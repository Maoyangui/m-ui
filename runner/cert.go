package runner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Maoyangui/m-ui/acme"
	"github.com/Maoyangui/m-ui/certutil"
	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/dnsapi"
	"github.com/Maoyangui/m-ui/ha"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/notify"
	"github.com/Maoyangui/m-ui/safe"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// certState 记录一次签发的进度,供面板轮询。
type certState struct {
	mu       sync.Mutex
	running  bool
	log      []string
	lastErr  string
	lastOK   int64
	lastTime int64
	txt      []acme.TXTRecord   // 手动 DNS:正在等用户加的记录
	cancel   context.CancelFunc // 取消正在进行的签发
	// renewWaiting 自动续期撞上了正在进行的签发:这次让开,那边一结束就补跑一轮续期检查(见 finishIssue)
	renewWaiting bool
	kick         chan struct{}      // 让续期检查马上补跑一轮(容量 1,见 kickRenew)
	acmeHook     func(*acme.Config) // 测试用:把签发指向假 CA / 假 Cloudflare
}

// errIssueCancelled 用户取消了这次签发。
var errIssueCancelled = errors.New("已取消")

// errIssueBusy 已经有一个签发在跑:同一时间只跑一个(手动 DNS 要等半小时,签发日志与进度也只有一份)。
var errIssueBusy = errors.New("已有签发任务在进行")

// CancelIssue 取消正在进行的签发:手动 DNS 填错了域名时,不用干等半小时。返回有没有东西可取消。
func (r *Runner) CancelIssue() bool {
	r.cert.mu.Lock()
	defer r.cert.mu.Unlock()
	if !r.cert.running || r.cert.cancel == nil {
		return false
	}
	r.cert.cancel()
	return true
}

func (c *certState) setTXT(recs []acme.TXTRecord) {
	c.mu.Lock()
	c.txt = recs
	c.mu.Unlock()
}

func (c *certState) logf(format string, a ...interface{}) {
	c.mu.Lock()
	c.log = append(c.log, time.Now().Format("15:04:05")+" "+fmt.Sprintf(format, a...))
	if len(c.log) > 200 {
		c.log = c.log[len(c.log)-200:]
	}
	c.mu.Unlock()
}

// DataDir 返回数据库所在目录(证书、备份的默认位置)。
func (r *Runner) DataDir() string {
	abs, err := filepath.Abs(r.dbPath)
	if err != nil {
		return filepath.Dir(r.dbPath)
	}
	return filepath.Dir(abs)
}

func (r *Runner) setSetting(key, val string) error {
	return saveSettings(r.db, map[string]string{key: val})
}

func saveSettings(db *gorm.DB, values map[string]string) error {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"value"}),
		}).Create(&model.Setting{Key: key, Value: values[key]}).Error; err != nil {
			return fmt.Errorf("保存设置 %s: %w", key, err)
		}
	}
	return nil
}

// certFileName 域名变成文件名:* 换成 _(*.example.com → _.example.com)。
func certFileName(domain string) string {
	return strings.NewReplacer("/", "", "\\", "", ":", "", "..", "", "*", "_").Replace(strings.TrimSpace(domain))
}

// certPaths 返回数据面证书路径(未设置时给出默认固定路径)。
func (r *Runner) certPaths(domain string) (string, string) {
	c, k := r.setting("certFile"), r.setting("keyFile")
	if c == "" || k == "" {
		return r.defaultCertPaths(domain)
	}
	return c, k
}

// defaultCertPaths 面板自己存证书的固定路径(数据目录下 cert/<域名>.crt / .key)。
func (r *Runner) defaultCertPaths(domain string) (string, string) {
	name := certFileName(domain)
	if name == "" {
		name = "main"
	}
	return filepath.Join(r.DataDir(), "cert", name+".crt"), filepath.Join(r.DataDir(), "cert", name+".key")
}

