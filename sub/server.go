package sub

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/Maoyangui/m-ui/acme"
	"github.com/Maoyangui/m-ui/camo"
	"github.com/Maoyangui/m-ui/certutil"
	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/ext"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/render"
	"github.com/Maoyangui/m-ui/safe"
	"github.com/Maoyangui/m-ui/util/slowreq"

	"gorm.io/gorm"
)

// Server 对外提供订阅:GET <subPath><用户名>[?format=clash]
type Server struct {
	db       *gorm.DB
	httpSrv  *http.Server
	listener net.Listener
	// Guard 应用层黑名单(可为 nil,见 guard 包):名单里的来源直接断开连接;SubMiss / SubOK 是给自动拉黑计数用的
	// (自动拉黑默认关着:关着时这两个什么都不做)。
	Guard interface {
		Blocked(ip string) bool
		SubMiss(ip, token string)
		SubOK(ip string)
	}
	// OnShareChange 生成/取消临时共享后调用:热更新数据面用户;
	// kick 为真表示有旧凭据被作废(取消,或在已有共享上重新生成),需要断开该用户现有连接。
	OnShareChange func(user string, kick bool)

	// 订阅端口对公网开放,又不需要登录:按来源 IP 做令牌桶限速(setting subRateLimit,每分钟次数,默认 120,0 = 不限),
	// 超出直接 429;地址对不上任何人的请求(扫描、猜用户名)按 IP 聚合,每 10 分钟落一行,而不是每个 404 写一行日志。
	guardMu  sync.Mutex
	buckets  map[string]*ipBucket
	misses   map[string]*missAgg
	stopOnce sync.Once
	stop     chan struct{}

	// 访问日志先进内存,每几秒一批落库(见 log):以前每个订阅请求同步写一行,高峰时每个请求都去抢写锁、
	// 占着连接池里的一条连接,写锁紧张时一等 10 秒(审计 I4)
	logMu   sync.Mutex
	logBuf  []model.SubLog
	logDrop int
	logKick chan struct{}

	// TLS 登记订阅端口用的证书加载器(runner 的 Watch):证书读不出来、正用临时自签证书顶着时,面板顶部据此提示;
	// 临时证书存在它的 TempDir 里、重启沿用。nil 不登记,临时证书只在内存里。
	TLS *certutil.Watch

	// WriteGate 订阅页的写请求(生成 / 取消临时共享)先过它:设为主机冻结写操作时 ok=false(回 503 和 msg);
	// 否则登记在途,做完调 done。nil = 不管。
	WriteGate func() (done func(), ok bool, msg string)
}

// 订阅访问日志的缓冲:满 logFlushAt 条提前落一批,最多攒 logBufMax 条(落库一直失败时再多的就丢掉、只计数)。
const (
	logFlushEvery = 3 * time.Second
	logFlushAt    = 2000
	logBufMax     = 20000
	logBatch      = 500 // 每条 INSERT 的行数:SQLite 一条语句最多 32766 个变量
)

type ipBucket struct {
	lim  *rate.Limiter
	seen int64
}

type missAgg struct {
	n           int
	first, last int64
	sample      string // 最近一次请求的地址段,方便看出是在猜什么
}

// DefaultRateLimit 每 IP 每分钟允许的订阅请求数(落地页一次打开约 6 个请求)。
const DefaultRateLimit = 120

func NewServer(db *gorm.DB) *Server {
	return &Server{db: db}
}

// allow 该来源 IP 这一次请求是否放行。限速看的是 TCP 对端地址而不是 X-Forwarded-For:后者谁都能写。
func (s *Server) allow(ip string) bool {
	perMin := s.settingInt("subRateLimit", DefaultRateLimit)
	if perMin <= 0 || ip == "" {
		return true
	}
	ip = model.IPKey(ip) // IPv6 按 /64:一个 /64 里的地址随便换,按单个地址限流等于没限
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if s.buckets == nil {
		s.buckets = map[string]*ipBucket{}
	}
	b := s.buckets[ip]
	if b == nil || int(b.lim.Burst()) != perMin {
		b = &ipBucket{lim: rate.NewLimiter(rate.Limit(float64(perMin)/60), perMin)}
		s.buckets[ip] = b
	}
	b.seen = time.Now().Unix()
	return b.lim.Allow()
}

// noteMiss 记一次"地址对不上":先聚合,housekeeping 定期落库。
func (s *Server) noteMiss(ip, key string) {
	now := time.Now().Unix()
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if s.misses == nil {
		s.misses = map[string]*missAgg{}
	}
	m := s.misses[ip]
	if m == nil {
		m = &missAgg{first: now}
		s.misses[ip] = m
	}
	m.n++
	m.last = now
	m.sample = truncate(key, 60)
}

