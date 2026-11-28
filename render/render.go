// Package render 把 m-ui 数据模型(线路/上游/用户)渲染成一份 sing-box 配置。
//
// 一条线路 = 一个入站 + 一条 "inbound→outbound" 路由规则(带分流规则时前面再加几条,见 route_rules.go)。支持的入站协议:
// hysteria2 / anytls / tuic / trojan / vless / vmess / shadowsocks / socks / http / mixed。
// TLS 三种模式:cert(节点证书)、reality、none;vless/vmess/trojan 可选 ws/grpc/httpupgrade/http 传输。
// 该渲染由 Hub 按节点执行,产物整份下发给对应 Agent。
package render

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Maoyangui/m-ui/database/model"

	"gorm.io/gorm"
)

// NodeCert 节点的服务端 TLS 材料(证书各机各签,路径固定)。
type NodeCert struct {
	ServerName string
	CertPath   string
	KeyPath    string
	// Named 这台服务器的证书库:线路单独选了证书时按名字找;这台没有那张就用上面的默认证书,不让整份配置起不来。
	Named map[string]NodeCert
	// Reality 这台服务器自己的 Reality 握手目标(model.Node.RealityMode / RealitySite);SNI 为空 = 跟线路里填的。
	Reality NodeReality
}

// NodeReality 一台服务器自己的 Reality 握手目标。
type NodeReality struct {
	SNI    string // 入站的 server_name,也是客户端要带的 SNI
	Server string // 握手转到哪儿:站点域名;偷自己时是 127.0.0.1
	Port   int
}

// RealityPerNode 这条线路的握手目标跟不跟服务器走:Reality 线路都跟,除非它有「没绑定服务器」的自定义地址 ——
// 那样的地址(CDN、负载均衡、端口映射)落到哪台上只有管理员知道,各台 SNI 不一样就有的通有的不通,所以整条线路仍用线路里填的。
// 渲染入站(每台自己)和出订阅(主机)都按这一个判断,两边才对得上。
func RealityPerNode(line model.Line) bool {
	if ParseTLS(line).Mode != "reality" {
		return false
	}
	var custom []struct {
		NodeId uint `json:"node_id"`
	}
	if len(line.Addrs) > 0 {
		_ = json.Unmarshal(line.Addrs, &custom)
	}
	for _, c := range custom {
		if c.NodeId == 0 {
			return false
		}
	}
	return true
}

// TLSConfig 是 Line.Tls 的结构。mode 为空时按协议取默认。
type TLSConfig struct {
	Mode        string `json:"mode"`           // cert | reality | none
	Cert        string `json:"cert,omitempty"` // cert 模式下单独选的证书(证书库里的名字);空 = 服务器的默认证书
	Fingerprint string `json:"fingerprint,omitempty"`
	Reality     struct {
		PrivateKey      string   `json:"private_key"`
		PublicKey       string   `json:"public_key"`
		ShortIDs        []string `json:"short_ids"`
		HandshakeServer string   `json:"handshake_server"`
		HandshakePort   int      `json:"handshake_port"`
	} `json:"reality"`
}

// Protocols 是面板支持的入站协议及其特性。
var Protocols = map[string]struct {
	TLSRequired  bool   // 没有 TLS 就无法工作
	TLSDefault   string // Tls 为空时的默认模式
	Transport    bool   // 支持 ws/grpc/httpupgrade/http 传输
	HotUsers     bool   // 支持不断线热换用户表
	CredKey      string // 凭据键(shadowsocks 按算法另算)
	SingleSecret bool   // 单口令入站(用户级凭据不下发)
}{
	"hysteria2":   {TLSRequired: true, TLSDefault: "cert", HotUsers: true, CredKey: "hysteria2"},
	"anytls":      {TLSRequired: true, TLSDefault: "cert", HotUsers: true, CredKey: "anytls"},
	"tuic":        {TLSRequired: true, TLSDefault: "cert", HotUsers: true, CredKey: "tuic"},
	"trojan":      {TLSDefault: "cert", Transport: true, HotUsers: true, CredKey: "trojan"},
	"vless":       {TLSDefault: "reality", Transport: true, HotUsers: true, CredKey: "vless"},
	"vmess":       {TLSDefault: "none", Transport: true, HotUsers: true, CredKey: "vmess"},
	"shadowsocks": {TLSDefault: "none", HotUsers: true, CredKey: "shadowsocks"},
	"socks":       {TLSDefault: "none", CredKey: "socks"},
	"http":        {TLSDefault: "cert", CredKey: "http"},
	"mixed":       {TLSDefault: "none", CredKey: "socks"},
}