// CertInfo 返回当前数据面证书信息。
func (r *Runner) CertInfo() acme.CertInfo {
	c, _ := r.certPaths(r.setting("webDomain"))
	return acme.Info(c)
}

// CertStatus 返回签发进度。
func (r *Runner) CertStatus() map[string]interface{} {
	r.cert.mu.Lock()
	defer r.cert.mu.Unlock()
	return map[string]interface{}{
		"running": r.cert.running, "log": append([]string(nil), r.cert.log...),
		"lastError": r.cert.lastErr, "lastOk": r.cert.lastOK, "lastTime": r.cert.lastTime, "txt": r.cert.txt,
	}
}

// IssueRequest 一次签发:域名与验证方式,签好之后顶替哪些用途。
type IssueRequest struct {
	Domain, Method     string
	Staging, AutoRenew bool
	Targets            CertTargets
	// Renew 续库里已有的这张(自动续期、证书库的「续期」按钮):按这张自己的设置签,不改签发表单的全局默认(acmeDomain 等)
	Renew bool
	// Auto 定时续期发起的:成败的通知由续期检查发(失败按退避去重,见 notifyRenewResult),这里不再每次都发
	Auto         bool
	directoryURL string // 测试用
}

// MethodHADNS 用主机容灾的 DNS 接口(Cloudflare / 阿里云 / 腾讯云 DNSPod,设置 haDnsProvider / haDnsToken)做 DNS 验证:
// 接任后带过来的订阅证书不能用时给订阅域名签一张(见 ha.ensureSubCert),续期也走它。
const MethodHADNS = "hadns"

// IssueCert 发起一次签发(异步),进度经 CertStatus 查询。
func (r *Runner) IssueCert(req IssueRequest) error {
	if err := r.startIssue(); err != nil {
		return err
	}
	safe.Go1("runner.finishIssue", req, func(req IssueRequest) { _ = r.finishIssue(req) })
	return nil
}

// 接任后重签证书:第一次不成,隔这么久再试(共 1 + len 次,前后约两个半小时)。之后还不成就交给每小时一轮的自动续期和证书页的提醒。
var takeoverIssueDelays = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 70 * time.Minute}

// issueForTakeover 接任(或设为主机)后给订阅 / 面板域名签证书,在后台跑:签不下来隔一会儿再试 ——
// 刚改完解析、DNS 验证的 TXT 记录还没生效,或者正好有别的签发在跑,等一等多半就好了,不能失败一次就停。
// certSetting 是签好后证书文件所在的那项设置(subCertFile / webCertFile):它指的证书已经能用了就不再试;
// 本机不再是主机了也停。每次的结果照旧写在证书页(noteRenewResult)。
func (r *Runner) issueForTakeover(req IssueRequest, certSetting string) {
	usable := func() bool {
		return ha.CertUsable(r.setting(certSetting), req.Domain, 15*24*time.Hour, time.Now())
	}
	safe.Go("runner.issueForTakeover", func() {
		tries, err := retryIssue(func() error { return r.runIssue(req) }, usable, r.IsNode, takeoverIssueDelays, time.Sleep,
			func(n int, err error, wait time.Duration) {
				logger.Warning("容灾:给 ", req.Domain, " 签证书第 ", n, " 次没成(", err, "),", wait, " 后再试")
			})
		if err != nil {
			logger.Warning("容灾:给 ", req.Domain, " 签证书试了 ", tries, " 次都没成,不再自动重试: ", err, "。到证书页看原因,处理后在那里重新签发")
		}
	})
}

// retryIssue 签到成功为止:run 失败后,证书已经能用了(usable)或者不该再试了(stop)就停,否则按 delays 依次等一会儿再来;
// delays 用完还不成,返回最后一次的错。返回一共试了几次。note 在每次决定再等时叫一下(记日志)。
func retryIssue(run func() error, usable, stop func() bool, delays []time.Duration, sleep func(time.Duration), note func(n int, err error, wait time.Duration)) (int, error) {
	for i := 0; ; i++ {
		err := run()
		if err == nil || usable() {
			return i + 1, nil
		}
		if i >= len(delays) || stop() {
			return i + 1, err
		}
		if note != nil {
			note(i+1, err, delays[i])
		}
		sleep(delays[i])
		if stop() {
			return i + 1, err
		}
		if usable() { // 等的这段时间里别的途径(手动签发、自动续期)已经把证书弄好了
			return i + 1, nil
		}
	}
}

