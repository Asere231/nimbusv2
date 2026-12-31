package smb

import (
	"encoding/binary"
	"math/bits"
)

// md4 is RFC 1320's digest. It is broken as one, and the standard library has
// none for that reason, but NTLM's password hash is defined as MD4.
func md4(msg []byte) [16]byte {
	n := len(msg)
	b := append(append([]byte{}, msg...), 0x80)
	for len(b)%64 != 56 {
		b = append(b, 0)
	}
	b = binary.LittleEndian.AppendUint64(b, uint64(n)*8)
	h := [4]uint32{0x67452301, 0xefcdab89, 0x98badcfe, 0x10325476}
	rounds := [3]struct {
		f     func(x, y, z uint32) uint32
		add   uint32
		order [16]int
		shift [4]int
	}{
		{func(x, y, z uint32) uint32 { return x&y | ^x&z }, 0,
			[16]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, [4]int{3, 7, 11, 19}},
		{func(x, y, z uint32) uint32 { return x&y | x&z | y&z }, 0x5a827999,
			[16]int{0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15}, [4]int{3, 5, 9, 13}},
		{func(x, y, z uint32) uint32 { return x ^ y ^ z }, 0x6ed9eba1,
			[16]int{0, 8, 4, 12, 2, 10, 6, 14, 1, 9, 5, 13, 3, 11, 7, 15}, [4]int{3, 9, 11, 15}},
	}
	for ; len(b) > 0; b = b[64:] {
		v := h
		for _, r := range rounds {
			for i, k := range r.order {
				t := v[0] + r.f(v[1], v[2], v[3]) + binary.LittleEndian.Uint32(b[4*k:]) + r.add
				v = [4]uint32{v[3], bits.RotateLeft32(t, r.shift[i%4]), v[1], v[2]}
			}
		}
		for i := range h {
			h[i] += v[i]
		}
	}
	var out [16]byte
	for i, x := range h {
		binary.LittleEndian.PutUint32(out[4*i:], x)
	}
	return out
}
