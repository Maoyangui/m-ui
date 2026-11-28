package passkey

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
)

// ---- 测试用的小认证器:自己造密钥、拼认证器数据、签名(和真的认证器产出的字节布局一样) ----

// cb 把值编成 CBOR(只编测试里用得到的几种)。映射用 [][2]interface{} 保持顺序。
func cb(v interface{}) []byte {
	head := func(major byte, n uint64) []byte {
		switch {
		case n < 24:
			return []byte{major<<5 | byte(n)}
		case n < 1<<8:
			return []byte{major<<5 | 24, byte(n)}
		case n < 1<<16:
			b := []byte{major<<5 | 25, 0, 0}
			binary.BigEndian.PutUint16(b[1:], uint16(n))
			return b
		default:
			b := []byte{major<<5 | 26, 0, 0, 0, 0}
			binary.BigEndian.PutUint32(b[1:], uint32(n))
			return b
		}
	}
	switch x := v.(type) {
	case int:
		if x >= 0 {
			return head(0, uint64(x))
		}
		return head(1, uint64(-1-x))
	case []byte:
		return append(head(2, uint64(len(x))), x...)
	case string:
		return append(head(3, uint64(len(x))), x...)
	case [][2]interface{}:
		out := head(5, uint64(len(x)))
		for _, kv := range x {
			out = append(out, cb(kv[0])...)
			out = append(out, cb(kv[1])...)
		}
		return out
	}
	panic("cb: 不认识的类型")
}

type softAuth struct {
	alg    int
	es     *ecdsa.PrivateKey
	ed     ed25519.PrivateKey
	rs     *rsa.PrivateKey
	credID []byte
	count  uint32
}

func newSoftAuth(t *testing.T, alg int) *softAuth {
	t.Helper()
	a := &softAuth{alg: alg, credID: make([]byte, 32)}
	rand.Read(a.credID)
	var err error
	switch alg {
	case AlgES256:
		a.es, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case AlgEdDSA:
		_, a.ed, err = ed25519.GenerateKey(rand.Reader)
	case AlgRS256:
		a.rs, err = rsa.GenerateKey(rand.Reader, 2048)
	}
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *softAuth) cose() []byte {
	switch a.alg {
	case AlgES256:
		x, y := make([]byte, 32), make([]byte, 32)
		a.es.X.FillBytes(x)
		a.es.Y.FillBytes(y)
		return cb([][2]interface{}{{1, 2}, {3, AlgES256}, {-1, 1}, {-2, x}, {-3, y}})
	case AlgEdDSA:
		return cb([][2]interface{}{{1, 1}, {3, AlgEdDSA}, {-1, 6}, {-2, []byte(a.ed.Public().(ed25519.PublicKey))}})
	default:
		e := []byte{1, 0, 1}
		return cb([][2]interface{}{{1, 3}, {3, AlgRS256}, {-1, a.rs.N.Bytes()}, {-2, e}})
	}
}

func (a *softAuth) authData(rpID string, flags byte, withCred bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	out := append([]byte{}, h[:]...)
	out = append(out, flags)
	cnt := make([]byte, 4)
	binary.BigEndian.PutUint32(cnt, a.count)
	out = append(out, cnt...)
	if withCred {
		out = append(out, make([]byte, 16)...) // aaguid
		l := make([]byte, 2)
		binary.BigEndian.PutUint16(l, uint16(len(a.credID)))
		out = append(out, l...)
		out = append(out, a.credID...)
		out = append(out, a.cose()...)
	}
	return out
}

func clientJSON(typ string, challenge []byte, origin string) []byte {
	b, _ := json.Marshal(map[string]interface{}{"type": typ, "challenge": B64.EncodeToString(challenge), "origin": origin, "crossOrigin": false})
	return b
}

func (a *softAuth) register(rpID string, flags byte) []byte {
	return cb([][2]interface{}{{"fmt", "none"}, {"attStmt", [][2]interface{}{}}, {"authData", a.authData(rpID, flags, true)}})
}

