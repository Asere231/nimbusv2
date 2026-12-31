package storage

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/nfs"
)

// NFS shares. Such a share is a Linux disk: names are told apart by case, and a
// file has an owner, a mode and perhaps the text of a symbolic link. So its files
// are not served over REST here, and the tree is this file's alone to change.
//
// Azure has them on premium FileStorage accounts that do not insist on HTTPS,
// which NFS is not.

// NFSProblem is why an account can have no NFS share, or "".
func NFSProblem(a AccountSettings) string {
	if a.Kind != "" && !strings.EqualFold(a.Kind, "FileStorage") || a.Kind == "" && !a.Premium {
		return "An NFS share needs a premium storage account of the kind FileStorage."
	}
	return ""
}

// RootSquash gives a setting its own spelling.
func RootSquash(raw string) (string, bool) {
	for _, s := range []string{"NoRootSquash", "RootSquash", "AllSquash"} {
		if strings.EqualFold(s, raw) {
			return s, true
		}
	}
	return "", false
}

func (s *Share) protocol() string {
	if s.NFS {
		return "NFS"
	}
	return "SMB"
}

func (s *Share) squash() string {
	if s.NFS && s.Squash == "" {
		return "NoRootSquash"
	}
	return s.Squash
}

// unixNode is what a node of an NFS share has beside the rest.
type unixNode struct {
	Kind   nfs.Kind  `json:"kind,omitempty"` // of one that is neither a file nor a directory
	Mode   uint32    `json:"mode"`
	UID    uint32    `json:"uid,omitempty"`
	GID    uint32    `json:"gid,omitempty"`
	Access time.Time `json:"accessed"`
	Target string    `json:"target,omitempty"`
	Links  uint32    `json:"-"` // how many names it has beside the first
}

func newUnix(dir bool, now time.Time) *unixNode {
	if dir {
		return &unixNode{Mode: 0o755, Access: now}
	}
	return &unixNode{Mode: 0o644, Access: now}
}

func (n *node) linked() bool { return n.unix != nil && n.unix.Links > 0 }

// ofProtocol makes a new share one of NFS, which keeps other things of a file.
func (s *Share) ofProtocol(isNFS bool) {
	if s.NFS = isNFS; isNFS {
		s.root.perm, s.perms = "", map[string][]byte{}
		s.root.unix = newUnix(true, s.root.Created)
	}
}

func (u *unixNode) saved() *unixNode {
	if u == nil {
		return nil
	}
	c := *u
	return &c
}

// Exports is what the NFS server asks of the accounts.
func (h *Handler) Exports() nfs.Exports { return exports{h} }

type exports struct{ h *Handler }

func (e exports) Accounts() []string {
	var out []string
	for _, a := range e.h.store.Accounts() {
		if len(e.Shares(a.Name)) > 0 {
			out = append(out, a.Name)
		}
	}
	slices.Sort(out)
	return out
}

func (e exports) Shares(account string) []string {
	a := e.h.store.Account(account)
	if a == nil || e.h.settings(a).HTTPSOnly {
		return nil
	}
	var out []string
	for _, s := range a.Shares() {
		if s.NFS {
			out = append(out, s.Name)
		}
	}
	return out
}

func (e exports) Share(account, name string) nfs.Export {
	a := e.h.store.Account(account)
	if a == nil || a.Name != account || e.h.settings(a).HTTPSOnly {
		return nil
	}
	s := a.Share(name)
	if s == nil || !s.NFS || s.Name != name {
		return nil
	}
	return exported{mounted{e.h.store, a, s}}
}

type exported struct{ mounted }

func (e exported) Instance() uint64 { return uint64(e.s.root.Created.UnixNano()) }

func (e exported) Squash() nfs.Squash {
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	switch e.s.Squash {
	case "RootSquash":
		return nfs.RootSquash
	case "AllSquash":
		return nfs.AllSquash
	}
	return nfs.NoSquash
}

func (e exported) Space() (total, free int64) {
	if e.enter() != nil {
		return 0, 0
	}
	defer e.s.mu.Unlock()
	total = e.s.Quota * gib
	return total, max(total-e.s.used, 0)
}

func (e exported) Root() (nfs.Node, error) { return e.Find(0) }

func (e exported) Find(id uint64) (nfs.Node, error) {
	if err := e.enter(); err != nil {
		return nil, err
	}
	defer e.s.mu.Unlock()
	n := e.s.byID[id]
	if n == nil {
		return nil, nfs.ErrStale
	}
	return &exportedNode{e, n}, nil
}

