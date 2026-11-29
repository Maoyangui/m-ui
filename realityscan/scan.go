// Package realityscan 给 Reality 找「邻居」握手目标:扫这台服务器所在的网段,找出 443 上支持 TLS 1.3 + H2 + X25519、
// 证书对得上域名的站点。用这样的站点当握手目标,SNI 指向的地址和这台服务器在同一段(同一家机房),比拿大厂域名
// 配一个不相干机房的地址像得多。
//
// 做法(每个地址两步,都只连 443):
//  1. 不带 SNI 握一次手,看对方出示的证书上写着哪些域名(这一步的证书不作数,只读名字);
//  2. 带着其中的域名再握一次,这次按系统信任库校验证书、要求 TLS 1.3、协商出 h2、只给 X25519 —— 和线路表单里
//     「检测」握手目标是同一套条件。过了的才算候选。
//
// 候选再查一次 DNS:域名解析出来就是这个地址的(SameIP)排在最前。
package realityscan

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Candidate 一个可以当握手目标的邻居站点。
type Candidate struct {
	Domain string `json:"domain"`
	IP     string `json:"ip"`
	Ms     int    `json:"ms"`     // 从这台服务器握手的耗时
	Issuer string `json:"issuer"` // 证书是谁签的(Let's Encrypt、DigiCert……)
	Days   int    `json:"days"`   // 证书还剩几天
	// SameIP 这个域名解析出来就是这个地址:SNI 和地址对得上,最像真的。
	// 为假 = 证书在这个地址上、但域名现在解析到别处(多半是 CDN 后面的源站,或者搬走了)。
	SameIP bool `json:"sameIp"`
}

// Progress 扫描进度。
type Progress struct {
	Total int `json:"total"` // 要扫的地址数
	Done  int `json:"done"`  // 已经扫完的
	Open  int `json:"open"`  // 其中 443 开着的
}

// Options 可以替换的部分(测试里把端口、信任库、解析换掉)。
type Options struct {
	Port        int // 默认 443
	Roots       *x509.CertPool
	Resolve     func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial        func(ctx context.Context, network, addr string) (net.Conn, error)
	Concurrency int           // 默认 48
	DialTimeout time.Duration // 默认 1.5 秒
	OnProgress  func(Progress)
	Limit       int // 最多留几个候选,默认 30
}

// ErrNoIPv4 这台服务器没有公网 IPv4:邻居按 IPv4 网段找。
var ErrNoIPv4 = errors.New("这台服务器没有公网 IPv4,没法按网段找邻居站点")

// Scan 扫 self 所在的 /bits 网段(bits 只认 24 到 20;默认 24),返回排好的候选。self 自己不扫。
func Scan(ctx context.Context, self netip.Addr, bits int, o Options) ([]Candidate, error) {
	self = self.Unmap()
	if !self.IsValid() || !self.Is4() || self.IsPrivate() || self.IsLoopback() || self.IsLinkLocalUnicast() {
		return nil, ErrNoIPv4
	}
	if bits < 20 || bits > 24 {
		bits = 24
	}
	if o.Port == 0 {
		o.Port = 443
	}
	if o.Concurrency <= 0 {
		o.Concurrency = 48
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = 1500 * time.Millisecond
	}
	if o.Limit <= 0 {
		o.Limit = 30
	}
	if o.Dial == nil {
		o.Dial = (&net.Dialer{}).DialContext
	}
	if o.Resolve == nil {
		o.Resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		}
	}
	prefix := netip.PrefixFrom(self, bits).Masked()
	var hosts []netip.Addr
	for a := prefix.Addr(); prefix.Contains(a); a = a.Next() {
		b := a.As4()
		if b[3] == 0 || b[3] == 255 || a == self { // 每个 /24 的头尾不扫
			continue
		}
		hosts = append(hosts, a)
	}
	var done, open atomic.Int64
	report := func() {
		if o.OnProgress != nil {
			o.OnProgress(Progress{Total: len(hosts), Done: int(done.Load()), Open: int(open.Load())})
		}
	}
	report()
	var mu sync.Mutex
	var out []Candidate
	sem := make(chan struct{}, o.Concurrency)
	var wg sync.WaitGroup
	for _, h := range hosts {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(h netip.Addr) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() { _ = recover() }() // 对面回什么奇怪的证书都不该把面板带倒
			c, isOpen := probe(ctx, h, o)
			if isOpen {
				open.Add(1)
			}
			if c != nil {
				mu.Lock()
				out = append(out, *c)
				mu.Unlock()
			}
			done.Add(1)
			report()
		}(h)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil && len(out) == 0 {
		return nil, err
	}
	// 同一个域名在好几个地址上(负载均衡):留最快的那个
	best := map[string]Candidate{}
	for _, c := range out {
		if b, ok := best[c.Domain]; !ok || better(c, b) {
			best[c.Domain] = c
		}
	}
	out = out[:0]
	for _, c := range best {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if better(out[i], out[j]) != better(out[j], out[i]) {
			return better(out[i], out[j])
		}
		return out[i].Domain < out[j].Domain
	})
	if len(out) > o.Limit {
		out = out[:o.Limit]
	}
	return out, nil
}

