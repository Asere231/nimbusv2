// Package krbtest is a domain for tests: it makes the login that a client of
// Active Directory would send. Nothing but tests uses it.
package krbtest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"time"

	"github.com/Asere231/nimbusv2/internal/krb"
	"github.com/Asere231/nimbusv2/internal/winsec"
)

// Ticket is what a login says.
type Ticket struct {
	Realm, User, Host string
	Key               []byte // the service's
	Domain            winsec.SID
	RID               uint32
	Groups            []uint32
	Extra             []winsec.SID
	Now, From, Until  time.Time // From and Until are an hour around Now if they are not said
	// To make a wrong one.
	Client    string // in the authenticator, if it is another
	NoPAC     bool
	Forged    bool   // the PAC is changed after it was signed
	Subkey    []byte // Key's length in bytes; 32 of 9s if nil
	NoSubkey  bool
	PACSigner []byte // Key if nil
}

var (
	der    = krb.DER
	number = krb.Number
	le     = binary.LittleEndian
)

func text(s string) []byte { return der(0x1b, []byte(s)) }
func in(n int, b ...[]byte) []byte {
	return der(byte(0xa0+n), b...)
}
func seq(parts ...[]byte) []byte { return der(0x30, parts...) }
func when(t time.Time) []byte {
	return der(0x18, []byte(t.UTC().Format("20060102150405Z")))
}
func name(kind int, parts ...string) []byte {
	var list [][]byte
	for _, p := range parts {
		list = append(list, text(p))
	}
	return seq(in(0, number(kind)), in(1, seq(list...)))
}
func key(k []byte) []byte {
	kind := krb.AES256
	if len(k) == 16 {
		kind = krb.AES128
	}
	return seq(in(0, number(kind)), in(1, der(4, k)))
}

// Request is the token, and the key that the two sides share after it.
func (t Ticket) Request() (token, shared []byte) {
	if t.Now.IsZero() {
		t.Now = time.Now()
	}
	if t.From.IsZero() {
		t.From = t.Now.Add(-time.Hour)
	}
	if t.Until.IsZero() {
		t.Until = t.Now.Add(time.Hour)
	}
	session := bytes.Repeat([]byte{7}, 32)
	if t.Subkey == nil {
		t.Subkey = bytes.Repeat([]byte{9}, 32)
	}
	part := []([]byte){in(0, der(3, []byte{0, 0, 0, 0, 0})), in(1, key(session)), in(2, text(t.Realm)), in(3, name(1, t.User)),
		in(4, seq(in(0, number(0)), in(1, der(4)))), in(5, when(t.From)), in(6, when(t.From)), in(7, when(t.Until))}
	if !t.NoPAC {
		pac := seq(seq(in(0, []byte{2, 2, 0, 128}), in(1, der(4, t.PAC()))))
		part = append(part, in(10, seq(seq(in(0, number(1)), in(1, der(4, pac))))))
	}
	ticket := der(0x61, seq(in(0, number(5)), in(1, text(t.Realm)), in(2, name(2, "cifs", t.Host)),
		in(3, krb.SealedPart(t.Key, 2, der(0x63, seq(part...))))))
	client := t.User
	if t.Client != "" {
		client = t.Client
	}
	auth := [][]byte{in(0, number(5)), in(1, text(t.Realm)), in(2, name(1, client)), in(4, number(42)), in(5, when(t.Now))}
	shared = session
	if !t.NoSubkey {
		auth = append(auth, in(6, key(t.Subkey)))
		shared = t.Subkey
	}
	req := der(0x6e, seq(in(0, number(5)), in(1, number(14)), in(2, der(3, []byte{0, 0x20, 0, 0, 0})), in(3, ticket),
		in(4, krb.SealedPart(session, 11, der(0x62, seq(auth...))))))
	return der(0x60, []byte{6, 9, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x12, 1, 2, 2, 1, 0}, req), shared
}

// SPNEGO wraps a token as a client's first message does.
func SPNEGO(token []byte) []byte {
	kinds := der(0x30, []byte{6, 9, 0x2a, 0x86, 0x48, 0x82, 0xf7, 0x12, 1, 2, 2}, []byte{6, 9, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x12, 1, 2, 2})
	return der(0x60, []byte{6, 6, 0x2b, 6, 1, 5, 5, 2}, in(0, seq(in(0, kinds), in(2, der(4, token)))))
}

// PAC is the smallest there is: who, and the two signatures.
func (t Ticket) PAC() []byte {
	info := t.info()
	for len(info)%8 != 0 {
		info = append(info, 0)
	}
	signature := append(le.AppendUint32(nil, 16), make([]byte, 12)...)
	parts := []struct {
		kind uint32
		b    []byte
	}{{1, info}, {6, signature}, {7, slices.Clone(signature)}}
	head := le.AppendUint32(nil, uint32(len(parts)))
	head = le.AppendUint32(head, 0)
	at := 8 + 16*len(parts)
	var body []byte
	mine := 0
	for _, p := range parts {
		if p.kind == 6 {
			mine = at + len(body) + 4
		}
		head = le.AppendUint32(head, p.kind)
		head = le.AppendUint32(head, uint32(len(p.b)))
		head = le.AppendUint64(head, uint64(at+len(body)))
		body = append(body, p.b...)
	}
	out := append(head, body...)
	signer := t.PACSigner
	if signer == nil {
		signer = t.Key
	}
	copy(out[mine:], krb.Checksum(signer, 17, out))
	if t.Forged {
		out[bytes.Index(out, le.AppendUint32(nil, t.RID))]++
	}
	return out
}

func (t Ticket) info() []byte {
	b := append([]byte{1, 0x10, 8, 0, 0xcc, 0xcc, 0xcc, 0xcc}, make([]byte, 8)...)
	u := func(v ...uint32) {
		for _, x := range v {
			b = le.AppendUint32(b, x)
		}
	}
	u(0x20000)
	b = append(b, make([]byte, 48)...)
	u(2*uint32(len(t.User))<<16|2*uint32(len(t.User)), 0x20004)
	b = append(b, make([]byte, 40)...)
	u(0, t.RID, t.Groups[0], uint32(len(t.Groups)), 0x20008, 0x20)
	b = append(b, make([]byte, 16+16)...)
	u(0x2000c)
	b = append(b, make([]byte, 40)...)
	extra := uint32(0)
	if len(t.Extra) > 0 {
		extra = 0x20010
	}
	u(uint32(len(t.Extra)), extra, 0, 0, 0)

	u(uint32(len(t.User)), 0, uint32(len(t.User)))
	for _, c := range t.User {
		b = le.AppendUint16(b, uint16(c))
	}
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	u(uint32(len(t.Groups)))
	for _, g := range t.Groups {
		u(g, 7)
	}
	sid := func(s winsec.SID) {
		u(uint32(s[1]))
		b = append(b, s...)
	}
	sid(t.Domain)
	if extra != 0 {
		u(uint32(len(t.Extra)))
		for i := range t.Extra {
			u(0x20020+4*uint32(i), 7)
		}
		for _, s := range t.Extra {
			sid(s)
		}
	}
	return b
}

// SID reads one, or panics.
func SID(s string) winsec.SID {
	out, err := winsec.ParseSID(s)
	if err != nil {
		panic(fmt.Sprint(s, ": ", err))
	}
	return out
}
