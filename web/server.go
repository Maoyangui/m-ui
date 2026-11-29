// Package web 提供 m-ui 管理面板:会话认证、REST API 与内嵌前端。
package web

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Maoyangui/m-ui/brand"
	"github.com/Maoyangui/m-ui/camo"
	"github.com/Maoyangui/m-ui/certutil"
	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/guard"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/notify"
	"github.com/Maoyangui/m-ui/ops"
	"github.com/Maoyangui/m-ui/runner"
	"github.com/Maoyangui/m-ui/safe"
	"github.com/Maoyangui/m-ui/totp"
	"github.com/Maoyangui/m-ui/util/slowreq"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

//go:embed assets/*
var assets embed.FS

const sessionCookie = "m-ui-session"

// innerBase 路由注册用的固定前缀;对外的面板路径(设置 webPath)在请求进入时改写到它,
// 因此改路径保存即生效,无需重启。各处理函数解析路径一律用 innerBase,拼对外地址才用 basePath()。
const innerBase = "/app/"

// Version 由 main 注入,状态接口与"关于"展示用。
var Version = "dev"

// session 记录登录人与过期时间;登录人用于操作审计。
// reseller 非 0 表示这是代理面板的会话,所有查询都被限制在该代理名下;
// pending 表示代理还没设过密码,进面板后必须先设置。
type session struct {
	user     string
	reseller uint
	pending  bool
	exp      time.Time
	// 管理员页「已登录设备」用(见 admin_sessions.go):登录时的来源和浏览器、怎么登录的、登录时间、最近活动(unix 秒);
	// seenSaved 是最近活动上一次落库的时间。代理的会话不记这些。
	ip, ua, via              string
	created, seen, seenSaved int64
}

// Server 是面板 HTTP 服务。
type Server struct {
	credID atomic.Uint64 // 凭据缓存的编号(见 credPrefix)
	// 中转入口来源地址的短缓存(见 relay_devices.go)
	relayMu  sync.Mutex
	relayAt  time.Time
	relaySet map[string]bool
	// legacyAgentPort 面板跟着主机走以后,本机原来的面板端口上还在接 agent 请求(见 startLegacyAgent;0 = 没有)
	legacyAgentPort atomic.Int64
	run             *runner.Runner
	db              *gorm.DB
	httpSrv         *http.Server
	listener        net.Listener
	// 面板换监听(见 panel_switch.go):panelMu 串行化换的过程,panelCur 是现在的监听,panelPending 是排着还没换的新地址
	panelMu      sync.Mutex
	panelCur     panelListen
	panelHandler http.Handler
	panelPending atomic.Pointer[panelSwitch]

	rSrv      *http.Server // 代理面板(独立端口/路径)
	rListener net.Listener

	mu     sync.Mutex
	donors donorState // 功德箱(见 donate.go)
	// resellerUserMu 串行化“检查代理用户数上限 + 创建用户”这个复合操作。
	// 单独 Count 后再 Create 在并发请求下会同时看到同一个余量，导致 UserLimit 被突破。
	resellerUserMu sync.Mutex
	rotateMu       sync.Mutex
	quotaMu        sync.Mutex // 串行化服务器流量额度的判定与保存(见 node_quota.go)
	agentApplyMu   sync.Mutex // 快照落库、重载和确认必须作为同一轮串行完成
	sessions       map[string]session
	loginFails     map[string][]int64 // ip → 最近失败时间
	apiFails       map[string][]int64 // 外部 API 鉴权失败:ip → 最近失败时间(主面板令牌与代理令牌共用,见 body_limit.go)
	keyUsedAt      map[uint]int64     // 外部 API 密钥 id → 上次把「最近使用」写进库的时间(见 noteKeyUse)
	apiLogOnce     sync.Once          // 外部 API 调用日志的写入协程(见 api_logs.go 的 apiLogPush)
	apiLogCh       chan model.ApiKeyLog
	upRecheck      map[uint]*time.Timer // 上游 id → 改过之后排着的那次自动复查(见 recheckUpstreamSoon)
	extRefreshFn   func(id uint) error  // 测试里替换「重新抓一遍外部订阅」;nil = 真去抓(见 refreshExtNow)
	ops            *ops.Runner

	pk             pkStore         // 通行密钥:发出去还没用掉的挑战码(见 passkey_api.go)
	totpPending    string          // 两步验证:已生成、待认证器验证一次后才生效的密钥
	totpPendingRS  map[uint]string // 同上,按代理
	lastTotpStep   int64           // 最近一次登录成功用掉的时间步,同一验证码不能再用(防重放)
	lastTotpStepRS map[uint]int64  // 同上,按代理

	onRulesNow func() // 测试用:数"立刻重判限速规则"被触发了几次(测试里没有数据面)

	// 概况「需要处理」的计数(见 attention.go):60 秒缓存
	attnMu sync.Mutex
	attnAt time.Time
	attn   attentionView
	// 副机:主机最近一次带令牌请求本机的时间(unix 秒),概况据此提示"主机多久没联系本机"
	hubSeenAt atomic.Int64
	startedAt int64 // 进程启动时间:副机重启后主机一直没来联系时,概况按它算「多久没联系」
	// 副机:最近一次没应用成主机推来的配置(见 dash_extras.go)
	applyRes applyState
	// 代理名下用户 → 代理名,60 秒缓存(概况的在线名单链接用)
	ownersMu sync.Mutex
	owners   map[string]string
	ownersAt time.Time
}

