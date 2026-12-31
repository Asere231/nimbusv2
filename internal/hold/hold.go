// Package hold keeps Nimbus's ports open while Nimbus itself is away.
//
// A port belongs to a process, so a Nimbus that is stopped and started again
// has its ports closed for a few seconds, and azurerm gives up on a closed port
// in the middle of an apply (measured with 4.81.0). With `nimbus start
// --hold-ports` the process somebody started, the FRONT, owns the ports and
// runs the real server as its CHILD. The child may crash, or be started again
// as a newer build; a connection made meanwhile waits for the next one.
//
// The front knows nothing about clouds, TLS or HTTP: it copies bytes. Two
// things have to survive the extra hop.
//
//   - WHO is calling. A SAS's sip and an aws:SourceIp condition are decided by
//     the caller's address, and behind the front every caller would be
//     127.0.0.1. So each connection to the child begins with the real one.
//   - That only the FRONT may say so. The child's ports are on loopback, where
//     any program can connect, so the first thing on a connection is a key.
//     Without it the connection is closed. Each child makes its own: when one
//     has just died, a stranger may take its port and be told the key, which
//     must then be worth nothing.
//
// The child answers one byte when it really takes the connection, and until
// then the front has passed on nothing. A connection the old child had not
// taken yet is therefore given to the new one and not lost.
package hold

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// EnvName tells a child where its front is. The child removes it at once, so
// that nothing it starts inherits the secret.
const EnvName = "NIMBUS_HOLD"

// Patience is how long a connection waits for a child. A client's own TLS
// timeout is usually shorter (ten seconds in Go) and then ends it sooner.
const Patience = 2 * time.Minute

// message is one line of the control connection. The child asks for a port
// (Port and At) or says that it serves (Ready), and the front answers each.
type message struct {
	Token string `json:"token,omitempty"`
	Port  string `json:"port,omitempty"`
	At    string `json:"at,omitempty"`
	Key   string `json:"key,omitempty"`
	Ready bool   `json:"ready,omitempty"`
	Error string `json:"error,omitempty"`
}

// ---- the front ------------------------------------------------------------

// Front owns the ports.
type Front struct {
	token string
	ctl   net.Listener

	mu      sync.Mutex
	ports   map[string]net.Listener // by the address asked for, ":4701"
	at      map[string]place        // where the child that is ready serves each
	link    net.Conn                // the control connection of the current child
	changed chan struct{}           // closed when at changes
	ready   chan struct{}           // closed when the current child is ready
	closed  bool
}

// place is where a child serves one port, and the key to it.
type place struct{ addr, key string }

// NewFront makes a front with no ports. The first child asks for them.
func NewFront() (*Front, error) {
	token, err := secret()
	if err != nil {
		return nil, err
	}
	ctl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	f := &Front{token: token, ctl: ctl, ports: map[string]net.Listener{},
		changed: make(chan struct{}), ready: make(chan struct{})}
	go f.control()
	return f, nil
}

// Env is the variable a child is started with.
func (f *Front) Env() string {
	return EnvName + "=" + f.ctl.Addr().String() + " " + f.token
}

// Ready is closed when the child started last serves.
func (f *Front) Ready() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ready
}

// Gone says that the child has ended. Connections wait from here on.
func (f *Front) Gone() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.link != nil {
		f.link.Close()
		f.link = nil
	}
	f.serveAt(nil)
	f.ready = make(chan struct{})
}

// serveAt changes where connections go. f.mu is held.
func (f *Front) serveAt(at map[string]place) {
	f.at = at
	close(f.changed)
	f.changed = make(chan struct{})
}

// StopChild asks the child to end, by closing the connection it watches. A
// front that is killed closes it as well, so no child is left on its own.
func (f *Front) StopChild() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.link != nil {
		f.link.Close()
	}
}

// Close gives the ports back.
func (f *Front) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	f.ctl.Close()
	for _, ln := range f.ports {
		ln.Close()
	}
	if f.link != nil {
		f.link.Close()
	}
	f.serveAt(nil)
}

