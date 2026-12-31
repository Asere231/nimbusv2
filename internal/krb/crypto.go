// Package krb is the server's half of a Kerberos login (RFC 4120), as a file
// server that belongs to an Active Directory domain does it: it opens the ticket
// a client shows with the password it shares with the domain, and reads in it who
// the client is and what groups it is in. It never speaks to a domain controller,
// and needs none: that the ticket opens is the proof.
//
// It knows AES alone (RFC 3962). RC4, which older domains still have, is left out.
package krb

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"errors"
)

// The kinds of key, as a ticket numbers them.
const (
	AES128 = 17
	AES256 = 18
)

// What a key is used for (RFC 4120 7.5.1). Each use has keys of its own.
const (
	useTicket        = 2
	useAuthenticator = 11
	useReply         = 12
	usePAC           = 17
)

const macLen = 12

func keyLen(kind int) int { return map[int]int{AES128: 16, AES256: 32}[kind] }

// KeyFrom makes a key of a password (RFC 3962 4), or nil for a kind it does not
// know.
func KeyFrom(kind int, password, salt string) []byte {
	n := keyLen(kind)
	if n == 0 {
		return nil
	}
	k, err := pbkdf2.Key(sha1.New, password, []byte(salt), 4096, n)
	if err != nil {
		return nil
	}
	return derive(k, []byte("kerberos"))
}

// derive is DK of RFC 3961 5.1: the constant is folded to a block and encrypted
// over and over until there is enough.
func derive(key, constant []byte) []byte {
	c, _ := aes.NewCipher(key)
	block := fold(constant, aes.BlockSize)
	var out []byte
	for len(out) < len(key) {
		c.Encrypt(block, block)
		out = append(out, block...)
	}
	return out[:len(key)]
}

func forUse(key []byte, use uint32, what byte) []byte {
	return derive(key, append(binary.BigEndian.AppendUint32(nil, use), what))
}

// fold is n-fold of RFC 3961 5.1: the input is repeated, each time turned right
// by 13 bits more, and the pieces of n bytes are added in ones' complement.
func fold(in []byte, n int) []byte {
	total := n * len(in) / gcd(n, len(in))
	bits := 8 * len(in)
	sum := make([]int, n)
	for i := range total {
		turn := 13 * (i / len(in)) % bits
		var b byte
		for j := range 8 {
			at := ((8*(i%len(in))+j-turn)%bits + bits) % bits
			b = b<<1 | in[at/8]>>(7-at%8)&1
		}
		sum[i%n] += int(b)
	}
	for carry := 0; ; {
		for i := n - 1; i >= 0; i-- {
			sum[i] += carry
			carry = sum[i] >> 8
			sum[i] &= 0xff
		}
		if carry == 0 {
			break
		}
	}
	out := make([]byte, n)
	for i, v := range sum {
		out[i] = byte(v)
	}
	return out
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

var errKey = errors.New("it was not made with this key")

// Open decrypts what a key sealed for a use, and checks that it is whole.
func Open(key []byte, use uint32, sealed []byte) ([]byte, error) {
	if len(sealed) < aes.BlockSize+macLen {
		return nil, errKey
	}
	body, mac := sealed[:len(sealed)-macLen], sealed[len(sealed)-macLen:]
	plain := unsteal(forUse(key, use, 0xaa), body)
	if !hmac.Equal(mac, sum(forUse(key, use, 0x55), plain)) {
		return nil, errKey
	}
	return plain[aes.BlockSize:], nil // a block of chance goes first
}

// Seal is the other way round.
func Seal(key []byte, use uint32, plain []byte) []byte {
	b := make([]byte, aes.BlockSize, aes.BlockSize+len(plain))
	_, _ = rand.Read(b)
	b = append(b, plain...)
	return append(steal(forUse(key, use, 0xaa), b), sum(forUse(key, use, 0x55), b)...)
}

// Checksum signs without hiding.
func Checksum(key []byte, use uint32, b []byte) []byte { return sum(forUse(key, use, 0x99), b) }

func sum(key, b []byte) []byte {
	h := hmac.New(sha1.New, key)
	h.Write(b)
	return h.Sum(nil)[:macLen]
}

// steal is CBC with ciphertext stealing: the last two blocks change places and
// the last is cut, so that the output is as long as the input.
func steal(key, plain []byte) []byte {
	c, _ := aes.NewCipher(key)
	n := len(plain)
	b := make([]byte, (n+aes.BlockSize-1)&^(aes.BlockSize-1))
	copy(b, plain)
	cipher.NewCBCEncrypter(c, make([]byte, aes.BlockSize)).CryptBlocks(b, b)
	if len(b) == aes.BlockSize {
		return b
	}
	at := len(b) - 2*aes.BlockSize
	out := append([]byte(nil), b[:at]...)
	out = append(out, b[at+aes.BlockSize:]...)
	return append(out, b[at:at+aes.BlockSize]...)[:n]
}

func unsteal(key, in []byte) []byte {
	c, _ := aes.NewCipher(key)
	n := len(in)
	if n > aes.BlockSize {
		cut := (n-1)%aes.BlockSize + 1 // what is left of the last block
		at := n - aes.BlockSize - cut
		last, before := in[at:at+aes.BlockSize], in[at+aes.BlockSize:]
		tail := make([]byte, aes.BlockSize)
		c.Decrypt(tail, last)
		copy(tail, before) // the rest of the block before comes back out of it
		b := append(append([]byte(nil), in[:at]...), tail...)
		in = append(b, last...)
	}
	out := make([]byte, len(in))
	cipher.NewCBCDecrypter(c, make([]byte, aes.BlockSize)).CryptBlocks(out, in)
	return out[:n]
}
