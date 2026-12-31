package keyvault

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"strings"
	"testing"
)

// From OpenSSL 4.0.1 on 2026-12-27, through the cryptography package inside az
// 2.92.0: a private key, its public point, a digest and OpenSSL's signature of
// it. The first three keys are 1, 2 and the largest there is.
var secp256k1Vectors = []struct{ d, x, y, digest, sig string }{
	{"0000000000000000000000000000000000000000000000000000000000000001", "79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798", "483ada7726a3c4655da4fbfc0e1108a8fd17b448a68554199c47d08ffb10d4b8", "50db240d003e4fa4832a8e5f5b38d51f260a68f6337c0c16f960c4ccfb1ac028", "db005bde548dbd8f843c29a59532a5802734eb0a026b81eb4f5a259dcd8ed7aeaa6d88e500ca66c9c3eea9d22c7386ff9be186547a676e8b0a7ef2ce73f9e861"},
	{"0000000000000000000000000000000000000000000000000000000000000002", "c6047f9441ed7d6d3045406e95c07cd85c778e4b8cef3ca7abac09b95c709ee5", "1ae168fea63dc339a3c58419466ceaeef7f632653266d0e1236431a950cfe52a", "bf949020174558630551a377686f51a7cd4519be43f3514f3bdfc205ee558e6a", "774ca1c6e22018640d2381f035a8ef765cbc35e2f4dd40394d4ad52380f8f40b4aa25b92b26bc4495de9aada0e9725f95c8489e97a3f427efb3bea37214b10af"},
	{"fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364140", "79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798", "b7c52588d95c3b9aa25b0403f1eef75702e84bb7597aabe663b82f6f04ef2777", "bf949020174558630551a377686f51a7cd4519be43f3514f3bdfc205ee558e6a", "b5b4eebf709e733de0a0bf9b3ae29825cd1fcf215c67237a60c3e21003d3926373ebe4ffa8d4337df41c974d70a075ef15c3a96ab652627da0ce728b02411c42"},
	{"4679868afc5eb4c8cf38660e2d59faf613a469f78b409529005b1a65edf2b061", "4805f0ccd02a5a2b9268ef7bc460be8e1742dd33ef8f07fd1c90baf3c890741c", "2e02430c5fcb5d274b24b861645b5d8f60bc157da137469abdcd8d9e0a0eb720", "d1d9837d9c14095c6ef3daeb72d1e13d7b2f1a75d02e6e6537a85163bb3dabfc", "56ed2a13acc40eacfb493c87c2cb401d3cf0348220ab4b452aef4be4a58834344a618ab18e02713b5f4064139c18f67ff285f584a92b9cb59b67900e5150f7ba"},
	{"0a8e10d3b32a538278f5e0713ae89151f091e12beabc4c9c309e793bc8eb2bc9", "2ebc9e4ee6231e117e9e8f66a2d8316c0d1b3d928a0deae1cac22520801fa7bb", "1394697df26dc05027e6d24c7ca7cbff723d54eb21015f18a42b0e2f43da9951", "392fc4f6eb742ba508f3e36df797013e044d1167691bb0cf4097f18e6b21e42a", "bb03ef98004584a8ad6a39534c033cf6b067ec2cc488c6eb824b9d43ca4b01af61e4308d14d06d40aae27223ce88178c9e3c9b76e2563b2f9e3f7da4716b2db1"},
}

func TestP256KAgreesWithOpenSSL(t *testing.T) {
	for _, v := range secp256k1Vectors {
		d := hexInt(v.d)
		x, y := secp256k1.ScalarBaseMult(d.Bytes())
		if x.Cmp(hexInt(v.x)) != 0 || y.Cmp(hexInt(v.y)) != 0 || !secp256k1.IsOnCurve(x, y) {
			t.Errorf("key %s has the point %x %x, want %s %s", v.d, x, y, v.x, v.y)
		}
		ver := &KeyVersion{Kty: "EC", Curve: "P-256K", EC: &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: secp256k1, X: x, Y: y}, D: d}}
		digest, _ := hex.DecodeString(v.digest)
		sig, _ := hex.DecodeString(v.sig)
		if ok, ref := verifyWith(ver, "ES256K", digest, sig); !ok || ref != "" {
			t.Errorf("key %s: OpenSSL's signature does not verify: %s", v.d, ref)
		}
		sig[40] ^= 1
		if ok, _ := verifyWith(ver, "ES256K", digest, sig); ok {
			t.Errorf("key %s: a changed signature verifies", v.d)
		}
	}
	// A key and its opposite add up to nothing, and nothing changes nothing.
	c, last := secp256k1, new(big.Int).Sub(secp256k1.params.N, big.NewInt(1))
	x, y := c.ScalarBaseMult(last.Bytes())
	if x, y = c.Add(x, y, c.params.Gx, c.params.Gy); x.Sign() != 0 || y.Sign() != 0 {
		t.Errorf("(N-1)G + G = %x %x, want the point at infinity", x, y)
	}
	if x, y = c.ScalarBaseMult(c.params.N.Bytes()); x.Sign() != 0 || y.Sign() != 0 {
		t.Errorf("NG = %x %x, want the point at infinity", x, y)
	}
	if c.IsOnCurve(big.NewInt(1), big.NewInt(1)) || c.IsOnCurve(new(big.Int).Add(c.params.Gx, c.params.P), c.params.Gy) {
		t.Error("a point that is not on the curve is said to be")
	}
}

