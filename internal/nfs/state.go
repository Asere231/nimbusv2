package nfs

import (
	"math"
	"slices"
	"time"
)

// What a client has here: a session, over which each call has a number so that
// one sent twice is carried out once, and what it has open and locked. All of it
// is lost when the server ends. A client is told that its session is not known,
// and then says again what it had.

type client struct {
	id        uint64
	owner     string
	verifier  [8]byte // of this run of the client
	confirmed bool
	seq       uint32 // of the last CREATE_SESSION, and what it was answered
	answer    []byte
	seen      time.Time
	sessions  int
	reclaimed bool
}

type session struct {
	id     [16]byte
	client *client
	slots  []slot
}

type slot struct {
	seq    uint32
	busy   bool
	answer []byte // nil for one that was not kept
}

type stateid struct {
	seq   uint32
	other [12]byte
}

type fileState struct {
	key    fileKey
	states map[*state]bool
	made   [8]byte // by which exclusive create, for one that is sent again
}

// state is a file that somebody has open, or the locks of one owner on it.
type state struct {
	stateid
	client *client
	file   *fileState
	owner  string
	access uint32
	open   *state // for locks, what they were taken with
	locks  []span
}

type span struct {
	from, to uint64 // to is after its last byte
	write    bool
}

const (
	shareRead  = 1
	shareWrite = 2
	keepAnswer = 16 << 10 // larger ones are not kept: they are reads
)

func (r *reader) stateid() (id stateid) {
	id.seq = r.u32()
	copy(id.other[:], r.take(12))
	return id
}

func (c *call) stateid() stateid {
	id := c.r.stateid()
	if id.seq == 1 && id.other == [12]byte{} {
		return c.state // the one that an operation before this left
	}
	return id
}

func (w *writer) stateid(id stateid) {
	w.u32(id.seq)
	w.raw(id.other[:])
}

func (s *Server) number() uint64 { s.next++; return s.next }

// drop forgets a client and all it had. s.mu is held, as for all that follow.
func (s *Server) drop(c *client) {
	for _, st := range s.states {
		if st.client == c {
			s.forget(st)
		}
	}
	for id, ses := range s.sessions {
		if ses.client == c {
			delete(s.sessions, id)
		}
	}
	delete(s.clients, c.id)
}

func (s *Server) forget(st *state) {
	delete(s.states, st.other)
	if delete(st.file.states, st); len(st.file.states) == 0 {
		delete(s.files, st.file.key)
	}
}

func (c *client) expired() bool { return time.Since(c.seen) > leaseTime+leaseTime/2 }

func (s *Server) dropExpired() {
	for _, c := range s.clients {
		if c.expired() {
			s.drop(c)
		}
	}
}

func (c *call) exchangeID() error {
	var verifier [8]byte
	copy(verifier[:], c.r.take(8))
	owner := c.r.text(1024)
	c.r.u32()
	if c.r.u32() != 0 { // protection of the state by Kerberos
		return errEncrUnsupported
	}
	if n := c.r.u32(); n > 1 {
		return errBadXDR
	} else if n == 1 {
		c.r.opaque(1024)
		c.r.opaque(1024)
		c.r.take(12)
	}
	if c.r.bad {
		return errBadXDR
	}
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	var cl *client
	for _, had := range s.clients {
		if had.owner == owner && had.verifier == verifier {
			cl = had
		}
	}
	if cl == nil {
		if len(s.clients) >= maxClients {
			if s.dropExpired(); len(s.clients) >= maxClients {
				return errDelay
			}
		}
		for _, had := range s.clients {
			if had.owner == owner && !had.confirmed {
				s.drop(had)
			}
		}
		cl = &client{id: s.number(), owner: owner, verifier: verifier}
		s.clients[cl.id] = cl
	}
	cl.seen = time.Now()
	flags := uint32(0x10000) // no pNFS
	if cl.confirmed {
		flags |= 1 << 31
	}
	c.w.u64(cl.id)
	c.w.u32(cl.seq+1, flags, 0)
	c.w.u64(0)
	c.w.text("nimbus")
	c.w.opaque(s.boot[:])
	c.w.u32(0)
	return nil
}

