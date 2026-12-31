package postgres

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// The front of every server: one port, as in the cloud, where each server is
// told apart by its hostname.
//
// A PostgreSQL connection begins in the clear. The client asks for TLS with a
// message of its own, or since version 17 begins with TLS at once, and then
// sends a start message with the user and the database. The hostname is only in
// the TLS handshake. Once a server is chosen and has let the client in, bytes
// are copied both ways and nothing in them is read.

// What a client may begin with instead of a protocol version.
const (
	codeCancel = 80877102
	codeTLS    = 80877103
	codeGSS    = 80877104
)

const (
	startLimit     = 10000 // Postgres's own MAX_STARTUP_PACKET_LENGTH
	handshakeLimit = 30 * time.Second
	connLimit      = 1000
)

// Client is who asks.
type Client struct {
	Host           string // from the TLS handshake, "" without one
	Address        string // host:port it comes from
	User, Database string
	TLS            bool
}

// Refusal is an error a client is shown, with its SQLSTATE.
type Refusal struct{ Code, Message string }

func (r *Refusal) Error() string { return r.Message }

// Proxy is the port.
type Proxy struct {
	// Choose is given a client and answers the server's address, or a Refusal.
	Choose func(c Client) (address string, err error)
	// Refused is told of one that was turned away.
	Refused func(c Client, err error)

	mu     sync.Mutex
	ln     net.Listener
	stop   context.CancelFunc
	conns  *sync.WaitGroup // of this opening: another may begin while it is waited for
	open   int
	cancel map[string]string // the server each session's cancel key is for
}

// Open listens, on every address. It does nothing when it is open already.
func (p *Proxy) Open(port int, cfg *tls.Config) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln != nil {
		return nil
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(context.Background())
	p.ln, p.stop, p.cancel, p.conns = ln, stop, map[string]string{}, &sync.WaitGroup{}
	cfg = cfg.Clone()
	cfg.NextProtos = []string{"postgresql"}
	cfg.MinVersion = tls.VersionTLS12
	cfg.GetConfigForClient = nil
	go p.accept(ctx, ln, cfg, p.conns)
	return nil
}

// Close closes the port and every connection, unless something needs it by now.
func (p *Proxy) Close(needed func() bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln == nil || needed() {
		return
	}
	_ = p.ln.Close()
	p.stop()
	p.ln = nil
	conns := p.conns
	p.mu.Unlock()
	conns.Wait()
	p.mu.Lock()
}

// Addr is where it listens.
func (p *Proxy) Addr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln == nil {
		return ""
	}
	return p.ln.Addr().String()
}

func (p *Proxy) accept(ctx context.Context, ln net.Listener, cfg *tls.Config, conns *sync.WaitGroup) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.ln != ln || p.open >= connLimit {
			p.mu.Unlock()
			_ = c.Close()
			continue
		}
		p.open++
		conns.Add(1)
		p.mu.Unlock()
		go func() {
			defer func() {
				_ = c.Close()
				p.mu.Lock()
				p.open--
				p.mu.Unlock()
				conns.Done()
			}()
			p.serve(ctx, c, cfg)
		}()
	}
}

func (p *Proxy) serve(ctx context.Context, raw net.Conn, cfg *tls.Config) {
	ctx, done := context.WithCancel(ctx)
	defer done()
	defer context.AfterFunc(ctx, func() { _ = raw.Close() })()
	_ = raw.SetDeadline(time.Now().Add(handshakeLimit))

	conn, start, who, err := greet(ctx, raw, cfg)
	if err != nil {
		var no *Refusal
		if errors.As(err, &no) {
			refuse(conn, no)
		}
		return
	}
	if binary.BigEndian.Uint32(start[4:]) == codeCancel {
		p.passCancel(start)
		return
	}
	address, err := p.Choose(who)
	if err == nil {
		var back net.Conn
		if back, err = net.DialTimeout("tcp", address, 10*time.Second); err == nil {
			defer back.Close()
			defer context.AfterFunc(ctx, func() { _ = back.Close() })()
			if _, err = back.Write(start); err == nil {
				_ = raw.SetDeadline(time.Time{})
				p.copyBoth(conn, back, address)
				return
			}
		}
		err = &Refusal{"08006", "the server cannot be reached: " + err.Error()}
	}
	if p.Refused != nil {
		p.Refused(who, err)
	}
	var no *Refusal
	if !errors.As(err, &no) {
		no = &Refusal{"08006", err.Error()}
	}
	refuse(conn, no)
}

