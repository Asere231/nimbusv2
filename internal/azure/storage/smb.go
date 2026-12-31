package storage

import (
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/smb"
	"github.com/Asere231/nimbusv2/internal/winsec"
)

// The shares that REST serves, for a client that has one mounted. Both see one
// tree under one lock, so what one writes the other reads.
//
// An account's name is the user and either of its keys the password, as on
// Azure; an account that refuses its keys (allowSharedKeyAccess: false) refuses
// a mount with them too. A user of a domain logs in with neither: domain.go.

// SMB is what the SMB server asks of the accounts.
func (h *Handler) SMB() smb.Config {
	account := func(user string) *Account {
		// Some clients put a domain before the name: AZURE\account.
		user = user[strings.LastIndex(user, `\`)+1:]
		a := h.store.Account(strings.ToLower(user))
		if a == nil || h.settings(a).NoSharedKey {
			return nil
		}
		return a
	}
	return smb.Config{
		Secrets: func(user string) []string {
			if a := account(user); a != nil {
				keys, _ := a.keys()
				return keys[:]
			}
			return nil
		},
		Domain: h.domain, Domains: h.domains, Limit: h.shareLimit,
		Share: func(user, name string, who *smb.Person) (smb.Share, error) {
			a := account(user)
			if who != nil { // who needs no key
				a = h.store.Account(user)
			}
			if a == nil {
				return nil, smb.ErrDenied
			}
			s := a.Share(strings.ToLower(name))
			if s == nil || s.NFS {
				return nil, smb.ErrNotExist
			}
			return &mounted{h.store, a, s}, nil
		},
	}
}

type mounted struct {
	st *Store
	a  *Account
	s  *Share
}

// lock takes the share's lock, unless the share is gone.
func (m *mounted) lock() error {
	if m.a.Share(m.s.Name) != m.s || m.st.Account(m.a.Name) != m.a {
		return smb.ErrGone
	}
	m.s.mu.Lock()
	return nil
}

func (m *mounted) Open(path string) (smb.File, error) {
	if err := m.lock(); err != nil {
		return nil, err
	}
	defer m.s.mu.Unlock()
	parent, n := m.s.find(path)
	switch {
	case n != nil:
		return &mountedFile{m, n, path}, nil
	case parent == nil:
		return nil, smb.ErrNoParent
	case pathProblem(path) != "":
		return nil, smb.ErrName
	}
	return nil, smb.ErrNotExist
}

func (m *mounted) Make(path string, dir bool, by *smb.Person) (smb.File, error) {
	if pathProblem(path) != "" {
		return nil, smb.ErrName
	}
	if err := m.lock(); err != nil {
		return nil, err
	}
	defer m.s.mu.Unlock()
	parent, n := m.s.find(path)
	switch {
	case n != nil:
		return nil, smb.ErrExist
	case parent == nil:
		return nil, smb.ErrNoParent
	}
	var owner, group winsec.SID
	if by != nil {
		owner, group = by.SID, by.Group
	}
	n = m.s.addFor(parent, leafOf(path), dir, owner, group)
	parent.LastWrite = n.Created
	m.st.saveSharesSoon(m.a)
	return &mountedFile{m, n, path}, nil
}

func (m *mounted) Space() (total, free int64) {
	if m.lock() != nil {
		return 0, 0
	}
	defer m.s.mu.Unlock()
	total = m.s.Quota * gib
	return total, max(total-m.s.root.usage(), 0)
}

// mountedFile is a file that a client has open. It stays the same file whatever
// it is called by then, and after it was deleted.
type mountedFile struct {
	m    *mounted
	n    *node
	path string // when last looked
}

func (f *mountedFile) Key() any { return f.n }

func (f *mountedFile) Opened(delta int) {
	f.m.s.mu.Lock()
	defer f.m.s.mu.Unlock()
	f.n.mounts += delta
}

// where finds the file in its share again.
func (f *mountedFile) where() (parent *node, ok bool) {
	parent, n := f.m.s.find(f.path)
	if n == f.n {
		return parent, true
	}
	found := false
	f.m.s.root.walk("", func(path string, n *node) {
		if n == f.n {
			f.path, found = path, true
		}
	})
	if !found {
		return nil, false
	}
	parent, _ = f.m.s.find(f.path)
	return parent, true
}

func (f *mountedFile) facts(n *node, path string) smb.Info {
	return smb.Info{Name: n.Name, Path: path, ID: n.ID, Dir: n.dir(), Size: n.Size, Attributes: n.Attributes,
		Created: n.Created, LastWrite: n.LastWrite, Changed: n.Changed}
}

func (f *mountedFile) Info() (smb.Info, error) {
	if err := f.m.lock(); err != nil {
		return smb.Info{}, err
	}
	defer f.m.s.mu.Unlock()
	return f.facts(f.n, f.path), nil
}

func (f *mountedFile) Entries() ([]smb.Info, error) {
	if err := f.m.lock(); err != nil {
		return nil, err
	}
	defer f.m.s.mu.Unlock()
	out := []smb.Info{}
	for _, n := range f.n.list() {
		out = append(out, f.facts(n, strings.TrimPrefix(f.path+"/"+n.Name, "/")))
	}
	return out, nil
}

// into is a writer over a buffer of the right size.
type into struct{ rest []byte }

func (w *into) Write(p []byte) (int, error) {
	n := copy(w.rest, p)
	w.rest = w.rest[n:]
	return n, nil
}

func (f *mountedFile) ReadAt(p []byte, at int64) (int, error) {
	if err := f.m.lock(); err != nil {
		return 0, err
	}
	defer f.m.s.mu.Unlock()
	n := min(int64(len(p)), f.n.Size-at)
	if n <= 0 {
		return 0, nil
	}
	return int(n), f.n.data.read(&into{p[:n]}, at, at+n)
}

// change is every change of a file's content. A lease that REST gave stops it:
// a mount has no way to name one.
func (f *mountedFile) change(size int64, do func()) error {
	if err := f.m.lock(); err != nil {
		return err
	}
	defer f.m.s.mu.Unlock()
	switch {
	case f.n.Lease.held(time.Now().UTC()):
		return smb.ErrInUse
	case size > maxFileSize || !f.m.s.fits(size-f.n.Size):
		return smb.ErrFull
	}
	do()
	f.n.forgetCopy()
	f.n.touch()
	f.n.LastWrite, f.n.ContentMD5 = f.n.Modified, ""
	f.m.st.saveSharesSoon(f.m.a)
	return nil
}

func (f *mountedFile) WriteAt(p []byte, at int64) error {
	b := append([]byte(nil), p...)
	end := at + int64(len(b))
	return f.change(end, func() {
		f.n.put(at, b)
		f.n.Size = max(f.n.Size, end)
	})
}

func (f *mountedFile) Clear(from, to int64) error {
	return f.change(0, func() {
		if to = min(to, f.n.Size); from < to {
			f.n.clear(from, to)
		}
	})
}

func (f *mountedFile) Truncate(size int64) error {
	return f.change(size, func() {
		if size != f.n.Size {
			f.n.resize(size)
		}
	})
}

func (f *mountedFile) Set(c smb.Change) error {
	if err := f.m.lock(); err != nil {
		return err
	}
	defer f.m.s.mu.Unlock()
	f.n.touch()
	for _, t := range []struct {
		from *time.Time
		to   *time.Time
	}{{c.Created, &f.n.Created}, {c.LastWrite, &f.n.LastWrite}, {c.Changed, &f.n.Changed}} {
		if t.from != nil {
			*t.to = *t.from
		}
	}
	if c.Attributes != nil {
		f.n.Attributes = *c.Attributes
	}
	f.m.st.saveSharesSoon(f.m.a)
	return nil
}

func (f *mountedFile) Rename(to string, replace bool) error {
	if to == "" || pathProblem(to) != "" {
		return smb.ErrName
	}
	if err := f.m.lock(); err != nil {
		return err
	}
	defer f.m.s.mu.Unlock()
	was, ok := f.where()
	now := time.Now().UTC()
	switch {
	case !ok:
		return smb.ErrGone
	case was == nil || f.n.Lease.held(now): // the root, or leased
		return smb.ErrDenied
	case f.n.dir() && strings.HasPrefix(strings.ToLower(to), strings.ToLower(f.path)+"/"):
		return smb.ErrDenied
	}
	parent, old := f.m.s.find(to)
	switch {
	case parent == nil:
		return smb.ErrNoParent
	case old == nil || old == f.n: // its own name in another case is a rename too
	case !replace:
		return smb.ErrExist
	case old.dir() || f.n.dir() || old.Lease.held(now):
		return smb.ErrDenied
	}
	delete(was.children, strings.ToLower(f.n.Name))
	f.n.Name, f.path = leafOf(to), to
	parent.children[strings.ToLower(f.n.Name)] = f.n
	f.n.touch()
	was.LastWrite, parent.LastWrite = now, now
	f.m.st.saveSharesSoon(f.m.a)
	return nil
}

func (f *mountedFile) MayRemove() error {
	if err := f.m.lock(); err != nil {
		return err
	}
	defer f.m.s.mu.Unlock()
	return f.removable()
}

func (f *mountedFile) removable() error {
	switch {
	case f.n == f.m.s.root:
		return smb.ErrDenied
	case len(f.n.children) > 0:
		return smb.ErrNotEmpty
	case f.n.Lease.held(time.Now().UTC()):
		return smb.ErrInUse
	}
	return nil
}

func (f *mountedFile) Remove() error {
	if err := f.m.lock(); err != nil {
		return err
	}
	defer f.m.s.mu.Unlock()
	parent, ok := f.where()
	if !ok {
		return nil
	}
	if err := f.removable(); err != nil {
		return err
	}
	delete(parent.children, strings.ToLower(f.n.Name))
	parent.LastWrite = time.Now().UTC()
	f.m.st.saveSharesSoon(f.m.a)
	return nil
}

// Sync is a client's fsync: what it has written is on disk when it returns.
func (f *mountedFile) Sync() { f.m.st.SaveShares(f.m.a) }

// saveSharesSoon saves within a second. A mount writes far more often than a
// REST client does, and each save writes the account's list of files.
func (s *Store) saveSharesSoon(a *Account) {
	if a.sharesDue.CompareAndSwap(false, true) {
		time.AfterFunc(time.Second, func() {
			a.sharesDue.Store(false)
			s.SaveShares(a)
		})
	}
}

// FlushShares saves what saveSharesSoon still has to, as Nimbus stops.
func (s *Store) FlushShares() {
	for _, a := range s.Accounts() {
		if a.sharesDue.Load() {
			s.SaveShares(a)
		}
	}
}