// flushMisses 把聚合好的 404 一 IP 一行写进订阅日志(format=miss,user=-),并清掉闲置的限速桶。
func (s *Server) flushMisses() {
	now := time.Now().Unix()
	s.guardMu.Lock()
	rows := make([]model.SubLog, 0, len(s.misses))
	for ip, m := range s.misses {
		rows = append(rows, model.SubLog{Ts: m.last, User: "-", Ip: ip, Format: "miss", Status: 404,
			Ua: fmt.Sprintf("404 ×%d(%s 内,最近 %s)", m.n, spanText(m.last-m.first), m.sample)})
	}
	s.misses = map[string]*missAgg{}
	for ip, b := range s.buckets {
		if now-b.seen > 600 {
			delete(s.buckets, ip)
		}
	}
	s.guardMu.Unlock()
	if len(rows) > 0 {
		// 分批:被扫描时一个周期几千个来源 IP,一条 INSERT 写完会超过 SQLite 的变量上限,整批日志丢掉(审计 I4)
		if err := s.db.CreateInBatches(&rows, logBatch).Error; err != nil {
			logger.Warning("写订阅日志失败: ", err)
		}
	}
}

// flushLogs 把缓冲里的访问日志落库。失败的放回缓冲(超出上限的丢掉),下一轮再试。
func (s *Server) flushLogs() {
	s.logMu.Lock()
	rows, dropped := s.logBuf, s.logDrop
	s.logBuf, s.logDrop = nil, 0
	s.logMu.Unlock()
	if dropped > 0 {
		logger.Warning("订阅访问日志积压太多,丢掉了 ", dropped, " 条")
	}
	if len(rows) == 0 {
		return
	}
	if err := s.db.CreateInBatches(&rows, logBatch).Error; err != nil {
		logger.Warning("写订阅日志失败: ", err)
		s.logMu.Lock()
		rows = append(rows, s.logBuf...)
		if extra := len(rows) - logBufMax; extra > 0 {
			rows, s.logDrop = rows[extra:], s.logDrop+extra
		}
		for i := range rows {
			rows[i].Id = 0 // 失败的那批可能已经分到了自增 id
		}
		s.logBuf = rows
		s.logMu.Unlock()
	}
}

func spanText(sec int64) string {
	if sec < 60 {
		return fmt.Sprintf("%d 秒", sec)
	}
	return fmt.Sprintf("%d 分钟", sec/60)
}

// housekeeping 每 10 分钟落一次聚合的 404 并清闲置桶,每几秒落一批访问日志;Stop 时再各落最后一次。
func (s *Server) housekeeping() {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	logs := time.NewTicker(logFlushEvery)
	defer logs.Stop()
	// 每一轮各自兜住:订阅服务和数据面在同一个进程里,落日志这种杂活出错不能把进程带走
	for {
		select {
		case <-t.C:
			safe.Do("订阅日志落库", s.flushMisses)
		case <-logs.C:
			safe.Do("订阅日志落库", s.flushLogs)
		case <-s.logKicks():
			safe.Do("订阅日志落库", s.flushLogs)
		case <-s.stop:
			safe.Do("订阅日志落库", func() { s.flushMisses(); s.flushLogs() })
			return
		}
	}
}

func (s *Server) logKicks() chan struct{} {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if s.logKick == nil {
		s.logKick = make(chan struct{}, 1)
	}
	return s.logKick
}

