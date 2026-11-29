package realityscan

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newCA(t *testing.T) *testCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "scan test CA", Organization: []string{"Test Trust"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert, key, pool}
}

// leaf 签一张证书;selfSigned 时不经 CA(设备默认证书那种)。
func (ca *testCA) leaf(t *testing.T, names []string, cn string, validFor time.Duration, selfSigned bool) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(validFor), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	parent, signer := ca.cert, ca.key
	if selfSigned {
		parent, signer = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// site 起一个只做 TLS 握手的假站点,返回它的本地地址。
func site(t *testing.T, cfg *tls.Config) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(3 * time.Second))
				_ = c.(*tls.Conn).Handshake()
				buf := make([]byte, 1)
				_, _ = c.Read(buf)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestScanFindsUsableNeighbours(t *testing.T) {
	ca := newCA(t)
	month := 30 * 24 * time.Hour
	h2 := []string{"h2", "http/1.1"}
	sites := map[string]string{ // 假网段里的地址 → 本地假站点
		// 正常的站:域名解析就是这个地址
		"203.0.113.10": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"shop.example-store.jp"}, "shop.example-store.jp", 3*month, false)}, NextProtos: h2}),
		// 泛域名证书:换成 www. 试;域名现在解析到别处
		"203.0.113.11": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"*.cdn-site.net"}, "", 2*month, false)}, NextProtos: h2}),
		// 自签的设备默认证书
		"203.0.113.12": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"router.local", "nas.example-home.net"}, "router", 12*month, true)}, NextProtos: h2}),
		// 只到 TLS 1.2
		"203.0.113.13": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"old.example-legacy.com"}, "", 3*month, false)}, NextProtos: h2, MaxVersion: tls.VersionTLS12}),
		// 没有 h2
		"203.0.113.14": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"plain.example-h1.com"}, "", 3*month, false)}, NextProtos: []string{"http/1.1"}}),
		// 证书三天后到期
		"203.0.113.15": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"soon.example-expire.com"}, "", 3*24*time.Hour, false)}, NextProtos: h2}),
		// 在大陆被按名字封掉的大站
		"203.0.113.16": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"www.google.com", "video.youtube.com"}, "", 3*month, false)}, NextProtos: h2}),
		// 和 .10 同一个域名的第二台(负载均衡):只留一个
		"203.0.113.17": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"shop.example-store.jp"}, "", 3*month, false)}, NextProtos: h2}),
		// 证书没问题,但域名现在解析到别处、从这台按域名连不上(内部用的域名、搬走了的):握手是按域名去连的,不能列出来
		"203.0.113.19": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"internal.example-moved.org"}, "", 3*month, false)}, NextProtos: h2}),
		// 证书和域名对不上(不带 SNI 时出示默认证书,带了 SNI 还是这张 —— 名字里有个 IP 和一个没有点的名字,都不能用)
		"203.0.113.18": site(t, &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, []string{"localhost"}, "192.0.2.1", 3*month, false)}, NextProtos: h2}),
	}
	var mu sync.Mutex
	dialed := map[string]int{}
	o := Options{
		Roots: ca.pool, Concurrency: 32, DialTimeout: time.Second,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, _ := net.SplitHostPort(addr)
			mu.Lock()
			dialed[host]++
			mu.Unlock()
			if port != "443" {
				return nil, errors.New("只该连 443")
			}
			if host == "www.cdn-site.net" { // 按域名连:它解析到别处,那边也是这个站
				host = "203.0.113.11"
			}
			local, ok := sites[host]
			if !ok {
				return nil, errors.New("connection refused")
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", local)
		},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "shop.example-store.jp":
				return []netip.Addr{netip.MustParseAddr("203.0.113.10"), netip.MustParseAddr("203.0.113.17")}, nil
			case "www.cdn-site.net":
				return []netip.Addr{netip.MustParseAddr("198.51.100.9")}, nil
			}
			return nil, errors.New("no such host")
		},
	}
	var last Progress
	o.OnProgress = func(p Progress) { mu.Lock(); last = p; mu.Unlock() }
	self := netip.MustParseAddr("203.0.113.200")
	got, err := Scan(context.Background(), self, 24, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("应当只有两个候选: %+v", got)
	}
	if got[0].Domain != "shop.example-store.jp" || !got[0].SameIP || got[0].Issuer != "Test Trust" || got[0].Days < 80 || got[0].Days > 91 {
		t.Fatalf("解析对得上地址的排最前: %+v", got[0])
	}
	if got[0].IP != "203.0.113.10" && got[0].IP != "203.0.113.17" {
		t.Fatalf("地址: %+v", got[0])
	}
	if got[1].Domain != "www.cdn-site.net" || got[1].SameIP || got[1].IP != "203.0.113.11" {
		t.Fatalf("泛域名换成 www 试;解析到别处的排后面: %+v", got[1])
	}
	mu.Lock()
	defer mu.Unlock()
	if last.Total != 253 || last.Done != 253 || last.Open != len(sites) {
		t.Fatalf("进度: %+v(开着的应当是 %d)", last, len(sites))
	}
	if dialed["203.0.113.200"] != 0 || dialed["203.0.113.0"] != 0 || dialed["203.0.113.255"] != 0 {
		t.Fatalf("自己和网段头尾不该扫: %v %v %v", dialed["203.0.113.200"], dialed["203.0.113.0"], dialed["203.0.113.255"])
	}
	if dialed["203.0.114.1"] != 0 || dialed["203.0.112.1"] != 0 {
		t.Fatal("扫出了网段外面")
	}
}