func NewServer(run *runner.Runner) *Server {
	s := &Server{run: run, db: run.DB(), sessions: map[string]session{}, startedAt: time.Now().Unix(),
		totpPendingRS: map[uint]string{}, lastTotpStepRS: map[uint]int64{}, ops: ops.NewRunner()}
	if g := run.Guard(); g != nil {
		g.OnBan(s.onAutoBan) // 自动拉黑了一个来源:记审计、发通知
	}
	return s
}

// guardOf 应用层黑名单(测试里没有数据面时为 nil;它的方法对 nil 都安全)。
func (s *Server) guardOf() *guard.Guard {
	if s.run == nil {
		return nil
	}
	return s.run.Guard()
}

// guardWrap 面板、代理面板的最外层:黑名单里的来源不回任何内容,直接断开连接(接不过来连接的,比如 HTTP/2,回 403)。
// 集群里服务器的地址进不了黑名单(自动的豁免、手动的拒绝),主机和副机之间的同步不受影响。
func (s *Server) guardWrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g := s.guardOf(); g != nil && g.Blocked(s.sourceIP(r)) {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
					return
				}
			}
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// onAutoBan 自动拉黑了一个来源:记一条审计(执行者 GuardJob),发一条通知(和登录告警同一个开关)。
func (s *Server) onAutoBan(b model.FwBan) {
	s.auditAs(model.ActorGuardJob, "fw", "ban:auto", map[string]interface{}{"ip": b.Ip, "reason": b.Reason, "evidence": b.Evidence, "hits": b.Hits, "until": b.Expiry})
	if s.run != nil {
		mins := (b.Expiry - time.Now().Unix() + 59) / 60
		s.run.Notifier().Event("tgOnLogin", "🚫 <b>自动拉黑</b>\nIP:"+notify.Esc(b.Ip)+"\n"+notify.Esc(b.Evidence)+"\n"+strconv.FormatInt(mins, 10)+" 分钟后自动解除;面板「防火墙」里可以提前移出。")
	}
}

