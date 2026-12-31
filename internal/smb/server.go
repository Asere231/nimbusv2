// Package smb is an SMB 3 file server, as much of one as it takes for a Linux,
// macOS or Windows machine to mount an Azure file share: MS-SMB2 with dialects
// 3.0, 3.0.2 and 3.1.1, NTLMv2 and Kerberos logins, and signed messages. It knows nothing of
// Azure. Who may log in and what a share holds is asked of its Config.
//
// Left out: encryption, more than one channel, and everything by which
// a client keeps a file's content to itself (oplocks, leases, durable handles).
// So a client asks for each read and sends each write, and two that have one
// share mounted see the same file.
package smb

import (
	"bufio"
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"github.com/Asere231/nimbusv2/internal/krb"
	"github.com/Asere231/nimbusv2/internal/winsec"
	"io"
	"log"
	"net"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
)

// Share is a tree of files. A path has / between its parts and none at either
// end; "" is the root. Names are compared as the share likes to.
type Share interface {
	// Open finds what is at a path: ErrNotExist, or ErrNoParent where a
	// directory on the way is not there.
	Open(path string) (File, error)
	// Make makes an empty file or a directory: ErrExist where there is one.
	// It belongs to who made it, or for nil to whom its directory does.
	Make(path string, dir bool, by *Person) (File, error)
	// Space is the share's size and what is free of it, in bytes.
	Space() (total, free int64)
}

// File is one file or directory, whatever it is called by now.
type File interface {
	// Key is the same for every File of one file.
	Key() any
	// Opened says that a client has it open, or one less has.
	Opened(delta int)
	Info() (Info, error)
	Entries() ([]Info, error) // of a directory
	ReadAt(p []byte, at int64) (int, error)
	WriteAt(p []byte, at int64) error
	// Clear makes a range read as zeros. The size stays.
	Clear(from, to int64) error
	Truncate(size int64) error
	Set(Change) error
	Rename(to string, replace bool) error
	// Remove takes it out of the share. MayRemove says whether it could.
	Remove() error
	MayRemove() error
	Sync()
	// Security is its security descriptor. SetSecurity replaces the parts of it
	// that winsec's names say.
	Security() (*winsec.Descriptor, error)
	SetSecurity(d *winsec.Descriptor, parts uint32) error
}

// Info is what is known of a file.
type Info struct {
	Name, Path                  string // Path is from the share's root
	ID                          uint64
	Dir                         bool
	Size                        int64
	Attributes                  uint32 // beside AttrDirectory, which Dir says
	Created, LastWrite, Changed time.Time
}

// Change is what a client sets. A nil time and a nil Attributes stay.
type Change struct {
	Created, LastWrite, Changed *time.Time
	Attributes                  *uint32
}

const (
	AttrReadOnly  = 0x1
	AttrHidden    = 0x2
	AttrSystem    = 0x4
	AttrDirectory = 0x10
	AttrArchive   = 0x20
	AttrNormal    = 0x80
	attrSettable  = AttrReadOnly | AttrHidden | AttrSystem | AttrArchive
)

// Config is what the server asks.
type Config struct {
	// Secrets are the passwords a user may log in with, none for nobody's.
	Secrets func(user string) []string
	// Closed says whether a user's shares are closed to where a client is. Nil: none are.
	Closed func(c net.Conn, user string) bool
	// Share finds a share a user may mount: ErrNotExist or ErrDenied.
	// who is nil for one that logged in with a password.
	Share func(user, name string, who *Person) (Share, error)
	// Domain is that of a user's shares, false for none. Nil: none have one.
	Domain func(user string) (Domain, bool)
	// Domains says whether any user has one, and so whether to offer Kerberos.
	Domains func() bool
	// Limit is the most that the users of a domain may do in a user's shares.
	Limit func(user string) uint32
}

type Server struct {
	cfg  Config
	guid [16]byte

	mu     sync.Mutex // guards what is below, and each state's fields
	files  map[any]*state
	conns  map[*conn]bool
	nextID uint64
	closed bool
	lns    []net.Listener
	wg     sync.WaitGroup
}

