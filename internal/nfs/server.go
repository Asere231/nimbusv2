package nfs

import (
	"bufio"
	"crypto/rand"
	"errors"
	"io"
	"log"
	"net"
	"runtime/debug"
	"sync"
	"time"
)

// Config is what the server asks.
type Config struct {
	Exports Exports
	// Admit says whether whoever connects may be a client. Nil admits all.
	Admit func(net.Conn) bool
	// Closed says whether an account keeps them out. Nil: none does.
	Closed func(c net.Conn, account string) bool
}

type Server struct {
	cfg  Config
	boot [8]byte // told apart from an earlier run

	mu       sync.Mutex // guards all that follows
	conns    map[net.Conn]bool
	lns      []net.Listener
	closed   bool
	wg       sync.WaitGroup
	clients  map[uint64]*client
	sessions map[[16]byte]*session
	files    map[fileKey]*fileState
	states   map[[12]byte]*state
	next     uint64
}

func New(cfg Config) *Server {
	s := &Server{cfg: cfg, conns: map[net.Conn]bool{}, clients: map[uint64]*client{}, sessions: map[[16]byte]*session{},
		files: map[fileKey]*fileState{}, states: map[[12]byte]*state{}}
	_, _ = rand.Read(s.boot[:])
	s.next = be.Uint64(s.boot[:]) >> 24 << 16
	return s
}

const (
	maxIO      = 1 << 20
	maxRequest = maxIO + 16<<10
	maxOps     = 32
	maxSlots   = 64
	maxConns   = 1000
	maxClients = 1000
	maxStates  = 65536
	leaseTime  = 90 * time.Second
)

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
		s.mu.Lock()
		if s.closed || len(s.conns) >= maxConns || s.cfg.Admit != nil && !s.cfg.Admit(nc) {
			s.mu.Unlock()
			_ = nc.Close()
			continue
		}
		s.conns[nc] = true
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			s.serve(nc)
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
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// serve carries out the calls of a connection one after another. Each message
// is one or more fragments, whose length has its top bit set in the last.
func (s *Server) serve(nc net.Conn) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("nimbus: an NFS connection was ended by a fault in Nimbus: %v\n%s", r, debug.Stack())
		}
		_ = nc.Close()
		s.mu.Lock()
		delete(s.conns, nc)
		s.mu.Unlock()
	}()
	r := bufio.NewReaderSize(nc, 64<<10)
	for {
		var msg []byte
		for last := false; !last; {
			var h [4]byte
			if _, err := io.ReadFull(r, h[:]); err != nil {
				return
			}
			n := be.Uint32(h[:])
			last, n = n>>31 == 1, n&0x7fffffff
			if n > maxRequest || len(msg)+int(n) > maxRequest || n == 0 && !last {
				return
			}
			at := len(msg)
			msg = append(msg, make([]byte, n)...)
			if _, err := io.ReadFull(r, msg[at:]); err != nil {
				return
			}
		}
		out, ok := s.rpc(nc, msg)
		if !ok {
			return
		}
		be.PutUint32(out, uint32(len(out)-4)|1<<31)
		_ = nc.SetWriteDeadline(time.Now().Add(2 * time.Minute))
		if _, err := nc.Write(out); err != nil {
			return
		}
	}
}

// user is who a call says it is from.
type user struct {
	uid, gid uint32
	groups   []uint32
}

const nobody = 65534

// rpc answers one call. The first four bytes of the answer are left for its
// length.
func (s *Server) rpc(nc net.Conn, msg []byte) ([]byte, bool) {
	r := &reader{b: msg}
	id, kind, version, program, programVersion, proc := r.u32(), r.u32(), r.u32(), r.u32(), r.u32(), r.u32()
	flavor, cred := r.u32(), r.opaque(400)
	r.u32()
	r.opaque(400)
	if r.bad || kind != 0 {
		return nil, false
	}
	w := &writer{b: make([]byte, 4, 512)}
	w.u32(id, 1)
	if version != 2 {
		w.u32(1, 0, 2, 2) // denied: another version of RPC
		return w.b, true
	}
	u := user{uid: nobody, gid: nobody}
	switch flavor {
	case 0:
	case 1: // AUTH_SYS
		c := &reader{b: cred}
		c.u32()
		c.opaque(255)
		u.uid, u.gid = c.u32(), c.u32()
		n := c.u32()
		if n > 16 {
			c.bad = true
		}
		for range min(n, 16) {
			u.groups = append(u.groups, c.u32())
		}
		if c.bad {
			w.u32(1, 1, 1) // denied: a bad credential
			return w.b, true
		}
	default:
		w.u32(1, 1, 5) // denied: too weak, as is said of a kind that is not taken
		return w.b, true
	}
	w.u32(0, 0, 0) // accepted, with no verifier
	switch {
	case program != 100003:
		w.u32(1)
	case programVersion != 4:
		w.u32(2, 4, 4)
	case proc == 0:
		w.u32(0)
	case proc != 1:
		w.u32(3)
	default:
		at := len(w.b)
		w.u32(0)
		if !s.compound(nc, r, w, u) {
			w.b = w.b[:at]
			w.u32(4) // garbage
		}
	}
	return w.b, true
}