// actor 返回当前请求的登录用户名(审计用);未登录为空。
func (s *Server) actor(r *http.Request) string {
	if rid := scope(r); rid > 0 { // 代理面板里的操作记代理名,而不是 "?"
		var name string
		s.db.Model(&model.Reseller{}).Select("name").Where("id = ?", rid).Scan(&name)
		return name
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	sess, _ := s.getSession(c.Value)
	return sess.user
}

func (s *Server) setting(key string) string {
	var v string
	s.db.Raw("SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	return v
}

func (s *Server) settingInt(key string, def int) int {
	v, err := strconv.Atoi(s.setting(key))
	if err != nil {
		return def
	}
	return v
}

// basePath 面板路径,始终以 / 开头结尾。
func (s *Server) basePath() string {
	return normalizePath(s.setting("webPath"), "/app/")
}

// normalizePath 把用户填的路径规整成 /xxx/ 形式:去掉首尾空白与引号、反斜杠当斜杠、
// 补上首尾斜杠、压掉重复斜杠。填 app、/app、app/、"//app//"、\app\ 都得到 /app/;填 / 就是 /。
// 反斜杠:浏览器会把地址里的反斜杠当成斜杠发出来,路径里留着它面板就打不开;「/\主机名」这种开头还会被浏览器当成另一台主机的地址。
func normalizePath(p, def string) string {
	p = strings.TrimSpace(p)
	p = strings.Trim(p, "\"'")
	p = strings.TrimSpace(p)
	if p == "" {
		p = def
	}
	p = strings.ReplaceAll(p, "\\", "/")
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

// redirectTo 跳到 target,带上原查询串(少个斜杠的地址跳转时别把 ?lang= 之类丢了)。
func redirectTo(w http.ResponseWriter, r *http.Request, target string) {
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

func (s *Server) Start() error {
	base := innerBase
	logger.SetEnabled(s.setting("logEnabled") != "false")
	mux := http.NewServeMux()

	// 静态前端
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		return err
	}
	mux.Handle(base, assetCache(sub, http.StripPrefix(strings.TrimSuffix(base, "/"), http.FileServer(http.FS(sub)))))

	// API
	api := base + "api/"
	mux.HandleFunc(api+"login", s.handleLogin)
	mux.HandleFunc(api+"login/passkey", s.handlePasskeyLogin) // 通行密钥登录(不用登录就能调;只在域名 + https 下可用)
	mux.HandleFunc(api+"login/passkey/", s.handlePasskeyLogin)
	mux.HandleFunc(api+"logout", s.handleLogout)
	mux.HandleFunc(api+"health", s.handleHealth) // 只对本机开放:升级守护 / 安装脚本判健康用
	mux.HandleFunc(api+"status", s.auth(s.handleStatus))
	mux.HandleFunc(api+"lines", s.auth(s.masterOnly(s.handleLines)))
	mux.HandleFunc(api+"route-apps", s.auth(s.masterOnly(s.handleRouteApps))) // 分流规则:按应用名查域名
	mux.HandleFunc(api+"lines/", s.auth(s.masterOnly(s.handleLineItem)))
	mux.HandleFunc(api+"lines/sort", s.auth(s.masterOnly(s.handleLineSort)))
	mux.HandleFunc(api+"upstreams", s.auth(s.masterOnly(s.handleUpstreams)))
	mux.HandleFunc(api+"upstreams/sort", s.auth(s.masterOnly(s.handleUpstreamSort)))
	mux.HandleFunc(api+"upstreams/", s.auth(s.masterOnly(s.handleUpstreamItem)))
	mux.HandleFunc(api+"users", s.auth(s.masterOnly(s.handleUsers)))
	mux.HandleFunc(api+"users/", s.auth(s.masterOnly(s.handleUserItem)))
	mux.HandleFunc(api+"users/import", s.auth(s.masterOnly(s.handleUsersImport)))
	mux.HandleFunc(api+"settings", s.auth(s.handleSettings))
	mux.HandleFunc(api+"sub-logo", s.auth(s.masterOnly(s.handleSubLogo))) // 落地页 logo:副机只读,随主机同步
	mux.HandleFunc(api+"sub-templates", s.auth(s.masterOnly(s.handleSubTemplates)))
	mux.HandleFunc(api+"sublogs", s.auth(s.handleSubLogs))
	mux.HandleFunc(api+"password", s.auth(s.handlePassword))
	mux.HandleFunc(api+"reload", s.auth(s.handleReload))
	mux.HandleFunc(api+"update", s.auth(s.handleUpdate)) // 副机也是一份完整安装,自己更新自己
	mux.HandleFunc(api+"update/ack", s.auth(s.handleUpdateAck))
	mux.HandleFunc(api+"stats", s.auth(s.handleStats))
	mux.HandleFunc(api+"stats/top", s.auth(s.handleStatsTop))
	mux.HandleFunc(api+"stats/breakdown", s.auth(s.handleStatsBreakdown))
	mux.HandleFunc(api+"onlines", s.auth(s.handleOnlines))
	mux.HandleFunc(api+"logs", s.auth(s.handleLogs))
	mux.HandleFunc(api+"audit", s.auth(s.handleAudit))
	mux.HandleFunc(api+"keygen", s.auth(s.handleKeygen))
	mux.HandleFunc(api+"resellers", s.auth(s.masterOnly(s.handleResellers)))
	mux.HandleFunc(api+"resellers/", s.auth(s.masterOnly(s.handleResellerItem)))
	mux.HandleFunc(api+"plans", s.auth(s.masterOnly(s.handlePlans)))
	mux.HandleFunc(api+"plans/", s.auth(s.masterOnly(s.handlePlanItem)))
	mux.HandleFunc(api+"reward", s.auth(s.handleReward)) // 流量奖励:副机上只回 {enabled:false}
	mux.HandleFunc(api+"reward/", s.auth(s.handleReward))
	mux.HandleFunc(api+"camo", s.auth(s.masterOnly(s.handleCamo))) // 页面伪装:预览、换一个样子、各入口与 80 / 443 的状况
	mux.HandleFunc(api+"fw", s.auth(s.masterOnly(s.handleFw)))
	mux.HandleFunc(api+"fw/", s.auth(s.masterOnly(s.handleFw)))
	mux.HandleFunc(api+"rules", s.auth(s.masterOnly(s.handleRules)))
	mux.HandleFunc(api+"rules/", s.auth(s.masterOnly(s.handleRuleItem)))
	mux.HandleFunc(api+"limitstates", s.auth(s.masterOnly(s.handleLimitStates)))
	mux.HandleFunc(api+"notify/test", s.auth(s.handleNotifyTest))
	mux.HandleFunc(api+"cert", s.auth(s.handleCert))
	mux.HandleFunc(api+"cert/", s.auth(s.handleCertSub))
	mux.HandleFunc(api+"backup", s.auth(s.handleBackup))
	mux.HandleFunc(api+"backup/", s.auth(s.handleBackupSub))
	mux.HandleFunc(api+"ops", s.auth(s.handleOps))
	mux.HandleFunc(api+"ops/", s.auth(s.handleOpsSub))
	mux.HandleFunc(api+"conns/recent", s.auth(s.handleRecentConns))
	mux.HandleFunc(api+"exts", s.auth(s.masterOnly(s.handleExts)))
	mux.HandleFunc(api+"exts/", s.auth(s.masterOnly(s.handleExtItem)))
	mux.HandleFunc(api+"nodes", s.auth(s.handleNodes))
	mux.HandleFunc(api+"nodes/", s.auth(s.handleNodeItem))
	mux.HandleFunc(api+"nodes-update", s.auth(s.masterOnly(s.handleNodesUpdate))) // 服务器页:检查更新 / 让选中的副机更新 / 看进度
	mux.HandleFunc(api+"reality-check", s.auth(s.handleRealityCheck))
	mux.HandleFunc(api+"reach", s.auth(s.handleReach))        // 大陆连通检测:状态与结果
	mux.HandleFunc(api+"reach/run", s.auth(s.handleReachRun)) // 手动检测(一台或全部)
	mux.HandleFunc(api+"agent/", s.handleAgent)               // 内部按动作分别做令牌/会话鉴权
	mux.HandleFunc(api+"ha", s.auth(s.handleHA))              // 主机容灾与设为主机:设置与状态
	mux.HandleFunc(api+"ha/", s.handleHASub)                  // 内部按动作分别做会话 / HMAC(副机之间)鉴权
	mux.HandleFunc(base+"logo.svg", brand.ServeLogo)
	mux.HandleFunc(base+"help/", helpRedirect(base+"help/"))
	mux.HandleFunc(base+"support", s.handleSupport)
	mux.HandleFunc(base+"support/qr", s.handleSupportQR)
	mux.HandleFunc(base+"support/donors", s.handleSupportDonors)
	mux.HandleFunc(base+"support/pledge", s.handleSupportPledge)
	mux.HandleFunc(base+"support/pledge-check", s.handleSupportCheck)
	mux.HandleFunc(api+"admin/", s.auth(s.handleAdmin))
	mux.HandleFunc(api+"v1/", s.handlePublicAPI) // 外部 API:Bearer 令牌鉴权,与会话无关

	// 根路径不跳到面板:跳转等于把面板路径告诉每一个扫到这个端口的人,面板路径这层保护就没了。
	// 不认识的路径一律普通 404,对外看不出这个端口上跑的是什么;开着页面伪装时换成伪装站(它自己清掉面板的安全头,用户 N2)。
	mux.HandleFunc("/", camo.ServeOr404)
	// 对外前缀 → 内部前缀改写;对外前缀不是 innerBase 时,直接访问内部前缀视为不存在
	agentAlias := s.agentAliasPrefix() // 启动时算一次(成为主机后第一次启动就定了),不在每个请求里查库
	outer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secureHeaders(w)
		pub := s.basePath()
		// 少一个结尾斜杠也要能打开(/app → /app/);路径就是 / 时没有这一步
		if pub != "/" && r.URL.Path == strings.TrimSuffix(pub, "/") {
			redirectTo(w, r, pub)
			return
		}
		if pub == "/" { // 面板挂在根上:整段前缀就是 /,直接改写到内部前缀
			r.URL.Path = innerBase + strings.TrimPrefix(r.URL.Path, "/")
			r.URL.RawPath = ""
			mux.ServeHTTP(w, r)
			return
		}
		// 面板跟着主机走、端口没变只换了路径:原来路径上的 agent 请求照样接(别的服务器库里记的还是原来的地址)
		if alias := agentAlias; alias != "" && strings.HasPrefix(r.URL.Path, alias) && !strings.HasPrefix(r.URL.Path, pub) {
			r.URL.Path = innerBase + "api/agent/" + strings.TrimPrefix(r.URL.Path, alias)
			r.URL.RawPath = ""
			mux.ServeHTTP(w, r)
			return
		}
		if pub != innerBase && r.URL.Path != "/" {
			switch {
			case strings.HasPrefix(r.URL.Path, pub):
				r.URL.Path = innerBase + strings.TrimPrefix(r.URL.Path, pub)
				r.URL.RawPath = ""
			case strings.HasPrefix(r.URL.Path, innerBase):
				camo.ServeOr404(w, r)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})

	pl := s.wantPanelListen()
	ln, err := s.openPanelListener(pl) // 证书文件更新后自动换用,续期无需重启
	if err != nil {
		// 刚接任 / 被设为主机:迁来的面板端口在本机被别的程序占着 —— 改回本机原来的面板再试一次,
		// 绝不能因此让新主机起不来(见 ha/panelid.go)
		if h := s.haSvc(); h != nil && h.PanelFallback(err) {
			pl = s.wantPanelListen()
			ln, err = s.openPanelListener(pl)
		}
		// 本机原来的面板端口也被占着:挑一个空闲端口顶上(只在刚成为主机的那次启动),通知里写清新地址
		if h := s.haSvc(); err != nil && h != nil && h.JustBecame() {
			from := s.settingInt("webPort", 2053)
			if to := s.run.FreePortNear(from); to > 0 && h.FreePortFallback("panel", from, to, err) {
				pl = s.wantPanelListen()
				ln, err = s.openPanelListener(pl)
			}
		}
		if err != nil {
			// 面板绑不上(监听地址不在本机、端口被别的程序占着……):不能因此让整个进程退出 —— 数据面和订阅已经起来了,
			// 退出就是所有线路一起停、systemd 反复重启(审计 A3)。面板先不开,后台每 15 秒按当时的设置再试。
			logger.Error("面板没能在 ", pl.addr, " 上监听(", err, "),先不开面板,线路和订阅照常;每 15 秒重试。",
				"可以用 m-ui set 改面板的监听设置(webListen / webPort)后重启,或用 m-ui doctor 查原因")
			ln = nil
		}
	}
	scheme := "http"
	if pl.cert != "" {
		scheme = "https"
	}
	slow := &slowreq.Logger{Name: "面板", Shape: panelRouteShape} // 处理超过 3 秒记一条(同一路由每分钟最多一条)
	s.panelHandler = slow.Wrap(outer)
	if ln != nil {
		s.panelMu.Lock()
		s.servePanel(ln, pl)
		s.panelMu.Unlock()
		logger.Info("面板已启动 ", scheme, "://", pl.addr, s.basePath())
	} else {
		safe.Go("web.retryPanelListen", func() { s.retryPanelListen(panelRetryEvery) })
	}
	if s.run != nil {
		s.run.SetNodeQuotaHook(s.NodeQuotaTick) // 服务器的流量额度:定时任务叫这里判
	}
	if s.run != nil { // 证书页 / 签发里换了面板证书:runner 叫这里在进程里换监听,不重启 m-ui
		s.run.SetPanelSwitchHook(func(delay time.Duration) string {
			if sw := s.planPanelSwitch(delay); sw != nil {
				return sw.URL(s.panelHostHint())
			}
			return ""
		})
		// 代理面板的证书跟着面板一起换了:按新设置重新监听(代理面板没开时 StartReseller 什么都不做)
		s.run.SetResellerRestartHook(func() error {
			_ = s.StopReseller()
			return s.StartReseller()
		})
	}
	s.startLegacyAgent(mux)
	s.StartUpdateWatch()
	if err := s.StartReseller(); err != nil {
		if h := s.haSvc(); h != nil && h.ResellerFallback(err) { // 迁来的代理面板端口绑不上:改回本机原来的再试
			err = s.StartReseller()
		}
		if h := s.haSvc(); err != nil && h != nil && h.JustBecame() { // 还不行:挑一个空闲端口
			from := s.settingInt("resellerPort", 2054)
			if to := s.run.FreePortNear(from); to > 0 && h.FreePortFallback("reseller", from, to, err) {
				err = s.StartReseller()
			}
		}
		if err != nil {
			logger.Warning("代理面板启动失败: ", err)
		}
	}
	// 三个常驻的后台循环:每一轮各自兜住 panic(见 safe 包)—— 面板和数据面在同一个进程里,这里出错不能让用户断线
	go s.reapSessions()
	go s.followLoop()
	go s.tgBotLoop()
	return nil
}

// tlsFor 面板 / 代理面板的证书。读不出来(换机还原后文件不在、私钥配不上……)不能让整个进程起不来:
// 先用临时自签证书顶着,照样走 HTTPS(降成 http,会话 Cookie 和已经发出去的地址全乱),页面顶部提示;
// 文件放回原处几秒内自动换上,在证书页换一张也行。
func (s *Server) tlsFor(service, label, certFile, keyFile string) *tls.Config {
	rl := s.tlsWatch().Reloader(service, certFile, keyFile, s.setting("webDomain"), s.setting("publicIp"), s.setting("publicIp6"))
	if err := rl.Temp(); err != nil {
		logger.Error(label, "证书读不出来(", err, "):", label, "先用临时自签证书顶着,仍走 HTTPS,浏览器会提示证书不受信任。",
			"到证书页换一张证书,或把文件放回 ", certFile, "(放回后几秒内自动换上)")
	}
	s.watchTLS(service, rl)
	return rl.TLSConfig()
}

// watchTLS 把面板 / 代理面板现在用的证书加载器登记到 runner(nil = 没走 HTTPS 或已停),证书提示据此列出顶着临时证书的服务。
func (s *Server) watchTLS(service string, rl *certutil.Reloader) {
	s.tlsWatch().Set(service, rl)
}

// tlsWatch runner 的证书加载器登记处:临时证书存在数据目录里、重启沿用。没有 runner 时为 nil(临时证书只在内存里、不登记)。
func (s *Server) tlsWatch() *certutil.Watch {
	if s.run == nil {
		return nil
	}
	return s.run.TLSWatch()
}

// panelRouteShape 慢请求日志里面板 / 代理面板请求的路由形状:处理完以后路径已改写到 innerBase 之下,去掉前缀
// (对外路径本身是秘密,从不写进日志),数字 id 与令牌之类打码,如 /api/lines/:id。
func panelRouteShape(r *http.Request) string {
	return slowreq.RouteShape(r.URL.Path, innerBase)
}

// assetCache 给内嵌前端加上按内容哈希生成的 ETag,并要求浏览器每次校验(no-cache)。
// 内嵌文件没有修改时间,浏览器会按启发式长期缓存 ES 模块,升级后就会看到旧界面;
// 这里用整套资源的哈希做 ETag:未升级时全部 304,升级后立即拿到新文件。
// 网页和样式例外:不让浏览器存(no-store),gzip 压缩着发。「恢复标签页」「前进后退」时浏览器可以不校验、直接用缓存里的旧文件,
// 面板升级后就成了新脚本配旧样式 —— 用户 11-22 手机上概览「上游巡检」的对勾没了尺寸限制、撑满整张卡,刷新以后才正常。
// 样式只有一个文件(压缩后几十 KB),面板一次会话只加载一次;脚本几十个,照旧按 ETag 校验(旧脚本配新样式基本不走样)。
func assetCache(fsys fs.FS, next http.Handler) http.Handler {
	h := sha256.New()
	fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, _ := fs.ReadFile(fsys, p)
		h.Write([]byte(p))
		h.Write(b)
		return nil
	})
	etag := `"` + hex.EncodeToString(h.Sum(nil))[:16] + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if noStoreAsset(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
			r.Header.Del("Range") // 整份给(压缩着发时也没法按字节区间给)
			if r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				gw := &gzipWriter{ResponseWriter: w}
				defer gw.Close()
				next.ServeHTTP(gw, r)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// noStoreAsset 不让浏览器存的前端文件:网页(目录即 index.html)和样式(见 assetCache)。
func noStoreAsset(p string) bool {
	if strings.HasSuffix(p, "/") {
		return true
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".html", ".css":
		return true
	}
	return false
}

// gzipWriter 把 200 的正文 gzip 压缩着写(304、404、跳转之类原样);FileServer 写的 Content-Length 是压缩前的,去掉。
type gzipWriter struct {
	http.ResponseWriter
	gz   *gzip.Writer
	code int
}

func (g *gzipWriter) WriteHeader(code int) {
	if g.code != 0 {
		return
	}
	g.code = code
	if code == http.StatusOK {
		h := g.Header()
		h.Del("Content-Length")
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
		g.gz = gzip.NewWriter(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if g.code == 0 {
		g.WriteHeader(http.StatusOK)
	}
	if g.gz != nil {
		return g.gz.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzipWriter) Close() {
	if g.gz != nil {
		g.gz.Close()
	}
}

func (s *Server) Stop() error {
	_ = s.StopReseller()
	s.panelMu.Lock()
	srv := s.httpSrv
	s.panelMu.Unlock()
	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

// ---- 会话 ----

// newSession 建一个管理员会话(不记来源;登录流程用 newSessionFrom)。
func (s *Server) newSession(user string) string { return s.newSessionFrom(user, nil, "") }

// newSessionToken 生成一个绑着当前凭据的会话令牌(不落库)。
func (s *Server) newSessionToken(user string) string {
	b := make([]byte, 32)
	rand.Read(b)
	token := hex.EncodeToString(b)
	// Bind the token to the password hash that was checked at login.  A
	// password reset performed outside the running HTTP process (the menu or
	// `m-ui passwd`) therefore invalidates this token on its next request too.
	identity, password := user, ""
	var admin model.Admin
	if s.db != nil && s.db.Where("username = ?", user).First(&admin).Error == nil {
		identity, password = strconv.FormatUint(uint64(admin.Id), 10), admin.Password
	}
	return sessionTokenWithCredential(token, "admin", identity, password)
}

// validSession 判断这是不是一个有效的**管理员**会话。
// 代理会话与管理员会话共用一张表,而 Cookie 不区分端口:代理只要把自己的令牌
// 换个 Cookie 名塞给主面板,就会被当成管理员——所以这里必须把代理会话挡在外面。
func (s *Server) validSession(token string) bool {
	sess, ok := s.getSession(token)
	return ok && sess.reseller == 0 && s.sessionCredentialValid(token, sess)
}

func (s *Server) reapSessions() {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for range t.C {
		safe.Do("会话清理", func() {
			now := time.Now()
			func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				for token, sess := range s.sessions {
					if now.After(sess.exp) {
						delete(s.sessions, token)
					}
				}
				reapFails(s.loginFails, now.Unix()) // 扫描器会留下大量 IP,过期的清掉
				reapFails(s.apiFails, now.Unix())
			}()
			s.db.Where("exp < ?", now.Unix()).Delete(&model.Session{})
			s.purgeAdminLogins(now) // 登录日志:过了保留时间的删掉(没人登录的日子也照样清)
		})
	}
}

// sameOrigin 拦截跨站请求(CSRF):写操作只接受同源发起。
// JSON 接口不校验 Content-Type,恶意页面可用 text/plain 表单带 Cookie 伪造 POST;
// 现代浏览器对跨站请求都会带 Sec-Fetch-Site / Origin,据此拒绝即可。
// secureHeaders 面板与代理面板的基本响应头:禁止被 iframe 套壳(点击劫持)、
// 禁止 MIME 嗅探、不把面板地址带到外站。
func secureHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
}

func sameOrigin(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		if u, err := url.Parse(origin); err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

// masterOnly 副机上拒绝改动线路 / 上游 / 用户 / 套餐 / 外部节点:它们由主机下发,本机改了几秒后就会被覆盖。
// 只读请求与副机本地动作(测上游、踢线、二维码)放行。
func (s *Server) masterOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && s.role() == "node" {
			p := strings.TrimSuffix(r.URL.Path, "/")
			if !strings.HasSuffix(p, "/test") && !strings.HasSuffix(p, "/parse") && !strings.HasSuffix(p, "/kick") {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": nodeReadOnly})
				return
			}
		}
		next(w, r)
	}
}

const nodeReadOnly = "本机是副服务器:线路、上游、用户由主机统一下发,请到主机面板修改"

// auth 包装需要登录的处理函数。
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "跨站请求被拒绝"})
			return
		}
		c, err := r.Cookie(sessionCookie)
		if err != nil || !s.validSession(c.Value) {
			writeJSON(w, http.StatusUnauthorized, s.unauthorizedBody(r, false))
			return
		}
		s.touchSession(c.Value)
		if !isPanelUpload(r) {
			limitJSONBody(w, r, panelBodyLimit)
		}
		// 正在设为主机:写操作暂停(主机容灾自己的接口另外处理:要看进度、要能放弃);没冻结的写登记在途,
		// 设为主机置冻结后等它们做完才导出
		if !strings.HasPrefix(r.URL.Path, innerBase+"api/ha") {
			done, ok, msg := s.haWrite(r)
			if !ok {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": msg})
				return
			}
			defer done()
		}
		next(w, r)
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "跨站请求被拒绝"})
		return
	}
	if s.loginBlocked(s.sourceIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "失败次数过多,请 5 分钟后再试"})
		return
	}
	limitLoginBody(w, r)
	var req struct{ Username, Password, Code string }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求格式错误"})
		return
	}

	var admin model.Admin
	if err := s.db.Where("username = ?", req.Username).First(&admin).Error; err != nil {
		// 与密码错误一模一样:同样跑一次 bcrypt、同样的延迟与措辞、同样计入失败,看不出用户名存不存在
		dummyPasswordCheck(req.Password)
		time.Sleep(300 * time.Millisecond)
		logger.Warning("面板登录失败,来源 ", clientIP(r))
		s.noteLoginFailure(s.sourceIP(r))
		s.noteLogin(r, req.Username, false, "password", "password")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "用户名或密码错误"})
		return
	}
	if !checkPassword(req.Password, admin.Password) {
		time.Sleep(300 * time.Millisecond)
		logger.Warning("面板登录失败,来源 ", clientIP(r))
		s.noteLoginFailure(s.sourceIP(r))
		s.noteLogin(r, req.Username, false, "password", "password")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "用户名或密码错误"})
		return
	}
	// 两步验证:密码正确后才要求验证码,不向猜密码的人暴露是否开启
	if s.setting("totpEnabled") == "true" {
		if strings.TrimSpace(req.Code) == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]interface{}{"error": "请输入两步验证码", "totp": true, "needCode": true})
			return
		}
		ok, step := totp.Verify(s.setting("totpSecret"), req.Code, time.Now())
		s.mu.Lock()
		replay := ok && step <= s.lastTotpStep
		if ok && !replay {
			s.lastTotpStep = step
		}
		s.mu.Unlock()
		if !ok || replay {
			time.Sleep(300 * time.Millisecond)
			logger.Warning("面板两步验证失败,来源 ", clientIP(r))
			s.noteLoginFailure(s.sourceIP(r))
			s.noteLogin(r, req.Username, false, "password", "totp")
			writeJSON(w, http.StatusUnauthorized, map[string]interface{}{"error": "两步验证码错误", "totp": true})
			return
		}
	}
	s.finishLogin(w, r, admin, "password") // 通知、建会话、写 Cookie、记登录日志(见 passkey_api.go,通行密钥登录共用)
}