func (c *call) createSession() error {
	id, seq := c.r.u64(), c.r.u32()
	c.r.u32()
	var fore [6]uint32
	for i := range 2 {
		for j := range 6 {
			if v := c.r.u32(); i == 0 {
				fore[j] = v
			}
		}
		if n := c.r.u32(); n > 1 {
			return errBadXDR
		} else if n == 1 {
			c.r.u32()
		}
	}
	c.r.u32()
	n := c.r.u32()
	if n > 8 {
		return errBadXDR
	}
	for range n {
		switch c.r.u32() {
		case 0:
		case 1:
			c.r.u32()
			c.r.opaque(255)
			c.r.take(8)
			c.r.take(4 * int(min(c.r.u32(), 16)))
		default:
			return errBadXDR
		}
	}
	if c.r.bad {
		return errBadXDR
	}
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	cl := s.clients[id]
	switch {
	case cl == nil:
		return errStaleClient
	case seq == cl.seq && cl.answer != nil:
		c.w.raw(cl.answer)
		return nil
	case seq != cl.seq+1:
		return errMisordered
	case cl.sessions >= 16 || fore[5] == 0:
		return errResource
	}
	for _, had := range s.clients { // an earlier run of the same machine
		if had != cl && had.owner == cl.owner {
			s.drop(had)
		}
	}
	ses := &session{client: cl, slots: make([]slot, min(fore[5], maxSlots))}
	copy(ses.id[:], s.boot[:])
	be.PutUint64(ses.id[8:], s.number())
	s.sessions[ses.id] = ses
	cl.confirmed, cl.seq, cl.seen, cl.sessions = true, seq, time.Now(), cl.sessions+1
	w := &writer{}
	w.raw(ses.id[:])
	w.u32(seq, 0) // it survives no restart, and nobody is called back
	w.u32(0, min(fore[1], maxRequest), min(fore[2], maxRequest), min(fore[3], keepAnswer), min(fore[4], maxOps), uint32(len(ses.slots)), 0)
	w.u32(0, 4096, 4096, 0, 2, 1, 0)
	cl.answer = w.b
	c.w.raw(w.b)
	return nil
}

func (c *call) sessionID() (id [16]byte) {
	copy(id[:], c.r.take(16))
	return id
}

func (c *call) bindConn() error {
	id := c.sessionID()
	c.r.take(8)
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.s.sessions[id] == nil {
		return errBadSession
	}
	c.w.raw(id[:])
	c.w.u32(1, 0)
	return nil
}

func (c *call) destroySession() error {
	id := c.sessionID()
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	ses := c.s.sessions[id]
	if ses == nil {
		return errBadSession
	}
	ses.client.sessions--
	delete(c.s.sessions, id)
	return nil
}

func (c *call) destroyClient() error {
	id := c.r.u64()
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	cl := c.s.clients[id]
	switch {
	case cl == nil:
		return errStaleClient
	case cl.sessions > 0:
		return errClientBusy
	}
	c.s.drop(cl)
	return nil
}

func (c *call) reclaimComplete() error {
	one := c.r.yes()
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if one {
		return nil
	}
	if c.client().reclaimed {
		return errCompleteAlready
	}
	c.client().reclaimed = true
	return nil
}

// sequence begins every call of a session. cached is the answer to a call that
// was carried out already.
func (c *call) sequence() (sl *slot, cached []byte, err error) {
	id, seq, n, _ := c.sessionID(), c.r.u32(), c.r.u32(), c.r.u32()
	c.r.yes()
	if c.r.bad {
		return nil, nil, errBadXDR
	}
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	ses := s.sessions[id]
	if ses == nil {
		return nil, nil, errBadSession
	}
	if int(n) >= len(ses.slots) {
		return nil, nil, errBadSlot
	}
	sl = &ses.slots[n]
	switch {
	case sl.busy:
		return nil, nil, errDelay
	case seq == sl.seq && sl.answer != nil:
		return nil, sl.answer, nil
	case seq == sl.seq:
		return nil, nil, errRetryUncached
	case seq != sl.seq+1:
		return nil, nil, errMisordered
	}
	sl.seq, sl.busy, sl.answer = seq, true, nil
	ses.client.seen = time.Now()
	c.ses = ses
	c.w.raw(id[:])
	last := uint32(len(ses.slots) - 1)
	c.w.u32(seq, n, last, last, 0)
	return sl, nil, nil
}

func (s *Server) finish(sl *slot, answer []byte) {
	if sl == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sl.busy = false
	if len(answer) <= keepAnswer {
		sl.answer = slices.Clone(answer)
	}
}

// --- open files --------------------------------------------------------------

func (s *Server) fileOf(k fileKey) *fileState {
	f := s.files[k]
	if f == nil {
		f = &fileState{key: k, states: map[*state]bool{}}
		s.files[k] = f
	}
	return f
}