func (r *Runner) startIssue() error { return r.startIssueAuto(false) }

// startIssueAuto auto = 自动续期要签:撞上别的签发时记下来,那边一结束就补跑一轮续期检查(不用等下一个钟头)。
func (r *Runner) startIssueAuto(auto bool) error {
	r.cert.mu.Lock()
	defer r.cert.mu.Unlock()
	if r.cert.running {
		if auto {
			r.cert.renewWaiting = true
		}
		return errIssueBusy
	}
	r.cert.running, r.cert.log, r.cert.lastErr, r.cert.txt = true, nil, "", nil
	return nil
}

func (r *Runner) finishIssue(req IssueRequest) error {
	err := r.issueCert(req)
	r.noteRenewResult(req, err) // 结果先写回证书行(重启后照样在),再放开"签发中"
	r.cert.mu.Lock()
	r.cert.running, r.cert.txt = false, nil
	r.cert.lastTime = time.Now().Unix()
	if err != nil {
		r.cert.lastErr = err.Error()
	} else {
		r.cert.lastOK = time.Now().Unix()
	}
	waiting := r.cert.renewWaiting
	r.cert.renewWaiting = false
	r.cert.mu.Unlock()
	if waiting {
		r.kickRenew()
	}
	return err
}

// runIssue 同步签发一张(自动续期用,一张张来)。
func (r *Runner) runIssue(req IssueRequest) error {
	if err := r.startIssue(); err != nil {
		return err
	}
	return r.finishIssue(req)
}

