// Package sub 生成用户订阅:分享链接(link)与 clash 配置。
//
// 每个用户订阅列出其被分配的、已启用的线路,每条线路按"客户端侧代理"渲染:
// 客户端连接的是我们的入口服务器。线路的对外地址来自 Line.Addrs;为空时用入口主机 + 线路端口。
package sub

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"net/netip"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/render"
)

// Entry 是一个对外入口(如 香港/台湾):订阅里线路的连接地址与 SNI。
type Entry struct {
	Name     string  // 入口名(用于备注后缀,单入口时留空)
	Host     string  // 连接地址(IP 或域名)
	SNI      string  // TLS server_name
	Suffix   string  // 备注后缀,如 "-港 x2";单入口且倍率为 1 时留空
	Insecure bool    // 服务端为自签证书:客户端需允许不安全
	NodeId   uint    // 对应 nodes.id(0 = 不按服务器过滤线路)
	Ratio    float64 // 流量倍率(仅展示)
	// IP4 / IP6 这台服务器的两个地址(没有的为空):线路单独选了 IP 版本时用,见 Line.NodeFamily。
	IP4, IP6 string
	// Certs 这台服务器有哪些证书(证书名 → 清单);老版本副机不报,为空。
	Certs map[string]model.CertBrief
	// InsecureFixed 设置里强制了"允许不安全"开或关:不再按证书判断。
	InsecureFixed bool
	// RealitySNI 这台服务器自己的 Reality 握手域名(model.Node.RealitySNI);空 = 跟线路里填的。
	RealitySNI string
}

// realitySNI 这条 Reality 线路在这个地址上客户端要带的 SNI:地址落在一台有自己握手目标的服务器上、线路又跟服务器走时用那台的,
// 否则是线路里填的。和每台渲染入站用的是同一个判断(render.RealityPerNode)。
func realitySNI(line model.Line, c render.TLSConfig, a addr) string {
	if a.rsni != "" && render.RealityPerNode(line) {
		return a.rsni
	}
	return c.Reality.HandshakeServer
}

// certAddr 这条线路在这台服务器上实际用哪张证书,SNI 与"允许不安全"就跟着它走:单独选了且这台有的用那张,
// 否则是这台的默认证书(换了默认证书而面板域名没变时,客户端带着旧 SNI 校验不过)。老版本副机没报证书清单,地址不动。
// 不校验证书的不改 SNI:设置里强制了允许不安全时,SNI 是管理员自己定的。
func certAddr(a addr, line model.Line, e Entry) addr {
	b, ok := lineCertOn(line, e)
	if !ok {
		return a
	}
	if !e.InsecureFixed {
		a.insecure = b.SelfSigned
	}
	if !a.insecure {
		a.sni = certSNI(b, a.sni)
	}
	if b.SelfSigned {
		a.pin = b.Sha256
	}
	return a
}

// lineCertOn 这条证书模式的线路在这台服务器上实际出示哪张证书:单独选了且这台有的用那张,否则是这台的线路默认证书。
// 不是证书模式、或这台没报证书清单(老版本副机)的没有。
func lineCertOn(line model.Line, e Entry) (model.CertBrief, bool) {
	tls := render.ParseTLS(line)
	if tls.Mode != "cert" {
		return model.CertBrief{}, false
	}
	if b, ok := e.Certs[tls.Cert]; ok {
		return b, true
	}
	return defaultCertOf(e.Certs)
}

