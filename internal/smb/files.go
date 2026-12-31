package smb

import (
	"errors"
	"github.com/Asere231/nimbusv2/internal/winsec"
	"strings"
	"time"
)

// What is asked of a file: opening, reading, writing, locking and closing it.

const (
	accessRead    = 0x1 // of a directory: listing it
	accessWrite   = 0x2
	accessAppend  = 0x4
	accessExecute = 0x20
	accessAttrs   = 0x100
	accessDelete  = 0x10000
	accessMax     = 0x02000000
	genericAll    = 0x10000000
	genericExec   = 0x20000000
	genericWrite  = 0x40000000
	genericRead   = 0x80000000
	fullAccess    = 0x001f01ff

	shareRead   = 1
	shareWrite  = 2
	shareDelete = 4

	optDirectory     = 0x1
	optFile          = 0x40
	optDeleteOnClose = 0x1000
)

const (
	howSupersede = iota
	howOpen
	howCreate
	howOpenIf
	howOverwrite
	howOverwriteIf
)

// open is one client's handle on a file.
type open struct {
	id            uint64
	tree          *tree
	file          File
	dir           bool
	access, share uint32
	state         *state
	deleteOnClose bool

	entries []Info // of a listing under way
	at      int
	pattern string
	begun   bool
}

// state is what every handle on one file shares.
type state struct {
	key    any
	opens  map[*open]bool
	doomed bool // it goes with the last handle
	locks  []lockRange
}

type lockRange struct {
	of        *open
	from, n   uint64
	exclusive bool
}

// open is what a request means by a FileId: its own, or all ones for the file
// of the related command before it.
func (q *request) open() *open {
	off := 8
	switch q.command {
	case cmdRead, cmdWrite, cmdSetInfo:
		off = 16
	case cmdQueryInfo:
		off = 24
	}
	id := le.Uint64(q.body[off+8:])
	if id == ^uint64(0) && q.flags&flagRelated != 0 {
		id = q.last
	}
	o := q.ses.opens[id]
	if o == nil || o.tree != q.tree {
		return nil
	}
	q.last = id
	return o
}

// createContext finds what a create carries beside its name (MS-SMB2 2.2.13.2).
func createContext(msg, body []byte, name string) []byte {
	if len(body) < 56 {
		return nil
	}
	in, ok := part(msg, int(le.Uint32(body[48:])), int(le.Uint32(body[52:])))
	for ok && len(in) >= 16 {
		next, at, n := int(le.Uint32(in)), int(le.Uint16(in[4:])), int(le.Uint16(in[6:]))
		from, size := int(le.Uint16(in[10:])), int(le.Uint32(in[12:]))
		if at+n <= len(in) && string(in[at:at+n]) == name && size <= winsec.Max && from+size <= len(in) {
			return in[from:][:size]
		}
		if next < 16 || next > len(in) {
			return nil
		}
		in = in[next:]
	}
	return nil
}

func generic(a uint32) uint32 {
	const read, write, exec = 0x00120089, 0x00120116, 0x001200a0
	for _, g := range [][2]uint32{{genericRead, read}, {genericWrite, write}, {genericExec, exec}, {genericAll, fullAccess}, {accessMax, fullAccess}} {
		if a&g[0] != 0 {
			a = a&^g[0] | g[1]
		}
	}
	return a
}

// kinds is an access as share modes see it.
func kinds(access uint32) (k uint32) {
	if access&(accessRead|accessExecute) != 0 {
		k |= shareRead
	}
	if access&(accessWrite|accessAppend) != 0 {
		k |= shareWrite
	}
	if access&accessDelete != 0 {
		k |= shareDelete
	}
	return k
}

