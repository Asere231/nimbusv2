package krb

import (
	"bytes"
	"encoding/asn1"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/winsec"
)

// Skew is how far a client's clock may be from this one, as in every domain.
const Skew = 5 * time.Minute

// Login is who has shown a ticket.
type Login struct {
	Name    string // user@REALM
	Person  Person
	Key     []byte // what the two of them share from here on
	Reply   []byte // for the client, which asks to see that the server knows the key too; nil if it did not
	Expires time.Time
}

// Asked is what a login says before it is opened: which service it is for.
type Asked struct {
	Realm   string
	Service []string // cifs, and the host's name
	Kind    int      // of key
	options asn1.BitString
	ticket  []byte
	rest    fields // the message's
}

// ---- reading ----

// fields are the parts of a sequence by their numbers. Kerberos numbers all of
// them, and each holds one value.
type fields map[int]asn1.RawValue

var errForm = errors.New("it is no Kerberos login")

// sequence reads one, inside the application tag that a message has, or 0.
func sequence(b []byte, application int) (fields, error) {
	var v asn1.RawValue
	if _, err := asn1.Unmarshal(b, &v); err != nil {
		return nil, errForm
	}
	if application != 0 {
		if v.Class != asn1.ClassApplication || v.Tag != application {
			return nil, errForm
		}
		if _, err := asn1.Unmarshal(v.Bytes, &v); err != nil {
			return nil, errForm
		}
	}
	if v.Class != asn1.ClassUniversal || v.Tag != asn1.TagSequence {
		return nil, errForm
	}
	out := fields{}
	for rest := v.Bytes; len(rest) > 0; {
		var f, in asn1.RawValue
		var err error
		if rest, err = asn1.Unmarshal(rest, &f); err != nil || f.Class != asn1.ClassContextSpecific {
			return nil, errForm
		}
		if _, err = asn1.Unmarshal(f.Bytes, &in); err != nil {
			return nil, errForm
		}
		if _, twice := out[f.Tag]; twice {
			return nil, errForm
		}
		out[f.Tag] = in
	}
	return out, nil
}

func (f fields) number(at int) int {
	n := -1
	_, _ = asn1.Unmarshal(f[at].FullBytes, &n)
	return n
}

func (f fields) octets(at int) []byte {
	if f[at].Class != asn1.ClassUniversal || f[at].Tag != asn1.TagOctetString {
		return nil
	}
	return f[at].Bytes
}

func (f fields) text(at int) string {
	if f[at].Class != asn1.ClassUniversal || f[at].Tag != asn1.TagGeneralString {
		return ""
	}
	return string(f[at].Bytes)
}

func (f fields) when(at int) time.Time {
	var t time.Time
	_, _ = asn1.UnmarshalWithParams(f[at].FullBytes, &t, "generalized")
	return t
}

// name is a principal's, which has parts.
func (f fields) name(at int) (parts []string) {
	in, err := sequence(f[at].FullBytes, 0)
	if err != nil {
		return nil
	}
	for rest := in[1].Bytes; len(rest) > 0; {
		var v asn1.RawValue
		if rest, err = asn1.Unmarshal(rest, &v); err != nil || v.Tag != asn1.TagGeneralString {
			return nil
		}
		parts = append(parts, string(v.Bytes))
	}
	return parts
}

// sealed is an EncryptedData.
func (f fields) sealed(at int) (kind int, b []byte) {
	in, err := sequence(f[at].FullBytes, 0)
	if err != nil {
		return 0, nil
	}
	return in.number(0), in.octets(2)
}

// key is an EncryptionKey, nil for one that is of no kind known here.
func (f fields) key(at int) []byte {
	in, err := sequence(f[at].FullBytes, 0)
	if err != nil {
		return nil
	}
	k := in.octets(1)
	if len(k) == 0 || len(k) != keyLen(in.number(0)) {
		return nil
	}
	return k
}

var (
	oidKerberos = []byte{0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x12, 0x01, 0x02, 0x02}
	idRequest   = []byte{1, 0}
	idReply     = []byte{2, 0}
)

// Request is the login that a GSS-API token holds (RFC 4121 4.1), or nil.
func Request(token []byte) []byte {
	var v asn1.RawValue
	if _, err := asn1.Unmarshal(token, &v); err != nil || v.Class != asn1.ClassApplication || v.Tag != 0 {
		return nil
	}
	b, ok := bytes.CutPrefix(v.Bytes, append(slices.Clone(oidKerberos), idRequest...))
	if !ok {
		return nil
	}
	return b
}

