package model

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"gorm.io/gorm"
)

// Setting 面板设置,key/value。角色开关也存这里:nodeMode=false 为主(HK),true 为副(TW)。
type Setting struct {
	Id    uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	Key   string `json:"key" gorm:"uniqueIndex"`
	Value string `json:"value"`
}

// Admin 面板登录账号(bcrypt 哈希,从旧面板原样迁入)。
type Admin struct {
	Id         uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	Username   string `json:"username" gorm:"uniqueIndex"`
	Password   string `json:"-"`
	LastLogins string `json:"lastLogins"`
}

// Upstream 上游落地(旧面板的出站)。warp 本地代理也是一个 Upstream(type=socks 指向 127.0.0.1:40000)。
// direct 不入库,渲染时内置。
type Upstream struct {
	Id      uint            `json:"id" gorm:"primaryKey;autoIncrement"`
	Name    string          `json:"name" gorm:"uniqueIndex"`
	Type    string          `json:"type"`
	Options json.RawMessage `json:"options"`
	Sort    int             `json:"sort"`
	// FromLine / FromNode 这条上游是本面板的一条线路(链式代理):Type 与 Options 由线路算出来,线路或服务器地址变了自动重算。
	// 0 = 普通上游。RelayCreds 是上游连那条线路用的专用凭据,渲染时作为内部用户挂到目标线路的入站上。
	FromLine   uint            `json:"fromLine" gorm:"default:0;not null"`
	FromNode   uint            `json:"fromNode" gorm:"default:0;not null"`
	RelayCreds json.RawMessage `json:"relayCreds,omitempty"`
}

// Line 线路 = 用户在订阅里看到的一个节点。
// 合并了旧面板的"入站 + 路由规则":一条线路即 一个入口协议+端口 → 一个上游。
// 端口在所有入口服务器上一致,配置由 Hub 按服务器渲染下发。
type Line struct {
	Id         uint            `json:"id" gorm:"primaryKey;autoIncrement"`
	Name       string          `json:"name" gorm:"uniqueIndex"`
	Protocol   string          `json:"protocol"`          // hysteria2 | anytls | shadowsocks
	Port       int             `json:"port" gorm:"index"` // 端口只在同一台服务器上才会撞:部署范围没有交集的线路可以同端口
	UpstreamId uint            `json:"upstreamId"`        // 0 = direct
	Options    json.RawMessage `json:"options"`           // 协议入站附加参数(obfs、method、padding_scheme 等)
	// Addrs 订阅里对外公布的连接地址列表 [{server, server_port?, remark?, sni?}]。
	// 空 = 用入口节点主机 + 本线路端口(常态);非空 = 逐地址各出一条链接/代理。
	// 也是多入口的承载:每个入口一条 addr。
	Addrs json.RawMessage `json:"addrs,omitempty"`
	// NodeIds 该线路部署到哪些服务器 [1,2];空 = 全部服务器。渲染与订阅都按此过滤。
	NodeIds json.RawMessage `json:"nodeIds,omitempty"`
	// NodeFamily 双栈服务器上这条线路用哪个 IP 版本 {"服务器 id":"v4"|"v6"};没写的服务器跟随它自己的设置(Node.AddrFamily)。
	NodeFamily json.RawMessage `json:"nodeFamily,omitempty"`
	// Tls 线路 TLS 配置 {mode: cert|reality|none, reality:{private_key, public_key, short_ids, handshake_server, handshake_port}}。
	// 空 = 按协议默认(hy2/anytls/tuic/trojan 用节点证书,vless 用 reality,其余无)。
	Tls json.RawMessage `json:"tls,omitempty"`
	// Transport vless/vmess/trojan 的传输层(sing-box transport 对象:ws/grpc/httpupgrade/http);空 = TCP。
	Transport json.RawMessage `json:"transport,omitempty"`
	// RouteRules 分流规则 [{type, values, to}]:按目标分给不同出口,没命中的走 UpstreamId;空 = 不分流(见 render.RouteRule)。
	RouteRules json.RawMessage `json:"routeRules,omitempty"`
	// Forwards 中转入口 []LineForward(见 forward.go):客户端经中转连到这条线路;空 = 没有。
	Forwards json.RawMessage `json:"forwards,omitempty"`
	// NodeOpts 各个节点(这条线路在每台服务器上的直连、每个中转入口)自己的设置 {"s<服务器 id>" | "f<入口 id>": NodeOpt};空 = 都按默认。
	NodeOpts json.RawMessage `json:"nodeOpts,omitempty"`
	Enabled  bool            `json:"enabled" gorm:"default:true"`
	Sort     int             `json:"sort"`
}

// Cert 这台服务器证书库里的一张证书。各机各管各的,不随快照同步(见 runner/certstore.go)。
type Cert struct {
	Id        uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	Name      string `json:"name" gorm:"uniqueIndex"` // 域名(含 *.example.com)或 self-signed;线路按它选证书
	Source    string `json:"source"`                  // acme | selfsign | external
	CertFile  string `json:"certFile"`
	KeyFile   string `json:"keyFile"`
	Method    string `json:"method"`    // ACME 的验证方式:http | cloudflare | manual
	AutoRenew bool   `json:"autoRenew"` // 进入续期窗口后自动续期(手动 DNS 的不能)
	Staging   bool   `json:"staging"`
	CreatedAt int64  `json:"createdAt"`
	// 续期状态:每次签发 / 续期(自动的和手点的)之后写回,重启后照样在。证书页、主机代副机告警看它(见 runner/certrenew.go)。
	LastRenewAt  int64  `json:"lastRenewAt" gorm:"default:0;not null"` // 最近一次尝试的时间
	LastRenewOK  int64  `json:"lastRenewOk" gorm:"default:0;not null"` // 最近一次成功的时间
	LastRenewErr string `json:"lastRenewErr"`                          // 最近一次失败的原因;成功后清空
	RenewFails   int    `json:"renewFails" gorm:"default:0;not null"`  // 连续失败次数;成功后清零
	NextRenewAt  int64  `json:"nextRenewAt" gorm:"default:0;not null"` // 失败后退避:这之前不再自动重试;0 = 进了续期窗口就试
}

// CertBrief 一台服务器有哪张证书(副机随报告上来,存在 Node.Certs,不含私钥与路径)。
type CertBrief struct {
	Name       string   `json:"name"`
	Domains    []string `json:"domains,omitempty"`
	SelfSigned bool     `json:"selfSigned,omitempty"`
	NotAfter   int64    `json:"notAfter"`
	Default    bool     `json:"default,omitempty"` // 线路默认证书
	// Sha256 证书的 SHA-256 指纹(小写十六进制),只给自签证书报:订阅靠它让不认「允许不安全」的客户端
	// (新版 Xray 内核,链接参数 pcs)也能连。正式证书每次续期都变,不报。老版本副机没有这一项。
	Sha256 string `json:"sha256,omitempty"`
	// 以下是续期状态,老版本副机不报(全部可省):主机据此代副机告警,服务器页、线路选证书时标出续期失败。
	// 不进快照修订号(见 hub.revisionOf):续期失败一次不该把整份配置重推给所有副机。
	Source      string `json:"source,omitempty"`      // acme | selfsign | external
	Method      string `json:"method,omitempty"`      // http | cloudflare | manual
	AutoRenew   bool   `json:"autoRenew,omitempty"`   // 面板会自动续这张
	RenewBefore int64  `json:"renewBefore,omitempty"` // 到期前多少秒开始续
	RenewErr    string `json:"renewErr,omitempty"`    // 自动续期正在失败:最近一次的原因
	RenewFails  int    `json:"renewFails,omitempty"`  // 连续失败次数
	NextRenewAt int64  `json:"nextRenewAt,omitempty"` // 下次重试不早于
	InUse       bool   `json:"inUse,omitempty"`       // 线路默认、线路单独选的、面板、订阅、代理面板正用着
	// Restored 换机还原时从备份放进数据目录的副本(cert/restored/):原来续它的 certbot 等工具不在这台,没有谁续它,
	// 和手动 DNS 一样剩 30 天起提醒。老版本不认,照外部证书剩 14 天起提醒
	Restored bool `json:"restored,omitempty"`
}