// customCertAddr 自定义地址指了服务器的:「允许不安全」按那台上这条线路实际出示的证书判断,不再借第一台服务器的。
// 以前线路单独选了正式证书、那台的默认证书是自签时,照样带着「允许不安全」;指到一台自签的副机上、
// 而排第一的服务器是正式证书时又不带,客户端验不过。
// SNI 不替管理员改,证书指纹也不带:自定义地址常常是 CDN、中转、端口映射,TLS 在哪儿终止只有管理员知道。
// 所以正式证书只在「客户端会拿去校验的名字(填了 SNI 用 SNI,没填就是地址本身)证书盖得住」时才去掉「允许不安全」,
// 盖不住的维持这台默认证书的判断(和以前单台服务器时一样)。
func customCertAddr(a addr, line model.Line, e Entry) addr {
	a.insecure = e.Insecure
	b, ok := lineCertOn(line, e)
	if !ok || e.InsecureFixed {
		return a
	}
	if b.SelfSigned {
		a.insecure = true
		return a
	}
	name := a.sni
	if name == "" {
		name = a.server
	}
	for _, d := range b.Domains {
		if domainCovers(d, name) {
			a.insecure = false
			break
		}
	}
	return a
}

// pinFor 这个地址的链接要不要带证书指纹(pcs):自签证书、而且客户端连上的一定就是这台服务器自己的 TLS。
// 走 WebSocket / gRPC / HTTPUpgrade 而地址又是域名的不带 —— 那可能是套了 CDN(CDN 出示的是它自己的证书,
// 带了指纹反而对不上);地址是 IP,或是原始 TCP 上的 TLS(CDN 套不了)才带。
func pinFor(line model.Line, a addr) string {
	if a.pin == "" {
		return ""
	}
	if typ, _ := transportOf(line)["type"].(string); typ != "" && typ != "tcp" {
		if _, err := netip.ParseAddr(a.server); err != nil {
			return ""
		}
	}
	return a.pin
}

// defaultCertOf 这台服务器的线路默认证书。
func defaultCertOf(certs map[string]model.CertBrief) (model.CertBrief, bool) {
	for _, b := range certs {
		if b.Default {
			return b, true
		}
	}
	return model.CertBrief{}, false
}

// certSNI 用这张证书时客户端该带的 SNI:原来的 SNI 证书能覆盖就不动;否则用证书的第一个具体域名;
// 只有泛域名的就在它下面起一个(泛域名下任何一级都验得过)。
func certSNI(b model.CertBrief, cur string) string {
	if b.SelfSigned {
		return cur
	}
	for _, d := range b.Domains {
		if domainCovers(d, cur) {
			return cur
		}
	}
	for _, d := range b.Domains {
		if !strings.HasPrefix(d, "*.") {
			return d
		}
	}
	if len(b.Domains) > 0 {
		return "www." + strings.TrimPrefix(b.Domains[0], "*.")
	}
	return cur
}

// domainCovers 证书上的名字 pattern 能不能验过 host(泛域名只管一级)。
func domainCovers(pattern, host string) bool {
	if host == "" {
		return false
	}
	pattern, host = strings.ToLower(pattern), strings.ToLower(host)
	if pattern == host {
		return true
	}
	if base, ok := strings.CutPrefix(pattern, "*."); ok {
		i := strings.IndexByte(host, '.')
		return i > 0 && host[i+1:] == base
	}
	return false
}

// addr 是一条线路的一个对外地址(展开 Line.Addrs 或回落到入口)。
type addr struct {
	server   string
	port     int
	sni      string
	remark   string
	insecure bool
	relay    bool // 中转入口:中转只转这一个端口,端口跳跃不带
	// pin 自签证书的 SHA-256 指纹(十六进制):新版 Xray 内核删掉了「允许不安全」,这类客户端靠链接里的 pcs 校验这张证书。
	// 这台没报(老版本副机)或不是自签的为空;自定义地址不带(见 customCertAddr)。
	pin  string
	node uint // 直连地址落在哪台服务器上;0 = 不属于任何一台(自定义地址没指定服务器)
	fwd  int  // 中转入口的编号(LineForward.Id);直连为 0
	// autoRatio 节点名的后缀是面板自己拼的(末尾按 srvRatio 带着「 x倍率」):节点单独设了倍率时把这一截换成节点的。
	// 自定义地址的备注是用户写的,不动。srvRatio = 拼后缀时用的服务器倍率。
	autoRatio bool
	srvRatio  float64
	// rsni 这个地址落在的那台服务器自己的 Reality 握手域名(Entry.RealitySNI);中转入口跟出口那台。空 = 跟线路
	rsni string
}