// better 排序:域名解析对得上地址的在前;其次握手快的。
func better(a, b Candidate) bool {
	if a.SameIP != b.SameIP {
		return a.SameIP
	}
	return a.Ms < b.Ms
}

// probe 看一个地址:443 开没开;开着的话有没有能用的域名。
func probe(ctx context.Context, ip netip.Addr, o Options) (*Candidate, bool) {
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(o.Port))
	dctx, cancel := context.WithTimeout(ctx, o.DialTimeout)
	raw, err := o.Dial(dctx, "tcp", addr)
	cancel()
	if err != nil {
		return nil, false
	}
	// 第一步:不带 SNI,拿对方默认证书上的名字。不关证书校验:ServerName 写成这个 IP(IP 不会被当成 SNI 发出去),照常校验 ——
	// 证书多半对不上这个 IP,握手在校验那一步失败,失败的原因里带着对方出示的证书(没校验过的),这里只从里面读名字;
	// 第二步带着名字再握一次,那次才算数。
	hctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	conn := tls.Client(raw, &tls.Config{ServerName: ip.String(), RootCAs: o.Roots, MinVersion: tls.VersionTLS13, NextProtos: []string{"h2", "http/1.1"}, CurvePreferences: []tls.CurveID{tls.X25519}})
	err = conn.HandshakeContext(hctx)
	cancel()
	var certs []*x509.Certificate
	var verr *tls.CertificateVerificationError
	switch {
	case err == nil: // 证书正好连这个 IP 都盖得住
		certs = conn.ConnectionState().PeerCertificates
	case errors.As(err, &verr):
		certs = verr.UnverifiedCertificates
	}
	conn.Close()
	if len(certs) == 0 {
		return nil, true
	}
	names := Names(certs[0])
	if len(names) > 4 {
		names = names[:4]
	}
	// 第二步:带着域名再握一次,这次校验
	for _, name := range names {
		if c := verify(ctx, ip, name, o); c != nil {
			rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			if addrs, err := o.Resolve(rctx, name); err == nil {
				for _, a := range addrs {
					if a.Unmap() == ip {
						c.SameIP = true
					}
				}
			}
			cancel()
			if !c.SameIP {
				// 域名现在解析到别处:Reality 握手是按域名去连的(连的不是刚才扫到的这个地址)。从这台按域名连不上、
				// 或者那边不符合条件的,存下去线路就断了 —— 不列出来
				vctx, cancel := context.WithTimeout(ctx, 6*time.Second)
				ms, code := checkWith(vctx, o.Dial, name, o.Port, "", o.Roots)
				cancel()
				if code != "" {
					continue
				}
				c.Ms = ms
			}
			return c, true
		}
	}
	return nil, true
}

