package nfs

import (
	"errors"
	"hash/fnv"
	"net"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// place is a file handle taken apart: a node of an export, or one of the
// directories above them all, which the server makes up. The root has the
// accounts, and an account its shares.
type place struct {
	account, share string
	export         Export
	node           Node // nil above the exports
}

func (p *place) path() string { return path.Join("/", p.account, p.share) }

type fileKey struct {
	instance uint64
	path     string
	id       uint64
}

func (p *place) key(id uint64) fileKey { return fileKey{p.export.Instance(), p.path(), id} }

// handle is what a client keeps of a place. It means the same after a restart.
func (p *place) handle(id uint64) []byte {
	var instance uint64
	if p.node != nil {
		instance = p.export.Instance()
	}
	w := &writer{}
	w.u64(instance)
	w.u64(id)
	w.raw([]byte(p.path()))
	return w.b
}

func (s *Server) place(handle []byte) (*place, error) {
	r := &reader{b: handle}
	instance, id := r.u64(), r.u64()
	if r.bad || len(r.b) == 0 || r.b[0] != '/' {
		return nil, errBadHandle
	}
	p := &place{}
	p.account, p.share, _ = strings.Cut(string(r.b[1:]), "/")
	if p.share == "" {
		if p.account != "" && !slices.Contains(s.cfg.Exports.Accounts(), p.account) {
			return nil, ErrStale
		}
		return p, nil
	}
	p.export = s.cfg.Exports.Share(p.account, p.share)
	if p.export == nil || p.export.Instance() != instance {
		return nil, ErrStale
	}
	var err error
	p.node, err = p.export.Find(id)
	return p, err
}

func (p *place) attr() (Attr, error) {
	if p.node != nil {
		return p.node.Attr()
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(p.path()))
	return Attr{Kind: Dir, ID: h.Sum64()>>1 | 1<<62, Mode: 0o755, Links: 2, Change: uint64(time.Now().UnixNano()),
		Access: started, Modified: started, Changed: started}, nil
}

var started = time.Now()

// fileid is a node's number as a client sees it. The root of a share has 0, and
// no file has that.
func fileid(a Attr) uint64 { return a.ID + 2 }

// call is a compound under way: several operations, each about what the one
// before left as the current place. The first that fails is the last.
type call struct {
	s           *Server
	r           *reader
	w           *writer
	u           user
	here, saved *place
	ses         *session
	state       stateid // which an operation left for the next
}

func (c *call) client() *client { return c.ses.client }

func (s *Server) compound(nc net.Conn, r *reader, w *writer, u user) bool {
	tag, minor, n := r.opaque(1024), r.u32(), r.u32()
	if r.bad {
		return false
	}
	at := len(w.b)
	w.u32(0)
	w.opaque(tag)
	count := len(w.b)
	w.u32(0)
	end := func(status Errno, done int) bool {
		be.PutUint32(w.b[at:], uint32(status))
		be.PutUint32(w.b[count:], uint32(done))
		return true
	}
	if minor != 1 {
		return end(errMinorVersion, 0)
	}
	if n > maxOps {
		return end(errTooManyOps, 0)
	}
	c := &call{s: s, r: r, w: w, u: u}
	var slot *slot
	for i := range int(n) {
		op := r.u32()
		if r.bad {
			return end(errBadXDR, i)
		}
		known := operations[op]
		w.u32(op)
		status := len(w.b)
		w.u32(0)
		var err error
		switch {
		case len(w.b) > 2*maxRequest:
			err = Errno(10066) // too much to answer
		case op == opSequence:
			if i != 0 {
				err = errSequencePos
				break
			}
			var cached []byte
			slot, cached, err = c.sequence()
			if cached != nil {
				w.b = append(w.b[:at], cached...)
				return true
			}
		case known == nil && op >= 3 && op <= 58:
			err = errNotSupported
		case known == nil:
			be.PutUint32(w.b[status-4:], uint32(errIllegal))
			err = errIllegal
		case c.ses == nil && !alone[op]:
			err = errNotInSession
		default:
			err = known(c)
			if r.bad {
				err = errBadXDR
			}
			if err == nil && c.here != nil && c.here.account != "" && s.cfg.Closed != nil && s.cfg.Closed(nc, c.here.account) {
				err = ErrAccess
			}
		}
		if err != nil {
			var no Errno
			if !errors.As(err, &no) {
				no = ErrIO
			}
			// Only a lock that is refused says more than that it is.
			if no != errDenied {
				w.b = w.b[:status+4]
			}
			be.PutUint32(w.b[status:], uint32(no))
			end(no, i+1)
			s.finish(slot, w.b[at:])
			return true
		}
	}
	end(0, int(n))
	s.finish(slot, w.b[at:])
	return true
}

const opSequence = 53

// alone are the operations that need no session, as they make one or end it.
var alone = map[uint32]bool{41: true, 42: true, 43: true, 44: true, 57: true}

var operations map[uint32]func(*call) error

func init() {
	operations = map[uint32]func(*call) error{
		3: (*call).access, 4: (*call).close, 5: (*call).commit, 6: (*call).create, 9: (*call).getattr, 10: (*call).getfh,
		12: (*call).lock, 13: (*call).lockt, 14: (*call).locku, 15: (*call).lookup, 16: (*call).lookupp, 17: (*call).nverify,
		18: (*call).open, 21: (*call).downgrade, 22: (*call).putfh, 23: (*call).putroot, 24: (*call).putroot, 25: (*call).read,
		26: (*call).readdir, 27: (*call).readlink, 28: (*call).remove, 29: (*call).rename, 11: (*call).link, 31: (*call).restore, 32: (*call).save,
		33: (*call).secinfo, 34: (*call).setattr, 37: (*call).verify, 38: (*call).write, 41: (*call).bindConn, 42: (*call).exchangeID,
		43: (*call).createSession, 44: (*call).destroySession, 45: (*call).freeState, 52: (*call).secinfoNoName,
		55: (*call).testStates, 57: (*call).destroyClient, 58: (*call).reclaimComplete,
	}
}

// --- where -------------------------------------------------------------------

func (c *call) need() error {
	if c.here == nil {
		return errNoHandle
	}
	return nil
}

// needNode is the current place's node and what is known of it. The user is
// then who the export lets them be.
func (c *call) needNode() (Node, Attr, error) {
	if c.here == nil {
		return nil, Attr{}, errNoHandle
	}
	a, err := c.here.attr()
	if err == nil && c.here.node == nil {
		err = errNotSupported
	}
	return c.here.node, a, err
}

func (c *call) who() user {
	u := c.u
	if c.here != nil && c.here.export != nil {
		switch sq := c.here.export.Squash(); {
		case sq == AllSquash:
			return user{uid: nobody, gid: nobody}
		case sq == RootSquash:
			if u.uid == 0 {
				u.uid = nobody
			}
			if u.gid == 0 {
				u.gid = nobody
			}
			u.groups = slices.DeleteFunc(slices.Clone(u.groups), func(g uint32) bool { return g == 0 })
		}
	}
	return u
}

const (
	mayRead  = 4
	mayWrite = 2
	mayRun   = 1
)

func (u user) in(gid uint32) bool { return u.gid == gid || slices.Contains(u.groups, gid) }

// may is what the mode of a file lets a user do with it.
func (u user) may(a Attr) uint32 {
	switch {
	case u.uid == 0 && (a.Kind == Dir || a.Mode&0o111 != 0):
		return mayRead | mayWrite | mayRun
	case u.uid == 0:
		return mayRead | mayWrite
	case u.uid == a.UID:
		return a.Mode >> 6 & 7
	case u.in(a.GID):
		return a.Mode >> 3 & 7
	}
	return a.Mode & 7
}

func (u user) check(a Attr, want uint32) error {
	if u.may(a)&want != want {
		return ErrAccess
	}
	return nil
}

func (c *call) putroot() error { c.here = &place{}; return nil }

func (c *call) putfh() error {
	h := c.r.opaque(128)
	if c.r.bad {
		return errBadXDR
	}
	p, err := c.s.place(h)
	if err == nil {
		c.here = p
	}
	return err
}

func (c *call) getfh() error {
	if err := c.need(); err != nil {
		return err
	}
	a, err := c.here.attr()
	if err == nil {
		c.w.opaque(c.here.handle(a.ID))
	}
	return err
}

func (c *call) save() error {
	c.saved = c.here
	return c.need()
}

func (c *call) restore() error {
	if c.saved == nil {
		return errNoHandle
	}
	c.here = c.saved
	return nil
}

func goodName(name string) error {
	switch {
	case name == "":
		return ErrInval
	case len(name) > 255:
		return ErrNameTooLong
	case !utf8.ValidString(name):
		return ErrInval
	case strings.ContainsAny(name, "/\x00"):
		return ErrBadChar
	case name == "." || name == "..":
		return ErrBadName
	}
	return nil
}

// name reads the name of something in a directory.
func (c *call) name() (string, error) {
	name := c.r.text(4096)
	if c.r.bad {
		return "", errBadXDR
	}
	return name, goodName(name)
}

func (c *call) into(name string) error {
	h := c.here
	switch {
	case h.node != nil:
		a, err := h.node.Attr()
		if err != nil {
			return err
		}
		if a.Kind == Symlink {
			return errSymlink
		} else if a.Kind != Dir {
			return ErrNotDir
		}
		if err := c.who().check(a, mayRun); err != nil {
			return err
		}
		n, err := h.node.Lookup(name)
		if err == nil {
			c.here = &place{h.account, h.share, h.export, n}
		}
		return err
	case h.account != "":
		e := c.s.cfg.Exports.Share(h.account, name)
		if e == nil {
			return ErrNoEnt
		}
		root, err := e.Root()
		if err == nil {
			c.here = &place{h.account, name, e, root}
		}
		return err
	case !slices.Contains(c.s.cfg.Exports.Accounts(), name):
		return ErrNoEnt
	}
	c.here = &place{account: name}
	return nil
}

func (c *call) lookup() error {
	name, err := c.name()
	if err == nil {
		err = c.need()
	}
	if err != nil {
		return err
	}
	return c.into(name)
}

func (c *call) lookupp() error {
	if err := c.need(); err != nil {
		return err
	}
	h := c.here
	if h.node != nil {
		a, err := h.node.Attr()
		if err != nil {
			return err
		}
		if a.Kind != Dir {
			return ErrNotDir
		}
		if err := c.who().check(a, mayRun); err != nil {
			return err
		}
		n, err := h.node.Parent()
		if err != nil {
			return err
		}
		if n != nil {
			c.here = &place{h.account, h.share, h.export, n}
			return nil
		}
		c.here = &place{account: h.account}
		return nil
	}
	if h.account == "" {
		return ErrNoEnt
	}
	c.here = &place{}
	return nil
}

func (c *call) secinfo() error {
	if err := c.lookup(); err != nil {
		return err
	}
	return c.flavors()
}

func (c *call) secinfoNoName() error {
	parent := c.r.u32() == 1
	if err := c.need(); err != nil {
		return err
	}
	if parent {
		if err := c.lookupp(); err != nil {
			return err
		}
	}
	return c.flavors()
}

func (c *call) flavors() error {
	c.here = nil // which RFC 8881, 2.6.3.1.1.8, says both use up
	c.w.u32(1, 1)
	return nil
}

// --- attributes --------------------------------------------------------------

const (
	atSupported = 0
	atSize      = 4
	atError     = 11
	atHandle    = 19
	atMode      = 33
	atOwner     = 36
	atGroup     = 37
	atAccessSet = 48
	atModifySet = 54
)

var supported = bits(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 15, 16, 17, 18, 19, 20, 21, 22, 23, 26, 27, 28, 29, 30, 31, 33, 34, 35,
	36, 37, 41, 42, 43, 44, 45, 47, 48, 51, 52, 53, 54, 55, 75)

var settable = bits(atSize, atMode, atOwner, atGroup, atAccessSet, atModifySet)

const maxFile = 4 << 40

func (w *writer) time(t time.Time) {
	w.u64(uint64(t.Unix()))
	w.u32(uint32(t.Nanosecond()))
}

// attributes writes those that were asked for and that there are, in the order
// of their numbers.
func (c *call) attributes(w *writer, p *place, a Attr, want bitmap) {
	var have bitmap
	v := &writer{}
	var total, free int64
	if p.export != nil && (want.has(42) || want.has(43) || want.has(44)) {
		total, free = p.export.Space()
	}
	for n := range 32 * len(want) {
		if !want.has(n) || !supported.has(n) || n == atAccessSet || n == atModifySet {
			continue
		}
		switch n {
		case atSupported:
			v.bitmap(supported)
		case 1:
			v.u32(uint32(a.Kind))
		case 2: // a handle does not expire
			v.u32(0)
		case 3:
			v.u64(a.Change)
		case atSize:
			v.u64(uint64(a.Size))
		case 7, 16: // named attributes, names without case
			v.yes(false)
		case 5, 6, 9, 15, 17, 18, 26, 34:
			v.yes(true)
		case 8:
			if p.export != nil {
				v.u64(p.export.Instance())
				v.u64(1)
			} else {
				v.u64(0)
				v.u64(0)
			}
		case 10:
			v.u32(uint32(leaseTime / time.Second))
		case atError, 13:
			v.u32(0)
		case atHandle:
			v.opaque(p.handle(a.ID))
		case 20:
			v.u64(fileid(a))
		case 21, 22, 23:
			v.u64(1 << 30)
		case 27:
			v.u64(maxFile)
		case 28:
			v.u32(1)
		case 29:
			v.u32(255)
		case 30, 31:
			v.u64(maxIO)
		case atMode:
			v.u32(a.Mode)
		case 35:
			v.u32(a.Links)
		case atOwner:
			v.text(strconv.FormatUint(uint64(a.UID), 10))
		case atGroup:
			v.text(strconv.FormatUint(uint64(a.GID), 10))
		case 41:
			v.u32(0, 0)
		case 42, 43:
			v.u64(uint64(free))
		case 44:
			v.u64(uint64(total))
		case 45:
			v.u64(uint64(a.Used))
		case 47:
			v.time(a.Access)
		case 51:
			v.u64(0)
			v.u32(1)
		case 52:
			v.time(a.Changed)
		case 53:
			v.time(a.Modified)
		case 55: // where the share is mounted on, for its root
			if p.node != nil && a.ID == 0 {
				above, _ := (&place{account: p.account, share: p.share}).attr()
				v.u64(fileid(above))
			} else {
				v.u64(fileid(a))
			}
		case 75:
			v.bitmap(settable)
		}
		for len(have) <= n/32 {
			have = append(have, 0)
		}
		have[n/32] |= 1 << (n % 32)
	}
	w.bitmap(have)
	w.opaque(v.b)
}

func (c *call) getattr() error {
	want := c.r.bitmap()
	if err := c.need(); err != nil {
		return err
	}
	a, err := c.here.attr()
	if err == nil {
		c.attributes(c.w, c.here, a, want)
	}
	return err
}

func (c *call) compare() (bool, error) {
	want := c.r.bitmap()
	was := c.r.opaque(64 << 10)
	if err := c.need(); err != nil {
		return false, err
	}
	a, err := c.here.attr()
	if err != nil {
		return false, err
	}
	w := &writer{}
	c.attributes(w, c.here, a, want)
	now := &reader{b: w.b}
	have := now.bitmap()
	if !slices.Equal(have, want) {
		return false, errAttr
	}
	return string(now.opaque(1<<20)) == string(was), nil
}

func (c *call) verify() error {
	same, err := c.compare()
	if err == nil && !same {
		return errNotSame
	}
	return err
}

func (c *call) nverify() error {
	same, err := c.compare()
	if err == nil && same {
		return Errno(10009) // SAME
	}
	return err
}

// change is a set of attributes that a client sends.
type change struct {
	Set
	which       bitmap
	setsTimes   bool
	timeIsAsked bool // it says which, and not just now
}

func (c *call) readChange() (change, error) {
	var out change
	out.which = c.r.bitmap()
	v := &reader{b: c.r.opaque(64 << 10)}
	if c.r.bad {
		return out, errBadXDR
	}
	id := func() (*uint32, error) {
		n, err := strconv.ParseUint(v.text(1024), 10, 32)
		if err != nil {
			return nil, errBadOwner
		}
		u := uint32(n)
		return &u, nil
	}
	when := func() *time.Time {
		out.setsTimes = true
		t := time.Now()
		if v.u32() == 1 {
			out.timeIsAsked = true
			sec, nsec := int64(v.u64()), int64(v.u32())
			t = time.Unix(sec, nsec)
		}
		t = t.UTC()
		return &t
	}
	var err error
	for n := range 32 * len(out.which) {
		if !out.which.has(n) || err != nil {
			continue
		}
		switch n {
		case atSize:
			size := v.u64()
			if size > maxFile {
				return out, ErrFBig
			}
			s := int64(size)
			out.Size = &s
		case atMode:
			m := v.u32() & 0o7777
			out.Mode = &m
		case atOwner:
			out.UID, err = id()
		case atGroup:
			out.GID, err = id()
		case atAccessSet:
			out.Access = when()
		case atModifySet:
			out.Modified = when()
		default:
			return out, errAttr
		}
	}
	if err == nil && (v.bad || len(v.b) != 0) {
		err = errBadXDR
	}
	return out, err
}

// allowed says whether a user may make a change: what a mode is and whose a
// file is belong to its owner, and giving it away to root.
func (u user) allowed(a Attr, ch change) error {
	owner := u.uid == 0 || u.uid == a.UID
	switch {
	case ch.UID != nil && *ch.UID != a.UID && u.uid != 0,
		ch.GID != nil && *ch.GID != a.GID && !(u.uid == 0 || owner && u.in(*ch.GID)),
		(ch.Mode != nil || ch.UID != nil || ch.GID != nil) && !owner:
		return ErrPerm
	case ch.setsTimes && !owner && (ch.timeIsAsked || u.may(a)&mayWrite == 0):
		return ErrPerm
	}
	return nil
}

func (c *call) setattr() error {
	id := c.stateid()
	ch, err := c.readChange()
	if err != nil {
		return err
	}
	n, a, err := c.needNode()
	if err != nil {
		return err
	}
	u := c.who()
	if err := u.allowed(a, ch); err != nil {
		return err
	}
	if ch.Size != nil {
		if a.Kind == Dir {
			return ErrIsDir
		} else if a.Kind != File {
			return ErrInval
		}
		if err := c.mayUse(id, a, shareWrite); err != nil {
			return err
		}
	}
	if ch.Mode != nil && u.uid != 0 && !u.in(a.GID) {
		*ch.Mode &^= 0o2000
	}
	if err := n.Set(ch.Set); err != nil {
		return err
	}
	c.w.bitmap(ch.which)
	return nil
}

func (c *call) access() error {
	want := c.r.u32()
	if err := c.need(); err != nil {
		return err
	}
	a, err := c.here.attr()
	if err != nil {
		return err
	}
	may, got := c.who().may(a), uint32(0)
	if c.here.node == nil {
		may &^= mayWrite
	}
	// READ, LOOKUP, MODIFY, EXTEND, DELETE and EXECUTE
	if may&mayRead != 0 {
		got |= 0x01
	}
	if may&mayWrite != 0 {
		got |= 0x04 | 0x08
		if a.Kind == Dir {
			got |= 0x10
		}
	}
	if may&mayRun != 0 {
		if a.Kind == Dir {
			got |= 0x02
		} else {
			got |= 0x20
		}
	}
	c.w.u32(want&0x3f, want&got)
	return nil
}

// --- directories -------------------------------------------------------------

func (c *call) readdir() error {
	cookie, _ := c.r.u64(), c.r.take(8)
	c.r.u32()
	limit, want := int(min(c.r.u32(), maxIO)), c.r.bitmap()
	if err := c.need(); err != nil {
		return err
	}
	h := c.here
	type item struct {
		name string
		at   *place
		id   uint64
	}
	var items []item
	if h.node != nil {
		a, err := h.node.Attr()
		if err != nil {
			return err
		}
		if a.Kind != Dir {
			return ErrNotDir
		}
		if err := c.who().check(a, mayRead); err != nil {
			return err
		}
		all, err := h.node.List()
		if err != nil {
			return err
		}
		for _, e := range all {
			items = append(items, item{e.Name, &place{h.account, h.share, h.export, e.Node}, 0})
		}
	} else if h.account != "" {
		for i, name := range c.s.cfg.Exports.Shares(h.account) {
			if e := c.s.cfg.Exports.Share(h.account, name); e != nil {
				if root, err := e.Root(); err == nil {
					items = append(items, item{name, &place{h.account, name, e, root}, uint64(i) + 3})
				}
			}
		}
	} else {
		for i, name := range c.s.cfg.Exports.Accounts() {
			items = append(items, item{name, &place{account: name}, uint64(i) + 3})
		}
	}
	at := len(c.w.b)
	c.w.raw(make([]byte, 8))
	for i, e := range items {
		a, err := e.at.attr()
		if err != nil {
			continue // removed meanwhile
		}
		if e.id == 0 {
			e.id = fileid(a) // an entry keeps it, whatever else comes and goes
		}
		if e.id <= cookie {
			continue
		}
		one := &writer{}
		one.u32(1)
		one.u64(e.id)
		one.text(e.name)
		c.attributes(one, e.at, a, want)
		if len(c.w.b)-at+len(one.b)+8 > limit {
			if len(c.w.b)-at == 8 {
				return errTooSmall
			}
			c.w.u32(0, 0)
			return nil
		}
		c.w.raw(one.b)
		_ = i
	}
	c.w.u32(0, 1)
	return nil
}

func (c *call) readlink() error {
	n, a, err := c.needNode()
	if err != nil {
		return err
	}
	if a.Kind != Symlink {
		return ErrInval
	}
	target, err := n.Target()
	if err == nil {
		c.w.text(target)
	}
	return err
}

// changed writes what a directory was before a change and is after it.
func (c *call) changed(before uint64, dir Node) {
	a, _ := dir.Attr()
	c.w.yes(false) // something else may have come between
	c.w.u64(before)
	c.w.u64(a.Change)
}

// inside is the current place as a directory that the user may change.
func (c *call) inside() (Node, Attr, error) {
	n, a, err := c.needNode()
	switch {
	case err != nil:
		return nil, a, err
	case a.Kind != Dir:
		return nil, a, ErrNotDir
	}
	return n, a, c.who().check(a, mayWrite|mayRun)
}

// make makes something in a directory, for the user. A directory with the
// setgid bit gives its group on.
func (c *call) make(dir Node, d Attr, name string, kind Kind, ch change, target string) (Node, error) {
	u := c.who()
	mode, gid := uint32(0o644), u.gid
	switch kind {
	case Dir:
		mode = 0o755
	case Symlink:
		mode = 0o777
	}
	if ch.Mode != nil {
		mode = *ch.Mode
	}
	if d.Mode&0o2000 != 0 {
		gid = d.GID
		if kind == Dir {
			mode |= 0o2000
		}
	}
	mine := Attr{Kind: kind, UID: u.uid, GID: gid}
	if err := u.allowed(mine, ch); err != nil {
		return nil, err
	}
	n, err := dir.Make(name, kind, mode, u.uid, gid, target)
	if err != nil {
		return nil, err
	}
	ch.Mode = nil
	if ch.Set != (Set{}) {
		err = n.Set(ch.Set)
	}
	return n, err
}

func (c *call) create() error {
	kind, target := Kind(c.r.u32()), ""
	switch kind {
	case Symlink:
		target = c.r.text(4096)
	case Dir, Socket, Pipe:
	case 3, 4:
		return errNotSupported // a device
	default:
		return Errno(10007) // BADTYPE
	}
	name, err := c.name()
	if err != nil {
		return err
	}
	ch, err := c.readChange()
	if err != nil {
		return err
	}
	if ch.Size != nil || kind == Symlink && target == "" {
		return ErrInval
	}
	dir, d, err := c.inside()
	if err != nil {
		return err
	}
	n, err := c.make(dir, d, name, kind, ch, target)
	if err != nil {
		return err
	}
	c.changed(d.Change, dir)
	c.w.bitmap(ch.which)
	c.here = &place{c.here.account, c.here.share, c.here.export, n}
	return nil
}

// sticky keeps a user from what is another's in a directory like /tmp.
func (c *call) sticky(dir Node, d Attr, name string) error {
	u := c.who()
	if d.Mode&0o1000 == 0 || u.uid == 0 || u.uid == d.UID {
		return nil
	}
	n, err := dir.Lookup(name)
	if err != nil {
		return err
	}
	if a, err := n.Attr(); err != nil || a.UID != u.uid {
		return ErrAccess
	}
	return nil
}

func (c *call) remove() error {
	name, err := c.name()
	if err != nil {
		return err
	}
	dir, d, err := c.inside()
	if err == nil {
		err = c.sticky(dir, d, name)
	}
	if err == nil {
		err = dir.Remove(name)
	}
	if err == nil {
		c.changed(d.Change, dir)
	}
	return err
}

func (c *call) rename() error {
	from, err := c.name()
	if err != nil {
		return err
	}
	to, err := c.name()
	if err != nil {
		return err
	}
	if c.saved == nil || c.here == nil {
		return errNoHandle
	}
	target := c.here
	dst, t, err := c.inside()
	if err != nil {
		return err
	}
	c.here = c.saved
	defer func() { c.here = target }()
	src, d, err := c.inside()
	if err != nil {
		return err
	}
	if c.saved.path() != target.path() || c.saved.export.Instance() != target.export.Instance() {
		return ErrXDev
	}
	if err := c.sticky(src, d, from); err != nil {
		return err
	}
	if err := c.sticky(dst, t, to); err != nil && err != ErrNoEnt {
		return err
	}
	if err := src.Rename(from, dst, to); err != nil {
		return err
	}
	c.changed(d.Change, src)
	c.changed(t.Change, dst)
	return nil
}

// link gives the saved file one more name, in the current directory.
func (c *call) link() error {
	name, err := c.name()
	if err != nil {
		return err
	}
	if c.saved == nil || c.here == nil {
		return errNoHandle
	}
	dir, d, err := c.inside()
	if err != nil {
		return err
	}
	at := c.here
	c.here = c.saved
	n, a, err := c.needNode()
	c.here = at
	switch u := c.who(); {
	case err != nil:
		return err
	case a.Kind == Dir:
		return ErrIsDir
	case c.saved.path() != at.path() || c.saved.export.Instance() != at.export.Instance():
		return ErrXDev
	case u.uid != 0 && u.uid != a.UID && (a.Kind != File || a.Mode&0o6000 != 0 || u.check(a, mayRead|mayWrite) != nil):
		// As Linux with fs.protected_hardlinks: a link to what is not one's own
		// would keep it alive, or make a setuid program where it may be run.
		return ErrPerm
	}
	if err := dir.Link(name, n); err != nil {
		return err
	}
	c.changed(d.Change, dir)
	return nil
}