// enter takes the share's lock, and has its nodes ready to be found.
func (e exported) enter() error {
	if e.lock() != nil {
		return nfs.ErrStale
	}
	s := e.s
	if s.byID != nil {
		return nil
	}
	s.byID, s.used = map[uint64]*node{}, 0
	var add func(parent, n *node)
	add = func(parent, n *node) {
		if n.unix == nil {
			n.unix = &unixNode{Mode: 0o755, Access: n.LastWrite}
		}
		n.parent = parent
		if s.byID[n.ID] == nil { // and not once more for another name
			s.byID[n.ID] = n
			s.used += n.Size
		}
		s.change = max(s.change, uint64(n.Changed.UnixNano()))
		for _, c := range n.children {
			add(n, c)
		}
	}
	add(nil, s.root)
	return nil
}

// touched gives a node the time of now as that of its last change, and a later
// one than any change before had: a client that is shown the same twice believes
// what it has.
func (e exported) touched(n *node, content bool) {
	if e.s.touched(n); content {
		n.LastWrite = n.Modified
	}
	e.st.saveSharesSoon(e.a)
}

type exportedNode struct {
	e exported
	n *node
}

// in takes the lock for a node that is still in its share.
func (x *exportedNode) in() error {
	if err := x.e.enter(); err != nil {
		return err
	}
	if x.e.s.byID[x.n.ID] != x.n {
		x.e.s.mu.Unlock()
		return nfs.ErrStale
	}
	return nil
}

func (x *exportedNode) out() { x.e.s.mu.Unlock() }

func (n *node) kind() nfs.Kind {
	switch {
	case n.dir():
		return nfs.Dir
	case n.unix.Kind != 0:
		return n.unix.Kind
	}
	return nfs.File
}

func (x *exportedNode) Attr() (nfs.Attr, error) {
	if err := x.in(); err != nil {
		return nfs.Attr{}, err
	}
	defer x.out()
	n, u := x.n, x.n.unix
	a := nfs.Attr{Kind: n.kind(), ID: n.ID, Size: n.Size, Mode: u.Mode, UID: u.UID, GID: u.GID, Access: u.Access,
		Modified: n.LastWrite, Changed: n.Changed, Change: uint64(n.Changed.UnixNano()), Links: 1 + u.Links}
	for _, r := range n.data.ranges() {
		a.Used += r.End + 1 - r.Start
	}
	switch a.Kind {
	case nfs.Dir:
		a.Size, a.Used, a.Links = 4096, 4096, 2
		for _, c := range n.children {
			if c.dir() {
				a.Links++
			}
		}
	case nfs.Symlink:
		a.Size = int64(len(u.Target))
	}
	return a, nil
}

func (x *exportedNode) Set(c nfs.Set) error {
	if err := x.in(); err != nil {
		return err
	}
	defer x.out()
	n := x.n
	if c.Size != nil {
		if err := x.grow(*c.Size - n.Size); err != nil {
			return err
		}
		n.resize(*c.Size)
	}
	for _, f := range []struct{ from, to *uint32 }{{c.Mode, &n.unix.Mode}, {c.UID, &n.unix.UID}, {c.GID, &n.unix.GID}} {
		if f.from != nil {
			*f.to = *f.from
		}
	}
	x.e.touched(n, c.Size != nil)
	if c.Access != nil {
		n.unix.Access = *c.Access
	}
	if c.Modified != nil {
		n.LastWrite = *c.Modified
	}
	return nil
}

// grow counts what a file is about to be larger by, if there is room for it.
func (x *exportedNode) grow(by int64) error {
	if by > 0 && x.e.s.used+by > x.e.s.Quota*gib {
		return nfs.ErrNoSpace
	}
	x.e.s.used += by
	return nil
}

func (x *exportedNode) child(name string) (*node, error) {
	if !x.n.dir() {
		return nil, nfs.ErrNotDir
	}
	return x.n.children[name], nil
}

func (x *exportedNode) Lookup(name string) (nfs.Node, error) {
	if err := x.in(); err != nil {
		return nil, err
	}
	defer x.out()
	c, err := x.child(name)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, nfs.ErrNoEnt
	}
	return &exportedNode{x.e, c}, nil
}

func (x *exportedNode) Parent() (nfs.Node, error) {
	if err := x.in(); err != nil {
		return nil, err
	}
	defer x.out()
	if x.n.parent == nil {
		return nil, nil
	}
	return &exportedNode{x.e, x.n.parent}, nil
}

func (x *exportedNode) List() ([]nfs.Entry, error) {
	if err := x.in(); err != nil {
		return nil, err
	}
	defer x.out()
	out := make([]nfs.Entry, 0, len(x.n.children))
	for name, c := range x.n.children {
		out = append(out, nfs.Entry{Name: name, Node: &exportedNode{x.e, c}})
	}
	slices.SortFunc(out, func(a, b nfs.Entry) int {
		return cmp.Or(cmp.Compare(a.Node.(*exportedNode).n.ID, b.Node.(*exportedNode).n.ID), cmp.Compare(a.Name, b.Name))
	})
	return out, nil
}

