package postgres

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// The verifier of RFC 7677's own example: user, pencil.
func TestAVerifierIsRFC7677s(t *testing.T) {
	salt := []byte{0x5b, 0x6d, 0x99, 0x68, 0x9d, 0x12, 0x35, 0x8e, 0xec, 0xa0, 0x4b, 0x14, 0x12, 0x36, 0xfa, 0x81}
	got, err := verifier("pencil", salt)
	const want = "SCRAM-SHA-256$4096:W22ZaJ0SNY7soEsUEjb6gQ==$WG5d8oPm3OtcPnkdi4Uo7BkeZkBFzpcXkuLmtbsT4qY=:wfPLwcE6nTWhTAmQ7tl2KeoiWGPlZqQxSrmfPwDl2dU="
	if err != nil || got != want {
		t.Errorf("%s %v\nwant %s", got, err, want)
	}
}

func testTLS(t *testing.T) *tls.Config {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"a.pg", "b.pg"}, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
}

// backend stands for a server: it lets everybody in with a key of its own, says
// what it was asked, and passes on any cancel it gets.
func backend(t *testing.T, key string, cancels chan<- string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				start := packet(c)
				if len(start) >= 8 && binary.BigEndian.Uint32(start[4:]) == codeCancel {
					cancels <- key + " " + string(start[8:])
					return
				}
				_, _ = c.Write(message('R', "\x00\x00\x00\x00"))
				_, _ = c.Write(message('K', key))
				_, _ = c.Write(message('Z', "I"))
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

func packet(r io.Reader) []byte {
	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil
	}
	b := make([]byte, binary.BigEndian.Uint32(head))
	copy(b, head)
	_, _ = io.ReadFull(r, b[4:])
	return b
}

func message(kind byte, body string) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, uint32(4+len(body))), body...)
}

func startup(code uint32, rest string) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(8+len(rest)))
	return append(binary.BigEndian.AppendUint32(b, code), rest...)
}

func TestTheProxyTellsServersApart(t *testing.T) {
	cancels := make(chan string, 2)
	servers := map[string]string{"a.pg": backend(t, "AAAAaaaa", cancels), "b.pg": backend(t, "BBBBbbbb", cancels)}
	var seen Client
	p := &Proxy{Choose: func(c Client) (string, error) {
		seen = c
		if at := servers[c.Host]; at != "" {
			return at, nil
		}
		return "", &Refusal{"28000", "no server is called " + c.Host}
	}}
	if err := p.Open(0, testTLS(t)); err != nil {
		t.Fatal(err)
	}
	defer p.Close(func() bool { return false })
	_, port, _ := net.SplitHostPort(p.Addr())
	dial := func() net.Conn {
		t.Helper()
		c, err := net.Dial("tcp", "127.0.0.1:"+port)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		t.Cleanup(func() { c.Close() })
		return c
	}
	insecure := func(host string, protos ...string) *tls.Config {
		return &tls.Config{ServerName: host, InsecureSkipVerify: true, NextProtos: protos}
	}
	hello := startup(3<<16, "user\x00me\x00database\x00shop\x00\x00")

	// As libpq asks: GSS first, then TLS, then the start.
	c := dial()
	answer := make([]byte, 1)
	_, _ = c.Write(startup(codeGSS, ""))
	_, _ = io.ReadFull(c, answer)
	if answer[0] != 'N' {
		t.Errorf("GSS answered %q", answer)
	}
	_, _ = c.Write(startup(codeTLS, ""))
	_, _ = io.ReadFull(c, answer)
	s := tls.Client(c, insecure("b.pg"))
	_, _ = s.Write(hello)
	want := append(append(message('R', "\x00\x00\x00\x00"), message('K', "BBBBbbbb")...), message('Z', "I")...)
	got := make([]byte, len(want))
	if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %q %v", got, err)
	}
	if seen.User != "me" || seen.Database != "shop" || !seen.TLS || seen.Host != "b.pg" {
		t.Errorf("chose by %+v", seen)
	}
	_, _ = s.Write([]byte("ping"))
	echo := make([]byte, 4)
	if _, _ = io.ReadFull(s, echo); string(echo) != "ping" {
		t.Errorf("echoed %q", echo)
	}
	// A cancel names nothing but the key, and comes without TLS.
	_, _ = dial().Write(startup(codeCancel, "nobodys!"))
	_, _ = dial().Write(startup(codeCancel, "BBBBbbbb"))
	select {
	case to := <-cancels:
		if to != "BBBBbbbb BBBBbbbb" {
			t.Errorf("the cancel went to %s", to)
		}
	case <-time.After(5 * time.Second):
		t.Error("the cancel was lost")
	}
	s.Close()

	// TLS straight away, as from version 17 on, and only with its ALPN.
	s = tls.Client(dial(), insecure("a.pg", "postgresql"))
	_, _ = s.Write(hello)
	if _, err := io.ReadFull(s, got); err != nil || !strings.Contains(string(got), "AAAAaaaa") {
		t.Errorf("straight TLS: %q %v", got, err)
	}
	s = tls.Client(dial(), insecure("a.pg"))
	_, _ = s.Write(hello)
	if n, _ := s.Read(got); n != 0 {
		t.Errorf("without ALPN it answered %q", got[:n])
	}

	// A refusal is an error of Postgres's own shape.
	c = dial()
	_, _ = c.Write(hello)
	all, _ := io.ReadAll(c)
	if len(all) < 5 || all[0] != 'E' || int(binary.BigEndian.Uint32(all[1:])) != len(all)-1 || !strings.Contains(string(all), "C28000\x00Mno server is called ") {
		t.Errorf("refused with %q", all)
	}
	for _, bad := range [][]byte{{0, 0, 0, 1}, {0x7f, 0xff, 0xff, 0xff}, startup(2<<16, "")} {
		c = dial()
		_, _ = c.Write(bad)
		if all, _ := io.ReadAll(c); len(all) == 0 || all[0] != 'E' {
			t.Errorf("%x answered %q", bad, all)
		}
	}
	// What is slipped in before TLS does not come out of it.
	c = dial()
	_, _ = c.Write(append(startup(codeTLS, ""), hello...))
	all, _ = io.ReadAll(c)
	if bytes.Contains(all, []byte("28000")) || bytes.Contains(all, []byte("AAAA")) {
		t.Errorf("clear text was taken for the encrypted start: %q", all)
	}
	p.Close(func() bool { return true })
	if p.Addr() == "" {
		t.Error("closed though it was needed")
	}
}