func (r *Runner) issueCert(req IssueRequest) error {
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	if domain == "" {
		err := errors.New("未填写域名")
		r.cert.logf("%v", err)
		return err
	}
	if req.Method == "" {
		req.Method = acme.MethodHTTP
	}
	certFile, keyFile := r.storedPaths(domain)
	cfg := acme.Config{
		Email: r.setting("acmeEmail"), Domain: domain, Method: req.Method,
		CFToken: r.setting("acmeCfToken"), Staging: req.Staging,
		CertPath: certFile, KeyPath: keyFile, AccountKey: r.setting("acmeAccountKey"), Logf: r.cert.logf,
		OnTXT: r.cert.setTXT, DirectoryURL: req.directoryURL,
	}
	if req.Method == MethodHADNS {
		kind := r.setting("haDnsProvider")
		p, err := dnsapi.New(kind, r.setting("haDnsToken"), r.ha.DNSAPIOverride()) // 演练时换成测试地址(环境变量 M_UI_TEST_CF_API)
		if err != nil {
			err = fmt.Errorf("这张证书靠主机容灾的 DNS 接口验证,但那个接口用不了(%w):到容灾设置里填好,或到证书页换一种验证方式重签", err)
			r.cert.logf("失败: %v", err)
			return err
		}
		cfg.DNS, cfg.DNSLabel = dnsapi.ACME(p), "主机容灾的 DNS 接口("+dnsapi.Label(kind)+")"
	}
	if r.cert.acmeHook != nil {
		r.cert.acmeHook(&cfg)
	}
	if req.Method == acme.MethodHTTP && !acme.IsWildcard(domain) {
		defer r.camoHold80()() // 页面伪装占着 80 端口时先让出来,签完(成功、失败都算)再放回去(用户 N2)
	}
	// 本机能查出来的问题先查掉,查出来就不去找 CA:80 端口被线路占着、Cloudflare Token 看不到这个域名……
	// 每次失败的验证都算进 CA 的限额(同一账户同一域名每小时 5 次),以前这些要走完一遍流程才报错
	if err := r.issuePrecheck(cfg); err != nil {
		r.cert.logf("失败: %v", err)
		if !req.Auto {
			r.notifier.Event("tgOnCert", "🔴 <b>证书签发失败</b>:"+notify.Esc(domain)+"\n"+notify.Esc(err.Error()))
		}
		return err
	}
	wait := 8 * time.Minute
	if req.Method == acme.MethodManual {
		wait = 30 * time.Minute // 要等人去 DNS 服务商加记录
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	r.cert.mu.Lock()
	r.cert.cancel = cancel
	r.cert.mu.Unlock()
	res, err := acme.Issue(ctx, cfg)
	r.cert.mu.Lock()
	r.cert.cancel = nil
	r.cert.mu.Unlock()
	if res.AccountKey != "" && res.AccountKey != cfg.AccountKey {
		if saveErr := r.setSetting("acmeAccountKey", res.AccountKey); saveErr != nil {
			return errors.Join(err, saveErr)
		}
	}
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		r.cert.logf("%v", errIssueCancelled)
		return errIssueCancelled
	}
	if err != nil {
		r.cert.logf("失败: %v", err)
		if !req.Auto {
			r.notifier.Event("tgOnCert", "🔴 <b>证书签发失败</b>:"+notify.Esc(domain)+"\n"+notify.Esc(err.Error()))
		}
		return err
	}
	// 证书写好之后才占锁:手动 DNS 要等半小时,这期间证书页别的操作(换证书、删证书)不能跟着卡住
	r.certOpMu.Lock()
	defer r.certOpMu.Unlock()
	if err := r.saveCertRow(model.Cert{Name: domain, Source: "acme", CertFile: certFile, KeyFile: keyFile,
		Method: req.Method, AutoRenew: req.AutoRenew && req.Method != acme.MethodManual, Staging: req.Staging}); err != nil {
		return fmt.Errorf("证书已写入 %s,记进证书库失败: %w", certFile, err)
	}
	values := map[string]string{}
	if !req.Renew { // 续期不改签发表单的默认值:以前续一张证书就把表单里的域名换成了它
		values["acmeDomain"] = domain
	}
	if req.Targets.Lines {
		values["certSource"] = "acme"
	}
	if err := r.afterCertChange(certFile, keyFile, domain, req.Targets, values); err != nil {
		return err
	}
	if !req.Auto {
		r.notifier.Event("tgOnCert", fmt.Sprintf("🟢 <b>证书已签发</b>:%s\n到期 %s", notify.Esc(domain), res.NotAfter.Format("2006-01-02")))
	}
	return nil
}