func cleanPath(raw string) string {
	return strings.Trim(strings.ReplaceAll(raw, `\`, "/"), "/")
}

func (c *conn) create(q *request) ([]byte, status) {
	b := q.body
	raw, ok := part(q.msg, int(le.Uint16(b[44:])), int(le.Uint16(b[46:])))
	if !ok {
		return nil, statusInvalidParameter
	}
	if q.tree.share == nil {
		return nil, statusNameNotFound // no pipes
	}
	if len(q.ses.opens) >= maxOpens {
		return nil, statusInsufficient
	}
	path := cleanPath(fromUTF16(raw))
	how, opt := le.Uint32(b[36:]), le.Uint32(b[40:])
	attrs := le.Uint32(b[28:]) & attrSettable
	asked := le.Uint32(b[24:])
	o := &open{tree: q.tree, access: generic(asked), share: le.Uint32(b[32:]), deleteOnClose: opt&optDeleteOnClose != 0}
	if how > howOverwriteIf || opt&optDirectory != 0 && opt&optFile != 0 || o.deleteOnClose && o.access&accessDelete == 0 {
		return nil, statusInvalidParameter
	}

	// The whole of it under one lock, so that two clients that make the same
	// file, or open one in ways that exclude each other, cannot both succeed.
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	ses, secd := q.ses, (*winsec.Descriptor)(nil)
	file, err := q.tree.share.Open(path)
	action := uint32(1) // opened
	var in Info
	switch {
	case errors.Is(err, ErrNotExist) && how != howOpen && how != howOverwrite:
		if b := createContext(q.msg, b, "SecD"); b != nil { // the permissions come with it
			if secd, err = winsec.Parse(b); err != nil {
				return nil, statusInvalidSecurity
			}
			if secd.Owner != "" && !ses.mayOwn(secd) {
				return nil, statusInvalidOwner
			}
		}
		if ses.who != nil {
			// Who makes a file has the handle they asked for, whatever its
			// permissions come to be; the share's limit stays.
			if st := ses.mayAdd(q.tree, path, opt&optDirectory != 0); st != statusOK {
				return nil, st
			}
			if generic(asked&^accessMax)&^q.tree.limit() != 0 {
				return nil, statusAccessDenied
			}
			o.access &= q.tree.limit()
		}
		if file, err = q.tree.share.Make(path, opt&optDirectory != 0, ses.who); err != nil {
			return nil, statusOf(err)
		}
		if attrs != 0 && attrs != AttrArchive && opt&optDirectory == 0 {
			_ = file.Set(Change{Attributes: &attrs})
		}
		if secd != nil {
			parts := uint32(winsec.Owner | winsec.Group | winsec.DACL | winsec.SACL)
			if ses.who != nil {
				parts = winsec.DACL
			}
			if err := file.SetSecurity(secd, parts); err != nil {
				_ = file.Remove() // and not one with other permissions than were asked for
				return nil, statusOf(err)
			}
		}
		action = 2
	case err != nil:
		return nil, statusOf(err)
	case how == howCreate:
		return nil, statusNameCollision
	}
	if in, err = file.Info(); err != nil {
		return nil, statusOf(err)
	}
	o.file, o.dir = file, in.Dir
	st := s.files[file.Key()]
	if action != 2 {
		overwrite := how == howOverwrite || how == howOverwriteIf || how == howSupersede
		may, mst := ses.may(q.tree, path, file)
		if mst != statusOK {
			return nil, mst
		}
		if ses.who != nil && asked&accessMax != 0 {
			o.access &= may // all there is, and no less than what was named beside it
		}
		wants := o.access | generic(asked&^accessMax)
		if overwrite {
			wants |= accessWrite
		}
		switch {
		case wants&^may != 0 || ses.who != nil && o.access == 0 || o.deleteOnClose && o.access&accessDelete == 0:
			return nil, statusAccessDenied
		case st != nil && st.doomed:
			return nil, statusDeletePending
		case in.Dir && opt&optFile != 0:
			return nil, statusFileIsDirectory
		case !in.Dir && opt&optDirectory != 0:
			return nil, statusNotADirectory
		case in.Dir && overwrite:
			return nil, statusInvalidParameter
		case in.Attributes&AttrReadOnly != 0 && !in.Dir && wants&(accessWrite|accessAppend) != 0:
			// Asking for all there is gets what there is.
			if overwrite || asked&accessMax == 0 {
				return nil, statusAccessDenied
			}
			o.access &^= accessWrite | accessAppend
			wants = o.access
		case o.deleteOnClose && in.Attributes&AttrReadOnly != 0:
			return nil, statusCannotDelete
		}
		if st != nil {
			for other := range st.opens {
				if kinds(wants) == 0 || kinds(other.access) == 0 {
					continue // one that is for neither content nor deleting stops nobody
				}
				if kinds(wants)&^other.share != 0 || kinds(other.access)&^o.share != 0 {
					return nil, statusSharingViolation
				}
			}
		}
		if o.deleteOnClose {
			if err := file.MayRemove(); err != nil {
				return nil, statusOf(err)
			}
		}
		if overwrite {
			if err := file.Truncate(0); err != nil {
				return nil, statusOf(err)
			}
			attrs |= AttrArchive
			_ = file.Set(Change{Attributes: &attrs})
			if action = 3; how == howSupersede {
				action = 0
			}
			in, _ = file.Info()
		}
	}
	if st == nil {
		st = &state{key: file.Key(), opens: map[*open]bool{}}
		s.files[st.key] = st
	}
	s.nextID++
	o.id, o.state = s.nextID, st
	st.opens[o] = true
	file.Opened(1)
	q.ses.opens[o.id], q.last = o, o.id

	out := make([]byte, 88)
	le.PutUint16(out, 89)
	le.PutUint32(out[4:], action)
	putFacts(out[8:], in)
	le.PutUint64(out[64:], o.id)
	le.PutUint64(out[72:], o.id)
	return out, statusOK
}

// putFacts writes the four times, two sizes and the attributes, as Create,
// Close and FileNetworkOpenInformation all have them.
func putFacts(b []byte, in Info) {
	putTimes(b, in)
	le.PutUint64(b[32:], uint64(allocated(in)))
	le.PutUint64(b[40:], uint64(in.Size))
	le.PutUint32(b[48:], attributes(in))
}

func putTimes(b []byte, in Info) {
	le.PutUint64(b, fileTime(in.Created))
	le.PutUint64(b[8:], fileTime(in.LastWrite)) // the last access, which nothing keeps
	le.PutUint64(b[16:], fileTime(in.LastWrite))
	le.PutUint64(b[24:], fileTime(in.Changed))
}

func allocated(in Info) int64 { return (in.Size + 4095) &^ 4095 }

func attributes(in Info) uint32 {
	a := in.Attributes & attrSettable
	switch {
	case in.Dir:
		return a&^AttrArchive | AttrDirectory
	case a == 0:
		return AttrNormal
	}
	return a
}

func (c *conn) close(q *request, o *open) ([]byte, status) {
	out := make([]byte, 60)
	le.PutUint16(out, 60)
	if le.Uint16(q.body[2:])&1 != 0 {
		if in, err := o.file.Info(); err == nil {
			le.PutUint16(out[2:], 1)
			putFacts(out[8:], in)
		}
	}
	c.s.closeOpen(q.ses, o)
	return out, statusOK
}

// closeOpen lets a handle go, and with the last one a file that is to be
// deleted.
func (s *Server) closeOpen(ses *session, o *open) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(ses.opens, o.id)
	st := o.state
	if !st.opens[o] {
		return
	}
	delete(st.opens, o)
	o.file.Opened(-1)
	kept := st.locks[:0]
	for _, l := range st.locks {
		if l.of != o {
			kept = append(kept, l)
		}
	}
	st.locks = kept
	st.doomed = st.doomed || o.deleteOnClose
	if len(st.opens) > 0 {
		return
	}
	delete(s.files, st.key)
	if st.doomed {
		_ = o.file.Remove()
	}
}

// ---- content ----

func (c *conn) read(q *request, o *open) ([]byte, status) {
	b := q.body
	n, at := le.Uint32(b[4:]), int64(le.Uint64(b[8:]))
	switch {
	case o.dir:
		return nil, statusInvalidDevice
	case o.access&(accessRead|accessExecute) == 0:
		return nil, statusAccessDenied
	case n > maxIO || at < 0:
		return nil, statusInvalidParameter
	case c.s.blocked(o, at, int64(n), false):
		return nil, statusLockConflict
	}
	out := make([]byte, 16+int(n))
	got, err := o.file.ReadAt(out[16:], at)
	if err != nil {
		return nil, statusOf(err)
	}
	if got == 0 && n > 0 || uint32(got) < le.Uint32(b[32:]) {
		return nil, statusEndOfFile
	}
	le.PutUint16(out, 17)
	out[2] = headerLen + 16
	le.PutUint32(out[4:], uint32(got))
	return out[:16+got], statusOK
}

func (c *conn) writeFile(q *request, o *open) ([]byte, status) {
	b := q.body
	n, at := int(le.Uint32(b[4:])), int64(le.Uint64(b[8:]))
	data, ok := part(q.msg, int(le.Uint16(b[2:])), n)
	switch {
	case !ok || n > maxIO || at < 0 || at > 1<<62:
		return nil, statusInvalidParameter
	case o.dir:
		return nil, statusInvalidDevice
	case o.access&(accessWrite|accessAppend) == 0:
		return nil, statusAccessDenied
	case o.access&accessWrite == 0 && !atEnd(o, at): // who may only add
		return nil, statusAccessDenied
	case c.s.blocked(o, at, int64(n), true):
		return nil, statusLockConflict
	}
	if err := o.file.WriteAt(data, at); err != nil {
		return nil, statusOf(err)
	}
	if le.Uint32(b[44:])&1 != 0 { // write through
		o.file.Sync()
	}
	out := make([]byte, 16)
	le.PutUint16(out, 17)
	le.PutUint32(out[4:], uint32(n))
	return out, statusOK
}

func atEnd(o *open, at int64) bool {
	in, err := o.file.Info()
	return err == nil && at >= in.Size
}

// ---- locks ----

const (
	lockShared    = 1
	lockExclusive = 2
	lockUnlock    = 4
	lockNow       = 0x10
)

func overlap(a, an, b, bn uint64) bool {
	return an > 0 && bn > 0 && a <= b+bn-1 && b <= a+an-1
}

// blocked says whether somebody else's lock stops a read or a write. Locks are
// not only for those who ask, as they are on Linux.
func (s *Server) blocked(o *open, from, n int64, write bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range o.state.locks {
		if l.of != o && (write || l.exclusive) && overlap(l.from, l.n, uint64(from), uint64(n)) {
			return true
		}
	}
	return false
}

// take takes every lock of a request, or none.
func (s *Server) take(o *open, want []lockRange) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range want {
		for _, l := range o.state.locks {
			if (w.exclusive || l.exclusive) && overlap(l.from, l.n, w.from, w.n) {
				return false
			}
		}
	}
	o.state.locks = append(o.state.locks, want...)
	return true
}

func (c *conn) lock(q *request, o *open) (body []byte, st status, reply bool) {
	n := int(le.Uint16(q.body[2:]))
	raw, ok := part(q.msg, headerLen+24, 24*n)
	if !ok || n == 0 || n > 1000 || o.dir {
		return nil, statusInvalidParameter, true
	}
	if o.access&(accessRead|accessExecute|accessWrite|accessAppend) == 0 {
		return nil, statusAccessDenied, true
	}
	ok4 := []byte{4, 0, 0, 0}
	var want []lockRange
	wait := true
	for ; len(raw) > 0; raw = raw[24:] {
		l, flags := lockRange{of: o, from: le.Uint64(raw), n: le.Uint64(raw[8:])}, le.Uint32(raw[16:])
		if l.n > 0 && l.from+l.n-1 < l.from {
			return nil, statusInvalidParameter, true
		}
		if flags == lockUnlock {
			if len(want) > 0 {
				return nil, statusInvalidParameter, true
			}
			if !c.s.unlock(l) {
				return nil, statusRangeNotLocked, true
			}
			continue
		}
		switch flags &^ lockNow {
		case lockShared:
		case lockExclusive:
			l.exclusive = true
		default:
			return nil, statusInvalidParameter, true
		}
		wait = wait && flags&lockNow == 0
		want = append(want, l)
	}
	if len(want) == 0 || c.s.take(o, want) {
		return ok4, statusOK, true
	}
	if !wait || !q.alone {
		return nil, statusLockNotGranted, true
	}
	c.wait(q, o, want, ok4)
	return nil, statusOK, false
}

func (s *Server) unlock(l lockRange) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := l.of.state
	for i, h := range st.locks {
		if h.of == l.of && h.from == l.from && h.n == l.n {
			st.locks = append(st.locks[:i:i], st.locks[i+1:]...)
			return true
		}
	}
	return false
}

// wait answers that a lock is being waited for, and answers again when it is
// taken, the client gives up, or the file is closed.
func (c *conn) wait(q *request, o *open, want []lockRange, body []byte) {
	stop := make(chan struct{})
	id := q.message
	c.amu.Lock()
	if len(c.waiting) >= 256 || c.waiting[id] != nil {
		c.amu.Unlock()
		h := q.header
		h.flags, h.credits = flagResponse, max(h.charge, 1)
		b := h.answer(statusInsufficient, errorBody())
		q.ses.seal(b)
		c.write(b)
		return
	}
	c.waiting[id] = stop
	c.amu.Unlock()

	h := q.header
	h.flags, h.async = flagResponse|flagAsync, id
	h.credits = max(h.charge, min(h.credits, 256), 1)
	interim := h.answer(statusPending, errorBody())
	q.ses.seal(interim)
	c.write(interim)

	ses := q.ses
	c.s.wg.Add(1)
	go func() {
		defer c.s.wg.Done()
		st := statusOK
		for tick := 5 * time.Millisecond; !c.s.take(o, want); tick = min(2*tick, 100*time.Millisecond) {
			select {
			case <-stop:
				st = statusCancelled
			case <-c.gone:
				return
			case <-time.After(tick):
				if !c.s.isOpen(o) {
					st = statusRangeNotLocked
				}
			}
			if st != statusOK {
				break
			}
		}
		c.amu.Lock()
		delete(c.waiting, id)
		c.amu.Unlock()
		if st == statusOK && !c.s.isOpen(o) { // it closed as the lock came
			for _, l := range want {
				c.s.unlock(l)
			}
			st = statusRangeNotLocked
		}
		h.credits = 0
		if st != statusOK {
			body = errorBody()
		}
		b := h.answer(st, body)
		ses.seal(b)
		c.write(b)
	}()
}

func (s *Server) isOpen(o *open) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return o.state.opens[o]
}

func (c *conn) cancel(q *request) {
	id := q.message
	if q.flags&flagAsync != 0 {
		id = q.async
	}
	c.amu.Lock()
	defer c.amu.Unlock()
	if stop := c.waiting[id]; stop != nil {
		close(stop)
		delete(c.waiting, id)
	}
}