func (x *exportedNode) Make(name string, kind nfs.Kind, mode, uid, gid uint32, target string) (nfs.Node, error) {
	if err := x.in(); err != nil {
		return nil, err
	}
	defer x.out()
	switch had, err := x.child(name); {
	case err != nil:
		return nil, err
	case had != nil:
		return nil, nfs.ErrExist
	}
	n := x.e.s.add(x.n, name, kind == nfs.Dir)
	n.unix = &unixNode{Mode: mode, UID: uid, GID: gid, Access: n.Created, Target: target}
	if kind != nfs.Dir && kind != nfs.File {
		n.unix.Kind = kind
	}
	x.e.touched(n, true)
	return &exportedNode{x.e, n}, nil
}

// Link gives a file one more name.
func (x *exportedNode) Link(name string, to nfs.Node) error {
	dst, ok := to.(*exportedNode)
	if !ok || dst.e.s != x.e.s {
		return nfs.ErrXDev
	}
	if err := x.in(); err != nil {
		return err
	}
	defer x.out()
	switch had, err := x.child(name); {
	case err != nil:
		return err
	case x.e.s.byID[dst.n.ID] != dst.n:
		return nfs.ErrStale
	case dst.n.dir():
		return nfs.ErrIsDir
	case had != nil:
		return nfs.ErrExist
	}
	x.e.s.link(x.n, name, dst.n)
	x.e.st.saveSharesSoon(x.e.a)
	return nil
}

func (s *Share) link(dir *node, name string, n *node) {
	n.unix.Links++
	s.put(dir, name, n)
	s.touched(n)
}

func (x *exportedNode) Remove(name string) error {
	if err := x.in(); err != nil {
		return err
	}
	defer x.out()
	c, err := x.child(name)
	switch {
	case err != nil:
		return err
	case c == nil:
		return nfs.ErrNoEnt
	case len(c.children) > 0:
		return nfs.ErrNotEmpty
	}
	x.e.s.remove(x.n, name)
	x.e.st.saveSharesSoon(x.e.a)
	return nil
}

func (x *exportedNode) Rename(name string, to nfs.Node, as string) error {
	dst, ok := to.(*exportedNode)
	if !ok || dst.e.s != x.e.s {
		return nfs.ErrXDev
	}
	if err := x.in(); err != nil {
		return err
	}
	defer x.out()
	c, err := x.child(name)
	if err != nil {
		return err
	}
	old, err := dst.child(as)
	switch {
	case err != nil:
		return err
	case c == nil:
		return nfs.ErrNoEnt
	case x.e.s.byID[dst.n.ID] != dst.n:
		return nfs.ErrStale
	case old == c:
		return nil
	}
	for at := dst.n; at != nil; at = at.parent {
		if at == c {
			return nfs.ErrInval // a directory into itself
		}
	}
	switch {
	case old == nil:
	case old.dir() != c.dir():
		return nfs.ErrExist
	case len(old.children) > 0:
		return nfs.ErrNotEmpty
	default:
		x.e.s.remove(dst.n, as)
	}
	delete(x.n.children, name)
	c.Name, c.parent = as, dst.n
	dst.n.children[as] = c
	x.e.touched(c, false)
	x.e.touched(x.n, true)
	if dst.n != x.n {
		x.e.touched(dst.n, true)
	}
	return nil
}

func (x *exportedNode) Target() (string, error) {
	if err := x.in(); err != nil {
		return "", err
	}
	defer x.out()
	return x.n.unix.Target, nil
}

func (x *exportedNode) ReadAt(p []byte, at int64) (int, error) {
	if err := x.in(); err != nil {
		return 0, err
	}
	defer x.out()
	n := min(int64(len(p)), x.n.Size-at)
	if n <= 0 {
		return 0, nil
	}
	return int(n), x.n.data.read(&into{p[:n]}, at, at+n)
}

func (x *exportedNode) WriteAt(p []byte, at int64) error {
	b := slices.Clone(p) // it is part of the whole message
	if err := x.in(); err != nil {
		return err
	}
	defer x.out()
	end := at + int64(len(b))
	if end > x.n.Size {
		if err := x.grow(end - x.n.Size); err != nil {
			return err
		}
		x.n.Size = end
	}
	x.n.put(at, b)
	x.e.touched(x.n, true)
	return nil
}

func (x *exportedNode) Sync() { x.e.st.SaveShares(x.e.a) }