// issuePrecheck 签发前在本机先查一遍:HTTP 验证要临时占 80 端口,被线路或别的程序占着就点名;
// Cloudflare 验证先确认 Token 看得到这个域名所在的区域(换过 Token 的,以前要等 CA 那边下了单才报错)。
func (r *Runner) issuePrecheck(cfg acme.Config) error {
	switch cfg.Method {
	case acme.MethodHTTP:
		if acme.IsWildcard(cfg.Domain) {
			return nil // 泛域名不能走 HTTP 验证,acme.Issue 会直接拒绝
		}
		return r.port80Problem()
	case acme.MethodCloudflare:
		if strings.TrimSpace(cfg.CFToken) == "" {
			return nil // acme.Issue 会说要填 Token
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cf := &acme.Cloudflare{Token: cfg.CFToken, BaseURL: cfg.CFBaseURL}
		if _, _, err := cf.ZoneFor(ctx, acme.BaseDomain(cfg.Domain)); err != nil {
			return fmt.Errorf("Cloudflare 预检失败: %w", err)
		}
	}
	return nil
}

// DataPlaneCert 当前线路入站(数据面)用的证书与私钥路径。
func (r *Runner) DataPlaneCert() (string, string) { return r.certPaths(r.setting("webDomain")) }

// CertSource 证书来源:acme(Let's Encrypt 签发)/ selfsign(自签)/ external(服务器上已有)。
func (r *Runner) CertSource() string {
	src := r.setting("certSource")
	if src != "" {
		return src
	}
	if info := r.CertInfo(); info.Exists && info.SelfSigned { // 老库没有该设置,按证书本身推断
		return "selfsign"
	}
	if r.setting("acmeDomain") != "" {
		return "acme"
	}
	return ""
}

// afterCertChange 证书写好之后:targets 勾了的用途换成它(订阅立即重启生效,面板监听器需重启 m-ui),没勾的不动。
// 这张证书本来就在某个用途上的(续期),路径没变,不用换。
func (r *Runner) afterCertChange(certFile, keyFile, domain string, targets CertTargets, values map[string]string) error {
	wantSubCert, wantSubKey := r.setting("subCertFile"), r.setting("subKeyFile")
	if targets.Sub {
		wantSubCert, wantSubKey = certFile, keyFile
	}
	wantWebCert, wantWebKey := r.setting("webCertFile"), r.setting("webKeyFile")
	if targets.Panel {
		wantWebCert, wantWebKey = certFile, keyFile
	}
	if values == nil {
		values = map[string]string{}
	}
	if targets.Lines || r.setting("certFile") == "" { // 还没有默认证书时,第一张就是默认的
		values["certFile"], values["keyFile"] = certFile, keyFile
	}
	var restartSub, webChanged bool
	if err := r.db.Transaction(func(tx *gorm.DB) error {
		var rows []model.Setting
		if err := tx.Where("key IN ?", []string{"webDomain", "subCertFile", "subKeyFile", "webCertFile", "webKeyFile", "subRestartPending"}).Find(&rows).Error; err != nil {
			return err
		}
		current := map[string]string{}
		for _, row := range rows {
			current[row.Key] = row.Value
		}
		// 面板域名还空着、这张证书又真要用上时才取它的域名:只进证书库的证书不该改掉订阅地址和 SNI。
		// 泛域名不能当访问地址(也进不了 SNI),面板域名只从具体域名上取
		used := targets.Panel || targets.Sub || values["certFile"] != ""
		if used && !targets.keepWeb && domain != "" && !acme.IsWildcard(domain) && current["webDomain"] == "" {
			values["webDomain"] = domain
		}
		restartSub = current["subCertFile"] != wantSubCert || current["subKeyFile"] != wantSubKey || current["subRestartPending"] == "true"
		webChanged = current["webCertFile"] != wantWebCert || current["webKeyFile"] != wantWebKey
		values["subCertFile"], values["subKeyFile"] = wantSubCert, wantSubKey
		values["webCertFile"], values["webKeyFile"] = wantWebCert, wantWebKey
		if restartSub {
			values["subRestartPending"] = "true"
		}
		return saveSettings(tx, values)
	}); err != nil {
		return fmt.Errorf("保存证书设置失败: %w", err)
	}
	var applyErr error
	if restartSub {
		if err := r.RestartSub(); err != nil {
			r.cert.logf("重启订阅服务失败: %v", err)
			applyErr = fmt.Errorf("证书设置已保存，重启订阅服务失败: %w", err)
		} else if err := r.setSetting("subRestartPending", ""); err != nil {
			applyErr = err
		} else if wantSubCert == "" {
			r.cert.logf("订阅已改为 HTTP(用户需重新获取订阅地址)")
		} else {
			r.cert.logf("订阅服务已用该证书重启(HTTPS)")
		}
	}
	if webChanged {
		r.resellerFollowPanel()
		// 几秒后在进程里换面板的监听(不重启 m-ui):证书页的进度里带着新地址,页面等它能连上就跳过去
		if u := r.switchPanel(5 * time.Second); u != "" {
			r.cert.logf("面板几秒后改用新的证书设置,新地址 %s(不用重启 m-ui,页面会自动跳过去)", u)
		} else if wantWebCert == "" {
			r.cert.logf("面板已取消 HTTPS,重启 m-ui 后生效(地址改回 http://)")
		} else {
			r.cert.logf("面板已启用 HTTPS,重启 m-ui 后生效")
		}
	}

	r.syncLocalCerts()
	// 证书文件内容变了但路径没变:sing-box 监视着 certificate_path / key_path,写入后自动热加载,不用重启数据面
	// (以前每次续期都强制重启,所有人掉线一次)。ReloadAll 按渲染结果比:路径或域名真变了才重启,否则无操作。
	if err := r.ReloadAll(); err != nil {
		r.cert.logf("数据面重载失败: %v", err)
		applyErr = errors.Join(applyErr, fmt.Errorf("证书设置已保存，数据面重载失败: %w", err))
	} else {
		r.cert.logf("证书已生效(路径没变的由数据面自动热加载,不重启)")
	}
	return applyErr
}

// resellerFollowPanel 面板的证书设置变了之后叫:代理面板自己没设证书时是跟面板用同一张的(web 层 StartReseller),
// 让它按新的设置重新监听。以前只换面板的监听,代理面板要等下次重启 m-ui 才跟上(这期间面板是 https、代理面板还是 http)。
// 代理面板单独设了证书的不动。
func (r *Runner) resellerFollowPanel() {
	if r.setting("resellerCertFile") != "" || r.setting("resellerKeyFile") != "" {
		return
	}
	if err := r.restartReseller(); err != nil {
		r.cert.logf("代理面板跟着面板换证书时没能重新监听(重启 m-ui 后生效): %v", err)
		return
	}
	if r.resellerRestart != nil && !strings.EqualFold(r.setting("resellerEnabled"), "false") && !r.IsNode() {
		r.cert.logf("代理面板跟面板用同一张证书,已一起换上")
	}
}

// SelfSign 生成自签证书(无域名 / 纯 IP 场景)。默认只给线路入站用:
// 自签证书不被系统信任,面板与订阅走 HTTPS 会让浏览器和客户端报错;
// 订阅链接会自动带"允许不安全",客户端打开该开关即可连上。
func (r *Runner) SelfSign(hosts []string, targets CertTargets) error {
	r.certOpMu.Lock()
	defer r.certOpMu.Unlock()
	if len(hosts) == 0 { // 无域名场景不该逼用户填东西:自动用本机探测到的公网 IP / 入口地址
		hosts = r.autoCertHosts()
	}
	if len(hosts) == 0 {
		return errors.New("没有探测到本机公网 IP,请手动填写服务器 IP")
	}
	certFile, keyFile := r.storedPaths(SelfSignedName)
	if err := certutil.GenerateSelfSigned(hosts, certFile, keyFile, 3650); err != nil {
		return err
	}
	if err := r.saveCertRow(model.Cert{Name: SelfSignedName, Source: "selfsign", CertFile: certFile, KeyFile: keyFile}); err != nil {
		return err
	}
	r.cert.logf("自签证书已生成: %s,包含地址 %s(用于线路入站;订阅里每个节点会自动带允许不安全标记)", certFile, strings.Join(hosts, ", "))
	values := map[string]string{}
	if targets.Lines {
		values["certSource"] = "selfsign"
	}
	return r.afterCertChange(certFile, keyFile, "", targets, values)
}

// autoCertHosts 自签证书默认包含的地址:本机公网 IP(v4/v6)、本机节点手填的连接地址、已设置的域名。
// 客户端连哪个地址、证书里就要有哪个地址,否则即使允许不安全也可能被某些客户端拒绝。
func (r *Runner) autoCertHosts() []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		for _, h := range strings.Split(v, ",") {
			h = strings.TrimSpace(h)
			if h != "" && !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
	}
	add(r.setting("publicIp"))
	add(r.setting("publicIp6")) // 双栈机器的 IPv6(服务器选了"自动地址用 IPv6"时客户端连的就是它)
	var local model.Node
	if err := r.db.Where("is_local = ?", true).First(&local).Error; err == nil {
		add(local.PublicIP)
		add(local.PublicIP6)
		add(local.Addr)
		add(local.Domain)
	}
	add(r.setting("webDomain"))
	return out
}