// ratioSuffix 节点名末尾的倍率标记;1 倍(或没设)不标。
func ratioSuffix(r float64) string {
	if r > 0 && r != 1 {
		return " x" + strconv.FormatFloat(r, 'f', -1, 64)
	}
	return ""
}

// key 这个地址是线路的哪个节点(model.DirectKey / ForwardKey);自定义地址没指定服务器的没有键(不能单独关)。
func (a addr) key() string {
	switch {
	case a.relay && a.fwd != 0:
		return model.ForwardKey(a.fwd)
	case !a.relay && a.node != 0:
		return model.DirectKey(a.node)
	}
	return ""
}

// subAddrs 订阅里这条线路的全部地址:各服务器(或自定义地址)之后,接着这条线路的中转入口。
// 线路上关了输出的节点(Line.NodeOpts 的 hidden)、这个用户不要的节点(hide,见 model.UserLineHide)不给。
// 「线路作上游」(relay.go)只要出口本身的地址,用 resolveAddrs,不走这里。
func subAddrs(line model.Line, entries []Entry, allowed map[uint]bool, hide map[string]bool) []addr {
	all := append(resolveAddrs(line, entries, allowed), forwardAddrs(line, entries, allowed)...)
	opts := model.ParseNodeOpts(line.NodeOpts)
	if len(opts) == 0 && len(hide) == 0 {
		return all
	}
	kept := all[:0:0]
	for _, a := range all {
		k := a.key()
		if k != "" && (opts[k].Hidden || hide[k]) {
			continue
		}
		// 节点单独设了倍率:节点名末尾标的是它实际生效的倍率,不是服务器的
		if o := opts[k]; k != "" && o.Ratio > 0 && a.autoRatio {
			a.remark = strings.TrimSuffix(a.remark, ratioSuffix(a.srvRatio)) + ratioSuffix(o.Ratio)
		}
		kept = append(kept, a)
	}
	return kept
}

// forwardAddrs 线路的中转入口(model.LineForward)展开成订阅地址:地址是中转(集群中转用那台的连接地址,外部中转用填的地址),
// 端口是中转入口的端口;SNI、证书校验跟出口那台走(TLS 在出口上终止)。出口服务器停用、不在部署范围、用户在这条线路上
// 被收窄到别的服务器,以及集群中转那台停用 / 删了的,都不给。节点名:线路名 + 出口后缀 + "-" + 中转名(倍率仍放最后)。
func forwardAddrs(line model.Line, entries []Entry, allowed map[uint]bool) []addr {
	fs := model.ParseForwards(line.Forwards)
	if len(fs) == 0 {
		return nil
	}
	byNode := make(map[uint]Entry, len(entries))
	for _, e := range entries {
		if e.NodeId != 0 {
			byNode[e.NodeId] = e
		}
	}
	var out []addr
	for _, f := range fs {
		if f.Off || f.Port < 1 || f.Port > 65535 || f.Via == f.To {
			continue
		}
		exit, ok := byNode[f.To]
		if !ok || !render.LineOnNode(line, f.To) || (len(allowed) > 0 && !allowed[f.To]) {
			continue
		}
		host, name := model.BareHost(f.Host), strings.TrimSpace(f.Name)
		if f.Via != 0 {
			via, ok := byNode[f.Via]
			if !ok {
				continue
			}
			host = via.Host
			if name == "" {
				name = via.Name
			}
		}
		if host == "" {
			continue
		}
		if name == "" {
			name = host
		}
		a := certAddr(addr{server: host, port: f.Port, sni: exit.SNI, insecure: exit.Insecure, relay: true, fwd: f.Id, rsni: exit.RealitySNI}, line, exit)
		ratio := ""
		if exit.Ratio > 0 && exit.Ratio != 1 {
			ratio = " x" + strconv.FormatFloat(exit.Ratio, 'f', -1, 64)
		}
		a.remark = strings.TrimSuffix(exit.Suffix, ratio) + "-" + name + ratio
		a.autoRatio, a.srvRatio = true, exit.Ratio
		out = append(out, a)
	}
	return out
}

