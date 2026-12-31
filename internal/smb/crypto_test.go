package smb

import (
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 1320, appendix A.5.
func TestMD4(t *testing.T) {
	for in, want := range map[string]string{
		"": "31d6cfe0d16ae931b73c59d7e0c089c0", "abc": "a448017aaf21d8525fc10ae87aa6729d",
		"message digest": "d9130a8164549fe818874806e1c7014b",
		"12345678901234567890123456789012345678901234567890123456789012345678901234567890": "e33b4ddc9c38f2199c3e7b164fcc0536",
	} {
		if got := md4([]byte(in)); hex.EncodeToString(got[:]) != want {
			t.Errorf("md4(%q) = %x, want %s", in, got, want)
		}
	}
}

// RFC 4493, section 4.
func TestCMAC(t *testing.T) {
	c := newCMAC(unhex(t, "2b7e151628aed2a6abf7158809cf4f3c"))
	msg := unhex(t, "6bc1bee22e409f96e93d7e117393172aae2d8a571e03ac9c9eb76fac45af8e5130c81c46a35ce411e5fbc1191a0a52eff69f2445df4f9b17ad2b417be66c3710")
	for n, want := range map[int]string{0: "bb1d6929e95937287fa37d129b756746", 16: "070a16b46b4d4144f79bdd9dd04a287c",
		40: "dfa66747de9ae63030ca32611497c827", 64: "51f0bebf7e3b9d92fc49741779363cfe"} {
		if got := c.sum(msg[:n]); hex.EncodeToString(got[:]) != want {
			t.Errorf("%d bytes = %x, want %s", n, got, want)
		}
	}
	// Longer than the buffer it goes through.
	long := make([]byte, 10000)
	for i := range long {
		long[i] = byte(i * 7)
	}
	var x [16]byte
	for at := 0; at < len(long)-16; at += 16 {
		for i := range x {
			x[i] ^= long[at+i]
		}
		c.block.Encrypt(x[:], x[:])
	}
	for i := range x {
		x[i] ^= long[len(long)-16+i] ^ c.k1[i]
	}
	c.block.Encrypt(x[:], x[:])
	if got := c.sum(long); got != x {
		t.Errorf("long = %x, want %x", got, x)
	}
}

// MS-NLMP 4.2.4: User, Password, Domain and the values it gives for them.
func TestNTLMv2IsMicrosoftsExample(t *testing.T) {
	challenge := [8]byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}
	blob := unhex(t, "01010000000000000000000000000000aaaaaaaaaaaaaaaa00000000 02000c0044006f006d00610069006e00 01000c00530065007200760065007200 00000000 00000000")
	proof := unhex(t, "68cd0ab851e51c96aabc927bebef6a1c")
	user, domain := toUTF16("User"), toUTF16("Domain")
	msg := make([]byte, 72)
	copy(msg, ntlmSignature)
	binary.LittleEndian.PutUint32(msg[8:], 3)
	put := func(at int, v []byte) {
		binary.LittleEndian.PutUint16(msg[at:], uint16(len(v)))
		binary.LittleEndian.PutUint32(msg[at+4:], uint32(len(msg)))
		msg = append(msg, v...)
	}
	put(20, append(proof, blob...))
	put(28, domain)
	put(36, user)
	put(52, unhex(t, "c5dad2544fc9799094ce1ce90bc9d03e"))
	binary.LittleEndian.PutUint32(msg[60:], 0xe2888233)
	secrets := func(u string) []string { return []string{"wrong", "Password"} }
	who, _, key, ok := ntlmLogin(msg, challenge, secrets)
	if !ok || who != "User" || hex.EncodeToString(key) != strings.Repeat("55", 16) {
		t.Errorf("login = %v %s %x", ok, who, key)
	}
	if _, _, _, ok := ntlmLogin(msg, challenge, func(string) []string { return []string{"wrong"} }); ok {
		t.Error("a wrong password was taken")
	}
	if _, _, _, ok := ntlmLogin(msg, [8]byte{}, secrets); ok {
		t.Error("an answer to another challenge was taken")
	}
	for n := range msg {
		ntlmLogin(msg[:n], challenge, secrets) // must not panic
	}
}

func TestSPNEGO(t *testing.T) {
	inner := append([]byte(ntlmSignature), 1, 0, 0, 0, 9, 9)
	first := der(0x60, oidSPNEGO, der(0xa0, der(0x30, der(0xa0, der(0x30, oidNTLM)), der(0xa2, der(0x04, inner)))))
	for _, tok := range [][]byte{first, spnegoAnswer(false, inner), spnegoAnswer(false, append(inner, make([]byte, 400)...))} {
		got, wrapped := unwrapSPNEGO(tok)
		if !wrapped || !strings.HasPrefix(string(got), string(inner)) {
			t.Errorf("%x = %x", tok, got)
		}
	}
	if got, wrapped := unwrapSPNEGO(inner); wrapped || string(got) != string(inner) {
		t.Errorf("raw = %x %v", got, wrapped)
	}
	if got, _ := unwrapSPNEGO(spnegoOffer(false)); got != nil {
		t.Errorf("the offer = %x", got)
	}
}
