// Package passkey 校验通行密钥(WebAuthn)的注册和登录回应。
//
// 只做面板登录用得到的那一小块,不引第三方库:
//   - 注册:浏览器 navigator.credentials.create() 的回应里取出凭据 id 和公钥(ES256 / EdDSA / RS256)。
//     不验「证明」(attestation,也就是这把密钥是哪家厂商的哪种设备):面板不需要知道,注册时要的也是 none。
//   - 登录:navigator.credentials.get() 的回应,用存着的公钥验签名。
//
// 两边都核对:回应的类型、挑战码(一次性,服务端发的)、来源(必须正好是面板的 https 地址)、依赖方 id 的哈希(面板的域名)、
// 「用户在场」「用户已验证」(指纹 / 面容 / PIN)两个标志。签名计数只增不减的才收(都为 0 的是同步型密钥,不比)。
package passkey

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
)

// COSE 算法编号(也是 pubKeyCredParams 里的 alg)。
const (
	AlgES256 = -7
	AlgEdDSA = -8
	AlgRS256 = -257
)

// Algs 注册时告诉浏览器的可用算法,按偏好排。
var Algs = []int{AlgES256, AlgEdDSA, AlgRS256}

// 认证器数据里的标志位。
const (
	flagUP = 0x01 // 用户在场
	flagUV = 0x04 // 用户已验证(指纹 / 面容 / PIN)
	flagBE = 0x08 // 可备份(同步型密钥)
	flagBS = 0x10 // 已备份
	flagAT = 0x40 // 带凭据数据(注册时)
	flagED = 0x80 // 带扩展
)

// Credential 注册成功后要存下来的东西。
type Credential struct {
	ID        []byte // 凭据 id
	PublicKey []byte // 公钥(PKIX DER)
	Alg       int    // COSE 算法编号
	SignCount uint32
	AAGUID    []byte // 认证器型号 id(16 字节;很多为全 0)
	Synced    bool   // 同步型密钥(可备份):签名计数通常一直是 0
}

// B64 WebAuthn 里的二进制都用不带填充的 base64url。
var B64 = base64.RawURLEncoding

// Decode 解 base64url(带不带填充都认;有的浏览器扩展会带)。
func Decode(s string) ([]byte, error) {
	for len(s) > 0 && s[len(s)-1] == '=' {
		s = s[:len(s)-1]
	}
	return B64.DecodeString(s)
}

type clientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
}

// checkClientData 核对 clientDataJSON:类型、挑战码、来源。
func checkClientData(raw []byte, typ string, challenge []byte, origin string) error {
	var cd clientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return errors.New("通行密钥的回应读不出来")
	}
	if cd.Type != typ {
		return errors.New("通行密钥的回应类型不对")
	}
	got, err := Decode(cd.Challenge)
	if err != nil || len(challenge) == 0 || subtle.ConstantTimeCompare(got, challenge) != 1 {
		return errors.New("通行密钥的回应对不上这一次的请求(可能过期了,请重试)")
	}
	if cd.Origin != origin {
		return fmt.Errorf("通行密钥的回应来自 %s,不是面板的地址 %s", cd.Origin, origin)
	}
	if cd.CrossOrigin {
		return errors.New("通行密钥的回应来自嵌在别的网站里的页面,已拒绝")
	}
	return nil
}

// authData 认证器数据解出来的各段。
type authData struct {
	flags     byte
	signCount uint32
	aaguid    []byte
	credID    []byte
	coseKey   interface{}
}

// parseAuthData 解认证器数据;withCred 为真时要求带着凭据数据(注册)。
func parseAuthData(b []byte, rpID string, requireUV, withCred bool) (*authData, error) {
	if len(b) < 37 {
		return nil, errors.New("认证器数据太短")
	}
	want := sha256.Sum256([]byte(rpID))
	if subtle.ConstantTimeCompare(b[:32], want[:]) != 1 {
		return nil, fmt.Errorf("这把通行密钥不是给 %s 用的", rpID)
	}
	ad := &authData{flags: b[32], signCount: binary.BigEndian.Uint32(b[33:37])}
	if ad.flags&flagUP == 0 {
		return nil, errors.New("认证器没有确认用户在场")
	}
	if requireUV && ad.flags&flagUV == 0 {
		return nil, errors.New("认证器没有验证用户(需要指纹、面容或 PIN)")
	}
	rest := b[37:]
	if !withCred {
		return ad, nil
	}
	if ad.flags&flagAT == 0 {
		return nil, errors.New("注册的回应里没有凭据数据")
	}
	if len(rest) < 18 {
		return nil, errors.New("凭据数据太短")
	}
	ad.aaguid = append([]byte(nil), rest[:16]...)
	n := int(binary.BigEndian.Uint16(rest[16:18]))
	rest = rest[18:]
	if n == 0 || n > 1023 || len(rest) < n {
		return nil, errors.New("凭据 id 的长度不对")
	}
	ad.credID = append([]byte(nil), rest[:n]...)
	key, _, err := decodeCBOR(rest[n:], 0)
	if err != nil {
		return nil, fmt.Errorf("公钥读不出来: %w", err)
	}
	ad.coseKey = key
	return ad, nil
}

