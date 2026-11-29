package web

import (
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/Maoyangui/m-ui/acme"
)

// 登录页的「自签证书」说明(用户 2026-11-29:新装的面板默认用自签证书,浏览器会提示「不安全」,不懂的人看了会以为面板有问题)。
//
// 这次请求是直接经 TLS 到这台的(不是经受信任的反向代理 —— 那时浏览器看到的是反代的证书),而且这个服务现在用的证书是自签的
// (证书文件读不出来时也算:那时正顶着临时自签证书),status 和 401 的回应里就带 selfSigned=true,登录页据此在登录框下面写一句:
// 这是自签证书的正常现象、连接照样是加密的、有域名后签一张正式证书就不再提示。
// 证书是不是自签,浏览器握手时就看得见,带这一项不多透露什么。

var selfSignedCache = struct {
	sync.Mutex
	m map[string]selfSignedEntry
}{m: map[string]selfSignedEntry{}}

type selfSignedEntry struct {
	at  time.Time
	val bool
}

// certSelfSigned 这张证书是不是自签的(读不出来也算)。半分钟看一次文件:登录页不用登录就会来问,不让它每次都读盘。
func certSelfSigned(certFile string) bool {
	selfSignedCache.Lock()
	defer selfSignedCache.Unlock()
	if e, ok := selfSignedCache.m[certFile]; ok && time.Since(e.at) < 30*time.Second {
		return e.val
	}
	info := acme.Info(certFile)
	val := !info.Exists || info.SelfSigned
	if len(selfSignedCache.m) > 16 { // 证书路径换来换去也只留几条
		selfSignedCache.m = map[string]selfSignedEntry{}
	}
	selfSignedCache.m[certFile] = selfSignedEntry{at: time.Now(), val: val}
	return val
}

// loginSelfSigned 这次打开面板(reseller = 代理面板)时,浏览器看到的是不是这台的自签证书。
func (s *Server) loginSelfSigned(r *http.Request, reseller bool) bool {
	if r == nil || r.TLS == nil {
		return false // 走的是 http,或者 TLS 在反代那里就结束了
	}
	if nets := s.trustedProxies(); len(nets) > 0 && ipInNets(net.ParseIP(peerIP(r)), nets) {
		return false // 经受信任的反代过来:浏览器看到的是反代的证书
	}
	cert, key := s.setting("webCertFile"), s.setting("webKeyFile")
	if reseller { // 代理面板:单独配了证书用它的,没配和面板共用一张(见 startReseller)
		if c, k := s.setting("resellerCertFile"), s.setting("resellerKeyFile"); c != "" || k != "" {
			cert, key = c, k
		}
	}
	if cert == "" || key == "" {
		return false
	}
	return certSelfSigned(cert)
}

// unauthorizedBody 面板 / 代理面板的「未登录」:scope 让登录页认出这是代理面板(右上角的「帮助说明」直接打开代理视图,见 app.js helpLink);
// selfSigned 让登录页说明浏览器为什么提示「不安全」。
func (s *Server) unauthorizedBody(r *http.Request, reseller bool) map[string]interface{} {
	out := map[string]interface{}{"error": "未登录"}
	if reseller {
		out["scope"] = "reseller"
	}
	// 每次都带(true / false):登录失败的 401(密码错、验证码错)不带这一项,登录页据此分得清「不是自签」和「这次没说」
	out["selfSigned"] = s.loginSelfSigned(r, reseller)
	return out
}