func New(cfg Config) *Server {
	s := &Server{cfg: cfg, files: map[any]*state{}, conns: map[*conn]bool{}}
	_, _ = rand.Read(s.guid[:])
	var b [8]byte
	_, _ = rand.Read(b[:])
	s.nextID = le.Uint64(b[:]) >> 16 // a session's id is no secret, but need not be 1
	return s
}

func (s *Server) id() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	return s.nextID
}

// Serve accepts connections until the listener is closed.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ln.Close()
	}
	s.lns = append(s.lns, ln)
	s.mu.Unlock()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		c := &conn{s: s, nc: nc, sessions: map[uint64]*session{}, waiting: map[uint64]chan struct{}{}, gone: make(chan struct{}), done: make(chan struct{})}
		s.mu.Lock()
		if s.closed || len(s.conns) >= 1000 {
			s.mu.Unlock()
			_ = nc.Close()
			continue
		}
		s.conns[c] = true
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			c.serve()
		}()
	}
}

// Close ends every connection and waits for them.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	for _, ln := range s.lns {
		_ = ln.Close()
	}
	for c := range s.conns {
		_ = c.nc.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// conn is one TCP connection. Its messages are carried out one after another,
// except for a lock that waits.
type conn struct {
	s  *Server
	nc net.Conn

	wmu  sync.Mutex    // one answer at a time
	gone chan struct{} // the client is
	done chan struct{} // and what it had open is closed

	dialect  uint16
	preauth  [64]byte
	asked    []byte // the fixed part of the client's Negotiate, for the 3.0 check
	dialects []uint16
	sessions map[uint64]*session
	ready    bool              // somebody has logged in
	owned    map[uint64]string // whose each session is; guarded by the server's mu

	amu     sync.Mutex
	waiting map[uint64]chan struct{} // locks being waited for, by message
}

type session struct {
	id        uint64
	user      string
	secret    string    // the password it logged in with, or that opened its ticket
	who       *Person   // of a domain; nil for the account itself
	ends      time.Time // with the ticket
	proven    func()    // what is done once it has signed something; nil after that
	sign      *cmac
	ready     bool
	preauth   [64]byte
	challenge [8]byte
	trees     map[uint32]*tree
	opens     map[uint64]*open
}

type tree struct {
	id    uint32
	share Share         // nil for IPC$
	limit func() uint32 // of a domain's users
	name  string
}

const (
	maxIO        = 1 << 20
	maxMessage   = maxIO + 64<<10
	maxStranger  = 64 << 10 // before anybody has logged in
	loginTime    = 30 * time.Second
	maxOpens     = 16384
	maxSessions  = 64
	maxTrees     = 256
	capLargeMTU  = 4
	signRequired = 3 // enabled and required
	dialect300   = 0x0300
	dialect302   = 0x0302
	dialect311   = 0x0311
	dialectAny   = 0x02ff
)

func (c *conn) serve() {
	defer func() {
		// A message that breaks this connection breaks no other.
		if r := recover(); r != nil {
			log.Printf("nimbus: a mounted share's connection was ended by a fault in Nimbus: %v\n%s", r, debug.Stack())
		}
		close(c.gone)
		_ = c.nc.Close()
		for _, ses := range c.sessions {
			c.s.end(ses)
		}
		c.s.mu.Lock()
		delete(c.s.conns, c)
		c.s.mu.Unlock()
		close(c.done)
	}()
	r := bufio.NewReaderSize(c.nc, 64<<10)
	_ = c.nc.SetReadDeadline(time.Now().Add(loginTime))
	for {
		var h [4]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return
		}
		n, limit := int(binary.BigEndian.Uint32(h[:])), maxStranger
		if c.ready {
			limit = maxMessage
		}
		if n > limit { // the first byte is 0 in every message there is
			return
		}
		msg := make([]byte, n)
		if _, err := io.ReadFull(r, msg); err != nil {
			return
		}
		if !c.message(msg) {
			return
		}
	}
}