func (a *softAuth) sign(t *testing.T, authData, clientData []byte) []byte {
	t.Helper()
	cd := sha256.Sum256(clientData)
	signed := append(append([]byte{}, authData...), cd[:]...)
	h := sha256.Sum256(signed)
	var sig []byte
	var err error
	switch a.alg {
	case AlgES256:
		sig, err = ecdsa.SignASN1(rand.Reader, a.es, h[:])
	case AlgEdDSA:
		sig = ed25519.Sign(a.ed, signed)
	default:
		sig, err = rsa.SignPKCS1v15(rand.Reader, a.rs, crypto.SHA256, h[:])
	}
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

const (
	testOrigin = "https://panel.example.com:2053"
	testRP     = "panel.example.com"
)

// 三种算法:注册 → 登录 → 再登录(计数要涨)
func TestRegisterAndLogin(t *testing.T) {
	for _, alg := range Algs {
		a := newSoftAuth(t, alg)
		ch := []byte("challenge-for-register-0123456789")
		cred, err := VerifyRegistration(clientJSON("webauthn.create", ch, testOrigin), a.register(testRP, flagUP|flagUV|flagAT), ch, testOrigin, testRP, true)
		if err != nil {
			t.Fatalf("alg %d 注册: %v", alg, err)
		}
		if string(cred.ID) != string(a.credID) || cred.Alg != alg || len(cred.PublicKey) == 0 {
			t.Fatalf("alg %d 注册出来的凭据不对: %+v", alg, cred)
		}
		prev := cred.SignCount
		for i := 0; i < 2; i++ {
			a.count++
			ch2 := []byte("challenge-for-login-" + string(rune('a'+i)) + "-0123456789")
			ad := a.authData(testRP, flagUP|flagUV, false)
			cd := clientJSON("webauthn.get", ch2, testOrigin)
			n, err := VerifyAssertion(cd, ad, a.sign(t, ad, cd), ch2, testOrigin, testRP, cred.PublicKey, cred.Alg, prev, true)
			if err != nil {
				t.Fatalf("alg %d 第 %d 次登录: %v", alg, i+1, err)
			}
			if n != a.count {
				t.Fatalf("alg %d 计数应为 %d,得 %d", alg, a.count, n)
			}
			prev = n
		}
	}
}

// 每一项核对各自拦得住
func TestRejects(t *testing.T) {
	a := newSoftAuth(t, AlgES256)
	ch := []byte("challenge-0123456789-0123456789")
	reg := func(clientData, att []byte, origin, rp string, uv bool) error {
		_, err := VerifyRegistration(clientData, att, ch, origin, rp, uv)
		return err
	}
	good := a.register(testRP, flagUP|flagUV|flagAT)
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"类型不对", reg(clientJSON("webauthn.get", ch, testOrigin), good, testOrigin, testRP, true), "类型"},
		{"挑战码不对", reg(clientJSON("webauthn.create", []byte("another-challenge-0123456789abc"), testOrigin), good, testOrigin, testRP, true), "对不上"},
		{"来源不对(钓鱼站)", reg(clientJSON("webauthn.create", ch, "https://panel.example.com.evil.test"), good, testOrigin, testRP, true), "不是面板的地址"},
		{"来源差一个端口", reg(clientJSON("webauthn.create", ch, "https://panel.example.com"), good, testOrigin, testRP, true), "不是面板的地址"},
		{"http 的来源", reg(clientJSON("webauthn.create", ch, "http://panel.example.com:2053"), good, testOrigin, testRP, true), "不是面板的地址"},
		{"依赖方不对", reg(clientJSON("webauthn.create", ch, testOrigin), a.register("other.example.com", flagUP|flagUV|flagAT), testOrigin, testRP, true), "不是给"},
		{"没验证用户", reg(clientJSON("webauthn.create", ch, testOrigin), a.register(testRP, flagUP|flagAT), testOrigin, testRP, true), "没有验证用户"},
		{"用户不在场", reg(clientJSON("webauthn.create", ch, testOrigin), a.register(testRP, flagUV|flagAT), testOrigin, testRP, true), "在场"},
		{"没带凭据数据", reg(clientJSON("webauthn.create", ch, testOrigin), cb([][2]interface{}{{"fmt", "none"}, {"authData", a.authData(testRP, flagUP|flagUV, false)}}), testOrigin, testRP, true), "凭据数据"},
		{"回应被截断", reg(clientJSON("webauthn.create", ch, testOrigin), good[:len(good)-20], testOrigin, testRP, true), ""},
		{"回应是垃圾", reg(clientJSON("webauthn.create", ch, testOrigin), []byte{0xff, 0xff, 0xff}, testOrigin, testRP, true), ""},
		{"clientData 不是 JSON", reg([]byte("not json"), good, testOrigin, testRP, true), "读不出来"},
	}
	for _, c := range cases {
		if c.err == nil {
			t.Errorf("%s:应当被拒绝", c.name)
		} else if c.want != "" && !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s:报错应当提到「%s」,得 %v", c.name, c.want, c.err)
		}
	}
	// 不要求验证用户时,没有 UV 标志的也收(调用方自己决定要不要)
	if err := reg(clientJSON("webauthn.create", ch, testOrigin), a.register(testRP, flagUP|flagAT), testOrigin, testRP, false); err != nil {
		t.Errorf("不要求验证用户时应当通过: %v", err)
	}

	cred, err := VerifyRegistration(clientJSON("webauthn.create", ch, testOrigin), good, ch, testOrigin, testRP, true)
	if err != nil {
		t.Fatal(err)
	}
	a.count = 5
	ad := a.authData(testRP, flagUP|flagUV, false)
	cd := clientJSON("webauthn.get", ch, testOrigin)
	sig := a.sign(t, ad, cd)
	login := func(cd, ad, sig []byte, pub []byte, alg int, prev uint32) error {
		_, err := VerifyAssertion(cd, ad, sig, ch, testOrigin, testRP, pub, alg, prev, true)
		return err
	}
	if err := login(cd, ad, sig, cred.PublicKey, cred.Alg, 4); err != nil {
		t.Fatalf("正常登录应当通过: %v", err)
	}
	other := newSoftAuth(t, AlgES256)
	otherCred, _ := VerifyRegistration(clientJSON("webauthn.create", ch, testOrigin), other.register(testRP, flagUP|flagUV|flagAT), ch, testOrigin, testRP, true)
	bad := append([]byte{}, sig...)
	bad[len(bad)-1] ^= 1
	adTampered := append([]byte{}, ad...)
	adTampered[36] ^= 1 // 改了计数:签名对不上
	lcases := []struct {
		name string
		err  error
		want string
	}{
		{"签名被改", login(cd, ad, bad, cred.PublicKey, cred.Alg, 4), "签名"},
		{"别人的公钥", login(cd, ad, sig, otherCred.PublicKey, otherCred.Alg, 4), "签名"},
		{"认证器数据被改", login(cd, adTampered, sig, cred.PublicKey, cred.Alg, 0), "签名"},
		{"算法对不上公钥", login(cd, ad, sig, cred.PublicKey, AlgRS256, 4), "签名"},
		{"计数没涨(同一个回应重放)", login(cd, ad, sig, cred.PublicKey, cred.Alg, 5), "倒退"},
		{"计数倒退", login(cd, ad, sig, cred.PublicKey, cred.Alg, 9), "倒退"},
		{"注册的回应拿来登录", login(clientJSON("webauthn.create", ch, testOrigin), ad, sig, cred.PublicKey, cred.Alg, 4), "类型"},
		{"公钥读不出来", login(cd, ad, sig, []byte("junk"), cred.Alg, 4), "公钥"},
	}
	for _, c := range lcases {
		if c.err == nil {
			t.Errorf("%s:应当被拒绝", c.name)
		} else if !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s:报错应当提到「%s」,得 %v", c.name, c.want, c.err)
		}
	}
	// 同步型密钥:计数一直是 0,两边都是 0 不算倒退
	z := newSoftAuth(t, AlgES256)
	zc, _ := VerifyRegistration(clientJSON("webauthn.create", ch, testOrigin), z.register(testRP, flagUP|flagUV|flagAT|flagBE), ch, testOrigin, testRP, true)
	if !zc.Synced {
		t.Error("带可备份标志的应当记成同步型")
	}
	zad := z.authData(testRP, flagUP|flagUV, false)
	if _, err := VerifyAssertion(cd, zad, z.sign(t, zad, cd), ch, testOrigin, testRP, zc.PublicKey, zc.Alg, 0, true); err != nil {
		t.Errorf("计数都为 0 应当通过: %v", err)
	}
}

