package smb

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rc4"
	"encoding/binary"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

// NTLMv2, the server's side of it (MS-NLMP), and the SPNEGO wrapper that some
// clients put around it (RFC 4178). Azure Files takes the storage account's
// name as the user and its key, as the text it is, as the password.
//
// The older responses are refused, and so is a login with no password.

const (
	ntlmUnicode      = 0x1
	ntlmTarget       = 0x4
	ntlmSign         = 0x10
	ntlmSeal         = 0x20
	ntlmNTLM         = 0x200
	ntlmAlwaysSign   = 0x8000
	ntlmTypeServer   = 0x20000
	ntlmExtended     = 0x80000
	ntlmTargetInfo   = 0x800000
	ntlmVersion      = 0x2000000
	ntlm128          = 0x20000000
	ntlmKeyExchange  = 0x40000000
	ntlm56           = 0x80000000
	ntlmSignature    = "NTLMSSP\x00"
	ntlmChallengeLen = 56
)

func toUTF16(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 0, 2*len(u))
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return b
}

func fromUTF16(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

func hmacMD5(key []byte, parts ...[]byte) []byte {
	m := hmac.New(md5.New, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

// ntlmType reads which of the three messages one is, 0 for none.
func ntlmType(msg []byte) uint32 {
	if len(msg) < 12 || string(msg[:8]) != ntlmSignature {
		return 0
	}
	return binary.LittleEndian.Uint32(msg[8:])
}

// ntlmChallenge answers the client's first message.
func ntlmChallenge(negotiate []byte, challenge [8]byte, now time.Time) []byte {
	var asked uint32
	if len(negotiate) >= 16 {
		asked = binary.LittleEndian.Uint32(negotiate[12:])
	}
	flags := uint32(ntlmUnicode | ntlmTarget | ntlmNTLM | ntlmTypeServer | ntlmExtended | ntlmTargetInfo | ntlmVersion)
	flags |= asked & (ntlmSign | ntlmSeal | ntlmAlwaysSign | ntlm128 | ntlmKeyExchange | ntlm56)
	name := toUTF16("NIMBUS")
	var info []byte
	pair := func(id uint16, v []byte) {
		info = binary.LittleEndian.AppendUint16(info, id)
		info = binary.LittleEndian.AppendUint16(info, uint16(len(v)))
		info = append(info, v...)
	}
	pair(2, name)
	pair(1, name)
	pair(4, toUTF16("nimbus"))
	pair(3, toUTF16("nimbus"))
	pair(7, binary.LittleEndian.AppendUint64(nil, fileTime(now)))
	pair(0, nil)

	out := make([]byte, ntlmChallengeLen, ntlmChallengeLen+len(name)+len(info))
	copy(out, ntlmSignature)
	binary.LittleEndian.PutUint32(out[8:], 2)
	field := func(at, n, off int) {
		binary.LittleEndian.PutUint16(out[at:], uint16(n))
		binary.LittleEndian.PutUint16(out[at+2:], uint16(n))
		binary.LittleEndian.PutUint32(out[at+4:], uint32(off))
	}
	field(12, len(name), ntlmChallengeLen)
	binary.LittleEndian.PutUint32(out[20:], flags)
	copy(out[24:], challenge[:])
	field(40, len(info), ntlmChallengeLen+len(name))
	copy(out[48:], []byte{10, 0, 0, 0, 0, 0, 0, 15}) // a version, which only matters by being there
	return append(append(out, name...), info...)
}

// ntlmLogin checks the client's last message. It answers the user and the
// session's key, or ok false.
func ntlmLogin(msg []byte, challenge [8]byte, secrets func(user string) []string) (user, secret string, key []byte, ok bool) {
	if ntlmType(msg) != 3 || len(msg) < 64 {
		return "", "", nil, false
	}
	field := func(at int) []byte {
		n, off := int(binary.LittleEndian.Uint16(msg[at:])), int(binary.LittleEndian.Uint32(msg[at+4:]))
		if off > len(msg) || n > len(msg)-off {
			return nil
		}
		return msg[off : off+n]
	}
	response, domain, name, sealed := field(20), field(28), field(36), field(52)
	flags := binary.LittleEndian.Uint32(msg[60:])
	if flags&ntlmUnicode == 0 || len(response) < 16+28 || len(name) == 0 {
		return "", "", nil, false
	}
	user = fromUTF16(name)
	proof, blob := response[:16], response[16:]
	for _, secret = range secrets(user) {
		nt := md4(toUTF16(secret))
		v2 := hmacMD5(nt[:], toUTF16(strings.ToUpper(user)), domain)
		if !hmac.Equal(proof, hmacMD5(v2, challenge[:], blob)) {
			continue
		}
		key = hmacMD5(v2, proof)
		if flags&ntlmKeyExchange != 0 {
			if len(sealed) != 16 {
				return "", "", nil, false
			}
			c, _ := rc4.NewCipher(key)
			key = make([]byte, 16)
			c.XORKeyStream(key, sealed)
		}
		return user, secret, key, true
	}
	return "", "", nil, false
}

// ---- SPNEGO ----

var (
	oidSPNEGO = []byte{0x06, 0x06, 0x2b, 0x06, 0x01, 0x05, 0x05, 0x02}
	oidNTLM   = []byte{0x06, 0x0a, 0x2b, 0x06, 0x01, 0x04, 0x01, 0x82, 0x37, 0x02, 0x02, 0x0a}
)

func der(tag byte, parts ...[]byte) []byte {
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

// spnegoOffer is what the server says it speaks: NTLM, and Kerberos where an
// account has a domain.
func spnegoOffer(kerberos bool) []byte {
	kinds := oidNTLM
	if kerberos {
		kinds = bytes.Join(append(slices.Clone(kerberosOIDs), oidNTLM), nil)
	}
	return der(0x60, oidSPNEGO, der(0xa0, der(0x30, der(0xa0, der(0x30, kinds)))))
}

// spnegoDone ends a login with Kerberos, under the number that the client gave
// first.
func spnegoDone(asked, token []byte) []byte {
	kind, first := kerberosOIDs[1], len(asked)
	for _, oid := range kerberosOIDs {
		if at := bytes.Index(asked, oid); at >= 0 && at < first {
			kind, first = oid, at
		}
	}
	parts := [][]byte{der(0xa0, []byte{0x0a, 0x01, 0}), der(0xa1, kind)}
	if token != nil {
		parts = append(parts, der(0xa2, der(0x04, token)))
	}
	return der(0xa1, der(0x30, parts...))
}

func spnegoAnswer(done bool, token []byte) []byte {
	state := byte(1)
	if done {
		state = 0
	}
	parts := [][]byte{der(0xa0, []byte{0x0a, 0x01, state})}
	if !done {
		parts = append(parts, der(0xa1, oidNTLM))
	}
	if token != nil {
		parts = append(parts, der(0xa2, der(0x04, token)))
	}
	return der(0xa1, der(0x30, parts...))
}

// unwrapSPNEGO finds the NTLM message in a client's token. The message begins
// with its signature, so it is looked for as the octet string that holds one.
func unwrapSPNEGO(token []byte) (msg []byte, wrapped bool) {
	if ntlmType(token) != 0 {
		return token, false
	}
	return findToken(token, 0, func(b []byte) []byte {
		if ntlmType(b) == 0 {
			return nil
		}
		return b
	}), true
}

// findToken looks through a token's octet strings for one that is wanted.
func findToken(b []byte, depth int, want func([]byte) []byte) []byte {
	for len(b) >= 2 && depth < 8 {
		tag, n := b[0], int(b[1])
		b = b[2:]
		if n >= 0x80 {
			more := n & 0x7f
			if more < 1 || more > 3 || len(b) < more {
				return nil
			}
			n = 0
			for _, x := range b[:more] {
				n = n<<8 | int(x)
			}
			b = b[more:]
		}
		if n > len(b) {
			return nil
		}
		body := b[:n]
		switch {
		case tag == 0x04:
			if m := want(body); m != nil {
				return m
			}
		case tag&0x20 != 0: // it holds others
			if m := findToken(body, depth+1, want); m != nil {
				return m
			}
		}
		b = b[n:]
	}
	return nil
}