// Create, sign, verify, import, back up and restart, all for the one key type
// that x509 cannot write down.
func TestAP256KKeyDoesWhatAKeyDoes(t *testing.T) {
	srv, h := newTestVault(t)
	code, out, _ := call(t, srv, "POST", "/keys/k/create?api-version=7.4", `{"kty":"EC","crv":"P-256K"}`)
	if code != 200 {
		t.Fatalf("create = %d: %v", code, out)
	}
	key := out["key"].(map[string]any)
	if key["crv"] != "P-256K" || len(key["x"].(string)) != 43 || len(key["y"].(string)) != 43 {
		t.Errorf("the bundle is %v", key)
	}
	digest := sha256.Sum256([]byte("m"))
	sign := func(name, alg string) (int, string) {
		code, out, _ := call(t, srv, "POST", "/keys/"+name+"/sign?api-version=7.4", `{"alg":"`+alg+`","value":"`+b64u(digest[:])+`"}`)
		s, _ := out["value"].(string)
		return code, s
	}
	verify := func(sig string) bool {
		_, out, _ := call(t, srv, "POST", "/keys/k/verify?api-version=7.4", `{"alg":"ES256K","digest":"`+b64u(digest[:])+`","value":"`+sig+`"}`)
		return out["value"] == true
	}
	code, sig := sign("k", "ES256K")
	if code != 200 || !verify(sig) {
		t.Fatalf("sign = %d, and it does not verify", code)
	}
	// An older API version's name for the curve, and the point is checked.
	priv, _ := ecdsa.GenerateKey(secp256k1, rand.Reader)
	if code, out, _ := call(t, srv, "PUT", "/keys/i?api-version=7.4", importBody(ecJWK(priv, "SECP256K1"), nil)); code != 200 || out["key"].(map[string]any)["crv"] != "P-256K" {
		t.Errorf("import = %d: %v", code, out)
	}
	bad := ecJWK(priv, "P-256K")
	bad["x"] = b64u(secp256k1.params.Gx.Bytes())
	if code, out, _ := call(t, srv, "PUT", "/keys/bad?api-version=7.4", importBody(bad, nil)); code != 400 {
		t.Errorf("import with another key's point = %d: %v", code, out)
	}
	// What goes to disk, and into a backup, comes back as the same key.
	v := h.Store().Vault("kv-nimbus")
	if v == nil {
		t.Fatal("no vault")
	}
	back := restoreKey(persistKey(v.Key("k")))
	if back == nil || !back.Latest().EC.Equal(v.Key("k").Latest().EC) {
		t.Fatal("the key did not come back from its saved form")
	}
	// x509 has no such curve, so no certificate does either.
	code, out, _ = call(t, srv, "POST", "/certificates/c/create?api-version=7.4",
		`{"policy":{"issuer":{"name":"Self"},"key_props":{"kty":"EC","crv":"P-256K"},"x509_props":{"subject":"CN=x"}}}`)
	if code != 400 || !strings.Contains(mustJSON(out), "P-256K") {
		t.Errorf("a certificate with the curve = %d: %v", code, out)
	}
	if v.Key("c") != nil {
		t.Error("the refused certificate left a key")
	}
}

// about-keys-details gives each ES algorithm one curve and one digest: "ES256 -
// ECDSA for SHA-256 digests and keys created with curve P-256", and so on.
func TestAnESAlgorithmIsForOneCurve(t *testing.T) {
	srv, _ := newTestVault(t)
	size := map[string]int{"ES256": 32, "ES256K": 32, "ES384": 48, "ES512": 64}
	for crv, own := range map[string]string{"P-256": "ES256", "P-256K": "ES256K", "P-384": "ES384", "P-521": "ES512"} {
		name := strings.ReplaceAll(crv, "-", "")
		if code, out, _ := call(t, srv, "POST", "/keys/"+name+"/create?api-version=7.4", `{"kty":"EC","crv":"`+crv+`"}`); code != 200 {
			t.Fatalf("create %s = %d: %v", crv, code, out)
		}
		for alg, n := range size {
			want := 400
			if alg == own {
				want = 200
			}
			for _, op := range []string{"sign", "verify"} {
				code, out, _ := call(t, srv, "POST", "/keys/"+name+"/"+op+"?api-version=7.4",
					`{"alg":"`+alg+`","value":"`+b64u(make([]byte, n))+`","digest":"`+b64u(make([]byte, n))+`"}`)
				if code != want {
					t.Errorf("%s %s with a %s key = %d, want %d: %v", op, alg, crv, code, want, out)
				}
			}
		}
		if code, _, _ := call(t, srv, "POST", "/keys/"+name+"/sign?api-version=7.4", `{"alg":"`+own+`","value":"`+b64u(make([]byte, 20))+`"}`); code != 400 {
			t.Errorf("%s took a 20-byte digest: %d", own, code)
		}
	}
}
