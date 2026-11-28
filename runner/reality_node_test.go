package runner

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Maoyangui/m-ui/certutil"
	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/realityscan"
	"github.com/Maoyangui/m-ui/render"
)

func setLocalReality(t *testing.T, r *Runner, mode, site string) {
	t.Helper()
	if err := r.db.Model(&model.Node{}).Where("is_local = ?", true).Updates(map[string]interface{}{"reality_mode": mode, "reality_site": site}).Error; err != nil {
		t.Fatal(err)
	}
}

// 本机这一行的握手目标 → 渲染用的样子:邻居站点握手到那个域名的 443;偷自己握手到回环上的站点(端口定了才算)。
func TestNodeRealityOf(t *testing.T) {
	r := newCamoRunner(t)
	if got := NodeCertOf(r.db).Reality; got != (render.NodeReality{}) {
		t.Fatalf("没设:空 %+v", got)
	}
	setLocalReality(t, r, "site", "shop.example.jp")
	if got := NodeCertOf(r.db).Reality; got != (render.NodeReality{SNI: "shop.example.jp", Server: "shop.example.jp", Port: 443}) {
		t.Fatalf("邻居站点: %+v", got)
	}
	setLocalReality(t, r, "self", "n1.example.com")
	if got := NodeCertOf(r.db).Reality; got != (render.NodeReality{}) {
		t.Fatalf("偷自己但站点的端口还没定:先跟线路 %+v", got)
	}
	mustSet(t, r, realitySelfPortKey, "34567")
	if got := NodeCertOf(r.db).Reality; got != (render.NodeReality{SNI: "n1.example.com", Server: "127.0.0.1", Port: 34567}) {
		t.Fatalf("偷自己: %+v", got)
	}
	setLocalReality(t, r, "weird", "x.example.com")
	if got := NodeCertOf(r.db).Reality; got != (render.NodeReality{}) {
		t.Fatalf("不认识的类型当没设: %+v", got)
	}
	setLocalReality(t, r, "site", "  ")
	if got := NodeCertOf(r.db).Reality; got != (render.NodeReality{}) {
		t.Fatalf("没有域名当没设: %+v", got)
	}
}

// 偷自己:渲染之前回环上的站点已经起来(端口记进设置、之后固定),用这台的证书,协商得出 h2,给的是一个像样的网页;
// 改回别的类型就关掉。只听回环。
func TestSelfStealSite(t *testing.T) {
	r := newCamoRunner(t)
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	if err := certutil.GenerateSelfSigned([]string{"n1.example.com"}, certFile, keyFile, 30); err != nil {
		t.Fatal(err)
	}
	mustSet(t, r, "certFile", certFile, "keyFile", keyFile)
	if r.nodeCert(); r.setting(realitySelfPortKey) != "" {
		t.Fatal("没设偷自己时不该开站点")
	}
	setLocalReality(t, r, "self", "n1.example.com")
	nc := r.nodeCert()
	port, _ := strconv.Atoi(r.setting(realitySelfPortKey))
	if port <= 0 || nc.Reality != (render.NodeReality{SNI: "n1.example.com", Server: "127.0.0.1", Port: port}) {
		t.Fatalf("渲染拿到的握手目标应当指向刚开的站点: 端口=%d %+v", port, nc.Reality)
	}
	pem, _ := os.ReadFile(certFile)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	// 和握手目标检测同一套条件:TLS 1.3、X25519、h2、证书对得上域名
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if ms, code := realityscan.Check(ctx, "n1.example.com", port, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), pool); code != "" {
		t.Fatalf("回环上的站点要过握手目标检测: %q(%d ms)", code, ms)
	}
	if _, code := realityscan.Check(ctx, "other.example.com", port, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), pool); code != "cert" {
		t.Fatalf("别的域名证书对不上: %q", code)
	}
	cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "n1.example.com"}, DisableKeepAlives: true}}
	resp, err := cl.Get("https://127.0.0.1:" + strconv.Itoa(port) + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(strings.ToLower(string(body)), "<html") || len(body) < 500 {
		t.Fatalf("握手目标后面要是个像样的网页: %d %d 字节", resp.StatusCode, len(body))
	}
	// 再渲染一次:站点不重开、端口不变
	if r.nodeCert(); r.setting(realitySelfPortKey) != strconv.Itoa(port) {
		t.Fatal("端口应当固定")
	}
	// 外网地址上不听
	if ifs, _ := net.InterfaceAddrs(); len(ifs) > 0 {
		for _, a := range ifs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLoopback() || ipn.IP.To4() == nil {
				continue
			}
			c, err := net.DialTimeout("tcp", net.JoinHostPort(ipn.IP.String(), strconv.Itoa(port)), time.Second)
			if err == nil {
				c.Close()
				t.Fatalf("站点不该在 %s 上听", ipn.IP)
			}
		}
	}
	// 改成邻居站点:关掉
	setLocalReality(t, r, "site", "shop.example.jp")
	r.nodeCert()
	if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second); err == nil {
		c.Close()
		t.Fatal("不偷自己了站点应当关掉")
	}
	// 再改回来:还用记下的那个端口
	setLocalReality(t, r, "self", "n1.example.com")
	if got := r.nodeCert().Reality.Port; got != port {
		t.Fatalf("重新打开用记下的端口: %d → %d", port, got)
	}
}