// limitLoginBody 登录接口不用登录就能调:请求体封顶、限时读完,
// 一个几 GB 的 JSON 撑不爆内存(数据面在同一进程里,OOM 就是全员断线),慢慢发的请求也占不住连接。
func limitLoginBody(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.delSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

// loginKey 登录限流按什么计数:IPv4 按单个地址;IPv6 按 /64 —— 一台机器通常分到整段 /64,
// 按完整地址计数的话每次换一个源地址就永远不会被挡。
func loginKey(ip string) string { return model.IPKey(ip) }

var (
	dummyHashOnce sync.Once
	dummyHash     []byte
)

// dummyPasswordCheck 用户名不存在时也跑一次 bcrypt,响应耗时与密码错误相同。
func dummyPasswordCheck(plain string) {
	dummyHashOnce.Do(func() { dummyHash, _ = bcrypt.GenerateFromPassword([]byte("m-ui"), bcrypt.DefaultCost) })
	_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(plain))
}

// loginBlocked 该 IP(IPv6 为所在 /64)是否处于冷却期:10 分钟内失败 10 次就先挡 5 分钟,
// 否则空密码首登、弱口令都能被慢速爆破(每次失败只 sleep 300ms)。
func (s *Server) loginBlocked(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return failBlocked(s.loginFails, loginKey(ip), time.Now().Unix())
}