// resolveAddrs 把线路的对外地址展开为一组 addr。
// allowed 是用户在这条线路上被收窄到的服务器集合(空 = 全部)。
func resolveAddrs(line model.Line, entries []Entry, allowed map[uint]bool) []addr {
	var custom []struct {
		Server     string `json:"server"`
		ServerPort int    `json:"server_port"`
		Remark     string `json:"remark"`
		SNI        string `json:"sni"`
		NodeId     uint   `json:"node_id"` // 可选:这条地址属于哪台服务器,按服务器分配 / 收窄时据此过滤;0 = 不属于任何一台,总是给
	}
	if len(line.Addrs) > 0 {
		_ = json.Unmarshal(line.Addrs, &custom)
	}
	insecure := len(entries) > 0 && entries[0].Insecure
	if len(custom) > 0 {
		byNode := make(map[uint]Entry, len(entries))
		for _, e := range entries {
			if e.NodeId != 0 {
				byNode[e.NodeId] = e
			}
		}
		out := make([]addr, 0, len(custom))
		for _, c := range custom {
			if c.NodeId != 0 {
				if !render.LineOnNode(line, c.NodeId) {
					continue // 线路没部署在那台服务器上
				}
				if len(allowed) > 0 && !allowed[c.NodeId] {
					continue // 用户在这条线路上只拿了别的服务器
				}
			}
			port := c.ServerPort
			if port == 0 {
				port = line.Port
			}
			// 保存时已规整(web.normLineAddrs);老数据里把 IPv6 写成 [v6] 的,这里再去一次方括号,
			// 不然拼出 [[v6]]:端口,sing-box 订阅里这个节点直接解析失败
			a := addr{server: model.BareHost(c.Server), port: port, sni: c.SNI, remark: c.Remark, insecure: insecure, node: c.NodeId}
			if e, ok := byNode[c.NodeId]; ok {
				a = customCertAddr(a, line, e)
				a.rsni = e.RealitySNI
			}
			out = append(out, a)
		}
		return out
	}
	family := model.ParseNodeFamily(line.NodeFamily)
	out := make([]addr, 0, len(entries))
	for _, e := range entries {
		if e.NodeId != 0 && !render.LineOnNode(line, e.NodeId) {
			continue // 该线路没部署在这台服务器上
		}
		if e.NodeId != 0 && len(allowed) > 0 && !allowed[e.NodeId] {
			continue // 用户在这条线路上只拿了别的服务器
		}
		host := e.Host
		switch family[e.NodeId] { // 这条线路单独选了 IP 版本;这台没有那个地址就还用默认的
		case "v4":
			if e.IP4 != "" {
				host = e.IP4
			}
		case "v6":
			if e.IP6 != "" {
				host = e.IP6
			}
		}
		out = append(out, certAddr(addr{server: host, port: line.Port, sni: e.SNI, remark: e.Suffix, insecure: e.Insecure, node: e.NodeId, autoRatio: true, srvRatio: e.Ratio, rsni: e.RealitySNI}, line, e))
	}
	return out
}

// userCred 取用户某协议的凭据字段。
func userCred(user model.User, protocol string) map[string]interface{} {
	var creds map[string]map[string]interface{}
	if len(user.Credentials) > 0 {
		_ = json.Unmarshal(user.Credentials, &creds)
	}
	if creds == nil {
		return map[string]interface{}{}
	}
	return creds[protocol]
}

// GenerateLinks 为一个用户在给定线路集合下生成分享链接(每条线路每个地址一到两行)。
func GenerateLinks(user model.User, lines []model.Line, entries []Entry) []string {
	return GenerateLinksFor(user, lines, entries, nil)
}