func (s *Server) setting(key string) string {
	var v string
	s.db.Raw("SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	return v
}

func (s *Server) settingBool(key string) bool {
	return strings.EqualFold(s.setting(key), "true")
}

func (s *Server) settingInt(key string, def int) int {
	v, err := strconv.Atoi(s.setting(key))
	if err != nil {
		return def
	}
	return v
}

// options 每次请求时读取,便于面板改设置后即时生效。
func (s *Server) options() Options {
	insecure := s.insecure()
	mode := strings.ToLower(strings.TrimSpace(s.setting("subInsecure")))
	fixed := mode == "true" || mode == "false"
	entries := EntriesFromNodes(s.db, s.setting("webDomain"), s.setting("publicIp"), s.setting("publicIp6"), !strings.EqualFold(s.setting("subServerAddr"), "domain"))
	for i := range entries {
		entries[i].Insecure, entries[i].InsecureFixed = insecure, fixed
		// 自动模式:知道这台服务器的默认证书,就按它自己的判断(主机是正式证书、副机是自签时,以前副机的节点连不上)
		if b, ok := defaultCertOf(entries[i].Certs); ok && !fixed {
			entries[i].Insecure = b.SelfSigned
		}
	}
	return Options{
		ProfileTitle: pick(s.setting("subProfileTitle"), s.setting("subPageTitle")),
		UpdateHours:  s.settingInt("subUpdates", 12),
		Encode:       s.settingBool("subEncode"),
		ShowNotice:   s.settingBool("subShowNotice"),
		ClashTmpl:    s.setting("subClashExt"),
		// 默认 Proxy/Auto 策略组:默认开,没设过(空值)也开,只有明写 false 才关(判法同 supportOnline)。
		ClashDefaultGroups: !strings.EqualFold(s.setting("subClashDefaultGroups"), "false"),
		ClashExtGroupType:  s.setting("subClashExtGroupType"),
		SingBoxTmpl:        s.setting("subSingboxExt"),
		Entries:            entries,
		Insecure:           insecure,
		TZ:                 s.setting("timezone"),
		Share:              s.shareSelfService(),
	}
}

// insecure 决定订阅是否带"允许不安全":设置 subInsecure=true/false 强制;auto(默认)按数据面证书是否自签判断。
func (s *Server) insecure() bool {
	switch strings.ToLower(strings.TrimSpace(s.setting("subInsecure"))) {
	case "true":
		return true
	case "false":
		return false
	}
	return CertIsSelfSigned(s.setting("certFile"), s.setting("webCertFile"))
}

// externalFor 取用户被分配的外部节点:单条链接直接用,外部订阅用主机抓取的缓存解析。
// Clash 里成不成组:分享链接只有一个节点,不成组;外部订阅看分配上的「单独成组」开关(ue.no_group,默认成组)。
// 外部订阅自己也有一列 no_group(新分配的默认值,见 model.ExtNode.NoGroup),订阅输出不看它:分配上的那一列起别名
// ue_no_group 单独取。以前两列同名都叫 no_group,靠「后一列盖前一列」才碰巧读到分配上的(审查后修正 F8-01)。
func (s *Server) externalFor(userID uint) []ExtItem {
	type extRow struct {
		model.ExtNode
		UeNoGroup bool `gorm:"column:ue_no_group"`
	}
	var rows []extRow
	s.db.Raw(`SELECT e.*, ue.no_group AS ue_no_group FROM ext_nodes e JOIN user_exts ue ON ue.ext_id = e.id
		WHERE ue.user_id = ? AND e.enabled = 1 ORDER BY e.sort, e.id`, userID).Scan(&rows)
	out := make([]ExtItem, 0, len(rows))
	for _, r := range rows {
		it := ext.Output(r.ExtNode) // 筛选、改名、前缀:链接侧与 Clash 侧按同一个名字和指纹判定
		if len(it.Nodes) == 0 {
			continue
		}
		out = append(out, ExtItem{Name: r.Name, Links: it.Links(), Clash: it.Clash(), NoGroup: r.UeNoGroup || r.Type == "link"})
	}
	return out
}

// sniFor 域名作 SNI;纯 IP 入口不发 SNI(自签 IP 证书场景)。
func sniFor(host string) string {
	if net.ParseIP(host) != nil {
		return ""
	}
	return host
}

// CertIsSelfSigned 读取数据面证书(certFile,回落 webCertFile)判断是否自签。
func CertIsSelfSigned(certFile, fallback string) bool {
	path := certFile
	if path == "" {
		path = fallback
	}
	if path == "" {
		return false
	}
	info := acme.Info(path)
	return info.Exists && info.SelfSigned
}

// EntriesFromNodes 由入口服务器表生成订阅入口。
//
// 连接地址:preferIP 时用 节点 Addr → 该服务器探测到的公网 IP(按节点的地址族选项,默认 IPv4)→ 域名
// (大陆 DNS 污染下客户端按域名解析会失败,直接给 IP 最稳),SNI 仍用域名保证 TLS 正常;否则用域名。
// 多入口时每条线路按入口各出一个节点并加 "-名称" 后缀;倍率不为 1 时再加 " x2" 之类标记。
func EntriesFromNodes(db *gorm.DB, webDomain, localPublicIP, localPublicIP6 string, preferIP bool) []Entry {
	var nodes []model.Node
	// 停用的、流量额度用完 / 到期被停止服务的(model.Node.Suspended)都不出节点:连上去也没人接。
	// 经它的中转入口、转给它的中转入口按这张表找服务器,跟着一起不出(见 forwardAddrs)
	db.Where("enabled = ? AND COALESCE(suspended, 0) = 0", true).Order("sort asc, id asc").Find(&nodes)
	var out []Entry
	for _, n := range nodes {
		domain := strings.TrimSpace(n.Domain)
		if domain == "" && n.IsLocal {
			domain = webDomain
		}
		pub, pub6 := n.PublicIP, n.PublicIP6
		if n.IsLocal {
			pub, pub6 = localPublicIP, localPublicIP6
		}
		ip := model.BareHost(n.Addr)
		if ip == "" {
			ip, _ = model.AutoIP(pub, pub6, n.AddrFamily)
		}
		host := domain
		if preferIP && ip != "" {
			host = ip
		}
		if host == "" {
			continue
		}
		e := Entry{Name: n.Name, Host: host, SNI: sniFor(domain), NodeId: n.Id, Ratio: n.Ratio, Suffix: "-" + n.Name, Certs: certsOf(n), RealitySNI: n.RealitySNI()}
		e.IP4, e.IP6 = model.FamilyIPs(n.Addr, pub, pub6)
		out = append(out, e)
	}
	if len(out) == 0 {
		host := webDomain
		if preferIP && localPublicIP != "" {
			host = localPublicIP
		}
		return []Entry{{Host: host, SNI: sniFor(webDomain)}}
	}
	for i := range out {
		if len(out) == 1 {
			out[i].Suffix = ""
		}
		if out[i].Ratio > 0 && out[i].Ratio != 1 {
			out[i].Suffix += " x" + strconv.FormatFloat(out[i].Ratio, 'f', -1, 64)
		}
	}
	return out
}

// certsOf 解出服务器记录里的证书清单。
func certsOf(n model.Node) map[string]model.CertBrief {
	if len(n.Certs) == 0 {
		return nil
	}
	var list []model.CertBrief
	if json.Unmarshal(n.Certs, &list) != nil || len(list) == 0 {
		return nil
	}
	out := make(map[string]model.CertBrief, len(list))
	for _, b := range list {
		out[b.Name] = b
	}
	return out
}

// currentPath 当前订阅路径(设置 subPath,规整为 /xxx/);每个请求读取,改路径保存即生效。
func (s *Server) currentPath() string {
	p := strings.Trim(strings.TrimSpace(s.setting("subPath")), "\"'")
	if strings.TrimSpace(p) == "" {
		p = "/sub/"
	}
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func (s *Server) Start() error {
	subPath := s.currentPath()

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handle())

	listen := s.setting("subListen")
	if listen == "" {
		listen = "0.0.0.0"
	}
	port := s.settingInt("subPort", 2056)
	addr := net.JoinHostPort(listen, strconv.Itoa(port))

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}

	certFile, keyFile := s.setting("subCertFile"), s.setting("subKeyFile")
	scheme := "http"
	var rl *certutil.Reloader
	if certFile != "" && keyFile != "" {
		// 证书读不出来(换机还原后文件不在、私钥配不上……)不能让整个进程起不来:先用临时自签证书顶着,照样走 HTTPS
		// (订阅地址是 https://,降成 http 客户端全断),文件放回原处几秒内自动换上
		rl = s.TLS.Reloader("sub", certFile, keyFile, s.setting("webDomain"), s.setting("publicIp"), s.setting("publicIp6"))
		if err := rl.Temp(); err != nil {
			logger.Error("订阅证书读不出来(", err, "):订阅先用临时自签证书顶着,仍走 HTTPS,但校验证书的客户端会更新失败。",
				"到证书页给订阅换一张证书,或把文件放回 ", certFile, "(放回后几秒内自动换上)")
		}
		// 证书文件更新后自动换用,续期无需重启。本机接任 / 被设为主机过(订阅证书是随主机身份带来的,本机原来的证书留给
		// 本机自己的域名):客户端请求的域名写在证书库里别的证书上时用那一张;没迁过身份的和以前一样只用订阅证书
		ln = tls.NewListener(ln, certutil.NewSNI(rl, s.sniCerts(certFile)...).TLSConfig())
		scheme = "https"
	}
	s.TLS.Set("sub", rl)

	s.listener = ln
	slow := &slowreq.Logger{Name: "订阅", Shape: func(r *http.Request) string { return subRouteShape(r.URL.Path, s.currentPath()) }}
	s.httpSrv = &http.Server{Handler: slow.Wrap(mux), ReadHeaderTimeout: 10 * time.Second}
	s.stop = make(chan struct{})
	safe.Go("sub.housekeeping", s.housekeeping)
	s.startGodusevpnRefresh() // 落地页里佛跳墙的下载链接始终指向最新发布
	go func() {
		if err := s.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			logger.Warning("订阅服务退出: ", err)
		}
	}()
	logger.Info("订阅服务已启动 ", scheme, "://", addr, subPath)
	return nil
}

