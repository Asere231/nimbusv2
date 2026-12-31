package keyvault

import (
	"crypto/elliptic"
	"crypto/rand"
	"math/big"
)

// The curve P-256K, which is secp256k1. Go's library does not have it, and its
// ECDSA works with any elliptic.Curve it is given, so only the arithmetic of
// points is here and the signing is still Go's. The generic one in
// crypto/elliptic is no use: it is for curves with a = -3 and here a is 0.
//
// math/big takes a time that depends on the numbers, and somebody who may sign
// and not read the key can measure it. So a secret number is never multiplied as
// it is; see ScalarBaseMult.
type secp256k1Curve struct{ params *elliptic.CurveParams }

var secp256k1 = secp256k1Curve{&elliptic.CurveParams{
	Name: "secp256k1", BitSize: 256, B: big.NewInt(7),
	P:  hexInt("fffffffffffffffffffffffffffffffffffffffffffffffffffffffefffffc2f"),
	N:  hexInt("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141"),
	Gx: hexInt("79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798"),
	Gy: hexInt("483ada7726a3c4655da4fbfc0e1108a8fd17b448a68554199c47d08ffb10d4b8"),
}}

func hexInt(s string) *big.Int {
	n, _ := new(big.Int).SetString(s, 16)
	return n
}

func (c secp256k1Curve) Params() *elliptic.CurveParams { return c.params }

// IsOnCurve reports whether y² = x³ + 7.
func (c secp256k1Curve) IsOnCurve(x, y *big.Int) bool {
	p := c.params.P
	if x.Sign() < 0 || y.Sign() < 0 || x.Cmp(p) >= 0 || y.Cmp(p) >= 0 {
		return false
	}
	left := new(big.Int).Mul(y, y)
	right := new(big.Int).Mul(x, x)
	right.Mul(right, x).Add(right, c.params.B)
	return left.Sub(left, right).Mod(left, p).Sign() == 0
}

// Add and the rest have (0, 0) for the point at infinity, as crypto/elliptic
// does.
func (c secp256k1Curve) Add(x1, y1, x2, y2 *big.Int) (x, y *big.Int) {
	switch {
	case x1.Sign() == 0 && y1.Sign() == 0:
		return new(big.Int).Set(x2), new(big.Int).Set(y2)
	case x2.Sign() == 0 && y2.Sign() == 0:
		return new(big.Int).Set(x1), new(big.Int).Set(y1)
	case x1.Cmp(x2) != 0:
		return c.chord(x1, y1, x2, new(big.Int).Sub(y2, y1), new(big.Int).Sub(x2, x1))
	case y1.Cmp(y2) == 0:
		return c.Double(x1, y1)
	}
	return new(big.Int), new(big.Int) // a point and its opposite
}

func (c secp256k1Curve) Double(x1, y1 *big.Int) (x, y *big.Int) {
	if y1.Sign() == 0 {
		return new(big.Int), new(big.Int)
	}
	up := new(big.Int).Mul(x1, x1)
	return c.chord(x1, y1, x1, up.Mul(up, big.NewInt(3)), new(big.Int).Lsh(y1, 1))
}

// chord is the third point on the line through (x1, y1) with the slope up/over,
// whose second point is at x2, mirrored.
func (c secp256k1Curve) chord(x1, y1, x2, up, over *big.Int) (x, y *big.Int) {
	p := c.params.P
	slope := new(big.Int).ModInverse(over.Mod(over, p), p)
	slope.Mul(slope, up).Mod(slope, p)
	x = new(big.Int).Mul(slope, slope)
	x.Sub(x, x1).Sub(x, x2).Mod(x, p)
	y = new(big.Int).Sub(x1, x)
	y.Mul(y, slope).Sub(y, y1).Mod(y, p)
	return x, y
}

func (c secp256k1Curve) ScalarMult(x1, y1 *big.Int, k []byte) (x, y *big.Int) {
	x, y = new(big.Int), new(big.Int)
	for _, b := range k {
		for bit := 7; bit >= 0; bit-- {
			x, y = c.Double(x, y)
			if b>>bit&1 == 1 {
				x, y = c.Add(x, y, x1, y1)
			}
		}
	}
	return x, y
}

// ScalarBaseMult is where the secret numbers come: a private key, and the number
// that each signature is made with, whose length alone would give the key away
// after enough signatures. Multiples of N change nothing in the answer, so a new
// random one is added each time, with its top bit set, which also makes every
// number as long as the next.
func (c secp256k1Curve) ScalarBaseMult(k []byte) (x, y *big.Int) {
	var r [8]byte
	if _, err := rand.Read(r[:]); err != nil {
		panic("no random numbers: " + err.Error())
	}
	r[0] |= 0x80
	blind := new(big.Int).SetBytes(r[:])
	blind.Mul(blind, c.params.N).Add(blind, new(big.Int).SetBytes(k))
	return c.ScalarMult(c.params.Gx, c.params.Gy, blind.Bytes())
}
