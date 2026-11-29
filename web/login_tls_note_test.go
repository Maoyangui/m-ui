package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Maoyangui/m-ui/certutil"
)

// 登录页的自签证书说明(login_tls_note.go):什么时候 401 / status 里带 selfSigned。
// 请求都走真的鉴权包装(s.auth / s.rauth)和真的 status 处理函数。

// caSignedCert 造一张「机构签发」的叶子证书(签发者和主体不是同一个),写到 dir 下,返回证书路径。
func caSignedCert(t *testing.T, dir, name string) string {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Issuing CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "panel.example.com"}, DNSNames: []string{"panel.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoginSelfSignedNote(t *testing.T) {
	s := loginFeatureServer(t)
	dir := t.TempDir()
	self, selfKey := filepath.Join(dir, "self.crt"), filepath.Join(dir, "self.key")
	if err := certutil.GenerateSelfSigned([]string{"203.0.113.9"}, self, selfKey, 30); err != nil {
		t.Fatal(err)
	}
	issued := caSignedCert(t, dir, "issued.crt")
	set := func(kv map[string]string) {
		t.Helper()
		if err := s.run.SetSettings(kv); err != nil {
			t.Fatal(err)
		}
	}
	noop := func(http.ResponseWriter, *http.Request) {}
	// 没登录时打一下面板 / 代理面板的接口,看 401 里说了什么
	unauth := func(reseller, tlsOn bool, peer string) map[string]interface{} {
		t.Helper()
		r := lfReq("GET", pkHost, "/app/api/status", "", "", "", tlsOn)
		if peer != "" {
			r.RemoteAddr = peer
		}
		h := s.auth(noop)
		if reseller {
			h = s.rauth(noop)
		}
		code, out, _ := lfDo(h, r)
		if code != http.StatusUnauthorized || out["error"] != "未登录" {
			t.Fatalf("没登录应 401「未登录」,得 %d %v", code, out)
		}
		return out
	}
	flag := func(out map[string]interface{}) bool { v, _ := out["selfSigned"].(bool); return v }

	// 面板走 http:明说 selfSigned=false(登录失败的 401 不带这一项,登录页靠「带没带」分清是「不是自签」还是「这次没说」)
	if out := unauth(false, false, ""); len(out) != 2 || out["selfSigned"] != false {
		t.Errorf("http 面板的 401 应只有 error 和 selfSigned=false,得 %v", out)
	}
	// 面板用自签证书,浏览器直接连上来:带 selfSigned
	set(map[string]string{"webCertFile": self, "webKeyFile": selfKey})
	if out := unauth(false, true, ""); !flag(out) {
		t.Errorf("自签证书 + 直连 https:401 应带 selfSigned,得 %v", out)
	}
	if out := unauth(false, true, ""); out["scope"] != nil {
		t.Errorf("主面板的 401 不带 scope,得 %v", out)
	}
	// 同一台,这次请求没走 TLS(TLS 在别处结束,或者有人用 http 打到了别的监听):不带
	if out := unauth(false, false, ""); flag(out) {
		t.Errorf("请求没走 TLS 时不该带 selfSigned,得 %v", out)
	}
	// 代理面板没单独配证书:和面板共用这张自签的,也带,并且带 scope
	if out := unauth(true, true, ""); !flag(out) || out["scope"] != "reseller" {
		t.Errorf("代理面板共用自签证书:401 应带 scope=reseller 和 selfSigned,得 %v", out)
	}
	// 代理面板单独配了一张机构签发的:代理面板不带,主面板照旧带
	set(map[string]string{"resellerCertFile": issued, "resellerKeyFile": selfKey})
	if out := unauth(true, true, ""); flag(out) || out["scope"] != "reseller" {
		t.Errorf("代理面板用正式证书:不该带 selfSigned,得 %v", out)
	}
	if out := unauth(false, true, ""); !flag(out) {
		t.Errorf("主面板仍是自签:应带 selfSigned,得 %v", out)
	}
	// 经受信任的反向代理过来:浏览器看到的是反代的证书,不带;别的来源照旧带
	set(map[string]string{"trustedProxies": "198.51.100.7"})
	if out := unauth(false, true, "198.51.100.7:40001"); flag(out) {
		t.Errorf("经受信任的反代过来不该带 selfSigned,得 %v", out)
	}
	if out := unauth(false, true, "203.0.113.50:40001"); !flag(out) {
		t.Errorf("不是从反代来的直连仍应带 selfSigned,得 %v", out)
	}
	set(map[string]string{"trustedProxies": ""})

	// 登录以后 status 里也有(退出登录回到登录页时用)
	cookie := lfLogin(t, s, "admin", "admin", "")
	code, out, _ := lfDo(s.auth(s.handleStatus), lfReq("GET", pkHost, "/app/api/status", "", cookie, "", true))
	if code != 200 || !flag(out) {
		t.Errorf("登录后的 status 应带 selfSigned=true,得 %d %v", code, out["selfSigned"])
	}

	// 换成机构签发的证书:不带了
	set(map[string]string{"webCertFile": issued})
	if out := unauth(false, true, ""); flag(out) {
		t.Errorf("正式证书不该带 selfSigned,得 %v", out)
	}
	// 证书文件读不出来:服务这时顶着临时自签证书,也算
	set(map[string]string{"webCertFile": filepath.Join(dir, "gone.crt")})
	if out := unauth(false, true, ""); !flag(out) {
		t.Errorf("证书读不出来(顶着临时自签证书)应带 selfSigned,得 %v", out)
	}
}