func (c *conn) write(msg []byte) bool {
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(len(msg)))
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.nc.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	bufs := net.Buffers{h[:], msg}
	_, err := bufs.WriteTo(c.nc)
	return err == nil
}

// request is one command, with what the ones before it in the same message left.
type request struct {
	header
	msg    []byte // the command from its header on
	body   []byte
	ses    *session
	tree   *tree
	last   uint64 // the open that a related command means
	failed status // of the Create before, for what is related to it
	alone  bool
}

// message carries out one message, which is one command or several. It answers
// false when the connection should end.
func (c *conn) message(msg []byte) bool {
	if len(msg) >= 4 && string(msg[:4]) == "\xffSMB" {
		return c.oldNegotiate(msg)
	}
	var out []byte
	var req request
	for first := true; ; first = false {
		h, ok := parseHeader(msg)
		if !ok || h.flags&flagResponse != 0 || len(out) > 8*maxIO { // no client asks for so much at once
			return false
		}
		one := msg
		if h.next != 0 {
			if h.next%8 != 0 || h.next < headerLen || int(h.next) > len(msg) {
				return false
			}
			one, msg = msg[:h.next], msg[h.next:]
		}
		if h.flags&flagRelated != 0 && !first {
			h.session, h.tree = req.session, req.header.tree
		} else {
			req = request{}
		}
		req.header, req.msg, req.body, req.alone = h, one, one[headerLen:], first && h.next == 0
		body, st, reply := c.run(&req)
		if st == statusSessionDeleted && !c.ready {
			return false // a stranger's guess
		}
		if reply {
			ans := h
			ans.flags = flagResponse | h.flags&flagRelated
			ans.next = 0
			ans.session, ans.tree = req.session, req.header.tree
			ans.credits = max(h.charge, min(h.credits, 256), 1)
			if body == nil {
				body = errorBody()
			}
			b := ans.answer(st, body)
			if h.next != 0 {
				b = pad8(b)
				le.PutUint32(b[20:], uint32(len(b)))
			}
			switch {
			case h.command == cmdNegotiate:
				c.mix(&c.preauth, b)
			case h.command == cmdSessionSetup && req.ses != nil && !req.ses.ready:
				c.mix(&req.ses.preauth, b)
			case req.ses != nil && req.ses.sign != nil:
				req.ses.seal(b)
			}
			out = append(out, b...)
		}
		if h.next == 0 {
			break
		}
	}
	return len(out) == 0 || c.write(out)
}

// mix is the hash over the messages of a login that 3.1.1 makes its keys from,
// so that nobody in between can have changed one.
func (c *conn) mix(h *[64]byte, msg []byte) {
	d := sha512.New()
	d.Write(h[:])
	d.Write(msg)
	d.Sum(h[:0])
}

func (ses *session) seal(b []byte) {
	le.PutUint32(b[16:], le.Uint32(b[16:])|flagSigned)
	clear(b[48:64])
	sum := ses.sign.sum(b)
	copy(b[48:64], sum[:])
}

// signed checks a request's signature.
func (ses *session) signed(h header, msg []byte) bool {
	if h.flags&flagSigned == 0 {
		return false
	}
	var had [16]byte
	copy(had[:], msg[48:64])
	clear(msg[48:64])
	sum := ses.sign.sum(msg)
	copy(msg[48:64], had[:])
	return sum == had
}

// fixed is each command's StructureSize. A body shorter than that is refused, so
// that what reads its fields need not look.
var fixed = [...]uint16{36, 25, 4, 9, 4, 57, 24, 24, 49, 49, 48, 57, 4, 4, 33, 32, 41, 33, 24}