// noteLoginFailure 记录某 IP 的失败次数,10 分钟内达到 5 次告警一次。
func (s *Server) noteLoginFailure(ip string) {
	s.guardOf().LoginFail(ip) // 自动拉黑的计数(默认关着:关着时什么都不做)
	ip = loginKey(ip)
	s.mu.Lock()
	if s.loginFails == nil {
		s.loginFails = map[string][]int64{}
	}
	n := failNote(s.loginFails, ip, time.Now().Unix())
	s.mu.Unlock()
	if n == 5 {
		s.run.Notifier().Event("tgOnLogin", "⚠️ <b>面板登录连续失败</b>\nIP:"+notify.Esc(ip)+" 10 分钟内失败 5 次")
	}
}

// checkPassword 兼容 bcrypt 哈希与(旧库可能残留的)明文。
func checkPassword(plain, stored string) bool {
	if strings.HasPrefix(stored, "$2") {
		return bcrypt.CompareHashAndPassword([]byte(stored), []byte(plain)) == nil
	}
	return subtle.ConstantTimeCompare([]byte(plain), []byte(stored)) == 1
}

func hashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	return string(b), err
}

// peerIP 取 TCP 对端地址。登录限流必须用它:X-Forwarded-For 是客户端能随便写的,
// 按它计数等于没有限流(每次换一个就绕过),还能伪造成别人的 IP 把人锁在门外。
func peerIP(r *http.Request) string {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	return ip
}