// Read reads as much of a login as is not sealed.
func Read(request []byte) (*Asked, error) {
	in, err := sequence(request, 14)
	if err != nil || in.number(0) != 5 || in.number(1) != 14 {
		return nil, errForm
	}
	a := &Asked{rest: in}
	_, _ = asn1.Unmarshal(in[2].FullBytes, &a.options)
	t, err := sequence(in[3].FullBytes, 1)
	if err != nil {
		return nil, errForm
	}
	a.Realm, a.Service = t.text(1), t.name(2)
	a.Kind, a.ticket = t.sealed(3)
	if a.Realm == "" || len(a.Service) == 0 || a.ticket == nil {
		return nil, errForm
	}
	return a, nil
}

// ---- deciding ----

// WrongKey says whether a login was only not made with the key it was tried with.
func WrongKey(err error) bool { return errors.Is(err, errKey) }

// Accept opens a login with the service's key. A ticket stays good until it
// ends, so whoever took one on its way could show it again; what they would get
// is a session whose every message must be signed with a key they have not.
func (a *Asked) Accept(key []byte, now time.Time) (*Login, error) {
	if len(key) == 0 || len(key) != keyLen(a.Kind) {
		return nil, errKey
	}
	b, err := Open(key, useTicket, a.ticket)
	if err != nil {
		return nil, err
	}
	t, err := sequence(b, 3)
	if err != nil {
		return nil, err
	}
	session := t.key(1)
	if session == nil {
		return nil, errors.New("its session has a key that is not AES")
	}
	ends, begins := t.when(7), t.when(5)
	if _, has := t[6]; has {
		begins = t.when(6)
	}
	switch {
	case ends.IsZero() || begins.IsZero():
		return nil, errForm
	case now.After(ends):
		return nil, errors.New("its ticket has ended")
	case now.Add(Skew).Before(begins):
		return nil, errors.New("its ticket has not begun")
	}

	_, sealed := a.rest.sealed(4)
	if b, err = Open(session, useAuthenticator, sealed); err != nil {
		return nil, err
	}
	who, err := sequence(b, 2)
	if err != nil {
		return nil, err
	}
	client, realm := t.name(3), t.text(2)
	if len(client) == 0 || !slices.Equal(client, who.name(2)) || realm != who.text(1) {
		return nil, errors.New("its ticket is somebody else's")
	}
	at := who.when(5)
	if d := now.Sub(at); d > Skew || d < -Skew {
		return nil, errors.New("the client's clock is more than five minutes from this one's")
	}

	l := &Login{Name: strings.Join(client, "/") + "@" + realm, Key: session, Expires: ends}
	if l.Person, err = person(t[10].Bytes, key); err != nil {
		return nil, err
	}
	if _, has := who[6]; has {
		if l.Key = who.key(6); l.Key == nil {
			return nil, errors.New("it asks for a key that is not AES")
		}
	}
	if a.options.At(2) == 1 { // mutual-required
		l.Reply = reply(session, who[5].FullBytes, who[4].FullBytes)
	}
	return l, nil
}

// reply says the client's time back to it, sealed with the session's key.
func reply(session, when, micro []byte) []byte {
	part := DER(0x7b, DER(0x30, DER(0xa0, when), DER(0xa1, micro)))
	msg := DER(0x6f, DER(0x30, DER(0xa0, Number(5)), DER(0xa1, Number(15)), DER(0xa2, SealedPart(session, useReply, part))))
	return DER(0x60, oidKerberos, idReply, msg)
}

// SealedPart is an EncryptedData.
func SealedPart(key []byte, use uint32, plain []byte) []byte {
	kind := AES256
	if len(key) == 16 {
		kind = AES128
	}
	return DER(0x30, DER(0xa0, Number(kind)), DER(0xa2, DER(0x04, Seal(key, use, plain))))
}

// DER writes one value.
func DER(tag byte, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	switch n := len(body); {
	case n < 0x80:
		return append([]byte{tag, byte(n)}, body...)
	case n < 0x100:
		return append([]byte{tag, 0x81, byte(n)}, body...)
	default:
		return append([]byte{tag, 0x82, byte(n >> 8), byte(n)}, body...)
	}
}

// Number is an INTEGER of one byte.
func Number(n int) []byte { return []byte{2, 1, byte(n)} }

// Person is somebody in a domain, by the numbers that a permission names.
type Person struct {
	SID, Group winsec.SID   // and the group that what they make belongs to
	Groups     []winsec.SID // all of them, Group too
}