// 证书连这个地址本身都盖得住的站(不带 SNI 的那一次握手直接成功,不走「校验失败」那条路):照样读得到名字、照样要过第二步。
func TestScanReadsNamesWhenCertCoversTheIP(t *testing.T) {
	ca := newCA(t)
	mk := func(dns string, ip string, signer *testCA) string {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: []string{dns}, IPAddresses: []net.IP{net.ParseIP(ip)},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, signer.cert, &key.PublicKey, signer.key)
		if err != nil {
			t.Fatal(err)
		}
		return site(t, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, NextProtos: []string{"h2", "http/1.1"}})
	}
	other := newCA(t) // 不在信任列表里的签发者
	sites := map[string]string{
		"203.0.113.20": mk("ipok.example-site.io", "203.0.113.20", ca),
		// 名字和地址都写对了,但签发者不受信任:第一步读得到名字,第二步校验不过,不能列出来
		"203.0.113.21": mk("rogue.example-site.io", "203.0.113.21", other),
	}
	o := Options{
		Roots: ca.pool, Concurrency: 32, DialTimeout: time.Second,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			local, ok := sites[host]
			if !ok {
				return nil, errors.New("connection refused")
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", local)
		},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "ipok.example-site.io":
				return []netip.Addr{netip.MustParseAddr("203.0.113.20")}, nil
			case "rogue.example-site.io":
				return []netip.Addr{netip.MustParseAddr("203.0.113.21")}, nil
			}
			return nil, errors.New("no such host")
		},
	}
	got, err := Scan(context.Background(), netip.MustParseAddr("203.0.113.200"), 24, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Domain != "ipok.example-site.io" || got[0].IP != "203.0.113.20" || !got[0].SameIP {
		t.Fatalf("只该列出签发者受信任的那一个: %+v", got)
	}
}

func TestScanRangeAndInputs(t *testing.T) {
	refuse := Options{Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("refused") }, Concurrency: 64}
	for _, bad := range []string{"10.0.0.5", "192.168.1.9", "127.0.0.1", "2001:db8::1", "169.254.1.1"} {
		if _, err := Scan(context.Background(), netip.MustParseAddr(bad), 24, refuse); !errors.Is(err, ErrNoIPv4) {
			t.Errorf("%s 不是公网 IPv4,应当拒绝: %v", bad, err)
		}
	}
	// /22:四个 /24,每个的头尾不扫,自己不扫
	var n int
	var mu sync.Mutex
	o := refuse
	o.OnProgress = func(p Progress) { mu.Lock(); n = p.Total; mu.Unlock() }
	if got, err := Scan(context.Background(), netip.MustParseAddr("203.0.113.7"), 22, o); err != nil || len(got) != 0 {
		t.Fatalf("没有开着的地址:空结果、不报错: %v %v", got, err)
	}
	if n != 4*254-1 {
		t.Fatalf("/22 要扫 %d 个,实际 %d", 4*254-1, n)
	}
	// 乱给的范围按 /24
	if _, err := Scan(context.Background(), netip.MustParseAddr("203.0.113.7"), 8, o); err != nil || n != 253 {
		t.Fatalf("范围不认时按 /24: %v %d", err, n)
	}
	// 取消:不卡住
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Scan(ctx, netip.MustParseAddr("203.0.113.7"), 24, refuse); err == nil {
		t.Fatal("已取消的扫描应当返回错误")
	}
}

func TestUsableDomain(t *testing.T) {
	for _, ok := range []string{"www.example.jp", "a-b.example.co.uk", "shop.xn--fiqs8s", "cdn1.some-site.io"} {
		if !UsableDomain(ok) {
			t.Errorf("%s 应当能用", ok)
		}
	}
	for _, bad := range []string{"", "localhost", "localhost.localdomain", "router.local", "nas.lan", "192.0.2.1", "a.b", "noperiod", "*.example.com", "ex ample.com",
		"www.google.com", "i.ytimg.youtube.com", "api.telegram.org", "-bad.example.com", "bad-.example.com", "under_score.example.com", "host.internal", "example.123",
		strings.Repeat("a", 64) + ".example.com"} {
		if UsableDomain(bad) {
			t.Errorf("%q 不该能用", bad)
		}
	}
}