// run carries out one command. reply is false for the ones nobody answers.
func (c *conn) run(q *request) (body []byte, st status, reply bool) {
	if int(q.command) >= len(fixed) {
		return nil, statusInvalidParameter, true
	}
	if size := fixed[q.command]; len(q.body) < int(size&^1) || le.Uint16(q.body) != size {
		return nil, statusInvalidParameter, true
	}
	switch q.command {
	case cmdNegotiate:
		body, st = c.negotiate(q)
		return body, st, true
	case cmdSessionSetup:
		body, st = c.sessionSetup(q)
		return body, st, true
	}
	if q.ses = c.sessions[q.session]; q.ses == nil || !q.ses.ready {
		q.ses = nil
		return nil, statusSessionDeleted, q.command != cmdCancel
	}
	if !q.ses.signed(q.header, q.msg) {
		return nil, statusAccessDenied, q.command != cmdCancel
	}
	q.ses.prove()
	if !c.s.good(q.ses) {
		// The password was changed, or the user may not log in any more, or the
		// ticket has ended. That
		// ends what was opened with it, and not only the next login.
		c.s.end(q.ses)
		delete(c.sessions, q.session)
		return nil, statusSessionDeleted, q.command != cmdCancel
	}
	if c.s.cfg.Closed != nil && c.s.cfg.Closed(c.nc, q.ses.user) {
		return nil, statusAccessDenied, q.command != cmdCancel
	}
	if q.flags&flagRelated != 0 && q.failed != statusOK {
		return nil, q.failed, true
	}
	switch q.command {
	case cmdCancel:
		c.cancel(q)
		return nil, statusOK, false
	case cmdEcho:
		return []byte{4, 0, 0, 0}, statusOK, true
	case cmdLogoff:
		c.s.end(q.ses)
		delete(c.sessions, q.session)
		return []byte{4, 0, 0, 0}, statusOK, true
	case cmdTreeConnect:
		body, st = c.treeConnect(q)
		return body, st, true
	}
	if q.tree = q.ses.trees[q.header.tree]; q.tree == nil {
		return nil, statusNameDeleted, true
	}
	switch q.command {
	case cmdTreeDisconnect:
		c.s.leave(q.ses, q.tree)
		return []byte{4, 0, 0, 0}, statusOK, true
	case cmdCreate:
		body, st = c.create(q)
		q.failed = st
		return body, st, true
	case cmdIoctl:
		body, st = c.ioctl(q)
		return body, st, true
	case cmdChangeNotify, cmdOplockBreak:
		return nil, statusNotSupported, true
	}
	o := q.open()
	if o == nil {
		return nil, statusFileClosed, true
	}
	switch q.command {
	case cmdClose:
		body, st = c.close(q, o)
	case cmdFlush:
		o.file.Sync()
		body = []byte{4, 0, 0, 0}
	case cmdRead:
		body, st = c.read(q, o)
	case cmdWrite:
		body, st = c.writeFile(q, o)
	case cmdLock:
		return c.lock(q, o)
	case cmdQueryDirectory:
		body, st = c.queryDirectory(q, o)
	case cmdQueryInfo:
		body, st = c.queryInfo(q, o)
	case cmdSetInfo:
		body, st = c.setInfo(q, o)
	}
	return body, st, true
}

// ---- negotiate ----

// oldNegotiate answers a client that begins in SMB 1 to find out what there is:
// it is told to ask again in SMB 2.
func (c *conn) oldNegotiate(msg []byte) bool {
	if c.dialect != 0 || !strings.Contains(string(msg), "SMB 2.???") {
		return false
	}
	h := header{command: cmdNegotiate, credits: 1, flags: flagResponse}
	return c.write(h.answer(statusOK, c.negotiated(dialectAny, nil)))
}

func (c *conn) negotiate(q *request) ([]byte, status) {
	if c.dialect != 0 {
		return nil, statusInvalidParameter
	}
	b := q.body
	list, ok := part(q.msg, headerLen+36, 2*int(le.Uint16(b[2:])))
	if !ok {
		return nil, statusInvalidParameter
	}
	best := uint16(0)
	c.dialects = nil
	for i := 0; i+1 < len(list); i += 2 {
		d := le.Uint16(list[i:])
		c.dialects = append(c.dialects, d)
		if (d == dialect300 || d == dialect302 || d == dialect311) && d > best {
			best = d
		}
	}
	if best == 0 {
		return nil, statusNotSupported
	}
	var contexts []byte
	if best == dialect311 {
		if !offersSHA512(q.msg, int(le.Uint32(b[28:])), int(le.Uint16(b[32:]))) {
			return nil, statusInvalidParameter
		}
		contexts = make([]byte, 8+6+32)
		le.PutUint16(contexts, 1)
		le.PutUint16(contexts[2:], 6+32)
		le.PutUint16(contexts[8:], 1)
		le.PutUint16(contexts[10:], 32)
		le.PutUint16(contexts[12:], 1)
		_, _ = rand.Read(contexts[14:])
	}
	c.dialect, c.asked = best, slices.Clone(b[:36])
	c.mix(&c.preauth, q.msg)
	return c.negotiated(best, contexts), statusOK
}