func (f *Front) control() {
	for {
		c, err := f.ctl.Accept()
		if err != nil {
			return
		}
		go f.talk(c)
	}
}

func (f *Front) talk(c net.Conn) {
	in, out := json.NewDecoder(io.LimitReader(c, 1<<20)), json.NewEncoder(c)
	var hello message
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if in.Decode(&hello) != nil || !same(hello.Token, f.token) {
		c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	f.mu.Lock()
	if f.closed || f.link != nil {
		f.mu.Unlock()
		c.Close()
		return
	}
	f.link = c
	f.mu.Unlock()

	at := map[string]place{}
	for {
		var m message
		if in.Decode(&m) != nil {
			return
		}
		var reply message
		if m.Ready {
			f.mu.Lock()
			if f.link == c {
				f.serveAt(at)
				close(f.ready)
			}
			f.mu.Unlock()
		} else if err := f.own(m.Port); err != nil {
			reply.Error = err.Error()
		} else {
			at[m.Port] = place{m.At, m.Key}
		}
		if out.Encode(reply) != nil || m.Ready {
			// Nothing more is expected. The connection stays open: the child
			// takes its end as the word to stop.
			return
		}
	}
}

// own binds a port the first time a child asks for it, and keeps it after.
func (f *Front) own(port string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return net.ErrClosed
	}
	if f.ports[port] != nil {
		return nil
	}
	ln, err := net.Listen("tcp", port)
	if err != nil {
		return err
	}
	f.ports[port] = ln
	go func() {
		for {
			c, err := ln.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil { // out of file handles, say: it passes
				time.Sleep(50 * time.Millisecond)
				continue
			}
			go f.pass(c, port)
		}
	}()
	return nil
}

// pass gives one client connection to the child, waiting for one if need be.
func (f *Front) pass(client net.Conn, port string) {
	defer client.Close()
	deadline := time.NewTimer(Patience)
	defer deadline.Stop()
	for {
		f.mu.Lock()
		at, changed, closed := f.at[port], f.changed, f.closed
		f.mu.Unlock()
		if closed {
			return
		}
		if at.addr != "" {
			if child, err := f.introduce(at, client.RemoteAddr().String()+" "+client.LocalAddr().String()); err == nil {
				splice(client, child)
				return
			}
			// The child is ending and Gone has not been said yet.
			changed = nil
		}
		again := make(<-chan time.Time)
		if at.addr != "" {
			again = time.After(50 * time.Millisecond)
		}
		select {
		case <-changed:
		case <-again:
		case <-deadline.C:
			return
		}
	}
}