// UDPOnly 只监听 UDP 的协议(QUIC):不占同号的 TCP 端口(比如 HTTP 验证要用的 TCP 80)。
func UDPOnly(protocol string) bool { return protocol == "hysteria2" || protocol == "tuic" }

// ParseTLS 解析线路的 TLS 配置并补默认模式。
func ParseTLS(line model.Line) TLSConfig {
	var c TLSConfig
	if len(line.Tls) > 0 {
		_ = json.Unmarshal(line.Tls, &c)
	}
	if c.Mode == "" {
		c.Mode = Protocols[line.Protocol].TLSDefault
		if c.Mode == "" {
			c.Mode = "none"
		}
	}
	return c
}

// panelOnlyOptions 是只给面板/订阅用、不能进 sing-box 入站的线路参数。
var panelOnlyOptions = map[string]bool{"vision": true, "port_hopping": true}

// LineOnNode 报告线路是否部署在某台服务器上:NodeIds 为空 = 全部;selfID 为 0(尚无本机记录)视为全部。
func LineOnNode(line model.Line, selfID uint) bool {
	if len(line.NodeIds) == 0 || selfID == 0 {
		return true
	}
	var ids []uint
	if json.Unmarshal(line.NodeIds, &ids) != nil || len(ids) == 0 {
		return true
	}
	for _, id := range ids {
		if id == selfID {
			return true
		}
	}
	return false
}

// AllowPrivate 设置 allowPrivate=true 时不加私网屏蔽规则(有人确实要经代理访问内网时打开)。
func AllowPrivate(db *gorm.DB) bool {
	var v string
	db.Raw("SELECT value FROM settings WHERE key = ?", "allowPrivate").Scan(&v)
	return strings.EqualFold(v, "true")
}