// LineHides 用户在各线路上不要的节点(线路 id → 节点键集合,见 model.UserLineHide);没写的线路 = 都要。
type LineHides map[uint]map[string]bool

// hidesOf 可选参数里取 LineHides(没给为 nil)。
func hidesOf(h []LineHides) LineHides {
	if len(h) > 0 {
		return h[0]
	}
	return nil
}

// GenerateLinksFor 同 GenerateLinks,但按 lineNodes(线路 → 允许的服务器,缺省 = 全部)过滤入口;hides 可选,是用户不要的节点。
func GenerateLinksFor(user model.User, lines []model.Line, entries []Entry, lineNodes map[uint]map[uint]bool, hides ...LineHides) []string {
	var links []string
	hide := hidesOf(hides)
	for _, line := range lines {
		for _, a := range subAddrs(line, entries, lineNodes[line.Id], hide[line.Id]) {
			links = append(links, lineToURIs(line, user, a, line.Name+a.remark)...)
		}
	}
	return links
}

func lineToURIs(line model.Line, user model.User, a addr, remark string) []string {
	switch line.Protocol {
	case "hysteria2":
		return []string{hysteria2URI(line, user, a, remark)}
	case "anytls":
		return []string{anytlsURI(user, a, remark)}
	case "shadowsocks":
		return []string{shadowsocksURI(line, user, a, remark)}
	case "tuic":
		return []string{tuicURI(line, user, a, remark)}
	case "trojan":
		return []string{trojanURI(line, user, a, remark)}
	case "vless":
		return []string{vlessURI(line, user, a, remark)}
	case "vmess":
		return []string{vmessURI(line, user, a, remark)}
	case "socks":
		return []string{socksURI(user, a, remark)}
	case "http":
		return []string{httpURI(line, user, a, remark)}
	case "mixed":
		return []string{socksURI(user, a, remark), httpURI(line, user, a, remark)}
	}
	return nil
}

func hostPort(server string, port int) string {
	if strings.Contains(server, ":") { // IPv6
		return fmt.Sprintf("[%s]:%d", server, port)
	}
	return fmt.Sprintf("%s:%d", server, port)
}

// ---- 与旧面板字节级一致的三种既有格式(有真实数据黄金测试,勿改顺序)----

// hysteria2://<password>@host:port?security=tls&sni=<sni>&fastopen=<0|1>#remark
func hysteria2URI(line model.Line, user model.User, a addr, remark string) string {
	password, _ := userCred(user, "hysteria2")["password"].(string)
	q := "security=tls"
	if a.sni != "" {
		q += "&sni=" + url.QueryEscape(a.sni)
	}
	q += "&fastopen=" + boolParam(lineOption(line, "tcp_fast_open"))
	if a.insecure {
		q += "&insecure=1"
	}
	if ph := portHopping(line); ph != "" && !a.relay {
		q += "&mport=" + ph // 端口跳跃:Shadowrocket/NekoBox/sing-box 系客户端识别 mport
	}
	var o struct {
		Obfs struct {
			Type     string `json:"type"`
			Password string `json:"password"`
		} `json:"obfs"`
	}
	if len(line.Options) > 0 {
		_ = json.Unmarshal(line.Options, &o)
	}
	if o.Obfs.Password != "" { // 带混淆的线路:链接里没有这两项,客户端连不上
		t := o.Obfs.Type
		if t == "" {
			t = "salamander"
		}
		q += "&obfs=" + url.QueryEscape(t) + "&obfs-password=" + url.QueryEscape(o.Obfs.Password)
	}
	return withFragment(fmt.Sprintf("hysteria2://%s@%s?%s", escapeUserinfo(password), hostPort(a.server, a.port), q), remark)
}

// escapeUserinfo 按 URL userinfo 规则转义口令:旧面板导入的密码可能带 @ / ? #,不转义会把链接切坏。
// 字母数字原样不动,所以既有的黄金测试(与旧面板字节级一致)不受影响。
func escapeUserinfo(s string) string {
	return url.User(s).String()
}