// ServicePort 服务器上 m-ui 自己监听的一个端口(面板 / 订阅 / 代理面板)。
type ServicePort struct {
	Label string `json:"label"`
	Port  int    `json:"port"`
}

// Node 入口服务器。IsLocal 标记 Hub 所在机;副机通过 ApiUrl+Token 管理。
type Node struct {
	Id       uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	Name     string `json:"name" gorm:"uniqueIndex"`
	Domain   string `json:"domain"`
	ApiUrl   string `json:"apiUrl"`
	Token    string `json:"-"`
	Insecure bool   `json:"insecure"` // 副机面板用自签证书时跳过校验
	IsLocal  bool   `json:"isLocal"`
	Enabled  bool   `json:"enabled" gorm:"default:true"`
	Sort     int    `json:"sort"`
	// Addr 订阅里节点的连接地址(可填 IP);空 = 自动用该服务器探测到的公网 IP。域名仍作 SNI,绕开大陆 DNS 污染。
	Addr string `json:"addr"`
	// PublicIP 该服务器自动探测到的公网 IP(本机由 runner 写入,副机随报告上报):有 IPv4 时是 IPv4,纯 IPv6 机器是 IPv6。
	PublicIP string `json:"publicIp"`
	// PublicIP6 该服务器探测到的公网 IPv6;没有 IPv6(或副机版本旧、不上报)时为空。
	PublicIP6 string `json:"publicIp6"`
	// AddrFamily Addr 留空时订阅里用哪个探测地址:"" = IPv4(默认),"v6" = IPv6;选的那个没探测到就用另一个。
	AddrFamily string `json:"addrFamily"`
	// Ratio 流量倍率:经该服务器的流量按倍率计入用户用量(2 = 双倍扣量);0/1 = 原样。
	Ratio float64 `json:"ratio" gorm:"default:1"`
	// Group 分组名(香港 / 美国 / 专线……,随便起):服务器页按它分段、筛选,线路和用户的服务器选择器里可以整组勾。空 = 未分组。只是归类,不影响同步和订阅。
	Group string `json:"group,omitempty" gorm:"column:grp"`
	// CertFP 勾了"跳过证书校验"时记住的副机证书 SHA-256 指纹(首次连接写入),之后指纹变了就拒绝连接;空 = 还没记。
	CertFP string `json:"certFp,omitempty"`
	// Certs 这台服务器证书库的清单 []CertBrief(本机由 runner 写入,副机随报告上报)。线路编辑框与订阅的 SNI 用它。
	Certs json.RawMessage `json:"certs,omitempty"`
	// ServicePorts 这台服务器自己监听的服务端口 []ServicePort(面板 / 订阅;副机随报告上报,主机建线路时按它避让)。空 = 未知(老版本副机)。
	ServicePorts json.RawMessage `json:"servicePorts,omitempty"`
	// Suspended 这台服务器的流量额度用完 / 已到期,而且没有(或不能)把它整台停用(见 NodeQuota):服务器照常同步,
	// 但不再放行用户 —— 它渲染数据面时不下发任何用户、不开中转入口,订阅里也不发它的节点。主机每分钟判定并写入,随快照下发。
	// 老版本副机不认这个字段(照旧放行):额度到了要拦住它,只能用「自动停用」。
	Suspended bool `json:"suspended,omitempty"`
	// RealityMode / RealitySite 这台服务器上 Reality 线路的握手目标(用户 2026-11-29:不再只用大厂域名):
	//   ""     跟线路里填的(默认)
	//   "site" 用 RealitySite 这个站点 —— 多半是扫这台所在网段挑出来的邻居,SNI 指向的地址和这台在同一段
	//   "self" 偷自己:SNI 是 RealitySite(这台证书上的域名),握手转到本机只听回环的伪装站
	// 主机存、随快照发给每台:这台渲染入站、主机出订阅都按它。线路有没绑定服务器的自定义地址时不跟(见 render.RealityPerNode)。
	// 0.8.3 之前的副机不认这两项:保存时要那台答得上新接口,所以设得上的一定认。
	RealityMode string `json:"realityMode,omitempty"`
	RealitySite string `json:"realitySite,omitempty"`
	// Light 轻量副机模式:主机只下发这台机器数据面必需的裁剪快照(只含部署在本机的线路、有权连本机的用户、
	// 对应上游/限速/防火墙),不推送外部订阅缓存、Logo、代理表和无关用户;默认 false(完整副机,支持 HA 与订阅页)。
	Light bool `json:"light,omitempty"`
}

// RealitySNI 这台服务器自己的 Reality 握手域名;空 = 跟线路。
func (n Node) RealitySNI() string {
	if n.RealityMode != "site" && n.RealityMode != "self" {
		return ""
	}
	return strings.TrimSpace(n.RealitySite)
}

// Serving 这台服务器现在给不给用户用:启用着,而且没有因为额度 / 到期被停止服务。
func (n Node) Serving() bool { return n.Enabled && !n.Suspended }

// User 订阅用户。配额/流量为两台服务器聚合值,判定只在主端进行。
type User struct {
	Id          uint            `json:"id" gorm:"primaryKey;autoIncrement"`
	Enabled     bool            `json:"enabled" gorm:"default:true"`
	Name        string          `json:"name" gorm:"uniqueIndex"`
	Credentials json.RawMessage `json:"credentials,omitempty"` // 按协议存凭据,从旧库原样保留
	Volume      int64           `json:"volume"`                // 字节,0=不限
	Expiry      int64           `json:"expiry"`                // unix 秒,0=不限
	Up          int64           `json:"up"`
	Down        int64           `json:"down"`
	TotalUp     int64           `json:"totalUp"`
	TotalDown   int64           `json:"totalDown"`
	AutoReset   bool            `json:"autoReset"`
	ResetDays   int             `json:"resetDays"`
	NextReset   int64           `json:"nextReset"`
	DeviceLimit int             `json:"deviceLimit"` // 同时在线设备(源IP)上限,0=不限
	SpeedUp     int             `json:"speedUp"`     // 上行 Mbps,0=不限
	SpeedDown   int             `json:"speedDown"`   // 下行 Mbps,0=不限
	Remark      string          `json:"remark"`
	Desc        string          `json:"desc"`
	CreatedAt   int64           `json:"createdAt" gorm:"default:0;not null"`
	OnlineAt    int64           `json:"onlineAt" gorm:"default:0;not null"`
	ResellerId  uint            `json:"resellerId" gorm:"index"` // 归属代理,0=主面板直属
	SubToken    string          `json:"subToken" gorm:"index"`   // 代理建的用户用随机令牌做订阅地址(主面板用户为空,按用户名)
	ShareToken  string          `json:"shareToken" gorm:"index"` // 临时共享订阅令牌,空=未开启
	ShareCreds  json.RawMessage `json:"shareCreds,omitempty"`    // 共享地址专用凭据(与本人凭据不同,取消即失效)
	ShareAt     int64           `json:"shareAt"`                 // 令牌生成时间
	// PlanId 所属套餐:最后一次套用的,或手动归入的;0 = 不属于任何套餐。限速规则可以按它选用户(动态,以后套用的也算)。
	PlanId uint `json:"planId" gorm:"default:0;not null;index"`
	// ActivateDays 首次连接后多少天到期;0 = 不用。第一次产生流量时换算成 Expiry 并清零,在那之前 Expiry 为 0。
	ActivateDays int `json:"activateDays" gorm:"default:0;not null"`
	// DisabledReason 为什么被停用:manual(管理员 / 代理 / 外部 API 手动)、quota(超量)、expired(到期);启用时为空。
	// 自动恢复(补量、周期重置、延期)只对自动原因生效,手动停的人不会因为清了流量就复活。
	DisabledReason string `json:"disabledReason"`
}