// clientIP 日志、登录告警、"最近登录"里记的来源地址。X-Forwarded-For 谁都能写,只在请求来自本机
// (同机反向代理转过来)时才采信,并取最后一段 —— 那是反代自己看到的对端,前面的段仍可能是客户端伪造的。
func clientIP(r *http.Request) string {
	peer := peerIP(r)
	if ip := net.ParseIP(peer); ip == nil || !ip.IsLoopback() {
		return peer
	}
	v := r.Header.Get("X-Forwarded-For")
	if v == "" {
		return peer
	}
	parts := strings.Split(v, ",")
	if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
		return last
	}
	return peer
}

// writeJSON 先编码再写:编码失败(结果里混进了 ±Inf 之类)时返回 500 和原因,不能吞掉 —— 以前先写了状态码再编码,
// 失败了调用方拿到 200 空响应,正式执行的套餐操作其实已经落库。输出与 json.Encoder 逐字节相同(含结尾换行)。
func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	b, err := json.Marshal(v)
	if err != nil {
		logger.Warning("生成响应失败: ", err)
		status = http.StatusInternalServerError
		b, _ = json.Marshal(map[string]string{"error": "生成响应失败: " + err.Error()})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

func badRequest(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

// startLegacyAgent 面板跟着主机走了(见 ha/panelid.go):本机原来的面板端口上继续接 agent 请求(只接这一类,照常要令牌、
// 对纪元)。原主机回来时、别的服务器库里记的还是这个地址:接不到就核实不了新主机还活着,原主机不会变为副机,
// 成了两台同时当主机(真机演练里遇到)。
func (s *Server) startLegacyAgent(mux *http.ServeMux) {
	h := s.haSvc()
	if h == nil {
		return
	}
	pv := h.PrevPanelListen()
	if pv == nil || pv.Port == s.settingInt("webPort", 2053) {
		return // 端口没变:原来的路径在现在的面板上留了 agent 的别名(见 agentAliasPrefix)
	}
	listen := s.setting("webListen")
	if listen == "" {
		listen = "0.0.0.0"
	}
	addr := net.JoinHostPort(listen, strconv.Itoa(pv.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logger.Warning("容灾:本机原来的面板地址 ", addr, " 上接 agent 请求没起来(", err, "):原主机回来时可能联系不上本机")
		return
	}
	if pv.CertFile != "" && pv.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(pv.CertFile, pv.KeyFile)
		if err != nil {
			_ = ln.Close()
			logger.Warning("容灾:本机原来的面板证书读不出来(", err, "),原来的面板地址上不接 agent 请求")
			return
		}
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	}
	path := "/" + strings.Trim(pv.Path, "/") + "/"
	if path == "//" {
		path = innerBase
	}
	prefix := path + "api/agent/"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secureHeaders(w)
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		r.URL.Path = innerBase + "api/agent/" + strings.TrimPrefix(r.URL.Path, prefix)
		r.URL.RawPath = ""
		mux.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() { _ = srv.Serve(ln) }()
	s.legacyAgentPort.Store(int64(pv.Port))
	logger.Info("容灾:面板换成了原主机的,本机原来的面板地址 ", addr, path, " 继续接副机 / 原主机的 agent 请求")
}

// agentAliasPrefix 面板跟着主机走、端口没变只换了路径时,原来路径下的 agent 前缀("/旧路径/api/agent/");没有为空。
func (s *Server) agentAliasPrefix() string {
	h := s.haSvc()
	if h == nil {
		return ""
	}
	pv := h.PrevPanelListen()
	if pv == nil || pv.Port != s.settingInt("webPort", 2053) {
		return ""
	}
	path := "/" + strings.Trim(pv.Path, "/") + "/"
	if path == "//" || path == s.basePath() {
		return ""
	}
	return path + "api/agent/"
}