// portHopping 返回线路的端口跳跃范围("20000-30000"),未开启为空。
func portHopping(line model.Line) string {
	var o struct {
		PortHopping string `json:"port_hopping"`
	}
	if len(line.Options) > 0 {
		_ = json.Unmarshal(line.Options, &o)
	}
	return strings.TrimSpace(o.PortHopping)
}

// anytls://<password>@host:port?security=tls&sni=<sni>#remark
func anytlsURI(user model.User, a addr, remark string) string {
	password, _ := userCred(user, "anytls")["password"].(string)
	q := "security=tls"
	if a.sni != "" {
		q += "&sni=" + url.QueryEscape(a.sni)
	}
	if a.insecure {
		q += "&insecure=1"
	}
	return withFragment(fmt.Sprintf("anytls://%s@%s?%s", escapeUserinfo(password), hostPort(a.server, a.port), q), remark)
}

// ss://base64(method:password)@host:port#remark  (SIP002,备注原样)
func shadowsocksURI(line model.Line, user model.User, a addr, remark string) string {
	var opts map[string]interface{}
	_ = json.Unmarshal(line.Options, &opts)
	method, _ := opts["method"].(string)
	userinfo := base64.StdEncoding.EncodeToString([]byte(method + ":" + ssClientPassword(line, user)))
	// 备注要按 URL 片段编码:线路名里出现空格或 # 时,拼进去会把链接弄坏
	return withFragment(fmt.Sprintf("ss://%s@%s", userinfo, hostPort(a.server, a.port)), remark)
}

// ssClientPassword 客户端用的 shadowsocks 密码:2022 系列多用户为 "服务端PSK:用户PSK",
// 其余算法直接用用户密码。
func ssClientPassword(line model.Line, user model.User) string {
	var opts map[string]interface{}
	_ = json.Unmarshal(line.Options, &opts)
	method, _ := opts["method"].(string)
	password, _ := userCred(user, ssCredKey(method))["password"].(string)
	if strings.HasPrefix(method, "2022") {
		if psk, _ := opts["password"].(string); psk != "" {
			return psk + ":" + password
		}
	}
	return password
}

// ---- 新增协议 ----

// tlsQuery 按线路 TLS 模式给出客户端 TLS 参数(通用 v2ray 风格键名)。
func tlsQuery(line model.Line, a addr) []string {
	c := render.ParseTLS(line)
	switch c.Mode {
	case "cert":
		q := []string{"security=tls"}
		if c.Fingerprint != "" {
			q = append(q, "fp="+url.QueryEscape(c.Fingerprint))
		}
		if a.sni != "" {
			q = append(q, "sni="+url.QueryEscape(a.sni))
		}
		if a.insecure {
			q = append(q, "allowInsecure=1")
		}
		return q
	case "reality":
		fp := c.Fingerprint
		if fp == "" {
			fp = "chrome"
		}
		sid := ""
		if len(c.Reality.ShortIDs) > 0 {
			sid = c.Reality.ShortIDs[0]
		}
		return []string{
			"security=reality",
			"pbk=" + url.QueryEscape(c.Reality.PublicKey),
			"sid=" + url.QueryEscape(sid),
			"fp=" + url.QueryEscape(fp),
			"sni=" + url.QueryEscape(realitySNI(line, c, a)),
		}
	}
	return nil
}