func offersSHA512(msg []byte, off, n int) bool {
	for ; n > 0 && n < 100; n-- {
		h, ok := part(msg, off, 8)
		if !ok {
			return false
		}
		size := int(le.Uint16(h[2:]))
		data, ok := part(msg, off+8, size)
		if !ok {
			return false
		}
		if le.Uint16(h) == 1 && size >= 6 {
			for i := 0; i < int(le.Uint16(data)) && 4+2*i+2 <= size; i++ {
				if le.Uint16(data[4+2*i:]) == 1 {
					return true
				}
			}
		}
		off += (8 + size + 7) &^ 7
	}
	return false
}

func (c *conn) negotiated(dialect uint16, contexts []byte) []byte {
	b := make([]byte, 64)
	le.PutUint16(b, 65)
	le.PutUint16(b[2:], signRequired)
	le.PutUint16(b[4:], dialect)
	copy(b[8:], c.s.guid[:])
	le.PutUint32(b[24:], capLargeMTU)
	le.PutUint32(b[28:], maxIO)
	le.PutUint32(b[32:], maxIO)
	le.PutUint32(b[36:], maxIO)
	le.PutUint64(b[40:], fileTime(time.Now()))
	offer := spnegoOffer(c.s.cfg.Domains != nil && c.s.cfg.Domains())
	le.PutUint16(b[56:], headerLen+64)
	le.PutUint16(b[58:], uint16(len(offer)))
	b = append(b, offer...)
	if contexts != nil {
		b = pad8(b) // the header is 64 bytes, so this is 8 from its beginning too
		le.PutUint16(b[6:], 1)
		le.PutUint32(b[60:], uint32(headerLen+len(b)))
		b = append(b, contexts...)
	}
	return b
}

// ---- login ----

func (c *conn) sessionSetup(q *request) ([]byte, status) {
	b := q.body
	token, ok := part(q.msg, int(le.Uint16(b[12:])), int(le.Uint16(b[14:])))
	if !ok || c.dialect == 0 || b[2] != 0 { // a flag is a second channel
		return nil, statusInvalidParameter
	}
	if request := findToken(token, 0, krb.Request); request != nil {
		return c.ticketSetup(q, token, request)
	}
	msg, wrapped := unwrapSPNEGO(token)
	answer := func(done bool, tok []byte, st status) ([]byte, status) {
		if wrapped {
			tok = spnegoAnswer(done, tok)
		}
		out := make([]byte, 8, 8+len(tok))
		le.PutUint16(out, 9)
		le.PutUint16(out[4:], headerLen+8)
		le.PutUint16(out[6:], uint16(len(tok)))
		return append(out, tok...), st
	}
	switch ntlmType(msg) {
	case 1:
		ses, st := c.newSession(q)
		if st != statusOK {
			return nil, st
		}
		_, _ = rand.Read(ses.challenge[:])
		return answer(false, ntlmChallenge(msg, ses.challenge, time.Now()), statusMoreProcessing)
	case 3:
		ses := c.sessions[q.session]
		if ses == nil || ses.ready {
			return nil, statusSessionDeleted
		}
		user, secret, key, ok := ntlmLogin(msg, ses.challenge, c.s.cfg.Secrets)
		if !ok {
			delete(c.sessions, ses.id)
			return nil, statusLogonFailure
		}
		c.mix(&ses.preauth, q.msg)
		ses.user, ses.secret = user, secret
		c.loggedIn(q, ses, key, user)
		return answer(true, nil, statusOK)
	}
	return nil, statusInvalidParameter
}