// 停用原因。
const (
	DisabledManual  = "manual"
	DisabledQuota   = "quota"
	DisabledExpired = "expired"
)

// Reseller 代理:自带面板,能在自己额度内建用户。其用户的流量与设备数全部归到代理名下。
type Reseller struct {
	Id          uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	Name        string `json:"name" gorm:"uniqueIndex"`
	Password    string `json:"-"` // bcrypt;空=首次登录时自行设置
	TotpSecret  string `json:"-"`
	TotpEnabled bool   `json:"totpEnabled"`
	Volume      int64  `json:"volume"` // 名下用户用量之和的上限,字节,0=不限
	// 代理已用 = 名下用户的全时用量之和 + UsedCarried - UsedBase。
	// 全时用量(up+down+total_up+total_down)只增不减,所以代理自己重置/续费/周期清零都改不动额度;
	// 删用户时把它的全时用量结转到 UsedCarried,免得删号就能洗掉;只有主面板"重置流量"会抬高 UsedBase。
	UsedCarried int64 `json:"usedCarried" gorm:"default:0;not null"`
	UsedBase    int64 `json:"usedBase" gorm:"default:0;not null"`
	// ClaimBefore 空密码"首次登录设密码"的截止时间(建号/重置密码时给 24 小时);
	// 过了这个点仍未设密码就必须让主面板重新重置,否则账号会一直敞着等人认领。
	ClaimBefore int64  `json:"claimBefore"`
	Expiry      int64  `json:"expiry"`      // unix 秒,0=不限;到期后其用户一并停用
	SpeedUp     int    `json:"speedUp"`     // 带宽池(上行):名下用户合计上行速率上限,每台服务器各一份,Mbps,0=不限
	SpeedDown   int    `json:"speedDown"`   // 带宽池(下行),同上
	DeviceLimit int    `json:"deviceLimit"` // 设备池:名下用户同时在线的不同设备(源 IP)总数上限,跨服务器并集,0=不限
	UserLimit   int    `json:"userLimit"`   // 最多能建多少个用户,0=不限
	Enabled     bool   `json:"enabled" gorm:"default:true"`
	Remark      string `json:"remark"`
	CreatedAt   int64  `json:"createdAt" gorm:"default:0;not null"`
	LastLogins  string `json:"lastLogins"`
	// 代理自己的订阅落地页设置(文案留空则用主面板的;两个开关与主面板取与)
	PageEnabled bool `json:"pageEnabled" gorm:"default:true"`
	ShareOn     bool `json:"shareOn" gorm:"default:true"`
	// ProfileTitle 客户端里显示的订阅名(Profile-Title 头);留空跟随主面板
	ProfileTitle string `json:"profileTitle"`
	PageTitle    string `json:"pageTitle"`
	PageNotice   string `json:"pageNotice"`
	PageSupport  string `json:"pageSupport"`
	PageBuyURL   string `json:"pageBuyURL"` // 落地页 / 404 页上「选购订阅」按钮的地址;留空用主面板的
	// 代理自己的外部 API:在代理面板"我的账号"里开启并取令牌,接口与主面板的 v1 相同,作用域限定为该代理名下
	ApiEnabled bool   `json:"apiEnabled"`
	ApiToken   string `json:"-" gorm:"index"`
	// ApiIpAllow / ApiIpList 旧版里代理外部 API 的来源 IP 白名单(这个代理名下的全部密钥共用一份)。
	// 现在来源限制按密钥存(ApiKey.IpAllow / IpList),这两列只在升级后第一次用到时抄过去一次,留着是为了回退到旧版时照旧生效。
	ApiIpAllow bool   `json:"-"`
	ApiIpList  string `json:"-"`
	// Depleted 流量额度已用尽:主机每分钟判定并写入,随快照下发副机。为真时名下用户不下发数据面、订阅返回 404,
	// 用户行本身不改(以前是把他名下的用户全部 enabled=false,补量后又整体复活,连手动停用的一起)。
	Depleted bool `json:"depleted"`
}

// ShareSuffix 临时共享凭据在数据面里的名字后缀:sing-box 里叫 "alice#share",记账时去掉后缀归到 alice。
// 这样取消共享只断借用者的连接,本人不受影响。"#" 是用户名里禁止的字符,不会撞名。
const ShareSuffix = "#share"

// internalUserPrefix 数据面里的内部用户:不是面板用户,不计用量、不算在线(占位用户、线路作上游的专用用户)。
// "#" 是用户名里禁止的字符,不会撞名。
const internalUserPrefix = "m-ui#"

// RelayUserName 线路作上游时,上游在目标线路入站上的用户名。
func RelayUserName(upstreamID uint) string {
	return internalUserPrefix + "relay-" + strconv.FormatUint(uint64(upstreamID), 10)
}

// ResellerGroup 代理在数据面里的池名(设备池 / 带宽池按它归组)。
func ResellerGroup(id uint) string { return "r" + strconv.FormatUint(uint64(id), 10) }

// Owner 把数据面里的名字换回面板用户名(去掉共享后缀);内部用户返回空:不计用量、不算在线、不受设备数限制。
func Owner(dataPlaneName string) string {
	if len(dataPlaneName) >= len(internalUserPrefix) && dataPlaneName[:len(internalUserPrefix)] == internalUserPrefix {
		return ""
	}
	if len(dataPlaneName) > len(ShareSuffix) && dataPlaneName[len(dataPlaneName)-len(ShareSuffix):] == ShareSuffix {
		return dataPlaneName[:len(dataPlaneName)-len(ShareSuffix)]
	}
	return dataPlaneName
}

// ResellerLine 代理可用线路(主面板分配),代理只能把这些线路分给自己的用户。
type ResellerLine struct {
	ResellerId uint `json:"resellerId" gorm:"primaryKey;autoIncrement:false"`
	LineId     uint `json:"lineId" gorm:"primaryKey;autoIncrement:false"`
}