// 公钥本身不合规的不收
func TestBadKeys(t *testing.T) {
	x := make([]byte, 32)
	x[31] = 1
	bad := [][]byte{
		cb([][2]interface{}{{1, 2}, {3, AlgES256}, {-1, 1}, {-2, x}, {-3, x}}),                          // 不在曲线上的点
		cb([][2]interface{}{{1, 2}, {3, AlgES256}, {-1, 2}, {-2, x}, {-3, x}}),                          // P-384
		cb([][2]interface{}{{1, 2}, {3, AlgES256}, {-1, 1}, {-2, x[:31]}, {-3, x}}),                     // 坐标短一字节
		cb([][2]interface{}{{1, 1}, {3, AlgEdDSA}, {-1, 6}, {-2, x[:31]}}),                              // Ed25519 短一字节
		cb([][2]interface{}{{1, 3}, {3, AlgRS256}, {-1, make([]byte, 128)}, {-2, []byte{1, 0, 1}}}),     // RSA 1024
		cb([][2]interface{}{{1, 3}, {3, AlgRS256}, {-1, make([]byte, 256)}, {-2, []byte{2}}}),           // 偶数指数
		cb([][2]interface{}{{1, 2}, {3, -35}, {-1, 2}, {-2, x}, {-3, x}}),                               // ES384
		cb("not a map"), // 不是映射
	}
	for i, k := range bad {
		v, _, err := decodeCBOR(k, 0)
		if err != nil {
			t.Fatalf("第 %d 个:CBOR 应当解得出来: %v", i, err)
		}
		if _, _, err := coseToPublicKey(v); err == nil {
			t.Errorf("第 %d 个不合规的公钥应当被拒绝", i)
		}
	}
}