// sniCerts 订阅端口按 SNI 备选的证书:只在本机迁过主机身份(haBecame 有记录)时才有;库里的证书在订阅服务启动时读一次。
func (s *Server) sniCerts(skip string) []*certutil.Reloader {
	if strings.TrimSpace(s.setting("haBecame")) == "" {
		return nil
	}
	return s.storeCerts(skip)
}

// storeCerts 证书库里除 skip 之外、文件读得出来的证书(订阅端口按 SNI 备选;自签的不算)。
func (s *Server) storeCerts(skip string) []*certutil.Reloader {
	var rows []model.Cert
	s.db.Where("cert_file <> ? AND source <> ?", skip, "selfsign").Find(&rows)
	var out []*certutil.Reloader
	for _, c := range rows {
		if r, err := certutil.NewReloader(c.CertFile, c.KeyFile); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// Running 订阅服务起来了、还没停(开机时没起来,后台重试用它判断要不要接着试)。
func (s *Server) Running() bool {
	if s.httpSrv == nil || s.stop == nil {
		return false
	}
	select {
	case <-s.stop:
		return false
	default:
		return true
	}
}

func (s *Server) Stop() error {
	if s.httpSrv == nil {
		return nil
	}
	s.TLS.Set("sub", nil)
	if s.stop != nil {
		s.stopOnce.Do(func() { close(s.stop) })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := s.httpSrv.Shutdown(ctx)
	s.flushLogs() // 停机前在途的请求也记上
	return err
}

// subRouteShape 慢请求日志里订阅请求的路由形状:订阅路径记成 {sub},订阅键(用户名 / 订阅令牌 / 共享令牌)一律打码成 :key,
// 只留 /qr、/logo 这样的固定后缀;不在订阅路径下的记成 {other}。
func subRouteShape(path, subPath string) string {
	if !strings.HasPrefix(path, subPath) {
		return "{other}"
	}
	name := strings.TrimPrefix(path, subPath)
	switch {
	case name == "":
		return "{sub}/"
	case strings.HasSuffix(name, "/qr"):
		return "{sub}/:key/qr"
	case strings.HasSuffix(name, "/logo"):
		return "{sub}/:key/logo"
	}
	return "{sub}/:key"
}

func (s *Server) handle() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		subPath := s.currentPath()
		if !strings.HasPrefix(r.URL.Path, subPath) {
			camo.ServeOr404(w, r) // 根目录、陌生路径:开着页面伪装就是伪装站,没开是普通 404(用户 N2)
			return
		}
		if peer, _, _ := net.SplitHostPort(r.RemoteAddr); s.Guard != nil && s.Guard.Blocked(peer) {
			// 黑名单里的来源:不回任何内容,直接断开(接不过来连接的,比如 HTTP/2,回 403)
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
					return
				}
			}
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if peer, _, _ := net.SplitHostPort(r.RemoteAddr); !s.allow(peer) {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, subPath)
		wantQR := strings.HasSuffix(name, "/qr")
		name = strings.TrimSuffix(name, "/qr")
		wantLogo := !wantQR && strings.HasSuffix(name, "/logo") // 落地页上的 logo;用户名不能含 /,不会和谁撞名
		if wantLogo {
			name = strings.TrimSuffix(name, "/logo")
		}
		if name == "" || strings.Contains(name, "/") {
			camo.ServeOr404(w, r)
			return
		}

		// 用户名(主面板用户)→ 订阅令牌(代理建的用户)→ 临时共享令牌。
		// 不按启停过滤:到期 / 用尽 / 被停用的人也要能打开自己的落地页看到原因;客户端拉取才按 blocked 拦。
		var user model.User
		shared := false
		byName := s.db.Where("name = ? AND COALESCE(reseller_id, 0) = 0 AND COALESCE(sub_token, '') = ''", name)
		if err := byName.First(&user).Error; err != nil {
			if s.db.Where("sub_token = ?", name).First(&user).Error != nil {
				if !s.shareEnabled() || s.db.Where("share_token = ?", name).First(&user).Error != nil {
					if peer, _, _ := net.SplitHostPort(r.RemoteAddr); peer != "" {
						s.noteMiss(peer, name) // 按 IP 聚合,扫描器刷不爆日志表
						if s.Guard != nil {
							s.Guard.SubMiss(peer, name) // 换着地址猜的才会被拉黑;同一个旧地址反复刷新只算一个
						}
					}
					s.serveNotFound(w, r, name) // 地址对不上任何人:浏览器给"订阅地址无效"页,客户端纯 404
					return
				}
				shared = true // 共享地址:订阅内容与二维码照常,落地页是精简版;不给本人用量,也不能改共享状态
				if len(user.ShareCreds) == 0 {
					http.NotFound(w, r) // 老版本留下的令牌没有独立凭据,让用户重新生成
					return
				}
				user.Credentials = user.ShareCreds // 共享用单独凭据,取消即失效
			}
		}
		rs := s.resellerOf(user) // 代理用户:落地页文案与开关按代理的来
		// 代理关了「允许临时共享」:已有的共享地址一并失效(数据面也不再下发共享凭据,审计 MB25)
		if shared && rs != nil && !rs.ShareOn {
			s.serveNotFound(w, r, name)
			return
		}
		if wantLogo { // 跟落地页同一个开关;停用 / 到期的人照样给(他们的落地页照常出)
			if !s.pageEnabled(rs) {
				http.NotFound(w, r)
				return
			}
			s.serveLogo(w, r, rs)
			return
		}
		now := time.Now().Unix()
		// blocked = 客户端拿不到订阅:本人被停用、流量用尽或到期,或所属代理被停用 / 到期。
		// 落地页不受影响(顶部标出原因),只是客户端从这一刻起拉不到节点,不用等一分钟一次的执法。
		blocked := !user.Enabled || (user.Volume > 0 && user.Up+user.Down >= user.Volume) || (user.Expiry > 0 && user.Expiry < now) ||
			(rs != nil && (!rs.Enabled || rs.Depleted || (rs.Expiry > 0 && rs.Expiry < now)))
		if shared && (r.Method == http.MethodPost || r.URL.Query().Has("stats")) { // 借用者不能管理共享,也看不到本人用量
			s.log(r, user.Name, true, 404)
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Has("stats") { // 落地页"用量情况"的数据,只对本人地址
			s.serveStats(w, r, user)
			return
		}
		if r.Method == http.MethodPost {
			if blocked { // 停用状态下不能生成 / 取消共享
				http.NotFound(w, r)
				return
			}
			if s.WriteGate != nil { // 正在设为主机:共享状态改了也带不到新主机去,先挡住
				done, ok, msg := s.WriteGate()
				if !ok {
					w.Header().Set("Retry-After", "120")
					http.Error(w, msg, http.StatusServiceUnavailable)
					return
				}
				defer done()
			}
			s.handleShare(w, r, subPath, name, user, rs)
			return
		}
		if wantQR && !r.URL.Query().Has("node") { // 订阅地址的二维码;/qr?node= 是某个节点的,要先算出这个人的线路,在下面
			s.serveQR(w, r, subPath, name)
			return
		}

		var lines []model.Line
		s.db.Raw(`SELECT l.* FROM lines l JOIN user_lines ul ON ul.line_id = l.id
			WHERE ul.user_id = ? AND l.enabled = 1 ORDER BY l.sort`, user.Id).Scan(&lines)
		// 代理名下的用户按代理当前授权取交集:授权收回的线路不出现,收窄的只给授权的服务器(与数据面同一口径)
		links, scopes, _ := render.EffectiveLines(s.db, user.Id)
		lines = startable(keepLines(lines, links))

		opt := s.options()
		// 浏览器下载订阅时文件名带后缀(客户端拉的不带,见 Options.Download)
		opt.Download = isBrowserUA(r.UserAgent())
		opt.BuyURL = s.buyURL(rs) // 代理填了用代理的,否则用主面板的;随订阅发出去给客户端做续费入口
		opt.External = s.externalFor(user.Id)
		opt.LineNodes = lineNodesOf(scopes)
		opt.LineHides = lineHidesOf(s.db, user.Id)
		opt.Share = s.shareSelfService() && (rs == nil || rs.ShareOn)
		if rs != nil { // 代理填了标题就用代理的,客户端里显示的就是他的品牌
			opt.ProfileTitle = pick(rs.ProfileTitle, pick(rs.PageTitle, opt.ProfileTitle))
		}
		if shared {
			// 借用者那一份里不能有看得出本人是谁的东西(默认用户名就是订阅地址,知道了就能拿到本人的永久订阅):
			// 标题回落到站点标题,不注入带本人用量的提示节点;socks / http / mixed 的链接里写着用户名,这几条线路不给
			// (共享凭据在数据面里叫「名字#share」,这种链接本来也认证不过)。审计 MB23 / MB26
			opt.Shared, opt.ShowNotice = true, false
			opt.ProfileTitle = pick(opt.ProfileTitle, s.pageTitle(rs, opt))
			lines = withoutNamedLogin(lines)
		}
		// 落地页「节点」里点开一条线路(?nodes=线路 id)、看某个节点的二维码(/qr?node=键):给的是订阅里那几条分享链接,
		// 所以和客户端拉订阅同一个门槛 —— 停用 / 到期 / 用尽的人拿不到,落地页关着的也不给。不记订阅日志(不是拉订阅)。
		if wantQR || r.URL.Query().Has("nodes") {
			if blocked || !s.pageEnabled(rs) {
				http.NotFound(w, r)
				return
			}
			if wantQR {
				s.serveNodeQR(w, r, user, lines, opt)
			} else {
				s.serveLineNodes(w, r, user, lines, opt)
			}
			return
		}
		// 浏览器打开订阅地址 → 订阅页(不论状态;到期 / 用尽 / 停用在页面顶部标出;共享地址是精简版);
		// 客户端拉取 → 原始订阅,停用则 404
		if s.pageEnabled(rs) && WantsPage(r) {
			if r.URL.Query().Has("clients") { // 订阅页里那个下载箭头
				s.serveClients(w, r, subPath, name, s.pageTitle(rs, opt), rs)
				s.log(r, user.Name, shared, 200)
				return
			}
			s.servePage(w, r, subPath, name, user, lines, opt, rs, shared)
			s.log(r, user.Name, shared, 200)
			return
		}
		if blocked {
			// 拉不到节点,但「选购 / 续费」地址照样随这个 404 发出去 —— 到期 / 用尽的人正是这时候最需要它
			if u := headerSafe(opt.BuyURL); u != "" {
				w.Header().Set("Profile-Web-Page-Url", u)
			}
			s.log(r, user.Name, shared, 404)
			http.NotFound(w, r)
			return
		}
		format, forceMeta := NormalizeFormat(r.URL.Query().Get("format"))
		if r.URL.Query().Get("format") == "" && autoFormatOn(s.setting("subAutoFormat")) {
			// 通用地址:按客户端给它能用的格式
			format, _ = FormatForUA(r.UserAgent())
		}
		if format == "clash" && !forceMeta {
			// 老内核 Clash 不管从通用地址还是 ?format=clash(落地页的 Clash 地址 / clash:// 一键导入)进来,都只发它认识的协议
			opt.LegacyClash = LegacyClashUA(r.UserAgent())
		}
		if format == "page" { // 订阅页关着时 ?format=page 也只能给链接
			format = ""
		}
		// 记到请求上,订阅日志里也就记成实际给的格式(分享链接记 link,别被 WantsPage 记成 page)
		q := r.URL.Query()
		q.Set("format", pick(format, "link"))
		r.URL.RawQuery = q.Encode()

		var res Result
		switch format {
		case "clash":
			out, err := BuildClashSub(user, lines, opt)
			if err != nil {
				s.log(r, user.Name, shared, 500)
				http.Error(w, "生成失败", http.StatusInternalServerError)
				return
			}
			res = out
		case "json":
			out, err := BuildSingBoxSub(user, lines, opt)
			if err != nil {
				s.log(r, user.Name, shared, 500)
				http.Error(w, "生成失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			res = out
		default:
			res = BuildLinkSub(user, lines, opt)
		}

		for k, v := range res.Headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Vary", "User-Agent") // 同一个地址按客户端给不同内容,中间有缓存也别串
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(res.Body))
		}
		s.log(r, user.Name, shared, 200)
	}
}

// withoutNamedLogin 去掉用户名密码登录的线路(socks / http / mixed):它们的链接里写着用户名,共享地址不能给。
func withoutNamedLogin(lines []model.Line) []model.Line {
	out := make([]model.Line, 0, len(lines))
	for _, l := range lines {
		switch l.Protocol {
		case "socks", "http", "mixed":
			continue
		}
		out = append(out, l)
	}
	return out
}

// keepLines 只留分配里有的线路(顺序不变)。
func keepLines(lines []model.Line, links []model.UserLine) []model.Line {
	has := make(map[uint]bool, len(links))
	for _, l := range links {
		has[l.LineId] = true
	}
	out := lines[:0]
	for _, l := range lines {
		if has[l.Id] {
			out = append(out, l)
		}
	}
	return out
}

// lineHidesOf 用户在各线路上不要的节点(user_line_hides);一行都没有返回 nil。
func lineHidesOf(db *gorm.DB, userId uint) LineHides {
	var rows []model.UserLineHide
	db.Where("user_id = ?", userId).Find(&rows)
	if len(rows) == 0 {
		return nil
	}
	out := LineHides{}
	for _, r := range rows {
		if out[r.LineId] == nil {
			out[r.LineId] = map[string]bool{}
		}
		out[r.LineId][r.Key] = true
	}
	return out
}

// lineNodesOf 用户在各线路上被收窄到的服务器集合;没有行的线路不出现在结果里 = 全部。
func lineNodesOf(rows []model.UserLineNode) map[uint]map[uint]bool {
	if len(rows) == 0 {
		return nil
	}
	out := map[uint]map[uint]bool{}
	for _, r := range rows {
		if out[r.LineId] == nil {
			out[r.LineId] = map[uint]bool{}
		}
		out[r.LineId][r.NodeId] = true
	}
	return out
}

// resellerOf 取用户所属代理;主面板直属用户返回 nil。
func (s *Server) resellerOf(u model.User) *model.Reseller {
	if u.ResellerId == 0 {
		return nil
	}
	var rs model.Reseller
	if s.db.First(&rs, u.ResellerId).Error != nil {
		return nil
	}
	return &rs
}

// autoFormatOn「按客户端自动给格式」开关:默认开,写成 false / 0 / off / no 才算关(设置页同一判法)。
func autoFormatOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "false", "0", "off", "no":
		return false
	}
	return true
}