func (s *Server) newState(c *client, f *fileState, owner string) *state {
	st := &state{client: c, file: f, owner: owner}
	copy(st.other[:4], s.boot[:4])
	be.PutUint64(st.other[4:], s.number())
	s.states[st.other], f.states[st] = st, true
	return st
}

// find is a state that a client names.
func (c *call) find(id stateid) (*state, error) {
	st := c.s.states[id.other]
	switch {
	case st == nil || st.client != c.client() || id.seq > st.seq:
		return nil, errBadState
	case id.seq != 0 && id.seq < st.seq:
		return nil, errOldState
	}
	return st, nil
}

// mayUse says whether a file may be read or written with a state, and with none
// whether the user may. The owner always may: the mode counts when it is opened.
func (c *call) mayUse(id stateid, a Attr, how uint32) error {
	all := [12]byte(slices.Repeat([]byte{0xff}, 12))
	if id.other == [12]byte{} && id.seq == 0 || id.other == all {
		u, want := c.who(), uint32(mayRead)
		if how == shareWrite {
			want = mayWrite
		}
		if u.uid == a.UID {
			return nil
		}
		return u.check(a, want)
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	st, err := c.find(id)
	if err != nil {
		return err
	}
	if st.file.key != c.here.key(a.ID) {
		return errBadState
	}
	if st.open != nil {
		st = st.open
	}
	if st.access&how == 0 {
		return errOpenMode
	}
	return nil
}

func (c *call) open() error {
	c.r.u32()
	access, _ := c.r.u32()&3, c.r.u32()
	c.r.u64()
	owner := c.r.text(1024)
	const unchecked, guarded, exclusive, exclusive41 = 0, 1, 2, 3
	making, mode, ch, verifier := c.r.u32() == 1, uint32(0), change{}, [8]byte{}
	if making {
		mode = c.r.u32()
		if mode == exclusive || mode == exclusive41 {
			copy(verifier[:], c.r.take(8))
		}
		if mode > exclusive41 {
			return ErrInval
		}
		if mode != exclusive {
			var err error
			if ch, err = c.readChange(); err != nil {
				return err
			}
		}
	}
	claim := c.r.u32()
	name := ""
	switch claim {
	case 0:
		var err error
		if name, err = c.name(); err != nil {
			return err
		}
	case 1:
		c.r.u32()
	case 4:
	default:
		return errNotSupported
	}
	if c.r.bad {
		return errBadXDR
	}
	if access == 0 || claim != 0 && making {
		return ErrInval
	}
	n, a, err := c.needNode()
	if err != nil {
		return err
	}
	dir, before, made := n, a.Change, false
	if claim == 0 {
		if a.Kind != Dir {
			return ErrNotDir
		}
		if err := c.who().check(a, mayRun); err != nil {
			return err
		}
		n, err = dir.Lookup(name)
		if err == ErrNoEnt && making {
			if _, _, err := c.inside(); err != nil {
				return err
			}
			n, err = c.make(dir, a, name, File, ch, "")
			if err == ErrExist { // somebody was quicker
				n, err = dir.Lookup(name)
			} else {
				made = err == nil
			}
		}
		if err != nil {
			return err
		}
		if a, err = n.Attr(); err != nil {
			return err
		}
	}
	switch {
	case a.Kind == Dir:
		return ErrIsDir
	case a.Kind == Symlink:
		return errSymlink
	case a.Kind != File:
		return errWrongType
	}
	at := &place{c.here.account, c.here.share, c.here.export, n}
	key := at.key(a.ID)
	s := c.s
	again := false
	if making && !made {
		s.mu.Lock()
		again = verifier != [8]byte{} && s.files[key] != nil && s.files[key].made == verifier
		s.mu.Unlock()
		if mode != unchecked && !again {
			return ErrExist
		}
	}
	// A client that says it had the file open before a restart (claim 1) is asked
	// too. An owner may have shut out themself since, and goes on as they were.
	if u := c.who(); !made && !again && (claim != 1 || u.uid != a.UID) {
		want := uint32(0)
		if access&shareRead != 0 {
			want |= mayRead
		}
		if access&shareWrite != 0 {
			want |= mayWrite
		}
		// Running a program is reading it, for whoever may only run it.
		if may := u.may(a); may&want != want && !(want == mayRead && may&mayRun != 0) {
			return ErrAccess
		}
	}
	if making && !made && mode == unchecked && ch.Size != nil && *ch.Size == 0 && access&shareWrite != 0 {
		if err := n.Set(Set{Size: ch.Size}); err != nil {
			return err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.fileOf(key)
	var st *state
	for had := range f.states {
		if had.client == c.client() && had.owner == owner && had.open == nil {
			st = had
		}
	}
	if st == nil {
		if len(s.states) >= maxStates {
			s.dropExpired()
			if f = s.fileOf(key); len(s.states) >= maxStates {
				if len(f.states) == 0 {
					delete(s.files, key)
				}
				return errResource
			}
		}
		st = s.newState(c.client(), f, owner)
	}
	if made {
		f.made = verifier
	}
	st.access |= access
	st.seq++
	c.here, c.state = at, st.stateid
	c.w.stateid(st.stateid)
	c.changed(before, dir)
	c.w.u32(4) // locks may be asked for as POSIX has them
	if made {
		c.w.bitmap(ch.which)
	} else {
		c.w.bitmap(nil)
	}
	c.w.u32(0) // no delegation
	return nil
}

func (c *call) downgrade() error {
	id := c.stateid()
	c.r.u32()
	access := c.r.u32() & 3
	c.r.u32()
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	st, err := c.find(id)
	switch {
	case err != nil:
		return err
	case st.open != nil:
		return errBadState
	case access == 0 || access&^st.access != 0:
		return ErrInval
	}
	st.access = access
	st.seq++
	c.w.stateid(st.stateid)
	return nil
}

func (c *call) close() error {
	c.r.u32()
	id := c.stateid()
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	st, err := c.find(id)
	if err != nil {
		return err
	}
	if st.open != nil {
		return errBadState
	}
	for l := range st.file.states {
		if l.open == st && len(l.locks) > 0 {
			return errLocksHeld
		}
	}
	for l := range st.file.states {
		if l.open == st {
			c.s.forget(l)
		}
	}
	c.s.forget(st)
	c.w.stateid(stateid{seq: math.MaxUint32})
	return nil
}

func (c *call) read() error {
	id, at, count := c.stateid(), c.r.u64(), min(c.r.u32(), maxIO)
	n, a, err := c.file()
	if err != nil {
		return err
	}
	if err := c.mayUse(id, a, shareRead); err != nil {
		return err
	}
	if at >= uint64(a.Size) {
		c.w.u32(1, 0)
		return nil
	}
	// Read into the answer itself, with room for its length before it.
	head := len(c.w.b)
	c.w.raw(make([]byte, 8+int(min(uint64(count), uint64(a.Size)-at))))
	got, err := n.ReadAt(c.w.b[head+8:], int64(at))
	if err != nil {
		return err
	}
	c.w.b = c.w.b[:head+8+got]
	if at+uint64(got) >= uint64(a.Size) {
		be.PutUint32(c.w.b[head:], 1)
	}
	be.PutUint32(c.w.b[head+4:], uint32(got))
	c.w.raw(make([]byte, -got&3))
	return nil
}

func (c *call) file() (Node, Attr, error) {
	n, a, err := c.needNode()
	switch {
	case err != nil:
		return nil, a, err
	case a.Kind == Dir:
		return nil, a, ErrIsDir
	case a.Kind != File:
		return nil, a, errWrongType
	}
	return n, a, nil
}

func (c *call) write() error {
	id, at, stable, data := c.stateid(), c.r.u64(), c.r.u32(), c.r.opaque(maxIO)
	if c.r.bad {
		return errBadXDR
	}
	n, a, err := c.file()
	if err != nil {
		return err
	}
	if err := c.mayUse(id, a, shareWrite); err != nil {
		return err
	}
	if at > maxFile || at+uint64(len(data)) > maxFile {
		return ErrFBig
	}
	if len(data) > 0 {
		if err := n.WriteAt(data, int64(at)); err != nil {
			return err
		}
	}
	if stable != 0 {
		n.Sync()
		stable = 2
	}
	c.w.u32(uint32(len(data)), stable)
	c.w.raw(c.s.boot[:])
	return nil
}

func (c *call) commit() error {
	c.r.take(12)
	n, _, err := c.file()
	if err != nil {
		return err
	}
	n.Sync()
	c.w.raw(c.s.boot[:])
	return nil
}

func (c *call) testStates() error {
	n := c.r.u32()
	if n > 1024 {
		return errBadXDR
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.w.u32(n)
	for range n {
		_, err := c.find(c.r.stateid())
		no, _ := err.(Errno)
		c.w.u32(uint32(no))
	}
	return nil
}

func (c *call) freeState() error {
	id := c.stateid()
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	st, err := c.find(id)
	if err != nil {
		return err
	}
	if st.open == nil || len(st.locks) > 0 {
		return errLocksHeld
	}
	c.s.forget(st)
	return nil
}

// --- locks -------------------------------------------------------------------

func (c *call) span(kind uint32) (span, error) {
	from, length := c.r.u64(), c.r.u64()
	if c.r.bad {
		return span{}, errBadXDR
	}
	if kind < 1 || kind > 4 || length == 0 {
		return span{}, ErrInval
	}
	to := uint64(math.MaxUint64)
	if length != math.MaxUint64 {
		if to = from + length; to < from {
			return span{}, ErrInval
		}
	}
	return span{from, to, kind == 2 || kind == 4}, nil
}

// conflict is a lock of another that this one meets. One of a client that has
// not been heard of for longer than its lease is no longer there.
func (s *Server) conflict(f *fileState, mine *client, owner string, l span) (*state, span) {
	for again := true; again; {
		again = false
		for st := range f.states {
			if st.open == nil || st.client == mine && st.owner == owner {
				continue
			}
			for _, h := range st.locks {
				if h.from < l.to && l.from < h.to && (h.write || l.write) {
					if st.client != mine && st.client.expired() {
						s.drop(st.client)
						again = true
						break
					}
					return st, h
				}
			}
			if again {
				break
			}
		}
	}
	return nil, span{}
}

func (w *writer) denied(st *state, h span) error {
	length, kind := h.to-h.from, uint32(1)
	if h.to == math.MaxUint64 {
		length = math.MaxUint64
	}
	if h.write {
		kind = 2
	}
	w.u64(h.from)
	w.u64(length)
	w.u32(kind)
	w.u64(st.client.id)
	w.text(st.owner)
	return errDenied
}

// cut takes a range out of an owner's locks.
func cut(locks []span, l span) []span {
	var out []span
	for _, h := range locks {
		if h.to <= l.from || l.to <= h.from {
			out = append(out, h)
			continue
		}
		if h.from < l.from {
			out = append(out, span{h.from, l.from, h.write})
		}
		if l.to < h.to {
			out = append(out, span{l.to, h.to, h.write})
		}
	}
	return out
}

func (c *call) lock() error {
	kind := c.r.u32()
	c.r.yes()
	l, lerr := c.span(kind)
	fresh := c.r.yes()
	var id stateid
	owner := ""
	if fresh {
		c.r.u32()
		id = c.stateid()
		c.r.u32()
		c.r.u64()
		owner = c.r.text(1024)
	} else {
		id = c.stateid()
		c.r.u32()
	}
	if c.r.bad {
		return errBadXDR
	}
	if lerr != nil {
		return lerr
	}
	_, a, err := c.file()
	if err != nil {
		return err
	}
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := c.find(id)
	if err != nil {
		return err
	}
	if st.file.key != c.here.key(a.ID) || fresh != (st.open == nil) {
		return errBadState
	}
	open := st
	if fresh {
		st = nil
		for had := range open.file.states {
			if had.open != nil && had.client == c.client() && had.owner == owner {
				st = had
			}
		}
	} else {
		open, owner = st.open, st.owner
	}
	if need := map[bool]uint32{true: shareWrite, false: shareRead}[l.write]; open.access&need == 0 {
		return errOpenMode
	}
	if had, h := s.conflict(open.file, c.client(), owner, l); had != nil {
		return c.w.denied(had, h)
	}
	if st == nil {
		if len(s.states) >= maxStates {
			return errResource
		}
		st = s.newState(c.client(), open.file, owner)
		st.open = open
	}
	if len(st.locks) > 10000 {
		return errResource
	}
	st.locks = append(cut(st.locks, l), l)
	st.seq++
	c.state = st.stateid
	c.w.stateid(st.stateid)
	return nil
}

func (c *call) lockt() error {
	kind := c.r.u32()
	l, err := c.span(kind)
	if err != nil {
		return err
	}
	c.r.u64()
	owner := c.r.text(1024)
	_, a, err := c.file()
	if err != nil {
		return err
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if f := c.s.files[c.here.key(a.ID)]; f != nil {
		if had, h := c.s.conflict(f, c.client(), owner, l); had != nil {
			return c.w.denied(had, h)
		}
	}
	return nil
}

func (c *call) locku() error {
	kind := c.r.u32()
	c.r.u32()
	id := c.stateid()
	l, err := c.span(kind)
	if err != nil {
		return err
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	st, err := c.find(id)
	if err != nil {
		return err
	}
	if st.open == nil {
		return errBadState
	}
	st.locks = cut(st.locks, l)
	st.seq++
	c.state = st.stateid
	c.w.stateid(st.stateid)
	return nil
}