// VerifyRegistration 校验注册的回应,返回要存下来的凭据。
// origin 是面板的地址(https://主机[:端口]),rpID 是面板的域名(不带端口)。
func VerifyRegistration(clientDataJSON, attestationObject, challenge []byte, origin, rpID string, requireUV bool) (*Credential, error) {
	if err := checkClientData(clientDataJSON, "webauthn.create", challenge, origin); err != nil {
		return nil, err
	}
	obj, _, err := decodeCBOR(attestationObject, 0)
	if err != nil {
		return nil, fmt.Errorf("注册的回应读不出来: %w", err)
	}
	m, ok := obj.(map[interface{}]interface{})
	if !ok {
		return nil, errors.New("注册的回应格式不对")
	}
	raw, ok := m["authData"].([]byte)
	if !ok {
		return nil, errors.New("注册的回应里没有认证器数据")
	}
	ad, err := parseAuthData(raw, rpID, requireUV, true)
	if err != nil {
		return nil, err
	}
	pub, alg, err := coseToPublicKey(ad.coseKey)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("公钥存不下来: %w", err)
	}
	return &Credential{ID: ad.credID, PublicKey: der, Alg: alg, SignCount: ad.signCount, AAGUID: ad.aaguid, Synced: ad.flags&flagBE != 0}, nil
}

// VerifyAssertion 校验登录的回应。pubDER / alg 是注册时存下的公钥,prevCount 是上次的签名计数。
// 返回这一次的签名计数(调用方存回去)。
func VerifyAssertion(clientDataJSON, authenticatorData, signature, challenge []byte, origin, rpID string, pubDER []byte, alg int, prevCount uint32, requireUV bool) (uint32, error) {
	if err := checkClientData(clientDataJSON, "webauthn.get", challenge, origin); err != nil {
		return 0, err
	}
	ad, err := parseAuthData(authenticatorData, rpID, requireUV, false)
	if err != nil {
		return 0, err
	}
	pub, err := x509.ParsePKIXPublicKey(pubDER)
	if err != nil {
		return 0, errors.New("存着的公钥读不出来,请删掉这把通行密钥重新绑定")
	}
	cdHash := sha256.Sum256(clientDataJSON)
	signed := append(append(make([]byte, 0, len(authenticatorData)+32), authenticatorData...), cdHash[:]...)
	if err := verifySignature(pub, alg, signed, signature); err != nil {
		return 0, err
	}
	// 签名计数:两边都是 0 的不比(同步型密钥、不少平台认证器一直报 0);其余的必须比上次大,不然可能是被复制出去的那一把
	if (ad.signCount != 0 || prevCount != 0) && ad.signCount <= prevCount {
		return 0, errors.New("这把通行密钥的使用计数倒退了(可能被复制过),已拒绝;请删掉它重新绑定")
	}
	return ad.signCount, nil
}

func verifySignature(pub crypto.PublicKey, alg int, signed, sig []byte) error {
	bad := errors.New("通行密钥的签名不对")
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if alg != AlgES256 || k.Curve != elliptic.P256() {
			return bad
		}
		h := sha256.Sum256(signed)
		if !ecdsa.VerifyASN1(k, h[:], sig) {
			return bad
		}
	case ed25519.PublicKey:
		if alg != AlgEdDSA || !ed25519.Verify(k, signed, sig) {
			return bad
		}
	case *rsa.PublicKey:
		if alg != AlgRS256 {
			return bad
		}
		h := sha256.Sum256(signed)
		if rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], sig) != nil {
			return bad
		}
	default:
		return bad
	}
	return nil
}

// coseToPublicKey COSE_Key → Go 的公钥。只认 P-256 的 ES256、Ed25519、RSA(RS256,2048 位起)。
func coseToPublicKey(v interface{}) (crypto.PublicKey, int, error) {
	m, ok := v.(map[interface{}]interface{})
	if !ok {
		return nil, 0, errors.New("公钥格式不对")
	}
	num := func(k int64) (int64, bool) { n, ok := m[k].(int64); return n, ok }
	bin := func(k int64) []byte { b, _ := m[k].([]byte); return b }
	kty, _ := num(1)
	alg, _ := num(3)
	switch {
	case kty == 2 && alg == AlgES256: // EC2
		if crv, _ := num(-1); crv != 1 {
			return nil, 0, errors.New("这把通行密钥用的椭圆曲线不支持(只支持 P-256)")
		}
		x, y := bin(-2), bin(-3)
		if len(x) != 32 || len(y) != 32 {
			return nil, 0, errors.New("公钥的坐标长度不对")
		}
		pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
		// 点要在曲线上:转成 ecdh 的公钥时会检查(不在曲线上的点会让验签的结果没有意义)
		if _, err := pub.ECDH(); err != nil {
			return nil, 0, errors.New("公钥不是曲线上的点")
		}
		return pub, AlgES256, nil
	case kty == 1 && alg == AlgEdDSA: // OKP
		if crv, _ := num(-1); crv != 6 {
			return nil, 0, errors.New("这把通行密钥用的曲线不支持(只支持 Ed25519)")
		}
		x := bin(-2)
		if len(x) != ed25519.PublicKeySize {
			return nil, 0, errors.New("公钥的长度不对")
		}
		return ed25519.PublicKey(append([]byte(nil), x...)), AlgEdDSA, nil
	case kty == 3 && alg == AlgRS256: // RSA
		n, e := bin(-1), bin(-2)
		if len(n) < 256 || len(n) > 1024 || len(e) == 0 || len(e) > 4 {
			return nil, 0, errors.New("RSA 公钥的长度不对(要 2048 位以上)")
		}
		exp := 0
		for _, b := range e {
			exp = exp<<8 | int(b)
		}
		if exp < 3 || exp%2 == 0 {
			return nil, 0, errors.New("RSA 公钥的指数不对")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exp}, AlgRS256, nil
	}
	return nil, 0, fmt.Errorf("这把通行密钥的算法不支持(kty %d, alg %d)", kty, alg)
}