// greet reads up to and with the start message. Nothing is read ahead of what
// is asked for: bytes that somebody slipped in before the TLS handshake stay
// where they are, and break it.
func greet(ctx context.Context, raw net.Conn, cfg *tls.Config) (conn net.Conn, start []byte, who Client, err error) {
	conn, who.Address = raw, raw.RemoteAddr().String()
	secure := func(c net.Conn) error {
		t := tls.Server(c, cfg)
		if err := t.HandshakeContext(ctx); err != nil {
			return err
		}
		conn, who.TLS, who.Host = t, true, t.ConnectionState().ServerName
		return nil
	}
	head := make([]byte, 4)
	for asked := 0; ; asked++ {
		if _, err = io.ReadFull(conn, head); err != nil {
			return
		}
		if head[0] == 0x16 && asked == 0 { // a TLS handshake, straight away
			if err = secure(&replay{raw, bytes.NewReader(head)}); err != nil {
				return
			}
			if conn.(*tls.Conn).ConnectionState().NegotiatedProtocol != "postgresql" {
				err = errors.New("TLS without its question needs ALPN")
				return
			}
			continue
		}
		n := binary.BigEndian.Uint32(head)
		if n < 8 || n > startLimit {
			err = &Refusal{"08P01", "invalid length of startup packet"}
			return
		}
		start = make([]byte, n)
		copy(start, head)
		if _, err = io.ReadFull(conn, start[4:]); err != nil {
			return
		}
		switch code := binary.BigEndian.Uint32(start[4:]); {
		case n == 8 && (code == codeTLS || code == codeGSS) && asked < 3 && !who.TLS:
			if code == codeGSS {
				_, err = raw.Write([]byte{'N'})
			} else if _, err = raw.Write([]byte{'S'}); err == nil {
				err = secure(raw)
			}
			if err != nil {
				return
			}
		case code == codeCancel:
			return
		case code>>16 != 3:
			err = &Refusal{"0A000", fmt.Sprintf("unsupported frontend protocol %d.%d", code>>16, code&0xffff)}
			return
		default:
			fields := bytes.Split(start[8:], []byte{0})
			for i := 0; i+1 < len(fields) && len(fields[i]) > 0; i += 2 {
				switch string(fields[i]) {
				case "user":
					who.User = string(fields[i+1])
				case "database":
					who.Database = string(fields[i+1])
				}
			}
			if who.Database == "" {
				who.Database = who.User
			}
			return
		}
	}
}

// replay gives back what was read to see what it was.
type replay struct {
	net.Conn
	first *bytes.Reader
}

func (r *replay) Read(b []byte) (int, error) {
	if r.first.Len() > 0 {
		return r.first.Read(b)
	}
	return r.Conn.Read(b)
}

// refuse is an ErrorResponse, as Postgres sends one before anybody is in.
func refuse(c net.Conn, no *Refusal) {
	body := "SFATAL\x00VFATAL\x00C" + no.Code + "\x00M" + no.Message + "\x00\x00"
	msg := binary.BigEndian.AppendUint32([]byte{'E'}, uint32(4+len(body)))
	_, _ = c.Write(append(msg, body...))
}

func (p *Proxy) copyBoth(client, server net.Conn, address string) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(server, client)
		done <- struct{}{}
	}()
	go func() {
		key, ready := p.untilReady(client, server, address)
		if ready {
			_, _ = io.Copy(client, server)
		}
		p.mu.Lock()
		delete(p.cancel, key)
		p.mu.Unlock()
		done <- struct{}{}
	}()
	<-done
	_ = client.Close()
	_ = server.Close()
	<-done
}

// untilReady passes the server's messages on until it is ready for a query, and
// remembers the key it gave the client for cancelling one. A cancel comes over
// a connection of its own that names nothing but the key.
func (p *Proxy) untilReady(client io.Writer, server io.Reader, address string) (key string, ready bool) {
	head := make([]byte, 5)
	for {
		if _, err := io.ReadFull(server, head); err != nil {
			return key, false
		}
		n := binary.BigEndian.Uint32(head[1:])
		if n < 4 || n > 1<<20 {
			return key, false
		}
		msg := make([]byte, 1+n)
		copy(msg, head)
		if _, err := io.ReadFull(server, msg[5:]); err != nil {
			return key, false
		}
		if head[0] == 'K' {
			key = string(msg[5:])
			p.mu.Lock()
			p.cancel[key] = address
			p.mu.Unlock()
		}
		if _, err := client.Write(msg); err != nil {
			return key, false
		}
		if head[0] == 'Z' {
			return key, true
		}
	}
}

func (p *Proxy) passCancel(start []byte) {
	p.mu.Lock()
	address := p.cancel[string(start[8:])]
	p.mu.Unlock()
	if address == "" {
		return // Postgres says nothing either
	}
	if back, err := net.DialTimeout("tcp", address, 10*time.Second); err == nil {
		defer back.Close()
		_ = back.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = back.Write(start)
		_, _ = back.Read(make([]byte, 1)) // it closes once it has done it
	}
}