// transportQuery 把线路传输配置转成 v2ray 风格参数(type/host/path/serviceName)。
func transportQuery(line model.Line) []string {
	tr := transportOf(line)
	typ, _ := tr["type"].(string)
	if typ == "" {
		typ = "tcp"
	}
	q := []string{"type=" + typ}
	switch typ {
	case "ws":
		if p, _ := tr["path"].(string); p != "" {
			q = append(q, "path="+url.QueryEscape(p))
		}
		if h := wsHost(tr); h != "" {
			q = append(q, "host="+url.QueryEscape(h))
		}
	case "grpc":
		if s, _ := tr["service_name"].(string); s != "" {
			q = append(q, "serviceName="+url.QueryEscape(s))
		}
	case "httpupgrade":
		if h, _ := tr["host"].(string); h != "" {
			q = append(q, "host="+url.QueryEscape(h))
		}
		if p, _ := tr["path"].(string); p != "" {
			q = append(q, "path="+url.QueryEscape(p))
		}
	case "http":
		if hosts := stringList(tr["host"]); len(hosts) > 0 {
			q = append(q, "host="+url.QueryEscape(strings.Join(hosts, ",")))
		}
		if p, _ := tr["path"].(string); p != "" {
			q = append(q, "path="+url.QueryEscape(p))
		}
	}
	return q
}

func transportOf(line model.Line) map[string]interface{} {
	tr := map[string]interface{}{}
	if len(line.Transport) > 0 {
		_ = json.Unmarshal(line.Transport, &tr)
	}
	return tr
}

func wsHost(tr map[string]interface{}) string {
	if headers, ok := tr["headers"].(map[string]interface{}); ok {
		switch h := headers["Host"].(type) {
		case string:
			return h
		case []interface{}:
			if len(h) > 0 {
				s, _ := h[0].(string)
				return s
			}
		}
	}
	h, _ := tr["host"].(string)
	return h
}

