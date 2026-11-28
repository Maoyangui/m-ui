// Package pktest 测试用的软件认证器:造一把 ES256 密钥,按真认证器的字节布局拼出注册 / 登录的回应。
// 只给测试用(面板的登录测试、浏览器之外模拟一把通行密钥);正式程序不引用它。
package pktest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
)

var b64 = base64.RawURLEncoding

// Auth 一把软件通行密钥。Count 是签名计数(0 = 同步型密钥,一直不涨);UV 为假时回应里不带「用户已验证」。
type Auth struct {
	Key    *ecdsa.PrivateKey
	CredID []byte
	Count  uint32
	UV     bool
}

// New 造一把(P-256、随机凭据 id、带用户验证)。
func New() *Auth {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	id := make([]byte, 32)
	rand.Read(id)
	return &Auth{Key: k, CredID: id, UV: true}
}

func head(major byte, n int) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 1<<8:
		return []byte{major<<5 | 24, byte(n)}
	default:
		b := []byte{major<<5 | 25, 0, 0}
		binary.BigEndian.PutUint16(b[1:], uint16(n))
		return b
	}
}
func bstr(b []byte) []byte { return append(head(2, len(b)), b...) }
func tstr(s string) []byte { return append(head(3, len(s)), s...) }
func neg(n int) []byte     { return head(1, -1-n) }

func (a *Auth) cose() []byte {
	x, y := make([]byte, 32), make([]byte, 32)
	a.Key.X.FillBytes(x)
	a.Key.Y.FillBytes(y)
	out := head(5, 5)
	out = append(out, head(0, 1)...) // kty
	out = append(out, head(0, 2)...) // EC2
	out = append(out, head(0, 3)...) // alg
	out = append(out, neg(-7)...)    // ES256
	out = append(out, neg(-1)...)    // crv
	out = append(out, head(0, 1)...) // P-256
	out = append(out, neg(-2)...)
	out = append(out, bstr(x)...)
	out = append(out, neg(-3)...)
	out = append(out, bstr(y)...)
	return out
}

func (a *Auth) authData(rpID string, withCred bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	flags := byte(0x01) // 用户在场
	if a.UV {
		flags |= 0x04
	}
	if withCred {
		flags |= 0x40
	}
	out := append([]byte{}, h[:]...)
	out = append(out, flags)
	cnt := make([]byte, 4)
	binary.BigEndian.PutUint32(cnt, a.Count)
	out = append(out, cnt...)
	if withCred {
		out = append(out, make([]byte, 16)...)
		l := make([]byte, 2)
		binary.BigEndian.PutUint16(l, uint16(len(a.CredID)))
		out = append(out, l...)
		out = append(out, a.CredID...)
		out = append(out, a.cose()...)
	}
	return out
}

func clientData(typ, challengeB64, origin string) []byte {
	b, _ := json.Marshal(map[string]interface{}{"type": typ, "challenge": challengeB64, "origin": origin, "crossOrigin": false})
	return b
}

// Register 对一份「创建凭据」的挑战码(服务端给的 base64url 原文)作答:返回 clientDataJSON、attestationObject(都已是 base64url)。
func (a *Auth) Register(challengeB64, origin, rpID string) (clientDataJSON, attestationObject string) {
	cd := clientData("webauthn.create", challengeB64, origin)
	att := head(5, 3)
	att = append(att, tstr("fmt")...)
	att = append(att, tstr("none")...)
	att = append(att, tstr("attStmt")...)
	att = append(att, head(5, 0)...)
	att = append(att, tstr("authData")...)
	att = append(att, bstr(a.authData(rpID, true))...)
	return b64.EncodeToString(cd), b64.EncodeToString(att)
}

// Assert 对一份「取凭据」的挑战码作答:返回凭据 id、clientDataJSON、authenticatorData、signature(都已是 base64url)。
// 计数不为 0 的认证器每答一次加一(调用前自己设 Count)。
func (a *Auth) Assert(challengeB64, origin, rpID string) (id, clientDataJSON, authenticatorData, signature string) {
	cd := clientData("webauthn.get", challengeB64, origin)
	ad := a.authData(rpID, false)
	cdHash := sha256.Sum256(cd)
	h := sha256.Sum256(append(append([]byte{}, ad...), cdHash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.Key, h[:])
	if err != nil {
		panic(err)
	}
	return b64.EncodeToString(a.CredID), b64.EncodeToString(cd), b64.EncodeToString(ad), b64.EncodeToString(sig)
}