// CBOR:不完整、嵌套太深、谎报项数、重复的键、不定长,都报错而不是崩或吃光内存
func TestCBORHostile(t *testing.T) {
	deep := []byte{}
	for i := 0; i < 40; i++ {
		deep = append(deep, 0x81) // 只有一项的数组,套 40 层
	}
	deep = append(deep, 0x00)
	hostile := map[string][]byte{
		"空":           {},
		"字节串短了":       {0x58, 0x20, 1, 2, 3},
		"数组说有四十亿项":    {0x9a, 0xff, 0xff, 0xff, 0xff},
		"映射说有四十亿项":    {0xba, 0xff, 0xff, 0xff, 0xff},
		"嵌套四十层":       deep,
		"不定长数组":       {0x9f, 0x01, 0xff},
		"重复的键":        {0xa2, 0x01, 0x01, 0x01, 0x02},
		"键是数组":        {0xa1, 0x80, 0x01},
		"浮点数":         {0xfb, 0, 0, 0, 0, 0, 0, 0, 0},
		"头部被截断(8 字节)": {0x1b, 0, 0},
	}
	for name, b := range hostile {
		if _, _, err := decodeCBOR(b, 0); err == nil {
			t.Errorf("%s:应当报错", name)
		}
	}
	// 正常的:{1: 2, "a": h'0102', -1: [true, null]}
	v, rest, err := decodeCBOR([]byte{0xa3, 0x01, 0x02, 0x61, 'a', 0x42, 1, 2, 0x20, 0x82, 0xf5, 0xf6, 0x99}, 0)
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[interface{}]interface{})
	if m[int64(1)] != int64(2) || string(m["a"].([]byte)) != "\x01\x02" || len(m[int64(-1)].([]interface{})) != 2 || len(rest) != 1 {
		t.Errorf("解出来不对: %#v 剩 %d 字节", m, len(rest))
	}
}

func TestDecodeBase64(t *testing.T) {
	for _, s := range []string{"AQID", "AQID==", "AQIDBA", "AQIDBA=="} {
		if _, err := Decode(s); err != nil {
			t.Errorf("%q 应当解得出来: %v", s, err)
		}
	}
	if _, err := Decode("AQ+/"); err == nil { // 标准 base64 的字符(+ /)不认
		t.Error("不是 base64url 的应当报错")
	}
}