// startable 去掉入站注定起不来的线路(走 QUIC 的协议配了 Reality,见 render.Unstartable)。数据面渲染时跳过了它,
// 订阅里再给这个节点,客户端只是多一个永远连不上的;线路改好之后照常回来。
func startable(lines []model.Line) []model.Line {
	out := lines[:0:0]
	for _, l := range lines {
		if render.Unstartable(l) == "" {
			out = append(out, l)
		}
	}
	return out
}

// pageEnabled 订阅页开关:主面板关掉就都不出;代理可以只关自己的。
func (s *Server) pageEnabled(rs *model.Reseller) bool {
	if strings.EqualFold(s.setting("subPageEnabled"), "false") {
		return false
	}
	return rs == nil || rs.PageEnabled
}

// truncate 按字节截断(只用于落库的诊断字段,不追求字符边界)。
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// clientIP 订阅日志里记的来源,和面板同一规则:X-Forwarded-For 谁都能写,只在请求来自本机(同机反代转过来)时
// 才采信,并取最后一段(反代自己看到的对端)。以前无条件取第一段,谁都能把自己的访问记成任意 IP,
// 管理员据此查订阅是不是被转手就查不准了。
func clientIP(r *http.Request) string {
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(peer); ip == nil || !ip.IsLoopback() {
		return peer
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
		return last
	}
	return peer
}