// introduce connects to the child, says who is calling and where, and waits until the
// child has taken the connection.
func (f *Front) introduce(at place, who string) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", at.addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	var taken [1]byte
	if _, err = io.WriteString(c, at.key+" "+who+"\n"); err == nil {
		_, err = io.ReadFull(c, taken[:])
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// splice copies both ways until both have ended. An end is passed on as an end
// of that direction only: a client may finish its request and still read.
func splice(client, child net.Conn) {
	defer child.Close()
	up := make(chan struct{})
	go func() {
		defer close(up)
		if _, err := io.Copy(child, client); err != nil {
			child.Close()
			return
		}
		closeWrite(child)
	}()
	_, err := io.Copy(client, child)
	if err != nil {
		return // both are closed by the defers, which ends the other copy
	}
	closeWrite(client)
	select {
	case <-up:
	case <-time.After(5 * time.Second): // a client that never hangs up
	}
}

func closeWrite(c net.Conn) {
	if t, ok := c.(*net.TCPConn); ok {
		_ = t.CloseWrite()
	}
}

func secret() (string, error) {
	raw := make([]byte, 32)
	_, err := rand.Read(raw)
	return hex.EncodeToString(raw), err
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// ---- the child --------------------------------------------------------------

// Child is the real server's side.
type Child struct {
	key  string
	link net.Conn
	in   *json.Decoder
	gone chan struct{}
}

// Join connects to the front that env, the value of EnvName, names.
func Join(env string) (*Child, error) {
	addr, token, ok := strings.Cut(env, " ")
	if !ok {
		return nil, fmt.Errorf("%s is for Nimbus's own use", EnvName)
	}
	link, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	key, err := secret()
	if err != nil {
		link.Close()
		return nil, err
	}
	c := &Child{key: key, link: link, in: json.NewDecoder(link), gone: make(chan struct{})}
	if err := json.NewEncoder(link).Encode(message{Token: token}); err != nil {
		link.Close()
		return nil, err
	}
	return c, nil
}

// Listen is net.Listen("tcp", addr) with the front holding the port.
func (c *Child) Listen(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	if err := c.ask(message{Port: addr, At: ln.Addr().String(), Key: c.key}); err != nil {
		ln.Close()
		return nil, err
	}
	l := &listener{Listener: ln, key: c.key, introduced: make(chan net.Conn), done: make(chan struct{})}
	go l.accept()
	return l, nil
}

// Ready says that every listener is being served. The front sends connections
// from here on.
func (c *Child) Ready() error {
	if err := c.ask(message{Ready: true}); err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(io.Discard, c.link)
		close(c.gone)
	}()
	return nil
}

// Stop is closed when the front wants the child to end, or has ended itself.
func (c *Child) Stop() <-chan struct{} { return c.gone }

func (c *Child) ask(m message) error {
	if err := json.NewEncoder(c.link).Encode(m); err != nil {
		return err
	}
	var reply message
	if err := c.in.Decode(&reply); err != nil {
		return fmt.Errorf("the process holding the ports has gone: %w", err)
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	return nil
}

// listener gives out connections that the front has introduced.
type listener struct {
	net.Listener
	key        string
	introduced chan net.Conn
	done       chan struct{}
	once       sync.Once
}

func (l *listener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

func (l *listener) accept() {
	for {
		c, err := l.Listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go l.meet(c)
	}
}

// meet reads the introduction and offers the connection to Accept.
func (l *listener) meet(c net.Conn) {
	who, to, err := introduction(c, l.key)
	if err != nil {
		c.Close()
		return
	}
	select {
	case l.introduced <- &conn{TCPConn: c.(*net.TCPConn), who: who, to: to}:
	case <-l.done:
		c.Close()
	}
}

// introduction reads "KEY ADDRESS ADDRESS\n", the client's and the one it called, and not one byte more: what follows is
// the client's.
func introduction(c net.Conn, key string) (who, to net.Addr, err error) {
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	r := bufio.NewReaderSize(oneByOne{c}, 256)
	line, err := r.ReadSlice('\n')
	if err != nil {
		return nil, nil, err
	}
	said := strings.Split(strings.TrimSuffix(string(line), "\n"), " ")
	if !same(said[0], key) || len(said) != 3 {
		return nil, nil, errors.New("not the front")
	}
	if who, err = net.ResolveTCPAddr("tcp", said[1]); err == nil {
		to, err = net.ResolveTCPAddr("tcp", said[2])
	}
	return who, to, err
}

// oneByOne keeps a buffered reader from taking what comes after the line.
type oneByOne struct{ r io.Reader }

func (o oneByOne) Read(p []byte) (int, error) { return o.r.Read(p[:1]) }

func (l *listener) Accept() (net.Conn, error) {
	for {
		select {
		case c := <-l.introduced:
			// Only now has the server taken it, and only now is it told so.
			if _, err := c.Write([]byte{1}); err != nil {
				c.Close()
				continue
			}
			return c, nil
		case <-l.done:
			return nil, net.ErrClosed
		}
	}
}

// conn is a connection whose far end is the client and not the front.
type conn struct {
	*net.TCPConn
	who, to net.Addr
}

func (c *conn) RemoteAddr() net.Addr { return c.who }
func (c *conn) LocalAddr() net.Addr  { return c.to }