// Plan 套餐:配额/时长/设备/限速/线路的模板,用于建号、续费与批量操作。
type Plan struct {
	Id uint `json:"id" gorm:"primaryKey;autoIncrement"`
	// ResellerId 归属:0=主面板;代理只看得到也只能用自己建的套餐(名称在各自范围内唯一)
	ResellerId  uint            `json:"resellerId" gorm:"uniqueIndex:idx_plans_owner_name,priority:1;index"`
	Name        string          `json:"name" gorm:"uniqueIndex:idx_plans_owner_name,priority:2"`
	VolumeGB    float64         `json:"volumeGb"` // 0=不限;可以是小数(0.1 = 约 100 MB)
	Days        int             `json:"days"`     // 0=不限
	DeviceLimit int             `json:"deviceLimit"`
	SpeedUp     int             `json:"speedUp"`
	SpeedDown   int             `json:"speedDown"`
	AutoReset   bool            `json:"autoReset"`
	ResetDays   int             `json:"resetDays"`
	FirstUse    bool            `json:"firstUse"`            // 有时长的套餐从首次连接开始计时,而不是从套用那一刻
	LineIds     json.RawMessage `json:"lineIds,omitempty"`   // 空=不改动用户线路
	LineNodes   json.RawMessage `json:"lineNodes,omitempty"` // 线路 → 服务器范围 {"3":[1,2]};没写的线路 = 全部服务器
	LineHides   json.RawMessage `json:"lineHides,omitempty"` // 线路 → 不要的节点 {"3":["s2","f1"]}(键见 DirectKey / ForwardKey);没写的线路 = 都要
	Desc        string          `json:"desc"`
	Sort        int             `json:"sort"`
	// Price 参考价:只用于换套餐时按剩余价值折算、预览里估值,不收钱,也不给终端用户看;0 = 没填(不能折算)。
	// 后加的列:老库升级时 AutoMigrate 补上,老套餐都是 0。
	Price float64 `json:"price" gorm:"default:0;not null"`
}

// ApiCreate 外部 API 建号的幂等表(POST /users 带了 requestId / Idempotency-Key 的):同一个作用域里同一个键只建一次,
// 重试返回当时建的那个用户。只在主机上用,不进快照;随容灾的数据副本走(接任后重试照样认得)。超过 90 天的随手清掉。
type ApiCreate struct {
	// ResellerId 发起方的作用域:0 = 主面板的密钥,否则是那个代理(和 PlanOp 同一个口径)
	ResellerId uint   `json:"-" gorm:"primaryKey;autoIncrement:false"`
	RequestId  string `json:"requestId" gorm:"primaryKey"`
	ReqHash    string `json:"-"` // 规范化请求的 SHA-256:同键不同内容返回 409
	UserId     uint   `json:"userId"`
	CreatedAt  int64  `json:"createdAt"`
}

// PlanOp 一次套餐操作(续费 / 延期 / 换套餐)的记录:既是用户详情里的「套餐记录」,也是外部 API 的幂等表。
// 只在主机上,不进快照。Before / After 是变更前后的套餐状态,重放时原样返回。
type PlanOp struct {
	Id uint64 `json:"id" gorm:"primaryKey;autoIncrement"`
	// ResellerId 发起方的作用域(不是用户的归属):0 = 主面板(面板会话与主令牌共用),否则是那个代理(代理面板与代理令牌共用)。
	// 和 RequestId 组成唯一键:同一作用域里同一个幂等键只能执行一次,不同作用域互不干扰。
	ResellerId uint            `json:"-" gorm:"uniqueIndex:idx_plan_ops_req,priority:1;default:0;not null"`
	RequestId  *string         `json:"requestId,omitempty" gorm:"uniqueIndex:idx_plan_ops_req,priority:2"` // 幂等键;NULL = 调用方没给(NULL 不参与唯一)
	ReqHash    string          `json:"-"`                                                                  // 规范化请求的 SHA-256:同键不同内容返回 409
	UserId     uint            `json:"userId" gorm:"index"`
	UserName   string          `json:"userName"`
	Actor      string          `json:"actor"`
	Op         string          `json:"op"`        // renew | extend | replace | stack | prorate
	Usage      string          `json:"usage"`     // 本周期用量实际怎么处理的:keep | reset
	Direction  string          `json:"direction"` // upgrade | downgrade | same | mixed
	FromPlanId uint            `json:"fromPlanId"`
	FromPlan   string          `json:"fromPlan"` // 名字随记录存一份:套餐以后改名或删了,记录照样看得懂
	ToPlanId   uint            `json:"toPlanId"`
	ToPlan     string          `json:"toPlan"`
	Periods    int             `json:"periods"`
	Before     json.RawMessage `json:"before"`
	After      json.RawMessage `json:"after"`
	Remaining  json.RawMessage `json:"remaining,omitempty"`
	Credit     json.RawMessage `json:"credit,omitempty"`
	Warnings   json.RawMessage `json:"warnings,omitempty"`
	Remark     string          `json:"remark"`
	CreatedAt  int64           `json:"createdAt" gorm:"index"`
}

// 套餐记录的保留:一年(幂等键也只在这段时间里有效),条数再兜一道上限 —— 按作用域(主面板 / 每个代理)各算各的,
// 一个代理刷记录只会挤掉他自己最旧的,碰不到主面板和别的代理的记录与幂等键。
const (
	PlanOpKeepDays = 365
	PlanOpMaxRows  = 100000 // 每个作用域
)

// 数值上限。SQLite 的整数加法、乘法溢出时结果会变成 REAL,写进 users 表的整数列以后,整表读用户都会报错
// (面板、订阅、统计一起停),Go 里溢出则悄悄绕成负数。所以算配额、算天数的地方 —— Go 里和 SQL 里 —— 一律按这两个数
// 饱和;请求里直接给的天数超过 MaxDays 返回 400。
const (
	// MaxVolume 配额上限(字节):2^62,约 4.6 EB(4294967296 GB)。叠加、续 N 期算出来更大的按它算。
	MaxVolume = int64(1) << 62
	// MaxDays 天数上限:约 1 万年。套餐天数、重置周期、首次连接后的天数、一次加的天数都不超过它。
	MaxDays = 3650000
)

// AddDays 时间戳加 days 天:天数先封到 MaxDays,结果饱和不溢出;days ≤ 0 原样返回。
func AddDays(ts int64, days int) int64 {
	if days <= 0 {
		return ts
	}
	d := int64(CapDays(days)) * 86400
	if ts > math.MaxInt64-d {
		return math.MaxInt64
	}
	return ts + d
}

// CapDays 天数封到 [0, MaxDays]。
func CapDays(days int) int { return min(max(days, 0), MaxDays) }

// SumDays 两段天数相加(各自先封顶,和也封顶),不会溢出。
func SumDays(a, b int) int { return CapDays(CapDays(a) + CapDays(b)) }

// StartOnFirstUse 记流量的那条 UPDATE 顺带做"首次连接开始计时":等着计时的用户此刻换算成到期时间。
// 和记流量是同一条语句,不多一次写;用的是更新前的 activate_days。天数按 MaxDays 封顶,乘出来不会溢出成 REAL。
func StartOnFirstUse(update map[string]interface{}, now int64) {
	update["expiry"] = gorm.Expr("CASE WHEN activate_days > 0 THEN ? + MIN(activate_days, ?) * 86400 ELSE expiry END", now, MaxDays)
	update["activate_days"] = 0
}