// settingOn 布尔设置:只有写着 true 才算开。
func settingOn(db *gorm.DB, key string) bool {
	var v string
	db.Raw("SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	return strings.EqualFold(v, "true")
}

// shareEnabled 设置 subShareEnabled 为 false 时临时共享整体关掉(默认开),与 sub 包的同名判断一致。
func shareEnabled(db *gorm.DB) bool {
	var v string
	db.Raw("SELECT value FROM settings WHERE key = ?", "subShareEnabled").Scan(&v)
	return !strings.EqualFold(v, "false")
}

// LocalNodeID 返回本机在 nodes 表中的 id(没有则 0)。
func LocalNodeID(db *gorm.DB) uint {
	var n model.Node
	if err := db.Where("is_local = ?", true).First(&n).Error; err != nil {
		return 0
	}
	return n.Id
}

// BuildConfig 从数据库读取本机应部署的线路/全部上游/用户,渲染成 sing-box 配置字节。
func BuildConfig(db *gorm.DB, cert NodeCert) ([]byte, error) {
	var all []model.Line
	if err := db.Where("enabled = ?", true).Order("sort asc, id asc").Find(&all).Error; err != nil {
		return nil, err
	}
	self := LocalNodeID(db)
	lines := make([]model.Line, 0, len(all))
	for _, l := range all {
		if !LineOnNode(l, self) {
			continue
		}
		if why := Unstartable(l); why != "" { // 入站注定起不来的不渲染,别让它拖垮别的线路(见 combo.go)
			warnUnstartable(l.Name, why)
			continue
		}
		lines = append(lines, l)
	}
	var allUps []model.Upstream
	if err := db.Order("id asc").Find(&allUps).Error; err != nil {
		return nil, err
	}
	// 只渲染本机线路真正用到的上游:不部署线路的主机一个出站都不该有;一条坏掉的上游也不该让
	// 与它无关的机器整份配置渲染失败。没线路用的上游在面板上按"未使用"处理,测试走临时实例
	usedUp := map[uint]bool{}
	lineRules := make(map[uint][]RouteRule, len(lines))
	for _, l := range lines {
		rr, err := ParseRouteRules(l.RouteRules)
		if err != nil {
			return nil, fmt.Errorf("线路 %q: %w", l.Name, err)
		}
		lineRules[l.Id] = rr
		for _, id := range LineUpstreams(l) { // 分流规则指向的上游也要渲染出站,否则规则找不到出口、整份配置起不来
			usedUp[id] = true
		}
	}
	ExpandGroups(usedUp, allUps) // 线路只写了上游组时,成员的出站也要在
	upstreams := make([]model.Upstream, 0, len(allUps))
	upstreamById := make(map[uint]model.Upstream, len(allUps))
	for _, u := range allUps {
		upstreamById[u.Id] = u
		if usedUp[u.Id] {
			upstreams = append(upstreams, u)
		}
	}
	usersByLine, err := loadLineUsers(db, self)
	if err != nil {
		return nil, err
	}

	inbounds := make([]json.RawMessage, 0, len(lines))
	rules := []json.RawMessage{
		json.RawMessage(`{"action":"sniff"}`),
		json.RawMessage(`{"protocol":["dns"],"action":"hijack-dns"}`),
	}
	// 中转入口(见 forward.go):经本机转给别的服务器的,规则排在最前面,原样走直连出口
	forwards := forwardInbounds(db, self, all, localPorts(db, lines))
	if len(forwards) > 0 {
		tags := make([]string, 0, len(forwards))
		for _, f := range forwards {
			tags = append(tags, f.tag)
		}
		rule, _ := json.Marshal(map[string]interface{}{"inbound": tags, "action": "route", "outbound": "direct"})
		rules = append([]json.RawMessage{rule}, rules...)
	}
	if settingOn(db, "blockBT") {
		// 屏蔽 BT:VPS 上跑 BT 最常招来版权投诉。靠协议嗅探认(TCP 握手、uTP、UDP tracker),排在所有线路规则之前
		rules = append(rules, json.RawMessage(`{"protocol":["bittorrent"],"action":"reject"}`))
	}
	pureV6 := PureIPv6(db)
	if !AllowPrivate(db) {
		// 用户经代理不该摸到这台机器只听回环的服务(WARP 的 socks 口等)、内网,以及云厂商的元数据地址
		// 169.254.169.254(AWS 上拿到实例凭证只要一个 GET)。域名要先解析成 IP,"localhost"或指向 127.0.0.1 的
		// 自定义域名才拦得住;但 resolve 解析失败会直接拒绝连接,所以只对走直连出口的线路做——它们本来就要
		// 在本机解析域名,没有新增失败点;经上游(WARP / 远端代理)出去的线路,私网指的是上游那头的网络,
		// 由上游自己管,这里只拦写成 IP 字面量的。
		// 带分流规则的线路只解析最后走直连的那部分(见 routeResolveRules)。
		var directIn []string
		var splitResolve []json.RawMessage
		for _, l := range lines {
			if rr := lineRules[l.Id]; len(rr) > 0 {
				splitResolve = append(splitResolve, routeResolveRules(l, rr)...)
			} else if l.UpstreamId == 0 {
				directIn = append(directIn, l.Name)
			}
		}
		if len(directIn) > 0 {
			resolve, _ := json.Marshal(map[string]interface{}{"inbound": directIn, "action": "resolve"})
			rules = append(rules, resolve)
		}
		rules = append(rules, splitResolve...)
		rules = append(rules, json.RawMessage(`{"ip_is_private":true,"action":"reject"}`))
		// 本机和集群里别的服务器的公网地址不拦(用户 11-15 定,回到 0.7.16 的范围):开发途中加过「本机公网地址全端口」
		// 「集群里别的服务器的面板 / 订阅 / 代理面板 / 副机接口端口」两条,防的是按来源 IP 放行被经代理绕过,却让经代理开面板、
		// 走代理的商城 / 机器人调外部 API(和面板同一个端口)、连着代理刷新订阅、登代理面板一律失败 —— 客户端在全局 / 规则模式下
		// 会把这些地址送进代理,不会自己改走直连。面板、外部 API、订阅、副机接口本来就靠密码、两步验证、令牌鉴权。
	}
	var defaults []json.RawMessage // 纯 IPv6 时各线路的默认出口规则挪到最后(见下)
	for _, line := range lines {
		inbound, err := renderInbound(line, cert, usersByLine[line.Id])
		if err != nil {
			return nil, fmt.Errorf("线路 %q: %w", line.Name, err)
		}
		inbounds = append(inbounds, inbound)

		outboundTag := "direct"
		if line.UpstreamId != 0 {
			up, ok := upstreamById[line.UpstreamId]
			if !ok {
				return nil, fmt.Errorf("线路 %q 指向不存在的上游 #%d", line.Name, line.UpstreamId)
			}
			outboundTag = up.Name
		}
		for _, rr := range lineRules[line.Id] { // 分流规则排在这条线路的默认出口前面,从上往下第一条命中的算
			rule, err := routeRuleJSON(line.Name, rr, upstreamById)
			if err != nil {
				return nil, fmt.Errorf("线路 %q 的分流规则%w", line.Name, err)
			}
			rules = append(rules, rule)
		}
		rule, _ := json.Marshal(map[string]interface{}{"inbound": []string{line.Name}, "action": "route", "outbound": outboundTag})
		if pureV6 {
			defaults = append(defaults, rule)
		} else {
			rules = append(rules, rule)
		}
	}
	// 纯 IPv6 机器:客户端的远程 DNS 多是 1.1.1.1 这类 IPv4 地址,直连连不上,换成同一家的 IPv6(见 v6dns.go)。
	// 改址只该作用于最后走默认直连出口的流量:各线路的分流规则(都带 inbound,互不影响)先排,
	// 再排改址,最后排各线路的默认出口 —— 用户写了"1.1.1.1 走某上游"的照旧走上游、不被改址。
	// 有 IPv4 的机器不走这段,配置与以前逐字节一致。
	if pureV6 {
		rules = append(rules, v6DNSRules(lines)...)
		rules = append(rules, defaults...)
	}

	for _, f := range forwards {
		b, err := json.Marshal(f.inbound)
		if err != nil {
			return nil, err
		}
		inbounds = append(inbounds, b)
	}

	outbounds, err := renderOutbounds(upstreams)
	if err != nil {
		return nil, err
	}
	config := map[string]interface{}{
		"log":       map[string]interface{}{"level": "warn"}, // 级别由运行时按 logEnabled / coreLogLevel 调,配置文本不随开关变
		"dns":       map[string]interface{}{"servers": []map[string]interface{}{{"type": "local", "tag": "local"}}},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route":     map[string]interface{}{"rules": rules, "final": "direct"},
	}
	return json.MarshalIndent(config, "", "  ")
}

// loadLineUsers 返回 lineId → 启用用户列表(含凭据)。
// self 是本机在 nodes 表里的 id:用户在某条线路上被收窄到具体服务器时(user_line_nodes 有行),
// 只有包含本机的才挂到本机的入站上;没有行 = 该线路的全部服务器。代理名下的用户按代理当前授权取交集。
func loadLineUsers(db *gorm.DB, self uint) (map[uint][]model.User, error) {
	// 本机的流量额度用完 / 已到期、被停止服务(见 model.Node.Suspended):一个用户都不下发 —— 入站上只剩占位用户,
	// 谁也连不上、已有的连接随热更新踢掉;别的服务器把本机上的线路当上游用的专用用户也一样不给(那也是经本机的流量)
	if SelfHeld(db, self) {
		return map[uint][]model.User{}, nil
	}
	links, scopes, err := EffectiveLines(db, 0)
	if err != nil {
		return nil, err
	}
	type key struct{ u, l uint }
	allowed := map[key]map[uint]bool{}
	for _, sc := range scopes {
		k := key{sc.UserId, sc.LineId}
		if allowed[k] == nil {
			allowed[k] = map[uint]bool{}
		}
		allowed[k][sc.NodeId] = true
	}
	var users []model.User
	now := time.Now().Unix()
	// 代理被停用、到期或额度用尽 → 他名下的用户一并不下发(等同停用,节点立刻连不上);用户行本身不改。
	// 用户自己到期同样在这里拦:主机每分钟会把到期用户停用再推快照,但主机失联时副机只有这一道(审计 M035)
	live := db.Model(&model.Reseller{}).Select("id").
		Where("enabled = ? AND depleted = ? AND (expiry = 0 OR expiry > ?)", true, false, now)
	if err := db.Where("enabled = ? AND (expiry = 0 OR expiry > ?) AND (COALESCE(reseller_id,0) = 0 OR reseller_id IN (?))", true, now, live).
		Find(&users).Error; err != nil {
		return nil, err
	}
	userById := make(map[uint]model.User, len(users))
	for _, u := range users {
		userById[u.Id] = u
	}
	// 临时共享关了(全局开关,或代理关了「允许临时共享」)就不再下发共享凭据:以前只是不让新生成,已有的共享照样能连,
	// 本人还取消不了(审计 MB25)。两个开关都随快照同步,副机同样生效
	shareOn := shareEnabled(db)
	var noShare []uint
	if err := db.Model(&model.Reseller{}).Where("share_on = ?", false).Pluck("id", &noShare).Error; err != nil {
		return nil, err
	}
	resellerNoShare := make(map[uint]bool, len(noShare))
	for _, id := range noShare {
		resellerNoShare[id] = true
	}
	byLine := map[uint][]model.User{}
	for _, l := range links {
		u, ok := userById[l.UserId]
		if !ok {
			continue
		}
		if set := allowed[key{l.UserId, l.LineId}]; self > 0 && len(set) > 0 && !set[self] {
			continue // 该用户在这条线路上只拿了别的服务器
		}
		byLine[l.LineId] = append(byLine[l.LineId], u)
		// 临时共享:再挂一份共享凭据,数据面里叫 "名字#share"(core 的追踪器记账时去掉后缀归到本人),
		// 于是共享连接的流量/设备数/限速都算本人;取消共享撤下这份凭据时只断借用者的连接,本人不受影响。
		if shareOn && !resellerNoShare[u.ResellerId] && u.ShareToken != "" && len(u.ShareCreds) > 0 {
			shared := u
			shared.Name = u.Name + model.ShareSuffix
			shared.Credentials = u.ShareCreds
			byLine[l.LineId] = append(byLine[l.LineId], shared)
		}
	}
	// 线路作上游:上游的专用凭据挂到目标线路上,只在所选的那台服务器(self 为 0 = 还没有本机记录,按全部算)。
	// 名字是内部用户(见 model.Owner),不计用量、不算在线;id 往大了给,排在真实用户后面,顺序稳定。
	var relays []model.Upstream
	if err := db.Where("from_line > 0").Find(&relays).Error; err != nil {
		return nil, err
	}
	for _, up := range relays {
		if self > 0 && up.FromNode != self {
			continue
		}
		byLine[up.FromLine] = append(byLine[up.FromLine], model.User{Id: 1<<31 + up.Id, Name: model.RelayUserName(up.Id), Enabled: true, Credentials: up.RelayCreds})
	}
	for id := range byLine {
		sort.Slice(byLine[id], func(i, j int) bool { return byLine[id][i].Id < byLine[id][j].Id })
	}
	return byLine, nil
}

// InboundJSON 渲染单个线路的入站(含 TLS/传输,不含用户),供保存前校验与整体渲染共用。
func InboundJSON(line model.Line, cert NodeCert) (json.RawMessage, error) {
	inbound, err := inboundBase(line, cert)
	if err != nil {
		return nil, err
	}
	return json.Marshal(inbound)
}

func renderInbound(line model.Line, cert NodeCert, users []model.User) (json.RawMessage, error) {
	inbound, err := inboundBase(line, cert)
	if err != nil {
		return nil, err
	}
	userList, err := renderUsers(line, inbound, users)
	if err != nil {
		return nil, err
	}
	if userList != nil {
		inbound["users"] = userList
	}
	return json.Marshal(inbound)
}

// inboundBase 组装入站的协议参数 + 监听 + TLS + 传输(不含用户)。
func inboundBase(line model.Line, cert NodeCert) (map[string]interface{}, error) {
	spec, ok := Protocols[line.Protocol]
	if !ok {
		return nil, fmt.Errorf("不支持的协议 %s", line.Protocol)
	}
	inbound := map[string]interface{}{}
	if len(line.Options) > 0 {
		if err := json.Unmarshal(line.Options, &inbound); err != nil {
			return nil, fmt.Errorf("解析线路参数: %w", err)
		}
	}
	// Options 是 JSON 字面量 null(老库、手工改库、主机那边列为 NULL 推过来)时,Unmarshal 会把 map 置成 nil,
	// 下面一写就 panic:副机的 HTTP 处理协程崩掉、主机只看到 EOF、永远重试不成功。当空参数处理。
	if inbound == nil {
		inbound = map[string]interface{}{}
	}
	// 面板自有的开关键(vision / port_hopping 等),不是 sing-box 字段
	for k := range panelOnlyOptions {
		delete(inbound, k)
	}
	inbound["type"] = line.Protocol
	inbound["tag"] = line.Name
	inbound["listen"] = listenAddr()
	inbound["listen_port"] = line.Port

	tlsConf := ParseTLS(line)
	switch tlsConf.Mode {
	case "cert":
		use := cert
		if named, ok := cert.Named[tlsConf.Cert]; ok && tlsConf.Cert != "" {
			use = named
		}
		inbound["tls"] = map[string]interface{}{
			"enabled": true, "server_name": use.ServerName,
			"certificate_path": use.CertPath, "key_path": use.KeyPath,
		}
	case "reality":
		r := tlsConf.Reality
		if r.PrivateKey == "" || r.HandshakeServer == "" {
			return nil, fmt.Errorf("reality 需要 private_key 与 handshake_server")
		}
		port := r.HandshakePort
		if port == 0 {
			port = 443
		}
		shortIDs := r.ShortIDs
		if len(shortIDs) == 0 {
			shortIDs = []string{""}
		}
		sni, hs := r.HandshakeServer, r.HandshakeServer
		if nr := cert.Reality; nr.SNI != "" && nr.Server != "" && nr.Port > 0 && RealityPerNode(line) {
			sni, hs, port = nr.SNI, nr.Server, nr.Port // 这台服务器有自己的握手目标(邻居站点 / 偷自己)
		}
		inbound["tls"] = map[string]interface{}{
			"enabled": true, "server_name": sni,
			"reality": map[string]interface{}{
				"enabled":     true,
				"handshake":   map[string]interface{}{"server": hs, "server_port": port},
				"private_key": r.PrivateKey,
				"short_id":    shortIDs,
			},
		}
	case "none":
		if spec.TLSRequired {
			return nil, fmt.Errorf("%s 必须启用 TLS", line.Protocol)
		}
		delete(inbound, "tls")
	default:
		return nil, fmt.Errorf("未知 TLS 模式 %q", tlsConf.Mode)
	}
	if line.Protocol == "tuic" {
		// TUIC v5 客户端(小火箭 / nextin / sing-box)一律按 ALPN h3 握手,服务端显式声明,避免协商失败
		if tlsMap, ok := inbound["tls"].(map[string]interface{}); ok {
			tlsMap["alpn"] = []string{"h3"}
		}
	}

	if spec.Transport && len(line.Transport) > 0 {
		var tr map[string]interface{}
		if err := json.Unmarshal(line.Transport, &tr); err != nil {
			return nil, fmt.Errorf("解析传输配置: %w", err)
		}
		if typ, _ := tr["type"].(string); typ != "" && typ != "tcp" {
			inbound["transport"] = tr
		}
	}
	return inbound, nil
}

// HasTransport 报告线路是否配置了非 TCP 传输。
func HasTransport(line model.Line) bool {
	if len(line.Transport) == 0 {
		return false
	}
	var tr struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(line.Transport, &tr)
	return tr.Type != "" && tr.Type != "tcp"
}

// VisionEnabled 报告 vless 线路是否启用 xtls-rprx-vision(仅在有 TLS 且无传输时有效)。
func VisionEnabled(line model.Line) bool {
	if line.Protocol != "vless" {
		return false
	}
	var o struct {
		Vision bool `json:"vision"`
	}
	_ = json.Unmarshal(line.Options, &o)
	return o.Vision && ParseTLS(line).Mode != "none" && !HasTransport(line)
}

// CredKey 返回线路对应的用户凭据键。
func CredKey(line model.Line) string {
	if line.Protocol == "shadowsocks" {
		var o struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(line.Options, &o)
		return shadowsocksCredKey(o.Method)
	}
	return Protocols[line.Protocol].CredKey
}

// renderUsers 从用户凭据中取出该线路协议所需字段,渲染成入站 users 项。
func renderUsers(line model.Line, inbound map[string]interface{}, users []model.User) ([]map[string]interface{}, error) {
	spec := Protocols[line.Protocol]
	key := CredKey(line)
	vision := VisionEnabled(line)
	out := make([]map[string]interface{}, 0, len(users))
	for _, u := range users {
		var creds map[string]map[string]interface{}
		if len(u.Credentials) > 0 {
			if err := json.Unmarshal(u.Credentials, &creds); err != nil {
				return nil, fmt.Errorf("用户 %q 凭据解析失败: %w", u.Name, err)
			}
		}
		c := creds[key]
		password, _ := c["password"].(string)
		id, _ := c["uuid"].(string)
		// 凭据里缺这个协议的口令(比如以后加了新协议,老的共享凭据不会被补全)就不下发:空口令的用户谁都能冒用,
		// 缺 SS2022 密钥还会让整份配置起不来
		switch line.Protocol {
		case "vless", "vmess":
			if id == "" {
				continue
			}
		case "tuic":
			if id == "" || password == "" {
				continue
			}
		default:
			if password == "" {
				continue
			}
		}
		switch line.Protocol {
		case "hysteria2", "anytls", "trojan", "shadowsocks":
			out = append(out, map[string]interface{}{"name": u.Name, "password": password})
		case "tuic":
			out = append(out, map[string]interface{}{"name": u.Name, "uuid": id, "password": password})
		case "vless":
			e := map[string]interface{}{"name": u.Name, "uuid": id}
			if vision {
				e["flow"] = "xtls-rprx-vision"
			}
			out = append(out, e)
		case "vmess":
			out = append(out, map[string]interface{}{"name": u.Name, "uuid": id, "alterId": 0})
		case "socks", "http", "mixed":
			out = append(out, map[string]interface{}{"username": u.Name, "password": password})
		default:
			return nil, fmt.Errorf("协议 %s 不支持按用户下发", line.Protocol)
		}
	}
	_ = spec
	if len(out) == 0 {
		if p := placeholderUser(line, key); p != nil {
			out = append(out, p) // 不能留空用户表:见 placeholderUser
		}
	}
	return out, nil
}

func shadowsocksCredKey(method string) string {
	if strings.HasPrefix(method, "2022-blake3-aes-128") {
		return "shadowsocks16"
	}
	return "shadowsocks"
}

func renderOutbounds(upstreams []model.Upstream) ([]json.RawMessage, error) {
	outbounds := []json.RawMessage{
		json.RawMessage(`{"type":"direct","tag":"direct"}`),
		json.RawMessage(`{"type":"block","tag":"block"}`),
	}
	for _, u := range upstreams {
		encoded, err := OutboundJSON(u)
		if err != nil {
			return nil, err
		}
		outbounds = append(outbounds, encoded)
	}
	return outbounds, nil
}

// OutboundJSON 渲染单个上游为 sing-box 出站(整体渲染与保存前隔离校验共用)。
func OutboundJSON(u model.Upstream) (json.RawMessage, error) {
	opts := map[string]interface{}{}
	if len(u.Options) > 0 {
		if err := json.Unmarshal(u.Options, &opts); err != nil {
			return nil, fmt.Errorf("上游 %q 参数解析失败: %w", u.Name, err)
		}
	}
	// 和 inboundBase 同一个坑:参数是 JSON 字面量 null 时 Unmarshal 把 map 置成 nil,下一行写入就 panic ——
	// 主机、副机每次重载都崩,启动时撞上就反复崩溃重启。当空参数处理。
	if opts == nil {
		opts = map[string]interface{}{}
	}
	opts["type"] = u.Type
	opts["tag"] = u.Name
	return json.Marshal(opts)
}