func stringList(v interface{}) []string {
	switch x := v.(type) {
	case string:
		if x != "" {
			return []string{x}
		}
	case []interface{}:
		out := make([]string, 0, len(x))
		for _, i := range x {
			if s, ok := i.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// vless://uuid@host:port?type=..&security=..&...[&flow=xtls-rprx-vision]#remark
func vlessURI(line model.Line, user model.User, a addr, remark string) string {
	id, _ := userCred(user, "vless")["uuid"].(string)
	q := append(transportQuery(line), tlsQuery(line, a)...)
	if pin := pinFor(line, a); pin != "" {
		q = append(q, "pcs="+pin)
	}
	if render.VisionEnabled(line) {
		q = append(q, "flow=xtls-rprx-vision")
	}
	return withFragment(fmt.Sprintf("vless://%s@%s?%s", id, hostPort(a.server, a.port), strings.Join(q, "&")), remark)
}

// trojan://password@host:port?type=..&security=tls&sni=..#remark
func trojanURI(line model.Line, user model.User, a addr, remark string) string {
	password, _ := userCred(user, "trojan")["password"].(string)
	q := append(transportQuery(line), tlsQuery(line, a)...)
	if pin := pinFor(line, a); pin != "" {
		q = append(q, "pcs="+pin)
	}
	return withFragment(fmt.Sprintf("trojan://%s@%s?%s", url.PathEscape(password), hostPort(a.server, a.port), strings.Join(q, "&")), remark)
}

// tuic://uuid:password@host:port?security=tls&sni=..&congestion_control=..&udp_relay_mode=native&alpn=h3#remark
func tuicURI(line model.Line, user model.User, a addr, remark string) string {
	c := userCred(user, "tuic")
	id, _ := c["uuid"].(string)
	password, _ := c["password"].(string)
	var opts map[string]interface{}
	_ = json.Unmarshal(line.Options, &opts)
	cc, _ := opts["congestion_control"].(string)
	if cc == "" {
		cc = "cubic"
	}
	q := append(tlsQuery(line, a), "congestion_control="+cc, "udp_relay_mode=native", "alpn=h3")
	if a.insecure {
		q = append(q, "allow_insecure=1")
	}
	return withFragment(fmt.Sprintf("tuic://%s:%s@%s?%s", id, url.PathEscape(password), hostPort(a.server, a.port), strings.Join(q, "&")), remark)
}

// vmess://base64({v:2, ps, add, port, id, aid, net, type, host, path, tls, sni, fp})
func vmessURI(line model.Line, user model.User, a addr, remark string) string {
	id, _ := userCred(user, "vmess")["uuid"].(string)
	tr := transportOf(line)
	typ, _ := tr["type"].(string)
	obj := map[string]interface{}{
		"v": "2", "ps": remark, "add": a.server, "port": fmt.Sprint(a.port),
		"id": id, "aid": 0, "scy": "auto", "net": "tcp", "type": "none", "host": "", "path": "", "tls": "none",
	}
	switch typ {
	case "ws", "httpupgrade":
		obj["net"] = typ
		obj["path"], _ = tr["path"].(string)
		obj["host"] = wsHost(tr)
	case "grpc":
		obj["net"] = "grpc"
		obj["path"], _ = tr["service_name"].(string)
	case "http":
		obj["net"] = "tcp"
		obj["type"] = "http"
		obj["host"] = strings.Join(stringList(tr["host"]), ",")
		obj["path"], _ = tr["path"].(string)
	}
	c := render.ParseTLS(line)
	if c.Mode == "cert" {
		obj["tls"] = "tls"
		obj["sni"] = a.sni
		if c.Fingerprint != "" {
			obj["fp"] = c.Fingerprint
		}
		// 自签证书:这种链接以前没地方写「允许不安全」,导入后要用户自己去点。v2rayN 系认 insecure 和 pcs(证书指纹)
		if a.insecure {
			obj["insecure"] = "1"
		}
		if pin := pinFor(line, a); pin != "" {
			obj["pcs"] = pin
		}
	}
	b, _ := json.Marshal(obj)
	return "vmess://" + base64.StdEncoding.EncodeToString(b)
}

// socks5://user:pass@host:port#remark
func socksURI(user model.User, a addr, remark string) string {
	c := userCred(user, "socks")
	u := user.Name // 和数据面一样用当前用户名:凭据里存的是建号时的名字,改名后就对不上了(审计 MB26)
	p, _ := c["password"].(string)
	return withFragment(fmt.Sprintf("socks5://%s:%s@%s", url.PathEscape(u), url.PathEscape(p), hostPort(a.server, a.port)), remark)
}

// http(s)://user:pass@host:port[?sni=<sni>&allowInsecure=1]#remark
// https 的 sni 与"允许不安全"和其它 TLS 协议一个判定(自签 / 设置里强制允许不安全才带),写法同 trojan / vless 链接;
// 以前一个都不带,sing-box 订阅(由这条链接转出站)自签证书时报 x509 unknown authority 连不上,
// 连接地址是 IP 时 server_name 也成了 IP。
func httpURI(line model.Line, user model.User, a addr, remark string) string {
	c := userCred(user, "http")
	u := user.Name // 同 socksURI
	p, _ := c["password"].(string)
	scheme, query := "http", ""
	if render.ParseTLS(line).Mode == "cert" {
		scheme = "https"
		var q []string
		if a.sni != "" {
			q = append(q, "sni="+url.QueryEscape(a.sni))
		}
		if a.insecure {
			q = append(q, "allowInsecure=1")
		}
		if len(q) > 0 {
			query = "?" + strings.Join(q, "&")
		}
	}
	return withFragment(fmt.Sprintf("%s://%s:%s@%s%s", scheme, url.PathEscape(u), url.PathEscape(p), hostPort(a.server, a.port), query), remark)
}

// ---- 工具 ----

// withFragment 用 Go 的 URL 片段编码追加备注(CJK 百分号编码、括号等子分隔符保留字面),
// 与旧面板实现完全一致。
func withFragment(base, remark string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base + "#" + remark
	}
	u.Fragment = remark
	return u.String()
}

// lineOption 读取线路 Options 中的一个布尔选项。
func lineOption(line model.Line, key string) bool {
	var opts map[string]interface{}
	if len(line.Options) > 0 {
		_ = json.Unmarshal(line.Options, &opts)
	}
	v, _ := opts[key].(bool)
	return v
}

func boolParam(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func ssCredKey(method string) string {
	if strings.HasPrefix(method, "2022-blake3-aes-128") {
		return "shadowsocks16"
	}
	return "shadowsocks"
}