// GBToBytes GB 换算成字节(1 GB = 1024³,四舍五入);超出 MaxVolume 的按上限算 —— 浮点转整数越界在不同 CPU 上
// 结果不同(amd64 上是最小的负数),不能交给它。
func GBToBytes(gb float64) int64 {
	b := math.Round(gb * (1 << 30))
	switch {
	case math.IsNaN(b):
		return 0
	case b >= float64(MaxVolume):
		return MaxVolume
	case b <= -float64(MaxVolume):
		return -MaxVolume
	}
	return int64(b)
}

// ExtNode 外部节点:一条分享链接,或一个外部订阅地址;分配给用户后聚合进该用户的订阅。
type ExtNode struct {
	Id        uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	Name      string `json:"name" gorm:"uniqueIndex"`
	Type      string `json:"type"`   // link | sub
	Value     string `json:"value"`  // 分享链接 或 订阅 URL
	Prefix    string `json:"prefix"` // 节点名前缀(可空),如 "[中转] "
	Enabled   bool   `json:"enabled" gorm:"default:true"`
	Sort      int    `json:"sort"`
	Remark    string `json:"remark"`
	LastFetch int64  `json:"lastFetch"`                  // 最近一次抓取成功的时间(内容没变也算)
	LastTry   int64  `json:"lastTry" gorm:"default:0"`   // 最近一次抓取的时间(成功失败都算;定时刷新按它和 LastFetch 中较晚的一个排期)
	LastError string `json:"lastError"`                  // 最近一次抓取的错误;成功时清空。失败时缓存保持上次成功的内容
	NodeCount int    `json:"nodeCount"`                  // 输出到用户订阅的节点数(已扣除隐藏、排除的)
	NodeTotal int    `json:"nodeTotal" gorm:"default:0"` // 解析出的节点总数
	Cache     string `json:"cache,omitempty"`            // 外部订阅抓取到的内容(主机抓取,随快照下发副机)
	// ContentSig 解析出的节点列表的指纹(ext.ContentSig):刷新后内容没变就不重写缓存,面板也据此判断展开的列表是否作废。
	ContentSig string `json:"contentSig,omitempty"`
	// FetchAgent 上次抓取成功用的客户端身份:这个身份失败时保留旧缓存,别的身份失败不算数(见 ext.Fetch)。
	FetchAgent string `json:"fetchAgent,omitempty"`
	// 输出到用户订阅前的筛选与改名。按名字记的是老数据与名字唯一的节点;按指纹(地址、端口、凭据等,见 ext.Node.Key)
	// 记的不怕刷新后改名、换顺序,同名节点只按指纹记。两者命中其一就算(细则见 ext.Filter)。
	Hidden     json.RawMessage `json:"hidden,omitempty"`          // 按名字隐藏 [名字]
	Renames    json.RawMessage `json:"renames,omitempty"`         // 按名字改名 {名字: 新名}
	HiddenKeys json.RawMessage `json:"hiddenKeys,omitempty"`      // 按指纹隐藏 {指纹: 隐藏时的名字}
	RenameKeys json.RawMessage `json:"renameKeys,omitempty"`      // 按指纹改名 {指纹: {from: 改名时的名字, to: 新名}}
	Exclude    string          `json:"exclude"`                   // 名字含这些关键词的不输出,逗号分隔(官网、到期、剩余流量这类信息节点)
	PrefsRev   int64           `json:"prefsRev" gorm:"default:0"` // 隐藏 / 改名设置的版本号:面板保存时带上,对不上说明别处改过(乐观锁)
	// NoGroup 新分给用户时默认不单独成组(只对外部订阅;默认 false = 成组)。只是新分配的初始值:订阅输出看的是每个分配自己的
	// UserExt.NoGroup,已分配的不跟着变,除非保存时选了同步给已分配的用户(见 web/ext_api.go)。
	NoGroup bool `json:"noGroup" gorm:"default:false"`
}

// UserExt 用户-外部节点 多对多。
type UserExt struct {
	UserId uint `json:"userId" gorm:"primaryKey;autoIncrement:false"`
	ExtId  uint `json:"extId" gorm:"primaryKey;autoIncrement:false"`
	// NoGroup 该订阅不单独生成 Clash 策略组(默认 false = 生成组);节点照常追加。
	NoGroup bool `json:"noGroup" gorm:"default:false"`
}

// UserLine 用户-线路 多对多。
type UserLine struct {
	UserId uint `json:"userId" gorm:"primaryKey;autoIncrement:false"`
	LineId uint `json:"lineId" gorm:"primaryKey;autoIncrement:false"`
}

// UserLineNode 把用户在某条线路上的范围收窄到具体服务器:
// 一条线路部署在 A、B 两台时,用户可以只拿 A 上的那一个入口。
// 没有任何行 = 该线路的全部服务器(老数据、以及"全选"时都是这种,以后新加的服务器自动包含)。
type UserLineNode struct {
	UserId uint `json:"userId" gorm:"primaryKey;autoIncrement:false"`
	LineId uint `json:"lineId" gorm:"primaryKey;autoIncrement:false"`
	NodeId uint `json:"nodeId" gorm:"primaryKey;autoIncrement:false"`
}

// UserLineHide 用户不要这条线路的哪个节点(Key 见 DirectKey / ForwardKey):只影响订阅里发不发,不影响能不能连 ——
// 直连和经中转进来的是同一个入站、同一份凭据,数据面分不开。没有行 = 这条线路上他能用的节点都发。
type UserLineHide struct {
	UserId uint   `json:"userId" gorm:"primaryKey;autoIncrement:false"`
	LineId uint   `json:"lineId" gorm:"primaryKey;autoIncrement:false"`
	Key    string `json:"key" gorm:"primaryKey;column:node_key"`
}

// ResellerLineNode 代理的线路授权同样可以按服务器收窄。
type ResellerLineNode struct {
	ResellerId uint `json:"resellerId" gorm:"primaryKey;autoIncrement:false"`
	LineId     uint `json:"lineId" gorm:"primaryKey;autoIncrement:false"`
	NodeId     uint `json:"nodeId" gorm:"primaryKey;autoIncrement:false"`
}

// LineRef 是接口里表达"线路 × 服务器"分配的方式:NodeIds 为空 = 该线路的全部服务器。
// Hide = 这条线路里不要的节点(键见 DirectKey / ForwardKey:某台服务器上的直连、某个中转入口),空 = 够得着的节点都要
// (以后新加的也要)。只影响订阅里发不发,见 UserLineHide。
type LineRef struct {
	LineId  uint     `json:"lineId"`
	NodeIds []uint   `json:"nodeIds,omitempty"`
	Hide    []string `json:"hide,omitempty"`
}

// Session 面板与代理面板的登录会话:以前只在内存里,每次更新 / 重启所有人都要重新登录。
// Token 存的是令牌(随机部分加凭据指纹)的 SHA-256 十六进制,不是令牌本身;Reseller 非 0 为代理会话;Pending 为代理首登待设密码。
type Session struct {
	Token    string `json:"-" gorm:"primaryKey"`
	User     string `json:"user"`
	Reseller uint   `json:"reseller" gorm:"index"`
	Pending  bool   `json:"pending"`
	Exp      int64  `json:"exp" gorm:"index"`
	// 下面几项是 0.8.3 加的(管理员页「已登录设备」):登录时的来源和浏览器、登录时间、最近一次用这个会话的时间、怎么登录的
	// (password / passkey)。升级前就登录着的会话这几项是空的。
	IP        string `json:"ip"`
	UA        string `json:"ua"`
	CreatedAt int64  `json:"createdAt"`
	SeenAt    int64  `json:"seenAt"`
	Via       string `json:"via"`
}