// ---- 一个只够用的 CBOR 解码器 ----
// 认证器数据里的 COSE 公钥和注册回应(attestationObject)是 CBOR。只认定长的整数、字节串、文字、数组、映射、
// 标签(跳过标签本身)、真 / 假 / 空;不认不定长和浮点数(CTAP2 规定用定长的规范写法,这里用不到浮点)。
// 返回解出来的值和剩下没读的字节。映射的键是 int64 或 string。

const (
	cborMaxDepth = 8
	cborMaxItems = 4096 // 一层里最多几项:挡住声称有几十亿项的输入
)

func decodeCBOR(b []byte, depth int) (interface{}, []byte, error) {
	if depth > cborMaxDepth {
		return nil, nil, errors.New("嵌套太深")
	}
	if len(b) == 0 {
		return nil, nil, errors.New("数据不完整")
	}
	major, info := b[0]>>5, b[0]&0x1f
	b = b[1:]
	var arg uint64
	switch {
	case info < 24:
		arg = uint64(info)
	case info == 24:
		if len(b) < 1 {
			return nil, nil, errors.New("数据不完整")
		}
		arg, b = uint64(b[0]), b[1:]
	case info == 25:
		if len(b) < 2 {
			return nil, nil, errors.New("数据不完整")
		}
		arg, b = uint64(binary.BigEndian.Uint16(b)), b[2:]
	case info == 26:
		if len(b) < 4 {
			return nil, nil, errors.New("数据不完整")
		}
		arg, b = uint64(binary.BigEndian.Uint32(b)), b[4:]
	case info == 27:
		if len(b) < 8 {
			return nil, nil, errors.New("数据不完整")
		}
		arg, b = binary.BigEndian.Uint64(b), b[8:]
	default:
		return nil, nil, errors.New("不支持的写法(不定长)")
	}
	switch major {
	case 0: // 无符号整数
		if arg > 1<<62 {
			return nil, nil, errors.New("整数太大")
		}
		return int64(arg), b, nil
	case 1: // 负整数:-1 - arg
		if arg > 1<<62 {
			return nil, nil, errors.New("整数太大")
		}
		return -1 - int64(arg), b, nil
	case 2, 3: // 字节串 / 文字
		if arg > uint64(len(b)) {
			return nil, nil, errors.New("数据不完整")
		}
		v := b[:arg]
		if major == 3 {
			return string(v), b[arg:], nil
		}
		return bytes.Clone(v), b[arg:], nil
	case 4: // 数组
		if arg > cborMaxItems {
			return nil, nil, errors.New("项数太多")
		}
		out := make([]interface{}, 0, arg)
		for i := uint64(0); i < arg; i++ {
			var v interface{}
			var err error
			if v, b, err = decodeCBOR(b, depth+1); err != nil {
				return nil, nil, err
			}
			out = append(out, v)
		}
		return out, b, nil
	case 5: // 映射
		if arg > cborMaxItems {
			return nil, nil, errors.New("项数太多")
		}
		out := make(map[interface{}]interface{}, arg)
		for i := uint64(0); i < arg; i++ {
			var k, v interface{}
			var err error
			if k, b, err = decodeCBOR(b, depth+1); err != nil {
				return nil, nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, nil, errors.New("映射的键不是整数或文字")
			}
			if _, dup := out[k]; dup {
				return nil, nil, errors.New("映射里有重复的键")
			}
			if v, b, err = decodeCBOR(b, depth+1); err != nil {
				return nil, nil, err
			}
			out[k] = v
		}
		return out, b, nil
	case 6: // 标签:跳过,取里面的值
		return decodeCBOR(b, depth+1)
	default: // 7:简单值
		switch info {
		case 20:
			return false, b, nil
		case 21:
			return true, b, nil
		case 22, 23:
			return nil, b, nil
		}
		return nil, nil, errors.New("不支持的值(浮点数等)")
	}
}
