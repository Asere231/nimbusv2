// Package nfstest is an NFS 4.1 client for tests: one user on one machine, who
// sends one call at a time. The kernel's is the one that counts, and CI has it.
package nfstest

import (
	"encoding/binary"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var be = binary.BigEndian

// Msg is what is sent, or what is left of an answer.
type Msg []byte

func (m Msg) U32(v ...uint32) Msg {
	for _, n := range v {
		m = be.AppendUint32(m, n)
	}
	return m
}
func (m Msg) U64(v uint64) Msg { return be.AppendUint64(m, v) }
func (m Msg) Raw(p []byte) Msg { return append(m, p...) }
func (m Msg) Text(s string) Msg {
	return append(append(m.U32(uint32(len(s))), s...), make([]byte, -len(s)&3)...)
}

func (m *Msg) Take(n int) []byte { p := (*m)[:n]; *m = (*m)[n:]; return p }
func (m *Msg) Get32() uint32     { return be.Uint32(m.Take(4)) }
func (m *Msg) Get64() uint64     { return be.Uint64(m.Take(8)) }
func (m *Msg) GetText() string {
	n := int(m.Get32())
	s := string(m.Take(n))
	m.Take(-n & 3)
	return s
}

// boots tells one start of a machine from the next.
var boots atomic.Uint64

type Client struct {
	T        testing.TB
	UID, GID uint32
	Groups   []uint32
	Name     string
	addr     string
	c        net.Conn
	xid      uint32
	id       uint64
	session  []byte
	seq      uint32
	last     Msg // for sending it again
	boot     uint64
}

// Dial connects and makes a session.
func Dial(t testing.TB, addr, name string, uid, gid uint32) *Client {
	c := &Client{T: t, UID: uid, GID: gid, Name: name, addr: addr}
	c.Connect()
	c.Session()
	return c
}

func (c *Client) Connect() {
	c.T.Helper()
	nc, err := net.Dial("tcp", c.addr)
	if err != nil {
		c.T.Fatal(err)
	}
	c.T.Cleanup(func() { nc.Close() })
	c.c = nc
}

// Session begins again: the machine has started anew.
func (c *Client) Session() {
	c.boot = boots.Add(1)
	c.T.Helper()
	a, st := c.Call(1, Msg{}.U32(42).U64(c.boot).Text("machine "+c.Name).U32(0, 0, 0))
	if st != 0 {
		c.T.Fatal("EXCHANGE_ID", st)
	}
	a.Take(8)
	c.id = a.Get64()
	seq := a.Get32()
	a, st = c.Call(1, Msg{}.U32(43).U64(c.id).U32(seq, 0, 0, 1<<20+1000, 1<<20+1000, 4096, 16, 4, 0, 0, 4096, 4096, 0, 2, 1, 0, 0, 0))
	if st != 0 {
		c.T.Fatal("CREATE_SESSION", st)
	}
	a.Take(8)
	c.session, c.seq = append([]byte(nil), a.Take(16)...), 0
}

func (c *Client) ID() uint64 { return c.id }

// Call sends n operations as they are, and answers what came of them.
func (c *Client) Call(n int, ops Msg) (Msg, uint32) {
	c.T.Helper()
	c.last = Msg{}.Text("").U32(1, uint32(n)).Raw(ops)
	return c.Again()
}

// Again sends the last call once more, as after a lost connection.
func (c *Client) Again() (Msg, uint32) {
	c.T.Helper()
	c.xid++
	cred := Msg{}.U32(0).Text(c.Name).U32(c.UID, c.GID, uint32(len(c.Groups))).U32(c.Groups...)
	a, err := c.Send(Msg{}.U32(c.xid, 0, 2, 100003, 4, 1, 1).Text(string(cred)).U32(0, 0).Raw(c.last))
	if err != nil {
		c.T.Fatal(err)
	}
	if head := a.Take(24); be.Uint32(head) != c.xid || be.Uint32(head[20:]) != 0 {
		c.T.Fatalf("answer %x", head)
	}
	st := a.Get32()
	a.GetText()
	a.Get32()
	return a, st
}

// Send sends a message in two fragments, and reads one.
func (c *Client) Send(m Msg) (Msg, error) {
	_ = c.c.SetDeadline(time.Now().Add(20 * time.Second))
	at := len(m) / 2
	out := Msg{}.U32(uint32(at)).Raw(m[:at]).U32(uint32(len(m)-at) | 1<<31).Raw(m[at:])
	if _, err := c.c.Write(out); err != nil {
		return nil, err
	}
	var h [4]byte
	if _, err := io.ReadFull(c.c, h[:]); err != nil {
		return nil, err
	}
	a := make(Msg, be.Uint32(h[:])&0x7fffffff)
	_, err := io.ReadFull(c.c, a)
	return a, err
}

// Ops are the operations of one call, after the one that begins it.
type Ops struct {
	n int
	m Msg
}

func Op(code uint32, args ...Msg) Ops { return Ops{}.Op(code, args...) }

func (o Ops) Op(code uint32, args ...Msg) Ops {
	o.n++
	o.m = append(Msg(nil), o.m...).U32(code)
	for _, a := range args {
		o.m = o.m.Raw(a)
	}
	return o
}

// At goes to a path from the root of the server: what comes after is about it.
func At(path string) Ops {
	o := Op(24)
	for _, p := range strings.Split(strings.Trim(path, "/"), "/") {
		if p != "" {
			o = o.Op(15, Msg{}.Text(p))
		}
	}
	return o
}

// Do carries out operations in the session. The answer begins after those that
// only went somewhere.
func (c *Client) Do(o Ops) (Msg, uint32) {
	c.T.Helper()
	c.seq++
	a, st := c.Call(o.n+1, Msg{}.U32(53).Raw(c.session).U32(c.seq, 0, 3, 1).Raw(o.m))
	return after(a), st
}

// Skipped is an answer without its SEQUENCE and the going there.
func after(a Msg) Msg {
	if len(a) < 8 {
		return a
	}
	for len(a) >= 8 {
		code, st := be.Uint32(a), be.Uint32(a[4:])
		switch {
		case code == 53 && st == 0:
			a = a[8+36:]
		case (code == 24 || code == 15 || code == 32) && st == 0 && len(a) > 8:
			a = a[8:]
		default:
			return a[8:]
		}
	}
	return a
}

// --- what a program does -----------------------------------------------------

// Mode is a set of attributes that is a mode alone.
func Mode(mode uint32) Msg { return Msg{}.U32(2, 0, 2).Text(string(Msg{}.U32(mode))) }

// State is a file that is open, or a lock.
type State []byte

func split(path string) (dir, name string) {
	i := strings.LastIndex(path, "/")
	return path[:i], path[i+1:]
}

// Open opens a file: access is 1 to read and 2 to write. how is "", "create" or
// "exclusive".
func (c *Client) Open(path string, access uint32, how string, mode uint32) (State, uint32) {
	c.T.Helper()
	dir, name := split(path)
	m := Msg{}.U32(0, access, 0).U64(c.id).Text("owner")
	switch how {
	case "":
		m = m.U32(0)
	case "create":
		m = m.U32(1, 0).Raw(Mode(mode))
	case "exclusive":
		m = m.U32(1, 3).Raw([]byte("verified")).Raw(Mode(mode))
	}
	a, st := c.Do(At(dir).Op(18, m.U32(0).Text(name)))
	if st != 0 {
		return nil, st
	}
	return State(append([]byte(nil), a.Take(16)...)), 0
}

func (c *Client) Close(path string, s State) uint32 {
	c.T.Helper()
	_, st := c.Do(At(path).Op(4, Msg{}.U32(0).Raw(s)))
	return st
}

func (c *Client) Write(path string, s State, at uint64, data string) uint32 {
	c.T.Helper()
	_, st := c.Do(At(path).Op(38, Msg{}.Raw(s).U64(at).U32(2).Text(data)))
	return st
}

func (c *Client) Read(path string, s State, at uint64, n uint32) (string, uint32) {
	c.T.Helper()
	a, st := c.Do(At(path).Op(25, Msg{}.Raw(s).U64(at).U32(n)))
	if st != 0 {
		return "", st
	}
	a.Get32()
	return a.GetText(), 0
}

// Put makes a file with this in it.
func (c *Client) Put(path, data string, mode uint32) uint32 {
	c.T.Helper()
	s, st := c.Open(path, 3, "create", mode)
	if st == 0 {
		st = c.Write(path, s, 0, data)
	}
	if st == 0 {
		st = c.Close(path, s)
	}
	return st
}

func (c *Client) Mkdir(path string, mode uint32) uint32 {
	c.T.Helper()
	dir, name := split(path)
	_, st := c.Do(At(dir).Op(6, Msg{}.U32(2).Text(name).Raw(Mode(mode))))
	return st
}

func (c *Client) Symlink(path, target string) uint32 {
	c.T.Helper()
	dir, name := split(path)
	_, st := c.Do(At(dir).Op(6, Msg{}.U32(5).Text(target).Text(name).U32(0, 0)))
	return st
}

func (c *Client) Remove(path string) uint32 {
	c.T.Helper()
	dir, name := split(path)
	_, st := c.Do(At(dir).Op(28, Msg{}.Text(name)))
	return st
}

func (c *Client) Rename(from, to string) uint32 {
	c.T.Helper()
	d1, n1 := split(from)
	d2, n2 := split(to)
	o := At(d1).Op(32)
	to2 := At(d2)
	o = Ops{o.n + to2.n, append(append(Msg(nil), o.m...), to2.m...)}
	_, st := c.Do(o.Op(29, Msg{}.Text(n1).Text(n2)))
	return st
}

// Link gives a file another name.
func (c *Client) Link(from, to string) uint32 {
	dir, name := split(to)
	o, there := At(from).Op(32), At(dir)
	o = Ops{o.n + there.n, append(append(Msg(nil), o.m...), there.m...)}
	_, st := c.Do(o.Op(11, Msg{}.Text(name)))
	return st
}

// Set sends a set of attributes: the two words of their bitmap, and them.
func (c *Client) Set(path string, low, high uint32, values Msg) uint32 {
	c.T.Helper()
	_, st := c.Do(At(path).Op(34, make(Msg, 16), Msg{}.U32(2, low, high).Text(string(values))))
	return st
}

type Attr struct {
	Kind, Mode uint32
	Change     uint64
	Size       uint64
	Owner      string
}

func (c *Client) Stat(path string) (at Attr, st uint32) {
	c.T.Helper()
	a, st := c.Do(At(path).Op(9, Msg{}.U32(2, 1<<1|1<<3|1<<4, 1<<1|1<<4|1<<5)))
	if st != 0 {
		return at, st
	}
	a.Take(16)
	at.Kind, at.Change, at.Size, at.Mode = a.Get32(), a.Get64(), a.Get64(), a.Get32()
	at.Owner = a.GetText() + ":" + a.GetText()
	return at, 0
}

// List is the names in a directory, asked for so many bytes at a time.
func (c *Client) List(path string, limit uint32) (names []string, st uint32) {
	c.T.Helper()
	cookie := uint64(0)
	for {
		a, st := c.Do(At(path).Op(26, Msg{}.U64(cookie).U64(0).U32(0, limit, 1, 1<<1)))
		if st != 0 {
			return names, st
		}
		a.Take(8)
		for a.Get32() == 1 {
			cookie = a.Get64()
			names = append(names, a.GetText())
			a.Take(8)
			a.GetText()
		}
		if a.Get32() == 1 {
			return names, 0
		}
	}
}

// Lock takes a lock on a range with an open file. write says which kind.
func (c *Client) Lock(path string, open State, write bool, from, length uint64) (State, uint32) {
	c.T.Helper()
	kind := uint32(1)
	if write {
		kind = 2
	}
	a, st := c.Do(At(path).Op(12, Msg{}.U32(kind, 0).U64(from).U64(length).U32(1, 0).Raw(open).U32(0).U64(c.id).Text("locker")))
	if st != 0 {
		return nil, st
	}
	return State(append([]byte(nil), a.Take(16)...)), 0
}

func (c *Client) Unlock(path string, lock State, from, length uint64) (State, uint32) {
	c.T.Helper()
	a, st := c.Do(At(path).Op(14, Msg{}.U32(1, 0).Raw(lock).U64(from).U64(length)))
	if st != 0 {
		return nil, st
	}
	return State(append([]byte(nil), a.Take(16)...)), 0
}
