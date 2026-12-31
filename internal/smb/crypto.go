package smb

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
)

// cmac is AES-128-CMAC, RFC 4493, which signs every message of SMB 3.
type cmac struct {
	block  cipher.Block
	k1, k2 [16]byte
}

func newCMAC(key []byte) *cmac {
	b, err := aes.NewCipher(key)
	if err != nil {
		panic(err) // the key is always 16 bytes
	}
	c := &cmac{block: b}
	var l [16]byte
	b.Encrypt(l[:], l[:])
	c.k1 = double(l)
	c.k2 = double(c.k1)
	return c
}

func double(in [16]byte) (out [16]byte) {
	for i := range in {
		out[i] = in[i] << 1
		if i < 15 {
			out[i] |= in[i+1] >> 7
		}
	}
	if in[0]&0x80 != 0 {
		out[15] ^= 0x87
	}
	return out
}

// sum chains the whole blocks with the library's CBC, which uses the
// processor's own instructions: a file's bytes all go through here.
func (c *cmac) sum(msg []byte) [16]byte {
	n := 0
	if len(msg) > 0 {
		n = (len(msg) - 1) / 16 * 16
	}
	var x, last [16]byte
	if n > 0 {
		enc := cipher.NewCBCEncrypter(c.block, x[:])
		var buf [4096]byte
		for at := 0; at < n; {
			m := copy(buf[:], msg[at:n])
			enc.CryptBlocks(buf[:m], buf[:m])
			at += m
			copy(x[:], buf[m-16:m])
		}
	}
	rest := copy(last[:], msg[n:])
	k := &c.k1
	if rest < 16 {
		last[rest], k = 0x80, &c.k2
	}
	for i := range x {
		x[i] ^= last[i] ^ k[i]
	}
	c.block.Encrypt(x[:], x[:])
	return x
}

// deriveKey is the counter-mode KDF of NIST SP 800-108 as MS-SMB2 3.1.4.2 uses
// it: HMAC-SHA256, one block, 128 bits of it.
func deriveKey(key []byte, label, context string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte{0, 0, 0, 1})
	m.Write([]byte(label))
	m.Write([]byte{0})
	m.Write([]byte(context))
	m.Write([]byte{0, 0, 0, 128})
	return m.Sum(nil)[:16]
}