// AdminLogin 面板(管理员)的登录日志:成功和失败的都记。面板上不能手动删,只按设置的时间自动删(1 / 3 / 7 / 30 天或不删,
// 默认 7 天,见 web 的 adminLoginKeepDays);另外最多只留最近的 AdminLoginKeep 条。
// 失败的只在通过了限流那一关的才记(被挡在冷却期里的请求不进库),刷不满这张表。
type AdminLogin struct {
	Id   uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	At   int64  `json:"at" gorm:"index"`
	User string `json:"user"` // 登录用的用户名(失败的记输入的那个,截到 64 个字符)
	IP   string `json:"ip"`
	UA   string `json:"ua"`
	OK   bool   `json:"ok"`
	Via  string `json:"via"`  // password / passkey
	Note string `json:"note"` // 失败的原因:password(用户名或密码错)/ totp(两步验证码错)/ passkey(通行密钥没通过)
}

// AdminLoginKeep 登录日志最多留多少条(条数上限:选了「不自动删除」、或者被人用大量来源刷失败登录时,表也不会无限长)。
const AdminLoginKeep = 2000

// Passkey 管理员绑定的通行密钥(WebAuthn 凭据的公钥部分;私钥在用户的设备上,面板拿不到)。
type Passkey struct {
	Id      uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	AdminId uint   `json:"-" gorm:"index"`
	Name    string `json:"name"`
	// CredID 凭据 id(base64url);RPID 绑定时面板的域名:通行密钥只在这个域名下能用,面板换了域名要重新绑
	CredID string `json:"-" gorm:"uniqueIndex"`
	RPID   string `json:"rpId"`
	// PublicKey 公钥(PKIX DER);Alg COSE 算法编号;SignCount 上次的签名计数(同步型密钥一直是 0)
	PublicKey  []byte `json:"-"`
	Alg        int    `json:"-"`
	SignCount  uint32 `json:"-"`
	Synced     bool   `json:"synced"`
	CreatedAt  int64  `json:"createdAt"`
	LastUsedAt int64  `json:"lastUsedAt"`
	LastUsedIP string `json:"lastUsedIp"`
}

// Rule 限速规则:时段(schedule)或突发(burst)。主机每 10 秒判定,命中时给目标用户写一条 LimitState。
// 目标可叠加:全部用户 / 指定用户 / 指定代理名下的全部用户 / 指定套餐的用户(后两种是动态的,以后才归入的也算)。
type Rule struct {
	Id          uint            `json:"id" gorm:"primaryKey;autoIncrement"`
	ResellerId  uint            `json:"resellerId" gorm:"index"` // 归属:0 = 主面板(预留给代理面板自建规则)
	Name        string          `json:"name"`
	Enabled     bool            `json:"enabled"`
	Kind        string          `json:"kind"` // schedule | burst
	AllUsers    bool            `json:"allUsers"`
	UserIds     json.RawMessage `json:"userIds,omitempty"`
	ResellerIds json.RawMessage `json:"resellerIds,omitempty"`
	PlanIds     json.RawMessage `json:"planIds,omitempty"` // 指定套餐的用户(动态,以后套用这个套餐的也算)
	// 时段(面板时区):Days "1,2,5"(1 = 周一,空 = 每天);Start / End "HH:MM",结束早于开始 = 跨午夜,相等 = 全天
	Days  string `json:"days"`
	Start string `json:"start"`
	End   string `json:"end"`
	// 突发:最近 WindowMin 分钟内上下行合计达到 ThresholdBytes → 限速 PenaltyMin 分钟,到期自动解除,再达到再限
	WindowMin      int   `json:"windowMin"`
	ThresholdBytes int64 `json:"thresholdBytes"`
	PenaltyMin     int   `json:"penaltyMin"`
	// 限到多少 Mbps:0 = 该方向不改
	UpMbps   int `json:"upMbps"`
	DownMbps int `json:"downMbps"`
	// TightenOnly 界面叫「不超过用户自己的限速」:结果不会高于用户自己的限速;关掉后规则值直接覆盖(可用于放宽)
	TightenOnly bool `json:"tightenOnly"`
	// SkipLineIds 这条规则忽略的线路 [3,7](界面上「忽略部分线路」勾选的;空 = 不忽略,默认):
	// 走这些线路的连接不受这条规则限速;突发规则也不把这些线路上的流量计入用量(见 rules.LineUsage)。
	SkipLineIds json.RawMessage `json:"skipLineIds,omitempty"`
	Remark      string          `json:"remark"`
	Sort        int             `json:"sort"`
	CreatedAt   int64           `json:"createdAt"`
}

// LimitState 一条生效中的规则限速:主机写、随快照下发副机,主副机计算限速时叠加到用户自己的限速上。
// Until 为 0 = 时段规则(随窗口结束删除);突发规则到期即失效,副机据此在主机失联时也能自行放开。
// SkipLineIds 抄自规则:走这些线路的连接不受这一条状态的限速(老副机不认这个字段,照旧整条生效)。
type LimitState struct {
	Id          uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	RuleId      uint   `json:"ruleId" gorm:"uniqueIndex:idx_limit_rule_user,priority:1"`
	UserId      uint   `json:"userId" gorm:"uniqueIndex:idx_limit_rule_user,priority:2;index"`
	UserName    string `json:"userName"`
	RuleName    string `json:"ruleName"`
	UpMbps      int    `json:"upMbps"`
	DownMbps    int    `json:"downMbps"`
	TightenOnly bool   `json:"tightenOnly"`
	Since       int64  `json:"since"`
	Until       int64  `json:"until"`
	Reason      string `json:"reason"` // 触发原因,如 "10 分钟内 1.2 GB" / "时段 19:00 到 23:00"
	// SkipLineIds 这条状态不管的线路(抄自规则的 SkipLineIds;空 = 所有线路都限)
	SkipLineIds json.RawMessage `json:"skipLineIds,omitempty"`
}

// SubLog 订阅访问日志。
type SubLog struct {
	Id     uint64 `json:"id" gorm:"primaryKey;autoIncrement"`
	Ts     int64  `json:"ts" gorm:"index"`
	User   string `json:"user" gorm:"index"`
	Ip     string `json:"ip"`
	Ua     string `json:"ua"`
	Format string `json:"format"` // link | clash
	Status int    `json:"status"`
}

// Stats 流量时序(bucket 聚合,四元唯一键+累加合并模型,天然支持多机合并)。
type Stats struct {
	Id        uint64 `json:"id" gorm:"primaryKey;autoIncrement"`
	DateTime  int64  `json:"dateTime" gorm:"uniqueIndex:idx_stats_bucket,priority:3"`
	Resource  string `json:"resource" gorm:"uniqueIndex:idx_stats_bucket,priority:1"` // line | upstream | user
	Tag       string `json:"tag" gorm:"uniqueIndex:idx_stats_bucket,priority:2"`
	Direction bool   `json:"direction" gorm:"uniqueIndex:idx_stats_bucket,priority:4"`
	Traffic   int64  `json:"traffic"`
}