// ErrShadowsAutoRenew 要添加的外部证书和库里一张面板签发、开着自动续期的证书同名:换过去之后那张就不再自动续期,
// 要用户确认(UseExternalCertForce)。以前一声不吭就换了,自动续期从此关掉(审计 I2)。
var ErrShadowsAutoRenew = errors.New("同名证书开着自动续期")

// UseExternalCert 使用服务器上已有的证书(如 certbot / nginx / 商业证书):只记录路径,不复制文件,
// 证书续期后覆盖原文件即可,面板与订阅会自动换用(线路入站在下次重载时生效)。
// 库里同名的证书是面板签发、开着自动续期的,先拒绝(ErrShadowsAutoRenew),确认后用 UseExternalCertForce。
func (r *Runner) UseExternalCert(certFile, keyFile string, targets CertTargets) error {
	return r.useExternalCert(certFile, keyFile, targets, false)
}

// UseExternalCertForce 同 UseExternalCert,同名证书开着自动续期也照样换(用户确认过):那张的自动续期随之关掉。
func (r *Runner) UseExternalCertForce(certFile, keyFile string, targets CertTargets) error {
	return r.useExternalCert(certFile, keyFile, targets, true)
}

func (r *Runner) useExternalCert(certFile, keyFile string, targets CertTargets, force bool) error {
	r.certOpMu.Lock()
	defer r.certOpMu.Unlock()
	certFile, keyFile = strings.TrimSpace(certFile), strings.TrimSpace(keyFile)
	if certFile == "" || keyFile == "" {
		return errors.New("请填写证书与私钥的完整路径")
	}
	if err := certutil.Verify(certFile, keyFile); err != nil {
		return err
	}
	info := acme.Info(certFile)
	if info.Exists && info.DaysLeft < 0 {
		return fmt.Errorf("该证书已于 %s 过期", info.NotAfter.Format("2006-01-02"))
	}
	domain := ""
	if len(info.DNSNames) > 0 {
		domain = info.DNSNames[0]
	}
	name := certNameOf(info, certFile)
	if info.SelfSigned { // 用户自己的自签文件:不能和面板生成的那张抢 self-signed 这个名字
		name = strings.ToLower(strings.TrimSuffix(filepath.Base(certFile), filepath.Ext(certFile)))
	}
	var cur model.Cert
	shadow := r.db.Where("name = ?", name).First(&cur).Error == nil && cur.Source == "acme" && cur.AutoRenew
	if shadow && !force {
		return fmt.Errorf("%w:证书库里的 %s 是面板签发的,开着自动续期;换成服务器上的这张,它就不再自动续期", ErrShadowsAutoRenew, name)
	}
	if err := r.saveCertRow(model.Cert{Name: name, Source: "external", CertFile: certFile, KeyFile: keyFile}); err != nil {
		return err
	}
	r.cert.logf("已添加服务器上的证书 %s(%s,剩余 %d 天)", certFile, info.Subject, info.DaysLeft)
	if shadow {
		r.cert.logf("%s 原来是面板签发、自动续期的,换成服务器上的这张后不再自动续期", name)
	}
	values := map[string]string{}
	if targets.Lines {
		values["certSource"] = "external"
	}
	return r.afterCertChange(certFile, keyFile, domain, targets, values)
}

// RestartSub 用当前设置重启订阅服务(端口/证书变更后)。
func (r *Runner) RestartSub() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.subSrv != nil {
		r.subSrv.Stop()
	}
	time.Sleep(200 * time.Millisecond)
	r.subSrv = r.newSubServer()
	return r.subSrv.Start()
}