// log 记录订阅访问,供面板按用户汇总(替代 nginx 日志 + 汇总脚本)。
func (s *Server) log(r *http.Request, user string, shared bool, status int) {
	if status == http.StatusOK && s.Guard != nil {
		if peer, _, _ := net.SplitHostPort(r.RemoteAddr); peer != "" {
			s.Guard.SubOK(peer) // 成功拉到过订阅的来源多半是真用户的出口:自动拉黑对它放宽
		}
	}
	ip := clientIP(r)
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "link"
		if WantsPage(r) { // 共享地址也有(精简版)落地页,记成 page-share
			format = "page"
		}
	}
	if shared {
		format += "-share" // 后台一眼分辨是共享地址拉的
	}
	entry := model.SubLog{
		Ts: time.Now().Unix(), User: user, Ip: ip,
		Ua: truncate(r.UserAgent(), 200), Format: format, Status: status, // UA 是请求头,能塞很大
	}
	s.logMu.Lock()
	if len(s.logBuf) >= logBufMax {
		s.logDrop++
	} else {
		s.logBuf = append(s.logBuf, entry)
	}
	full := len(s.logBuf) >= logFlushAt
	if s.logKick == nil {
		s.logKick = make(chan struct{}, 1)
	}
	kick := s.logKick
	s.logMu.Unlock()
	if full {
		select { // 攒够一批就提前落,不等定时
		case kick <- struct{}{}:
		default:
		}
	}
}