// TrafficCursor 主端:对某副机某用户已计入聚合的单调计数快照。
// 副机计数器比游标小时分两种:主机上同名用户删了又建(副机那本也从头记了)按回绕从 0 计;
// 同一个用户的计数变小是副机账本回退(断电丢了最近几笔提交、虚机快照回滚),游标对齐、这一次不计。
// 两者靠游标记下的用户 id 与建号时间区分(老游标为 0 = 不知道,按回退处理,不会整段重算;
// 建号时间记 -1 表示并账那一刻主机上没有这个用户)。新版副机报了账本主人(AgentCounter.UserId)时记的是账本主人:
// 主人对不上就是删了又建后新开的一本,从 0 计,不看计数大小;LedgerId 记副机那本账的代号,主人一样、代号不一样
// 也是新开的一本(账本被整本清掉后同一个人从 0 重开:改名后再改回)。PrevLedgerId 记换下去的上一本的代号:
// 副机的库回滚到重开之前(虚机快照)报回上一本时按账本回退处理,不当成又重开了一本。
//
// 主人、代号这些都是本版主机连同计数一起写的,写时把计数抄进 StampUp / StampDown。老版本主机(0.7.16:升级之前、
// 回滚期间)只认 up / down 两列:插入的新游标这些列都是 0,已有的只改计数、别的原样留着 —— 那时副机那本可能已经换了。
// 计数和抄本对不上就是老主机动过,主人、代号都不能信(见 hub.cursorTrusted)。
// PrevLedgerId2..4 比 PrevLedgerId 更早换下去的几本的代号(越往后越早):同一个人的账本重开过不止一次,
// 副机的库回滚到更早那本时也认得出是账本回退。
// Cleared:老副机确认应用了没有这个名字的快照(停用推的空用户表,或者改名、删除之后),这本账已经被它清掉,
// 之后拉到的报告是从 0 重开的那本,不是账本回退;ClearedAt 是打标记时取的序号(主机给清账标记和拉报告发的同一个严格递增的号,
// 见 hub.Hub.ledgerSeq;不是时刻 —— 时钟会往回拨,换主机后新主机的钟也可能比原主机慢):拉取序号比它小的报告是清账之前
// 就在路上的,按增量计、不消耗标记。这个游标按清账之后的报告写一次就清掉。0 = 老格式的标记,只认计数变小。
type TrafficCursor struct {
	NodeId        uint   `json:"nodeId" gorm:"primaryKey;autoIncrement:false"`
	UserName      string `json:"userName" gorm:"primaryKey"`
	Up            int64  `json:"up"`
	Down          int64  `json:"down"`
	UserId        uint   `json:"userId" gorm:"default:0;not null"`
	UserCreatedAt int64  `json:"userCreatedAt" gorm:"default:0;not null"`
	LedgerId      int64  `json:"ledgerId" gorm:"default:0;not null"`
	PrevLedgerId  int64  `json:"prevLedgerId" gorm:"default:0;not null"`
	PrevLedgerId2 int64  `json:"prevLedgerId2" gorm:"default:0;not null"`
	PrevLedgerId3 int64  `json:"prevLedgerId3" gorm:"default:0;not null"`
	PrevLedgerId4 int64  `json:"prevLedgerId4" gorm:"default:0;not null"`
	StampUp       int64  `json:"stampUp" gorm:"default:0;not null"`
	StampDown     int64  `json:"stampDown" gorm:"default:0;not null"`
	Cleared       bool   `json:"cleared" gorm:"default:false;not null"`
	ClearedAt     int64  `json:"clearedAt" gorm:"default:0;not null"`
	// 账本里「走了单独设倍率的节点」那四个附带数(见 AgentCounter)上次并到哪了;和 Up / Down 一起对齐
	OUp   int64 `json:"oUp" gorm:"default:0;not null"`
	ODown int64 `json:"oDown" gorm:"default:0;not null"`
	XUp   int64 `json:"xUp" gorm:"default:0;not null"`
	XDown int64 `json:"xDown" gorm:"default:0;not null"`
}

// AgentCounter 副机端:本机每用户只增不减的流量账本(不直接写 User 表,避免与主端下发冲突)。
// UserId / UserCreatedAt 记这本账是哪个用户的(主机同步下来的 id 与建号时间):同名用户删了又建是另一本账,
// 主机据此从 0 计,不靠"计数比游标小"去猜。都是 0 = 不知道(升级前就有的账本、或者老版本副机),主机按老办法处理;
// id 为 0、建号时间为 OwnerAbsent = 记账时本机已经没有这个用户。
// LedgerId 这本账的代号:新开一本(插入新行、换了主人换一本)时随机取一个,同一本累加时不变。账本被整本清掉后
// 同一个主人从 0 重开(改名后再改回)主人还是那个人,靠代号认出是另一本。0 = 没有代号(升级前的账本),主机只看主人。
//
// OUp / ODown / XUp / XDown 是「走了单独设倍率的节点」(NodeOpt.Ratio)的那部分流量:O = 这部分的原始字节(已经含在 Up / Down 里),
// X = 这部分按各自节点的倍率乘好的字节。主机并账:计费 = (Up 的增量 − O 的增量) × 服务器倍率 + X 的增量(见 hub.chargeOf)。
// 和 Up / Down 是同一本账:一起累加、换一本时一起从头。没有节点单独设倍率时一直是 0;老版本不报(= 0),算法退化成全按服务器倍率。
type AgentCounter struct {
	UserName      string `json:"userName" gorm:"primaryKey"`
	Up            int64  `json:"up"`
	Down          int64  `json:"down"`
	UserId        uint   `json:"userId,omitempty" gorm:"default:0;not null"`
	UserCreatedAt int64  `json:"userCreatedAt,omitempty" gorm:"default:0;not null"`
	LedgerId      int64  `json:"ledgerId,omitempty" gorm:"default:0;not null"`
	OUp           int64  `json:"oUp,omitempty" gorm:"default:0;not null"`
	ODown         int64  `json:"oDown,omitempty" gorm:"default:0;not null"`
	XUp           int64  `json:"xUp,omitempty" gorm:"default:0;not null"`
	XDown         int64  `json:"xDown,omitempty" gorm:"default:0;not null"`
}

// NodeDecommission 停用 / 删除副机时还没送到的下线推送(一份空用户表):主机每轮重试,直到那台确认。
// 删掉的副机在 nodes 表里已经没有了,所以地址、令牌、证书指纹和要推的那份快照都记在这里;令牌不出接口。
type NodeDecommission struct {
	NodeId    uint   `json:"nodeId" gorm:"primaryKey;autoIncrement:false"`
	Name      string `json:"name"`
	ApiUrl    string `json:"-"`
	Token     string `json:"-"`
	Insecure  bool   `json:"-"`
	CertFP    string `json:"-"`
	Revision  string `json:"revision"`
	Snapshot  []byte `json:"-"` // 要推的快照(JSON),selfNodeId 已经是这台
	CreatedAt int64  `json:"createdAt"`
	Attempts  int    `json:"attempts"`
	LastTry   int64  `json:"lastTry"`
	LastError string `json:"lastError"`
}