func verify(ctx context.Context, ip netip.Addr, name string, o Options) *Candidate {
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(o.Port))
	hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	raw, err := o.Dial(hctx, "tcp", addr)
	if err != nil {
		return nil
	}
	defer raw.Close()
	conn := tls.Client(raw, &tls.Config{ServerName: name, RootCAs: o.Roots, MinVersion: tls.VersionTLS13, NextProtos: []string{"h2", "http/1.1"}, CurvePreferences: []tls.CurveID{tls.X25519}})
	if err := conn.HandshakeContext(hctx); err != nil {
		return nil
	}
	st := conn.ConnectionState()
	if st.NegotiatedProtocol != "h2" || len(st.PeerCertificates) == 0 {
		return nil
	}
	leaf := st.PeerCertificates[0]
	days := int(time.Until(leaf.NotAfter).Hours() / 24)
	if days < 7 { // 快到期的不要:它一过期,这条线路跟着连不上
		return nil
	}
	return &Candidate{Domain: name, IP: ip.String(), Ms: int(time.Since(start).Milliseconds()), Issuer: issuerOf(leaf), Days: days}
}

func issuerOf(c *x509.Certificate) string {
	if len(c.Issuer.Organization) > 0 {
		return c.Issuer.Organization[0]
	}
	return c.Issuer.CommonName
}

// Names 证书上能拿来当握手目标的域名:具体的名字在前;泛域名 *.x.com 换成 www.x.com 和 x.com 试。
// 不像公网域名的(localhost、内网后缀、IP、设备默认证书那种没有点的名字)、以及明摆着在大陆被按名字封掉的大站不要。
func Names(c *x509.Certificate) []string {
	var plain, wild []string
	seen := map[string]bool{}
	add := func(list *[]string, n string) {
		n = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(n), "."))
		if !UsableDomain(n) || seen[n] {
			return
		}
		seen[n] = true
		*list = append(*list, n)
	}
	all := append([]string{}, c.DNSNames...)
	if c.Subject.CommonName != "" {
		all = append(all, c.Subject.CommonName)
	}
	for _, n := range all {
		if strings.HasPrefix(n, "*.") {
			base := strings.TrimPrefix(n, "*.")
			add(&wild, "www."+base)
			add(&wild, base)
			continue
		}
		add(&plain, n)
	}
	return append(plain, wild...)
}

var badSuffix = []string{".local", ".localdomain", ".internal", ".lan", ".home", ".corp", ".invalid", ".test", ".example", ".localhost", ".arpa", ".onion"}

// blockedWords 在大陆按 SNI 封掉的大站:拿它们当握手目标,这条线路在大陆直接连不上。只挡最常见的,其余靠选了之后实测。
var blockedWords = []string{"google", "youtube", "gstatic", "ggpht", "facebook", "fbcdn", "instagram", "whatsapp", "twitter", "twimg", "telegram",
	"wikipedia", "wikimedia", "pornhub", "xvideos", "xhamster", "nytimes", "bbc.co", "bbc.com", "dropbox", "pinterest", "reddit", "discord", "tiktok", "netflix",
	"openai", "chatgpt", "signal.org", "medium.com", "blogspot", "wordpress.com", "tumblr", "vimeo", "twitch", "line.me", "line-apps", "v2ex", "github"}

// UsableDomain 这个名字像不像一个可以当握手目标的公网域名(在大陆按名字封掉的大站不算)。
func UsableDomain(n string) bool {
	if !UsableDomainLoose(n) {
		return false
	}
	for _, w := range blockedWords {
		if strings.Contains(n, w) {
			return false
		}
	}
	return true
}

// UsableDomainLoose 只看是不是一个公网域名的样子(管理员自己填的、这台自己证书上的域名用它:要不要用由人定)。
func UsableDomainLoose(n string) bool {
	if len(n) < 4 || len(n) > 253 || !strings.Contains(n, ".") || strings.ContainsAny(n, " /\\:*_@") {
		return false
	}
	if _, err := netip.ParseAddr(n); err == nil {
		return false
	}
	for _, s := range badSuffix {
		if strings.HasSuffix(n, s) {
			return false
		}
	}
	if strings.HasPrefix(n, "localhost") {
		return false
	}
	labels := strings.Split(n, ".")
	tld := labels[len(labels)-1]
	if len(tld) < 2 {
		return false
	}
	for _, r := range tld { // 顶级域是字母(或 xn-- 开头的)
		if !(r >= 'a' && r <= 'z') && !strings.HasPrefix(tld, "xn--") {
			return false
		}
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return false
		}
		for _, r := range l {
			if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '-' {
				return false
			}
		}
	}
	return true
}