// newSession begins one, for the first message of a login.
func (c *conn) newSession(q *request) (*session, status) {
	if len(c.sessions) >= maxSessions {
		return nil, statusInsufficient
	}
	if q.session != 0 { // logging in again on a session there is
		if c.sessions[q.session] == nil {
			return nil, statusSessionDeleted
		}
		return nil, statusNotSupported
	}
	ses := &session{id: c.s.id(), preauth: c.preauth, trees: map[uint32]*tree{}, opens: map[uint64]*open{}}
	c.sessions[ses.id] = ses
	q.ses, q.session = ses, ses.id
	c.mix(&ses.preauth, q.msg)
	return ses, statusOK
}

// loggedIn gives a session its key. whose is who may put another in its place.
func (c *conn) loggedIn(q *request, ses *session, key []byte, whose string) {
	if c.dialect == dialect311 {
		key = deriveKey(key, "SMBSigningKey\x00", string(ses.preauth[:]))
	} else {
		key = deriveKey(key, "SMB2AESCMAC\x00", "SmbSign\x00")
	}
	ses.sign, ses.ready = newCMAC(key), true
	q.ses = ses
	c.s.mu.Lock()
	if c.owned == nil {
		c.owned = map[uint64]string{}
	}
	c.owned[ses.id] = whose
	c.s.mu.Unlock()
	before := le.Uint64(q.body[16:])
	ses.proven = func() {
		c.ready = true
		_ = c.nc.SetReadDeadline(time.Time{})
		if before != 0 && before != ses.id {
			c.s.replace(before, whose, c)
		}
	}
	// A password was proven by the challenge. A ticket may be one that somebody
	// took on its way: only the key that is in it signs.
	if ses.who == nil {
		ses.prove()
	}
}

func (ses *session) prove() {
	if f := ses.proven; f != nil {
		ses.proven = nil
		f()
	}
}

// ticketSetup is a login with Kerberos, which takes one message.
func (c *conn) ticketSetup(q *request, token, request []byte) ([]byte, status) {
	user, password, l := c.s.domainLogin(request)
	if l == nil {
		return nil, statusLogonFailure
	}
	ses, st := c.newSession(q)
	if st != statusOK {
		return nil, st
	}
	who := &Person{Person: l.Person, Name: l.Name}
	who.all = slices.Concat([]winsec.SID{who.SID}, who.Groups, winsec.Domain)
	ses.user, ses.secret, ses.who, ses.ends = user, password, who, l.Expires
	c.loggedIn(q, ses, l.Key[:16], user+" "+who.SID.String())
	out := make([]byte, 8)
	tok := spnegoDone(token, l.Reply)
	le.PutUint16(out, 9)
	le.PutUint16(out[4:], headerLen+8)
	le.PutUint16(out[6:], uint16(len(tok)))
	return append(out, tok...), statusOK
}

// replace ends the session that a client had before its connection broke, which
// the server may not have noticed yet: what it has open is in the client's own
// way.
func (s *Server) replace(id uint64, user string, but *conn) {
	s.mu.Lock()
	var old *conn
	for c := range s.conns {
		if whose, ok := c.owned[id]; ok && c != but && whose == user {
			old = c
		}
	}
	s.mu.Unlock()
	if old != nil {
		_ = old.nc.Close()
		select {
		case <-old.done:
		case <-time.After(5 * time.Second):
		}
	}
}

// ---- trees ----