// 能不能偷自己:要一张受信任、没过期、带域名的线路默认证书。
func TestRealitySelfState(t *testing.T) {
	r := newCamoRunner(t)
	if st := r.RealitySelfState(); st.OK || st.Why != "nocert" {
		t.Fatalf("没有证书: %+v", st)
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	if err := certutil.GenerateSelfSigned([]string{"n1.example.com"}, certFile, keyFile, 30); err != nil {
		t.Fatal(err)
	}
	if err := r.db.Create(&model.Cert{Name: "self", CertFile: certFile, KeyFile: keyFile, Source: "selfsign"}).Error; err != nil {
		t.Fatal(err)
	}
	mustSet(t, r, "certFile", certFile, "keyFile", keyFile)
	if st := r.RealitySelfState(); st.OK || st.Why != "selfsigned" {
		t.Fatalf("自签证书不行: %+v", st)
	}
}

// 看护:握手目标连续两次没过才报;恢复了清掉;换了目标从头数;没单独设时不报。
func TestRealityWatch(t *testing.T) {
	r := newCamoRunner(t)
	old := realityCheckFn
	t.Cleanup(func() { realityCheckFn = old })
	code := ""
	var dials []string
	realityCheckFn = func(_ context.Context, server string, port int, dial string, _ *x509.CertPool) (int, string) {
		dials = append(dials, server+"|"+strconv.Itoa(port)+"|"+dial)
		return 12, code
	}
	r.realityWatchOnce()
	if r.RealityError() != "" || len(dials) != 0 {
		t.Fatalf("没单独设不测、不报: %q %v", r.RealityError(), dials)
	}
	setLocalReality(t, r, "site", "shop.example.jp")
	r.realityWatchOnce()
	if r.RealityError() != "" || len(dials) != 1 || dials[0] != "shop.example.jp|443|" {
		t.Fatalf("正常: %q %v", r.RealityError(), dials)
	}
	code = "connect"
	r.realityWatchOnce()
	if r.RealityError() != "" {
		t.Fatal("第一次没过先不报(抖动)")
	}
	r.realityWatchOnce()
	if r.RealityError() != "connect" {
		t.Fatalf("连续两次没过要报: %q", r.RealityError())
	}
	code = ""
	r.realityWatchOnce()
	if r.RealityError() != "" {
		t.Fatal("恢复了要清掉")
	}
	code = "cert"
	r.realityWatchOnce()
	r.realityWatchOnce()
	if r.RealityError() != "cert" {
		t.Fatalf("证书对不上: %q", r.RealityError())
	}
	// 换了目标:从头数
	setLocalReality(t, r, "site", "other.example.jp")
	r.realityWatchOnce()
	if r.RealityError() != "" {
		t.Fatal("换了目标从头数")
	}
	// 偷自己:连回环上的站点,SNI 是自己的域名
	setLocalReality(t, r, "self", "n1.example.com")
	mustSet(t, r, realitySelfPortKey, "34567")
	dials, code = nil, ""
	r.realityWatchOnce()
	if len(dials) != 1 || dials[0] != "n1.example.com|34567|127.0.0.1:34567" {
		t.Fatalf("偷自己测的是回环上的站点: %v", dials)
	}
	// 清掉设置:不再报
	code = "connect"
	r.realityWatchOnce()
	r.realityWatchOnce()
	setLocalReality(t, r, "", "")
	r.realityWatchOnce()
	if r.RealityError() != "" {
		t.Fatal("改回跟线路后不该还报着")
	}
}

// 扫描:没有公网 IPv4 说清楚;开始后能看到进度,结束后留着结果;正在扫时再点不重复开。
func TestRealityScanState(t *testing.T) {
	r := newCamoRunner(t)
	old := realityScanFn
	t.Cleanup(func() { realityScanFn = old })
	if err := r.RealityScanStart(false); !errors.Is(err, realityscan.ErrNoIPv4) {
		t.Fatalf("还不知道公网地址: %v", err)
	}
	mustSet(t, r, "publicIp", "2001:db8::1")
	if err := r.RealityScanStart(false); !errors.Is(err, realityscan.ErrNoIPv4) {
		t.Fatalf("只有 IPv6: %v", err)
	}
	mustSet(t, r, "publicIp", "203.0.113.9")
	release := make(chan struct{})
	calls := 0
	var gotBits int
	realityScanFn = func(_ context.Context, self netip.Addr, bits int, o realityscan.Options) ([]realityscan.Candidate, error) {
		calls++
		gotBits = bits
		o.OnProgress(realityscan.Progress{Total: 253, Done: 100, Open: 7})
		<-release
		if self.String() != "203.0.113.9" {
			return nil, errors.New("地址不对")
		}
		return []realityscan.Candidate{{Domain: "shop.example.jp", IP: "203.0.113.20", Ms: 9, Issuer: "Test", Days: 60, SameIP: true}}, nil
	}
	if st := r.RealityScan(); st.Running || st.At != 0 || st.Candidates == nil || len(st.Candidates) != 0 {
		t.Fatalf("没扫过: %+v", st)
	}
	if err := r.RealityScanStart(true); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		st := r.RealityScan()
		return st.Running && st.Done == 100 && st.Open == 7 && st.Total == 253 && st.Wide
	})
	if err := r.RealityScanStart(false); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitUntil(t, func() bool { return !r.RealityScan().Running })
	st := r.RealityScan()
	if calls != 1 || gotBits != 22 || st.At == 0 || st.Error != "" || len(st.Candidates) != 1 || st.Candidates[0].Domain != "shop.example.jp" {
		t.Fatalf("扫完: 调用=%d 范围=/%d %+v", calls, gotBits, st)
	}
	// 失败:原因留着
	realityScanFn = func(context.Context, netip.Addr, int, realityscan.Options) ([]realityscan.Candidate, error) {
		return nil, context.DeadlineExceeded
	}
	if err := r.RealityScanStart(false); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { st := r.RealityScan(); return !st.Running && st.Error != "" })
	if st := r.RealityScan(); st.Error != "扫描超时" || len(st.Candidates) != 0 {
		t.Fatalf("超时: %+v", st)
	}
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("等不到")
}