// PageLogo 落地页 logo:ResellerId 0 = 主面板,> 0 = 那个代理(他名下用户的落地页用它);每个归属最多一张。
// 存在库里而不是文件:随 VACUUM INTO 进备份,随快照下发副机(副机的订阅口也出落地页)。
// 只存 PNG / JPEG / GIF(服务端解码校验过);SVG 在浏览器里先转成 PNG 再传,服务端从不存、也从不输出用户的 SVG。
type PageLogo struct {
	Id         uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	ResellerId uint   `json:"resellerId" gorm:"uniqueIndex;not null"` // 不加 default:0:带默认值的零值列 gorm 建行时会省略,0 号(主面板)这一行就靠库的默认值了
	Mime       string `json:"mime"`                                   // image/png | image/jpeg | image/gif
	Data       []byte `json:"data"`                                   // 图片原样字节,≤ 64 KB
	Sum        string `json:"sum"`                                    // sha256 前 8 字节的十六进制:落地页地址里的版本号、ETag
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	UpdatedAt  int64  `json:"updatedAt"`
}

// Change 审计日志。
type Change struct {
	Id       uint64          `json:"id" gorm:"primaryKey;autoIncrement"`
	DateTime int64           `json:"dateTime"`
	Actor    string          `json:"actor"`
	Key      string          `json:"key"`
	Action   string          `json:"action"`
	Obj      json.RawMessage `json:"obj"`
}

// 定时任务写审计时用的执行者名(jobs 的流量重置 / 用尽停用、规则引擎)。概况「最近操作」的「人工」档按这份名单排除。
const (
	ActorResetJob   = "ResetJob"
	ActorDepleteJob = "DepleteJob"
	ActorRuleJob    = "RuleJob"
)

// JobActors 全部定时任务执行者名(新加任务时一并加进来)。
var JobActors = []string{ActorResetJob, ActorDepleteJob, ActorRuleJob, ActorFollowJob, ActorGuardJob, ActorQuotaJob}

// ActorQuotaJob 服务器流量额度的判定(用完 / 到期后停用或停止服务、重置或续期后恢复,见 web/node_quota.go)。
const ActorQuotaJob = "QuotaJob"

// 另两个自动执行者:外部节点上游跟随(web/upstream_follow.go)、防火墙自动拉黑(guard 包)。
const (
	ActorFollowJob = "FollowJob"
	ActorGuardJob  = "GuardJob"
)

// All 供 AutoMigrate 使用。
// ReachCheck 一次大陆连通检测(每台服务器只留最近几十条)。Detail 是完整结果的 JSON,界面展开明细时用。
type ReachCheck struct {
	Id      uint   `json:"id" gorm:"primaryKey;autoIncrement"`
	NodeId  uint   `json:"nodeId" gorm:"index"`
	At      int64  `json:"at"`
	Verdict string `json:"verdict"`
	Auto    bool   `json:"auto"`
	Detail  string `json:"detail"`
}

func All() []interface{} {
	return []interface{}{
		&Setting{}, &Admin{}, &Upstream{}, &Line{}, &Node{}, &User{}, &UserLine{}, &UserLineNode{}, &UserLineHide{}, &Plan{}, &ExtNode{}, &UserExt{},
		&Reseller{}, &ResellerLine{}, &ResellerLineNode{},
		&SubLog{}, &Stats{}, &TrafficCursor{}, &AgentCounter{}, &Change{}, &Session{}, &Rule{}, &LimitState{},
		&ReachCheck{}, &Cert{}, &NodeDecommission{}, &PlanOp{}, &ApiCreate{}, &PageLogo{}, &ApiKey{},
		&FwRule{}, &FwBan{}, &FwAllow{}, &UpstreamSource{}, &RewardCounter{},
		&LocalTotal{}, &NodeQuota{}, &ApiKeyLog{},
		&AdminLogin{}, &Passkey{},
	}
}

// ApiKey 外部 API 的密钥:主面板(ResellerId 0)或某个代理名下各一张列表,每把单独起名、勾权限、限来源 IP。
// 密钥只在主机上生效(不进快照);主机容灾的副本带着这张表,接任后照常可用。
//
// 升级前就有的那一把令牌(设置 apiToken / 代理的 ApiToken)是其中 IsDefault 的一行:令牌仍存在原处、认它也只看原处
// (升级不用改对接程序,回退到旧版本也照样能用),这一行只存它的名字、权限、启停与来源限制,Token 是随机占位串。
type ApiKey struct {
	Id         uint   `json:"id" gorm:"primaryKey"`
	ResellerId uint   `json:"resellerId" gorm:"index"`
	Name       string `json:"name"`
	Token      string `json:"token" gorm:"uniqueIndex"`
	Perms      string `json:"perms"` // 逗号分隔的权限名,见 web 包的 apiPerms
	Enabled    bool   `json:"enabled"`
	CreatedAt  int64  `json:"createdAt"`
	LastUsedAt int64  `json:"lastUsedAt"`
	LastUsedIP string `json:"lastUsedIp"`
	IsDefault  bool   `json:"isDefault"`
	// IpAllow 限不限来源;IpList 允许的来源 IP / 网段(逗号分隔,见 web 包的 parseIPList)。
	IpAllow bool   `json:"ipAllow"`
	IpList  string `json:"ipList"`
	// LogOff 不记这把密钥的调用日志(默认记);LogDays 调用日志留几天,到期自动删(0 = 默认 APILogDefaultDays)。见 ApiKeyLog
	LogOff  bool `json:"logOff" gorm:"default:false"`
	LogDays int  `json:"logDays" gorm:"default:0"`
}

// 调用日志的保留:每把密钥自己选几天(这几档),没选过按默认;不管选几天,每把最多留 APILogMaxRows 条(高频调用的对接程序不能把库撑大)。
const (
	APILogDefaultDays = 7
	APILogMaxRows     = 20000
)

// APILogDayChoices 能选的保留天数。
var APILogDayChoices = []int{1, 7, 30, 90}

// APILogDays 这把密钥的日志实际留几天。
func APILogDays(days int) int {
	for _, d := range APILogDayChoices {
		if d == days {
			return d
		}
	}
	return APILogDefaultDays
}

// ApiKeyLog 外部 API 的一次调用(用户 11-22:密钥那一行点「日志」看调用记录,白话版看得懂,悬停看具体执行的指令;代理面板也一样)。
// Action / Target 给界面拼成大白话(「新建用户 alice」),Method / Path / Query / Body 是悬停时显示的原始请求
// (Query、Body 里订阅地址、令牌之类的值打码,见 web 包的 apiLogQuery / apiLogBody);Status 是返回的 HTTP 状态,Err 是失败时的原因。
// 只记在本机,不进主从同步的快照、也不进给备用的容灾副本;按密钥的 LogDays 自动删、每把最多 APILogMaxRows 条(jobs 的清理),删密钥时一起删。
type ApiKeyLog struct {
	Id     uint   `json:"id" gorm:"primaryKey"`
	KeyId  uint   `json:"keyId" gorm:"index:idx_api_key_logs_key,priority:1"`
	At     int64  `json:"at" gorm:"index:idx_api_key_logs_key,priority:2"`
	IP     string `json:"ip"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	Status int    `json:"status"`
	Ms     int    `json:"ms"`
	Action string `json:"action"`
	Target string `json:"target"`
	Err    string `json:"err"`
}