func (c *conn) treeConnect(q *request) ([]byte, status) {
	raw, ok := part(q.msg, int(le.Uint16(q.body[4:])), int(le.Uint16(q.body[6:])))
	if !ok {
		return nil, statusInvalidParameter
	}
	parts := strings.Split(strings.Trim(fromUTF16(raw), `\`), `\`)
	if len(parts) != 2 || parts[1] == "" {
		return nil, statusBadNetworkName
	}
	if len(q.ses.trees) >= maxTrees {
		return nil, statusInsufficient
	}
	t := &tree{id: uint32(c.s.id()), name: parts[1]}
	kind := byte(1)
	if strings.EqualFold(t.name, "IPC$") {
		kind = 2
	} else {
		share, err := c.s.cfg.Share(q.ses.user, t.name, q.ses.who)
		if errors.Is(err, ErrDenied) {
			return nil, statusAccessDenied
		}
		if err != nil || share == nil {
			return nil, statusBadNetworkName
		}
		t.share = share
		if q.ses.who != nil {
			user := q.ses.user
			t.limit = func() uint32 { return c.s.cfg.Limit(user) }
			if t.limit() == 0 {
				return nil, statusAccessDenied
			}
		}
	}
	access := uint32(fullAccess)
	if t.limit != nil {
		access = t.limit()
	}
	q.ses.trees[t.id] = t
	q.tree, q.header.tree = t, t.id
	b := make([]byte, 16)
	le.PutUint16(b, 16)
	b[2] = kind
	le.PutUint32(b[12:], access)
	return b, statusOK
}

// leave ends a tree and what is open in it.
func (s *Server) leave(ses *session, t *tree) {
	for _, o := range ses.opens {
		if o.tree == t {
			s.closeOpen(ses, o)
		}
	}
	delete(ses.trees, t.id)
}

func (s *Server) end(ses *session) {
	for _, o := range ses.opens {
		s.closeOpen(ses, o)
	}
	clear(ses.trees)
}

// ---- controls ----

const (
	ctlDFS            = 0x00060194
	ctlCheckNegotiate = 0x00140204
	ctlSetSparse      = 0x000900c4
	ctlZero           = 0x000980c8
)

func (c *conn) ioctl(q *request) ([]byte, status) {
	b := q.body
	in, ok := part(q.msg, int(le.Uint32(b[24:])), int(le.Uint32(b[28:])))
	if !ok {
		return nil, statusInvalidParameter
	}
	var out []byte
	switch code := le.Uint32(b[4:]); code {
	case ctlDFS:
		return nil, statusFSDriverRequired
	case ctlCheckNegotiate:
		// A 3.0 client asks again, signed now, what was agreed before there
		// were keys. The answer to a changed question ends the connection.
		if len(in) < 24 || c.dialect == dialect311 || !c.sameQuestion(in) {
			_ = c.nc.Close()
			return nil, statusAccessDenied
		}
		out = make([]byte, 24)
		le.PutUint32(out, capLargeMTU)
		copy(out[4:], c.s.guid[:])
		le.PutUint16(out[20:], signRequired)
		le.PutUint16(out[22:], c.dialect)
	case ctlSetSparse, ctlZero:
		o := q.open()
		switch {
		case o == nil:
			return nil, statusFileClosed
		case o.access&accessWrite == 0:
			return nil, statusAccessDenied
		case code == ctlZero:
			if len(in) < 16 {
				return nil, statusInvalidParameter
			}
			from, to := int64(le.Uint64(in)), int64(le.Uint64(in[8:]))
			if from < 0 || to < from {
				return nil, statusInvalidParameter
			}
			if c.s.blocked(o, from, to-from, true) {
				return nil, statusLockConflict
			}
			if err := o.file.Clear(from, to); err != nil {
				return nil, statusOf(err)
			}
		}
	default:
		return nil, statusInvalidDevice
	}
	r := make([]byte, 48, 48+len(out))
	le.PutUint16(r, 49)
	copy(r[4:24], b[4:24])
	le.PutUint32(r[24:], headerLen+48)
	le.PutUint32(r[32:], headerLen+48)
	le.PutUint32(r[36:], uint32(len(out)))
	return append(r, out...), statusOK
}

func (c *conn) sameQuestion(in []byte) bool {
	n := int(le.Uint16(in[22:]))
	if len(in) < 24+2*n || n != len(c.dialects) {
		return false
	}
	for i, d := range c.dialects {
		if le.Uint16(in[24+2*i:]) != d {
			return false
		}
	}
	return string(in[:4]) == string(c.asked[8:12]) && string(in[4:20]) == string(c.asked[12:28]) &&
		le.Uint16(in[20:]) == le.Uint16(c.asked[4:])
}
