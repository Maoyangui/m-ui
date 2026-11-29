package web

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Maoyangui/m-ui/brand"
	"github.com/Maoyangui/m-ui/camo"
	"github.com/Maoyangui/m-ui/creds"
	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/ha"
	"github.com/Maoyangui/m-ui/hop"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/ops"
	"github.com/Maoyangui/m-ui/reach"
	"github.com/Maoyangui/m-ui/render"
	"github.com/Maoyangui/m-ui/runner"
	"github.com/Maoyangui/m-ui/safe"
	"github.com/Maoyangui/m-ui/sub"
	"github.com/Maoyangui/m-ui/tz"

	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	"gopkg.in/yaml.v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// randomBase64 生成 n 字节随机数据的 base64(shadowsocks 密码要求)。
func randomBase64(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(b)
}

// pathID 取出 /api/xxx/<id> 里的 id。
func pathID(r *http.Request, prefix string) (uint, error) {
	idx := strings.Index(r.URL.Path, prefix)
	if idx < 0 {
		return 0, errors.New("路径无效")
	}
	rest := r.URL.Path[idx+len(prefix):]
	rest = strings.Trim(rest, "/")
	if rest == "" {
		return 0, errors.New("缺少 id")
	}
	id, err := strconv.ParseUint(rest, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("id 无效: %s", rest)
	}
	return uint(id), nil
}

// ---- 状态 ----

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	var lineCount, linesEnabled, upstreamCount, userCount, enabledUsers, resellerUsers int64
	s.db.Model(&model.Line{}).Count(&lineCount)
	s.db.Model(&model.Line{}).Where("enabled = ?", true).Count(&linesEnabled)
	s.db.Model(&model.Upstream{}).Count(&upstreamCount)
	// 用户数与用户页同口径:只算直属用户,代理的单独给一个数
	s.db.Model(&model.User{}).Where("COALESCE(reseller_id,0) = 0").Count(&userCount)
	s.db.Model(&model.User{}).Where("COALESCE(reseller_id,0) = 0 AND enabled = ?", true).Count(&enabledUsers)
	s.db.Model(&model.User{}).Where("reseller_id > 0").Count(&resellerUsers)

	var totalUp, totalDown int64
	s.db.Model(&model.User{}).Select("COALESCE(SUM(up+total_up),0)").Scan(&totalUp)
	s.db.Model(&model.User{}).Select("COALESCE(SUM(down+total_down),0)").Scan(&totalDown)

	if rid := scope(r); rid > 0 {
		writeJSON(w, http.StatusOK, s.resellerStatus(r, rid))
		return
	}
	status := map[string]interface{}{
		"role":          s.role(),
		"coreRunning":   s.run.CoreRunning(),
		"blocked":       s.run.BlockedInbounds(), // 本机上端口被别的程序占着、因此没开的入站(没有为 null)
		"realityError":  s.run.RealityError(),    // 本机自己的 Reality 握手目标连不上了(没单独设、正常时为空)
		"fw":            s.reportFw(),            // 本机的防火墙状况(缓存的那份;刚启动还没量完为 null):规则没落成时概况、服务器页要提醒
		"uptime":        s.run.Uptime(),
		"lines":         lineCount,
		"upstreams":     upstreamCount,
		"users":         userCount,
		"enabledUsers":  enabledUsers,
		"trafficUp":     totalUp,
		"trafficDown":   totalDown,
		"domain":        s.setting("webDomain"),
		"timezone":      s.panelLocation().String(),
		"goroutines":    runtime.NumGoroutine(),
		"version":       Version,
		"repo":          brand.Repo,
		"onlineUsers":   len(mergeIPs(s.run.Onlines().Users, s.run.Hub().RemoteOnlineUsers())), // 含副机上的在线用户
		"linesEnabled":  linesEnabled,
		"resellerUsers": resellerUsers,
	}
	// 快速开始清单用
	var nodeCount, planCount int64
	s.db.Model(&model.Node{}).Count(&nodeCount)
	s.db.Model(&model.Plan{}).Count(&planCount)
	ci := s.run.CertInfo()
	status["nodes"] = nodeCount
	status["plans"] = planCount
	status["certExists"] = ci.Exists
	status["certSelfSigned"] = ci.SelfSigned
	status["certDaysLeft"] = ci.DaysLeft
	status["tgEnabled"] = s.run.Notifier().Enabled()
	status["defaultPassword"] = s.setting("adminDefault") == "true"
	status["selfSigned"] = s.loginSelfSigned(r, false) // 这次打开面板时浏览器看到的是自签证书:退出登录后登录页照样写说明(见 login_tls_note.go)
	status["panelTLS"] = s.setting("webCertFile") != ""
	status["subTLS"] = s.setting("subCertFile") != ""
	status["subPort"] = s.settingInt("subPort", 2056)
	status["subPath"] = s.setting("subPath")
	status["webPort"] = s.settingInt("webPort", 2053)
	status["webPath"] = s.basePath()
	status["reload"] = s.run.ReloadStatus()   // 最近一次重载:失败会在页面顶部常驻提示
	status["certAlerts"] = s.run.CertAlerts() // 续期失败、正用着又快到期的证书(主机连副机的一起):页面顶部提示
	if n := s.run.RestoreNotice(); n != nil { // 上次还原放进数据目录的证书副本(没有谁续)、还缺的:页面顶部提示一次,点「知道了」才消
		status["restore"] = n
	}
	// 本机部署了几条线路(两种角色都给):概况「本机 · 数据面」卡用(用户 N7);副机的「线路」卡也按它算
	localLines, localLinesOn := s.localLineCounts()
	status["coreLines"], status["coreLinesEnabled"] = localLines, localLinesOn
	if !s.run.IsNode() {
		status["reachBad"] = s.run.Reach().Bad() // 大陆连通异常的服务器:概览页顶部提示
		// IPv6 入站不通的服务器(只算 down,和服务器页同一份;没有时是空数组,主机上这个键始终在):概况"需要处理"用,不并进 reachBad
		status["v6Bad"] = s.run.Reach().V6Bad()
		status["attention"] = s.attention()          // 概况「需要处理」:用户快到期 / 流量将尽、代理额度、定时备份(60 秒缓存)
		status["reachState"] = s.run.Reach().State() // 大陆连通检测自己有没有在跑(停摆时概况不能说"一切正常")
	} else {
		// 副机:主机最近一次联系本机的时间、本机流量记账连续失败的轮数(概况「需要处理」与「与主机同步」卡用)
		if at := s.hubSeenAt.Load(); at > 0 {
			status["hubSeenAt"] = at
		} else if s.setting("hubRevision") != "" && s.startedAt > 0 { // 配过对,但本次启动以来主机还没联系过(hubSeenAt 只在内存里)
			status["hubQuietSince"] = s.startedAt
		}
		status["ledgerFails"] = s.run.LedgerFailures()
		// 最近一次没应用成主机推来的配置(版本太低被拒收、数据面应用失败),之后应用成功就清掉
		if msg, at := s.applyRes.get(); msg != "" {
			status["applyErr"], status["applyErrAt"] = msg, at
		}
		// 副机库里有主机下发的全部线路,本机只跑部署到自己的那些:概况的「线路」卡按本机算
		status["linesLocal"], status["linesLocalEnabled"] = localLines, localLinesOn
	}
	// 数据目录所在盘的总量与剩余(概况「本机负载」卡):一次 statfs;取不到(Windows 开发机)就不给
	if d := s.run.DiskStat(); d != nil {
		status["disk"] = d
	} else if total, free := ops.DiskUsage(s.run.DataDir()); total > 0 {
		status["disk"] = map[string]int64{"total": total, "free": free}
	}
	if h := s.haSvc(); h != nil { // 主机容灾的小结(页面顶部的提示、角色标签用;判定仍看 nodeMode)
		status["ha"] = h.Summary()
	}
	status["singBox"] = singBoxVersion
	status["dbSize"] = dbFileSize(s.run.DBPath())
	if st := s.lastUpgrade(); st != nil { // 上次一键更新回滚过:页面顶部要明说,管理员点"知道了"才消
		status["upgrade"] = st
	}
	if pct, ok := cpuPercent(); ok { // 固定 5 秒窗口取值,不随面板刷新频率变化,见 cpu_sample.go
		status["cpu"] = pct
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		status["memUsed"], status["memTotal"] = vm.Used, vm.Total
	}
	if bt, err := host.BootTime(); err == nil {
		status["bootTime"] = bt
	}
	writeJSON(w, http.StatusOK, status)
}

// singBoxVersion 内嵌的 sing-box 版本,从构建信息里读(设置页"关于"展示,不再手写)。
var singBoxVersion = func() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, d := range bi.Deps {
			if d.Path == "github.com/sagernet/sing-box" {
				return strings.TrimPrefix(d.Version, "v")
			}
		}
	}
	return ""
}()

// dbFileSize 数据库文件占用(含尚未并回的 WAL),概览"数据面"卡里给一眼。
func dbFileSize(path string) int64 {
	var n int64
	for _, p := range []string{path, path + "-wal"} {
		if st, err := os.Stat(p); err == nil {
			n += st.Size()
		}
	}
	return n
}

// role 返回本机角色:master(主/香港) 或 node(副/台湾)。
// panelLocation 面板时区(设置 timezone,默认 Asia/Shanghai):所有时间按它显示与对齐。
func (s *Server) panelLocation() *time.Location { return tz.Location(s.setting("timezone")) }

func (s *Server) role() string {
	if strings.EqualFold(s.setting("nodeMode"), "true") {
		return "node"
	}
	return "master"
}

// ---- 线路 ----

func (s *Server) handleLines(w http.ResponseWriter, r *http.Request) {
	rid := scope(r)
	if rid > 0 && r.Method != http.MethodGet {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权限"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		var lines []model.Line
		q := s.db.Order("sort asc, id asc")
		if rid > 0 {
			q = q.Where("id IN (SELECT line_id FROM reseller_lines WHERE reseller_id = ?)", rid)
		}
		q.Find(&lines)
		if rid > 0 { // 代理只需要名字、协议与部署到的服务器(选择器按入口展开),服务端凭据一律不给
			// Relays:这条线路现在发进订阅的中转入口(只给编号、名字、出口那台),代理给用户勾节点时用;地址、端口不给
			type relay struct {
				Id   int    `json:"id"`
				Name string `json:"name"`
				To   uint   `json:"to"`
			}
			type slim struct {
				Id       uint            `json:"id"`
				Name     string          `json:"name"`
				Protocol string          `json:"protocol"`
				Port     int             `json:"port"`
				Enabled  bool            `json:"enabled"`
				NodeIds  json.RawMessage `json:"nodeIds"`
				Relays   []relay         `json:"relays"`
			}
			var nodes []model.Node
			s.db.Select("id, name").Find(&nodes)
			nodeName := make(map[uint]string, len(nodes))
			for _, n := range nodes {
				nodeName[n.Id] = n.Name
			}
			out := make([]slim, 0, len(lines))
			for _, l := range lines {
				relays := []relay{}
				opts := model.ParseNodeOpts(l.NodeOpts)
				for _, f := range model.ParseForwards(l.Forwards) {
					if f.Id <= 0 || f.Off || opts[model.ForwardKey(f.Id)].Hidden {
						continue
					}
					name := strings.TrimSpace(f.Name)
					if name == "" {
						name = nodeName[f.Via] // 集群里的中转:那台的名字;别处的中转没起名字就只写编号(地址不给代理看)
					}
					if name == "" {
						name = "#" + strconv.Itoa(f.Id)
					}
					relays = append(relays, relay{f.Id, name, f.To})
				}
				out = append(out, slim{l.Id, l.Name, l.Protocol, l.Port, l.Enabled, l.NodeIds, relays})
			}
			writeJSON(w, http.StatusOK, out)
			return
		}
		// 附带上游名与用户数,便于前端直接展示
		type row struct {
			model.Line
			UpstreamName string `json:"upstreamName"`
			UserCount    int64  `json:"userCount"`
		}
		out := make([]row, 0, len(lines))
		for _, l := range lines {
			rr := row{Line: l, UpstreamName: "direct"}
			if l.UpstreamId != 0 {
				var name string
				s.db.Model(&model.Upstream{}).Select("name").Where("id = ?", l.UpstreamId).Scan(&name)
				if name != "" {
					rr.UpstreamName = name
				}
			}
			s.db.Model(&model.UserLine{}).Where("line_id = ?", l.Id).Count(&rr.UserCount)
			out = append(out, rr)
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPost:
		var p struct {
			model.Line
			AssignAll bool `json:"assignAll"` // 新线路直接分配给全部现有用户
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			badRequest(w, err)
			return
		}
		line := p.Line
		if err := s.validateLine(&line); err != nil {
			badRequest(w, err)
			return
		}
		if err := s.dryRunLine(&line); err != nil {
			badRequest(w, err)
			return
		}
		line.Id = 0
		enabled := line.Enabled // Create 会把 default:true 字段的 false 写成 true 并回填,先记下本意
		if line.Sort == 0 {
			var maxSort int
			s.db.Model(&model.Line{}).Select("COALESCE(MAX(sort),0)").Scan(&maxSort)
			line.Sort = maxSort + 1
		}
		// 整套配置通过 sing-box 干跑才落库:通不过就什么都不留,绝不让一条坏线路留在库里拖垮后续所有重载。
		// 干跑在事务外做(见 commitValidated),排队等干跑时不占数据库写锁
		err := s.commitValidated(func(tx *gorm.DB) error {
			line.Id, line.Enabled = 0, enabled // 可能要写第二遍:每遍都从同样的输入写起
			if err := tx.Create(&line).Error; err != nil {
				return err
			}
			// 建线路时取消了「启用」:以前这里不管,建出来的线路是启用的,端口照样开出来
			if !enabled {
				if err := tx.Model(&model.Line{}).Where("id = ?", line.Id).Update("enabled", false).Error; err != nil {
					return err
				}
				line.Enabled = false
			}
			if p.AssignAll {
				return assignLineToMainUsers(tx, line.Id)
			}
			return nil
		})
		if err != nil {
			badRequest(w, err)
			return
		}
		s.audit(r, "line", "create", line.Name)
		s.reloadAll("新增线路 " + line.Name)
		s.recheckLineUpstreamsSoon(line)
		writeJSON(w, http.StatusOK, line)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	}
}

func (s *Server) handleLineItem(w http.ResponseWriter, r *http.Request) {
	// /lines/sort 由专门的处理函数负责
	if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/sort") {
		s.handleLineSort(w, r)
		return
	}
	if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/batch") {
		s.handleLineBatch(w, r)
		return
	}
	if s.dispatchLineSubroute(w, r) {
		return
	}
	if p := strings.TrimSuffix(r.URL.Path, "/"); strings.HasSuffix(p, "/detail") {
		// 只认 /lines/{数字}/detail;/lines/detail 这种没有编号的按普通路径处理(切片前先确认编号段在)
		if i := strings.LastIndex(p, "/lines/"); i >= 0 && i+len("/lines/") <= len(p)-len("/detail") {
			if id, err := strconv.ParseUint(p[i+len("/lines/"):len(p)-len("/detail")], 10, 64); err == nil {
				s.handleLineDetail(w, r, uint(id))
				return
			}
		}
	}
	id, err := pathID(r, "/lines/")
	if err != nil {
		badRequest(w, err)
		return
	}
	switch r.Method {
	case http.MethodPut:
		var raw json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			badRequest(w, err)
			return
		}
		var line model.Line
		if err := json.Unmarshal(raw, &line); err != nil {
			badRequest(w, err)
			return
		}
		cols := []string{"name", "protocol", "port", "upstream_id", "options", "addrs", "node_ids", "tls", "transport", "enabled"}
		// 分流规则、IP 版本只在请求里带了这个字段时才改:外部程序按老格式改线路(不知道有这些字段)不能把它们清掉
		var keys map[string]json.RawMessage
		if json.Unmarshal(raw, &keys) == nil {
			if _, ok := keys["routeRules"]; ok {
				cols = append(cols, "route_rules")
			}
			if _, ok := keys["nodeFamily"]; ok {
				cols = append(cols, "node_family")
			}
		}
		// 中转入口同理:请求里没带就沿用库里的(照样按新的部署范围、端口再校验一遍),带了才改
		if _, ok := keys["forwards"]; ok {
			cols = append(cols, "forwards")
		} else {
			var cur model.Line
			if s.db.Select("forwards").First(&cur, id).Error == nil {
				line.Forwards = cur.Forwards
			}
		}
		// 节点设置(哪个节点不输出到订阅等):请求里没带就沿用库里的。无论带没带都按新的部署范围、中转入口规整后写回 ——
		// 入口删了、服务器撤了,它们的键跟着清掉(入口编号以后可能被新入口用上,不能留着旧设置)
		if _, ok := keys["nodeOpts"]; !ok {
			var cur model.Line
			if s.db.Select("node_opts").First(&cur, id).Error == nil {
				line.NodeOpts = cur.NodeOpts
			}
		}
		cols = append(cols, "node_opts")
		line.Id = id
		if err := s.validateLine(&line); err != nil {
			badRequest(w, err)
			return
		}
		if err := s.dryRunLine(&line); err != nil {
			badRequest(w, err)
			return
		}
		var widened *scopeWidened
		err := s.commitValidated(func(tx *gorm.DB) error { // 干跑通过才提交,干跑时不占写锁(见 commitValidated)
			if err := tx.Model(&model.Line{}).Where("id = ?", id).Select(cols).Updates(line).Error; err != nil {
				return err
			}
			// 部署服务器收窄了:指向已撤服务器的分配 / 授权 / 套餐范围一并整理(只剩已撤的改回全部并点名)
			var err error
			widened, err = fixLineScopesTx(tx, id, deployNodeIDs(line.NodeIds))
			if err != nil {
				return err
			}
			// 用户「不要哪个节点」的记录:节点已经不在(入口删了、服务器撤了)的清掉
			return pruneLineHidesTx(tx, id, s.lineNodeKeys(line))
		})
		if err != nil {
			badRequest(w, err)
			return
		}
		s.audit(r, "line", "update", line.Name)
		if !widened.empty() {
			s.audit(r, "line", "scope:widen", map[string]interface{}{"line": line.Name, "widened": widened})
		}
		s.reloadAll("修改线路 " + line.Name)
		s.syncRelays()                   // 端口、协议参数变了,用它当上游的跟着改
		s.recheckLineUpstreamsSoon(line) // 新用上的上游、新部署到的服务器:不等下一轮巡检,先补测一次
		writeJSON(w, http.StatusOK, struct {
			model.Line
			ScopeWidened *scopeWidened `json:"scopeWidened,omitempty"`
		}{line, widened})
	case http.MethodDelete:
		var line model.Line
		s.db.First(&line, id)
		var relay model.Upstream
		if s.db.Where("from_line = ?", id).First(&relay).Error == nil {
			badRequest(w, fmt.Errorf("上游「%s」用着这条线路,先删掉或改掉它", relay.Name))
			return
		}
		err := s.db.Transaction(func(tx *gorm.DB) error { // 线路和它的分配、授权一起删,不留半截
			if err := tx.Delete(&model.Line{}, id).Error; err != nil {
				return err
			}
			for _, t := range []interface{}{&model.UserLine{}, &model.UserLineNode{}, &model.UserLineHide{}, &model.ResellerLine{}, &model.ResellerLineNode{}} {
				if err := tx.Where("line_id = ?", id).Delete(t).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			badRequest(w, err)
			return
		}
		s.audit(r, "line", "delete", line.Name)
		s.reloadAll("删除线路 " + line.Name)
		writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	}
}

// assignLineToMainUsers 新线路直接分配给主面板的全部现有用户。
// 代理名下的用户不在内:他们只能用主面板授权给代理的线路,新线路此时还没授权给任何代理。
func assignLineToMainUsers(tx *gorm.DB, lineID uint) error {
	var userIds []uint
	if err := tx.Model(&model.User{}).Where("COALESCE(reseller_id,0) = 0").Pluck("id", &userIds).Error; err != nil {
		return err
	}
	for _, uid := range userIds {
		if err := tx.Create(&model.UserLine{UserId: uid, LineId: lineID}).Error; err != nil {
			return err
		}
	}
	return nil
}

// validateFullConfig 用事务内的当前数据渲染整套 sing-box 配置并干跑初始化。
// 单条入站/出站的 parse 校验抓不住"初始化才报错"的问题(如 ss2022 缺 PSK),
// 而这类错误会让之后每一次重载都失败,所以保存前必须整体干跑一遍。
// 保存走 commitValidated(干跑在事务外);这里给"就地校验当前库"的场合用。
func validateFullConfig(tx *gorm.DB, cert render.NodeCert) error {
	raw, err := renderFullConfig(tx, cert)
	if err != nil {
		return err
	}
	return dryRunFullConfig(raw)
}

// validateLine 校验线路必填项与唯一性(端口/名称)。
func (s *Server) validateLine(line *model.Line) error {
	line.Name = strings.TrimSpace(line.Name)
	if line.Name == "" {
		return errors.New("线路名称不能为空")
	}
	if _, ok := render.Protocols[line.Protocol]; !ok {
		return fmt.Errorf("不支持的协议: %s", line.Protocol)
	}
	if len(line.Tls) > 0 {
		var probe map[string]interface{}
		if err := json.Unmarshal(line.Tls, &probe); err != nil {
			return fmt.Errorf("TLS 配置不是合法 JSON: %w", err)
		}
		// REALITY 没填 short_id 就补一个:入站默认接受空 short_id,等于只靠公钥认人,弱了一截
		if mode, _ := probe["mode"].(string); mode == "reality" {
			r, _ := probe["reality"].(map[string]interface{})
			if r == nil {
				r = map[string]interface{}{}
			}
			changed := false
			if ids, _ := r["short_ids"].([]interface{}); len(ids) == 0 {
				r["short_ids"] = []string{creds.ShortID()}
				changed = true
			}
			// 公钥一律由私钥算出,不收前端传来的:以前私钥能手改、公钥只读,手改私钥后服务端用新私钥、
			// 订阅里还是旧公钥,客户端全部握手失败(审计 E3)。私钥顺带规范成 base64 RawURL。
			if pk, _ := r["private_key"].(string); strings.TrimSpace(pk) != "" {
				norm, pub, err := creds.RealityPublicKey(pk)
				if err != nil {
					return fmt.Errorf("REALITY 私钥不对:%v。要 32 字节的 base64(和 xray x25519、sing-box generate reality-keypair 生成的一样);不确定就点「生成」", err)
				}
				if r["private_key"] != norm || r["public_key"] != pub {
					r["private_key"], r["public_key"] = norm, pub
					changed = true
				}
			}
			if changed {
				probe["reality"] = r
				if b, err := json.Marshal(probe); err == nil {
					line.Tls = b
				}
			}
		}
	}
	// 协议和加密方式配不上的(Hysteria2 配 Reality 之类)在这里拦:有的入站起不来还连累别的线路,有的订阅给不出能用的节点,
	// 而保存前的干跑只构造不启动,都查不出来(见 render/combo.go)
	if err := render.CheckCombo(*line); err != nil {
		return err
	}
	if len(line.Transport) > 0 {
		var probe map[string]interface{}
		if err := json.Unmarshal(line.Transport, &probe); err != nil {
			return fmt.Errorf("传输配置不是合法 JSON: %w", err)
		}
	}
	if len(line.NodeIds) > 0 {
		var ids []uint
		if err := json.Unmarshal(line.NodeIds, &ids); err != nil {
			return fmt.Errorf("服务器列表格式错误: %w", err)
		}
		if len(ids) == 0 {
			line.NodeIds = nil // 空 = 全部服务器
		}
	}
	if line.Port < 1 || line.Port > 65535 {
		return errors.New("端口需在 1-65535 之间")
	}
	// 干跑校验不绑定端口,和本机面板/订阅/代理面板撞号要等数据面启动才炸,在这里先拦。
	// 只部署在别的服务器上的线路不占本机端口,和本机这几个端口无关(I3)
	if err := s.checkServicePorts(*line); err != nil {
		return err
	}
	// 线路之间撞端口(只看部署范围有交集的服务器):后面的 bind 探测只会说"被别的程序占用",
	// 这里先把占着端口的那条线路点名
	if name := s.lineOnPort(line); name != "" {
		return fmt.Errorf("端口 %d 已被线路%s占用,换一个", line.Port, name)
	}
	// 部署范围里的服务器上,别的线路的中转入口占着这个端口(中转入口见 line_forwards.go)
	var named []model.Node
	s.db.Select("id, name").Order("sort asc, id asc").Find(&named)
	if err := s.forwardOnLinePort(*line, s.forwardRefs(line.Id), named); err != nil {
		return err
	}
	// 走 UDP 的线路端口不能落进别的 hysteria2 线路的端口跳跃范围:那段 UDP 端口被 nft 整段转给那条线路,
	// 这条线路建好了也收不到包,干跑照样通过、面板毫无提示(审计 MB04)
	if usesUDP(line.Protocol) {
		if name, rng := s.hopCovering(line); name != "" {
			return fmt.Errorf("端口 %d 落在线路「%s」的端口跳跃范围 %s 里,UDP 包会被转给那条线路,换一个", line.Port, name, rng)
		}
	}
	// HTTP 验证每次续期都要临时占 TCP 80:新占用 80 的线路(新建或改端口)部署到有这种证书的服务器上就拦下
	// (以前一条走 CDN 的 80 线路推到全部服务器,这些证书从此天天续期失败)。原本就在 80 上的线路不拦:
	// 续期前的预检会点它的名,证书页也会提示
	if err := s.checkHTTP01Port(line); err != nil {
		return err
	}
	// 机器上可能还跑着别的项目:端口有变化时试着监听一次,占着就别让它进库
	// (端口没改的编辑不测——那时占着它的正是本机运行中的数据面;
	//  不部署在本机的线路也不测——本机数据面可能正用着这个端口跑另一条线路)
	if s.portChanged(line) && render.LineOnNode(*line, s.localNodeID()) && !s.linePortBindable(line.Port) {
		return fmt.Errorf("端口 %d 已被本机其它程序占用,换一个", line.Port)
	}
	// 部署范围里的副机上新占用的端口:让那几台自己试着监听一次(问不到不拦)
	if err := s.linePortBusyRemote(line); err != nil {
		return err
	}
	if len(line.Options) == 0 || strings.TrimSpace(string(line.Options)) == "null" { // null 同上,见 validateUpstream
		line.Options = json.RawMessage("{}")
	}
	var probe map[string]interface{}
	if err := json.Unmarshal(line.Options, &probe); err != nil {
		return fmt.Errorf("协议参数不是合法 JSON: %w", err)
	}
	if line.Protocol == "hysteria2" {
		if ph, _ := probe["port_hopping"].(string); strings.TrimSpace(ph) != "" {
			n, err := hop.Normalize(ph)
			if err != nil {
				return err
			}
			probe["port_hopping"] = n
			var others []model.Line
			s.db.Where("protocol = ? AND id != ?", "hysteria2", line.Id).Find(&others)
			var rules []hop.Rule
			a, b, _ := hop.ParseRange(n)
			rules = append(rules, hop.Rule{From: a, To: b, Port: line.Port})
			for _, o := range others {
				var oo struct {
					PortHopping string `json:"port_hopping"`
				}
				if json.Unmarshal(o.Options, &oo) == nil && oo.PortHopping != "" {
					if x, y, err := hop.ParseRange(oo.PortHopping); err == nil {
						rules = append(rules, hop.Rule{From: x, To: y, Port: o.Port})
					}
				}
			}
			var ports []int
			s.db.Model(&model.Line{}).Where("id != ?", line.Id).Pluck("port", &ports)
			for _, r := range s.forwardRefs(0) { // 集群中转入口的端口同样不能被端口跳跃范围盖住(从严:不分在哪台)
				if r.Network != "tcp" {
					ports = append(ports, r.Port)
				}
			}
			if err := hop.Overlaps(rules, ports); err != nil {
				return err
			}
			if b, err := json.Marshal(probe); err == nil {
				line.Options = b
			}
		} else if _, has := probe["port_hopping"]; has {
			delete(probe, "port_hopping")
			if b, err := json.Marshal(probe); err == nil {
				line.Options = b
			}
		}
	}
	if line.Protocol == "shadowsocks" {
		m, _ := probe["method"].(string)
		if m == "" {
			return errors.New("shadowsocks 线路必须设置 method")
		}
		if err := render.SSMethodProblem(m); err != nil {
			return err
		}
		// 2022 系列需要服务端 PSK(aes-128 为 16 字节,其余 32 字节),留空则自动生成
		if strings.HasPrefix(m, "2022-") {
			if p, _ := probe["password"].(string); p == "" {
				n := 32
				if strings.Contains(m, "aes-128") {
					n = 16
				}
				probe["password"] = randomBase64(n)
				if b, err := json.Marshal(probe); err == nil {
					line.Options = b
				}
			}
		}
	}
	// 名称全局唯一(端口在上面已按线路点名拦过)
	dup := s.db.Model(&model.Line{}).Where("name = ?", line.Name)
	if line.Id != 0 {
		dup = dup.Where("id != ?", line.Id)
	}
	var n int64
	dup.Count(&n)
	if n > 0 {
		return errors.New("线路名称已被占用")
	}
	if line.UpstreamId != 0 {
		var exists int64
		s.db.Model(&model.Upstream{}).Where("id = ?", line.UpstreamId).Count(&exists)
		if exists == 0 {
			return errors.New("指定的上游不存在")
		}
	}
	rules, err := render.ParseRouteRules(line.RouteRules)
	if err != nil {
		return err
	}
	for i, r := range rules {
		if r.To > 0 {
			var exists int64
			s.db.Model(&model.Upstream{}).Where("id = ?", r.To).Count(&exists)
			if exists == 0 {
				return fmt.Errorf("第 %d 条分流规则指向的上游不存在", i+1)
			}
		}
	}
	line.RouteRules = nil // 存整理过的(去空白、去重);没有规则就存空
	if len(rules) > 0 {
		line.RouteRules, _ = json.Marshal(rules)
	}
	if p := sub.RelayLoop(s.db, *line); p != "" {
		return fmt.Errorf("这样会绕成环,流量出不去:%s", p)
	}
	family, err := model.NormNodeFamily(line.NodeFamily)
	if err != nil {
		return err
	}
	line.NodeFamily = family
	addrs, err := normLineAddrs(line.Addrs)
	if err != nil {
		return err
	}
	line.Addrs = addrs
	var old *model.Line
	if line.Id != 0 {
		var cur model.Line
		if s.db.First(&cur, line.Id).Error == nil {
			old = &cur
		}
	}
	if err := s.normForwards(line, old); err != nil {
		return err
	}
	return s.normNodeOpts(line)
}

// handleLineSort 批量保存拖拽后的顺序。
func (s *Server) handleLineSort(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	var ids []uint
	if err := json.NewDecoder(r.Body).Decode(&ids); err != nil {
		badRequest(w, err)
		return
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		for i, id := range ids {
			if err := tx.Model(&model.Line{}).Where("id = ?", id).Update("sort", i+1).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		badRequest(w, err)
		return
	}
	s.audit(r, "line", "sort", ids)
	// 顺序只影响订阅展示,不需要重启数据面
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

// ---- 上游 ----

// upstreamOrder 上游列表的顺序:拖过的按拖出来的顺序排在前面(sort 从 1 起),没排过的(sort = 0:从没拖过、或拖完以后新加的)
// 接在后面、按添加的先后。线路编辑框里的上游下拉也是这个顺序。
const upstreamOrder = "CASE WHEN sort > 0 THEN 0 ELSE 1 END, sort asc, id asc"

// handleUpstreamSort POST /upstreams/sort [id, …]:保存拖动后的顺序(和线路页的拖动排序一样)。只是面板里的显示顺序,
// 不动数据面、不影响订阅。
func (s *Server) handleUpstreamSort(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	var ids []uint
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&ids); err != nil {
		badRequest(w, err)
		return
	}
	seen := make(map[uint]bool, len(ids))
	for _, id := range ids {
		if id == 0 || seen[id] {
			badRequest(w, errors.New("顺序里有重复或无效的上游"))
			return
		}
		seen[id] = true
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		for i, id := range ids {
			if err := tx.Model(&model.Upstream{}).Where("id = ?", id).Update("sort", i+1).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		badRequest(w, err)
		return
	}
	s.audit(r, "upstream", "sort", ids)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

func (s *Server) handleUpstreams(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var ups []model.Upstream
		s.db.Order(upstreamOrder).Find(&ups)
		// 线路上游:带上现在连不上的原因(线路停用了、服务器下线了),别等用户断网才发现
		type row struct {
			model.Upstream
			RelayProblem string        `json:"relayProblem,omitempty"`
			Source       *upSourceView `json:"source,omitempty"` // 从哪个外部节点加来的(全部测不通时会跟着订阅改,见 upstream_follow.go)
		}
		srcs := s.upstreamSources()
		out := make([]row, 0, len(ups))
		for _, u := range ups {
			rr := row{Upstream: u, Source: srcs[u.Id]}
			if u.FromLine > 0 {
				rr.RelayProblem = sub.RelayProblem(s.db, u)
			}
			rr.RelayCreds = nil // 面板用不到,不往浏览器发
			out = append(out, rr)
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPost:
		var up model.Upstream
		if err := json.NewDecoder(r.Body).Decode(&up); err != nil {
			badRequest(w, err)
			return
		}
		up.Id, up.RelayCreds = 0, nil
		if up.FromLine > 0 {
			if err := s.prepareRelayUpstream(&up); err != nil {
				badRequest(w, err)
				return
			}
		}
		if err := s.validateUpstream(&up); err != nil {
			badRequest(w, err)
			return
		}
		if err := s.dryRunUpstream(&up); err != nil {
			badRequest(w, err)
			return
		}
		err := s.commitValidated(func(tx *gorm.DB) error { // 干跑通过才提交,干跑时不占写锁(见 commitValidated)
			up.Id = 0 // 可能要写第二遍:每遍都从同样的输入写起
			if err := tx.Create(&up).Error; err != nil {
				return err
			}
			if up.FromLine > 0 { // 出站里要带自己的 id 算出来的用户名,建好才知道
				if err := sub.FillRelay(tx, &up); err != nil {
					return err
				}
				return tx.Model(&model.Upstream{}).Where("id = ?", up.Id).Updates(map[string]interface{}{"type": up.Type, "options": up.Options}).Error
			}
			return nil
		})
		if err != nil {
			badRequest(w, err)
			return
		}
		s.audit(r, "upstream", "create", up.Name)
		if up.FromLine > 0 {
			s.reloadUsers("线路上游 " + up.Name) // 目标线路多了一个专用用户
		}
		s.reloadUpstreams("新增上游 " + up.Name)
		up.RelayCreds = nil
		writeJSON(w, http.StatusOK, up)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	}
}

func (s *Server) handleUpstreamItem(w http.ResponseWriter, r *http.Request) {
	if s.dispatchUpstreamSubroute(w, r) {
		return
	}
	id, err := pathID(r, "/upstreams/")
	if err != nil {
		badRequest(w, err)
		return
	}
	switch r.Method {
	case http.MethodPut:
		var up model.Upstream
		if err := json.NewDecoder(r.Body).Decode(&up); err != nil {
			badRequest(w, err)
			return
		}
		up.Id = id
		var cur model.Upstream
		if err := s.db.First(&cur, id).Error; err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "上游不存在"})
			return
		}
		up.RelayCreds = cur.RelayCreds // 凭据只由服务端生成,不经表单
		if up.FromLine > 0 {
			if err := s.prepareRelayUpstream(&up); err != nil {
				badRequest(w, err)
				return
			}
			if p := sub.RelayLoopOf(s.db, up); p != "" {
				badRequest(w, fmt.Errorf("这样会绕成环,流量出不去:%s", p))
				return
			}
			if err := sub.FillRelay(s.db, &up); err != nil {
				badRequest(w, err)
				return
			}
		} else {
			up.FromNode = 0
		}
		if err := s.validateUpstream(&up); err != nil {
			badRequest(w, err)
			return
		}
		if err := s.dryRunUpstream(&up); err != nil {
			badRequest(w, err)
			return
		}
		var oldName string
		s.db.Model(&model.Upstream{}).Select("name").Where("id = ?", id).Scan(&oldName)
		err := s.commitValidated(func(tx *gorm.DB) error { // 干跑通过才提交,干跑时不占写锁(见 commitValidated)
			if err := tx.Model(&model.Upstream{}).Where("id = ?", id).
				Select("name", "type", "options", "from_line", "from_node", "relay_creds").Updates(up).Error; err != nil {
				return err
			}
			if oldName != "" && oldName != up.Name {
				if err := renameGroupMember(tx, oldName, up.Name); err != nil {
					return err
				}
			}
			if render.IsGroup(up) {
				return groupLoopCheck(tx)
			}
			return nil
		})
		if err != nil {
			badRequest(w, err)
			return
		}
		// 手动改过类型或参数:这条上游不再是订阅里那个节点的样子了,停止跟随(只改名不算)。
		// 来源还记着,只是停下:想让它以后再跟着订阅走,在上游页把跟随重新打开
		if !sameOutbound(cur.Type, cur.Options, up.Type, up.Options) {
			s.db.Model(&model.UpstreamSource{}).Where("upstream_id = ? AND stop = ?", id, "").Update("stop", model.FollowStopEdited)
		}
		s.audit(r, "upstream", "update", up.Name)
		if oldName != "" && oldName != up.Name {
			// 出站标签就是上游名:路由规则指着旧名字,只换出站会让用它的线路找不到出口,必须整体重载
			s.reloadAll("上游改名 " + oldName + " → " + up.Name)
		} else {
			if cur.FromLine != up.FromLine || cur.FromNode != up.FromNode {
				s.reloadUsers("线路上游 " + up.Name) // 专用用户换地方了
			}
			s.reloadUpstreams("修改上游 " + up.Name)
			s.recheckUpstreamSoon(up.Id)
		}
		up.RelayCreds = nil
		writeJSON(w, http.StatusOK, up)
	case http.MethodDelete:
		if using := lineNamesUsingUpstream(s.db, id); len(using) > 0 {
			badRequest(w, fmt.Errorf("这条上游还有 %d 条线路在用,不能删除:%s。先把这些线路的出站(或指向它的分流规则)换成别的", len(using), nameList(using, 8)))
			return
		}
		var delUp model.Upstream
		if s.db.First(&delUp, id).Error == nil {
			if g := groupsWith(s.db, delUp.Name); len(g) > 0 {
				badRequest(w, fmt.Errorf("这条上游在上游组「%s」里,先从组里去掉", g[0]))
				return
			}
		}
		if err := s.db.Delete(&model.Upstream{}, id).Error; err != nil {
			badRequest(w, err)
			return
		}
		s.db.Delete(&model.UpstreamSource{}, "upstream_id = ?", id)
		s.audit(r, "upstream", "delete", id)
		s.reloadUsers("删除上游") // 线路上游的专用用户要从目标线路撤下
		s.reloadUpstreams("删除上游")
		writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	}
}

// prepareRelayUpstream 线路上游保存前:选的线路和服务器要对得上,专用凭据只生成一次。
// 类型和参数先按线路算一份给校验用,出站里的用户名要等有了 id 才准(新建时在事务里重算)。
func (s *Server) prepareRelayUpstream(up *model.Upstream) error {
	var line model.Line
	if err := s.db.First(&line, up.FromLine).Error; err != nil {
		return errors.New("所选的线路不存在")
	}
	if up.FromNode == 0 {
		return errors.New("请选择用这条线路在哪台服务器上的入口")
	}
	if len(up.RelayCreds) == 0 {
		up.RelayCreds = generateCredentials(model.RelayUserName(up.Id))
	}
	return sub.FillRelay(s.db, up)
}

// syncRelays 线路或服务器改过之后,把用到它们的线路上游重算一遍。
func (s *Server) syncRelays() {
	if s.role() != "master" {
		return
	}
	changed, err := sub.SyncRelayUpstreams(s.db)
	if err != nil {
		logger.Warning("更新线路上游失败: ", err)
	}
	if changed && s.run != nil {
		s.reloadUpstreams("线路或服务器有变化,线路上游已更新")
	}
}

func (s *Server) validateUpstream(up *model.Upstream) error {
	up.Name = strings.TrimSpace(up.Name)
	if up.Name == "" {
		return errors.New("上游名称不能为空")
	}
	// direct / block 是内置出站的标签:重名会让整份配置的出站标签冲突,
	// 单独校验这个上游时看不出来,等到重载数据面才炸。
	if n := strings.ToLower(up.Name); n == "direct" || n == "block" {
		return errors.New("上游名称不能用 direct 或 block(内置出站占用)")
	}
	if up.Type == "" {
		return errors.New("上游类型不能为空")
	}
	// null 和空一样归一成 {}:把 null 解码进 map 不报错(map 变成 nil),校验照样放行,
	// 存进库以后渲染时一写就崩。
	if len(up.Options) == 0 || strings.TrimSpace(string(up.Options)) == "null" {
		up.Options = json.RawMessage("{}")
	}
	var probe map[string]interface{}
	if err := json.Unmarshal(up.Options, &probe); err != nil {
		return fmt.Errorf("上游参数不是合法 JSON: %w", err)
	}
	if render.IsGroup(*up) {
		if err := s.validateGroup(up); err != nil {
			return err
		}
	}
	dup := s.db.Model(&model.Upstream{}).Where("name = ?", up.Name)
	if up.Id != 0 {
		dup = dup.Where("id != ?", up.Id)
	}
	var n int64
	dup.Count(&n)
	if n > 0 {
		return errors.New("上游名称已存在")
	}
	return nil
}

// ---- 用户 ----

type userPayload struct {
	model.User
	PlanIdSet       *uint           `json:"planId"` // 没带这两个字段(外部程序按老格式改用户)就不动
	ActivateDaysSet *int            `json:"activateDays"`
	LineIds         []uint          `json:"lineIds"`  // 老字段:整条线路(全部服务器)
	LineRefs        []model.LineRef `json:"lineRefs"` // 新字段:线路 × 服务器;给了它就以它为准
	ExtIds          []uint          `json:"extIds"`
	ExtNoGroupIds   []uint          `json:"extNoGroupIds"` // 关了「单独成组」的外部订阅 id(nil = 老前端没传,沿用原来的开关,见 writeUserExts)
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var users []model.User
		q := s.db.Order("id asc")
		if scope(r) == 0 {
			q = q.Where("COALESCE(reseller_id,0) = 0") // 代理的用户不混进主面板用户页
		}
		s.scoped(r, q).Find(&users)
		localName := s.localNodeName()
		localLines, remoteLines := s.run.OnlineIPLines(), s.run.Hub().RemoteIPLinesAll()
		localIPs, remoteIPs := s.run.OnlineIPsAll(), s.run.Hub().RemoteIPsAll() // 一次锁拿全量,别按用户逐个抢数据面的锁
		subBase := s.subBase()
		type row struct {
			model.User
			LineIds       []uint              `json:"lineIds"`
			LineRefs      []model.LineRef     `json:"lineRefs"`
			ExtIds        []uint              `json:"extIds"`
			ExtNoGroupIds []uint              `json:"extNoGroupIds"`
			OnlineIP      []string            `json:"onlineIps"`
			OnlineOn      map[string][]string `json:"onlineLines"` // 源 IP → 该 IP 正在使用的线路(带服务器后缀)
			SubURL        string              `json:"subUrl"`
			ResellerName  string              `json:"resellerName,omitempty"` // 归属代理
		}
		refsBy, extIdsBy, noGroupBy := s.userLineRefMap(), s.userExtMap(), s.userExtNoGroupMap() // 三条查询代替每个用户三条
		rsNames := map[uint]string{}
		if scope(r) == 0 {
			var rss []model.Reseller
			s.db.Find(&rss)
			for _, x := range rss {
				rsNames[x.Id] = x.Name
			}
		}
		out := make([]row, 0, len(users))
		for _, u := range users {
			refs, eids := refsBy[u.Id], extIdsBy[u.Id]
			if eids == nil {
				eids = []uint{}
			}
			ngids := noGroupBy[u.Id]
			if ngids == nil {
				ngids = []uint{}
			}
			if refs == nil {
				refs = []model.LineRef{}
			}
			u.Credentials, u.ShareCreds = nil, nil // 列表不返回凭据
			out = append(out, row{
				User: u, LineIds: refIDs(refs), LineRefs: refs, ExtIds: eids, ExtNoGroupIds: ngids,
				OnlineIP:     mergeIPs(localIPs[u.Name], remoteIPs[u.Name]),
				OnlineOn:     s.onlineLines(u.Name, localName, localLines, remoteLines),
				SubURL:       subBase + subKey(u),
				ResellerName: rsNames[u.ResellerId],
			})
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPost:
		var p userPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			badRequest(w, err)
			return
		}
		if p.PlanIdSet != nil {
			p.User.PlanId = *p.PlanIdSet
		}
		if p.ActivateDaysSet != nil {
			p.User.ActivateDays = *p.ActivateDaysSet
		}
		if err := s.validateUser(&p.User); err != nil {
			badRequest(w, err)
			return
		}
		if err := s.planBelongs(p.User.PlanId, scope(r)); err != nil {
			badRequest(w, err)
			return
		}
		p.User.Id = 0
		p.User.CreatedAt = time.Now().Unix()
		s.applySubTokenPolicy(&p.User) // 设置里关掉"用用户名作订阅地址"时,发一个随机地址
		refs := lineRefsOf(p.LineIds, p.LineRefs)
		if rid := scope(r); rid > 0 {
			s.resellerUserMu.Lock()
			defer s.resellerUserMu.Unlock()
			if err := s.prepareResellerUser(rid, &p.User, refs); err != nil {
				badRequest(w, err)
				return
			}
			p.ExtIds = nil // 外部节点只由主面板分配
			p.ExtNoGroupIds = nil
		}
		// 凭据只由服务端生成(前端从不提交,编辑也不经表单覆盖):请求体里自带的一份坏凭据
		// 会让部署这条线路的每台机器渲染配置失败,热更新从此发不下去。临时共享同理,只能由用户自己生成。
		p.User.Credentials = generateCredentials(p.User.Name)
		p.User.ShareToken, p.User.ShareCreds, p.User.ShareAt = "", nil, 0
		disabled := !p.User.Enabled // Create 之后 gorm 会把默认值 true 回填进结构体,先记下本意
		p.User.DisabledReason = ""
		if disabled {
			p.User.DisabledReason = model.DisabledManual // 建号时就停用 = 手动停用,重置 / 续期不会自动启用
		}
		refs = s.normalizeRefs(refs)
		if err := s.checkRefHides(refs); err != nil {
			badRequest(w, err)
			return
		}
		err := s.db.Transaction(func(tx *gorm.DB) error { // 用户与分配一起落库:任一步失败整体回滚并报错
			if err := tx.Create(&p.User).Error; err != nil {
				return err
			}
			if err := ensureDisabled(tx, &p.User, disabled); err != nil {
				return err
			}
			if err := writeUserLineRefs(tx, p.User.Id, refs); err != nil {
				return err
			}
			if scope(r) > 0 { // 外部节点只由主面板分配,代理面板建号 / 改号不碰它
				return nil
			}
			return writeUserExts(tx, p.User.Id, p.ExtIds, p.ExtNoGroupIds)
		})
		if err != nil {
			badRequest(w, err)
			return
		}
		s.audit(r, "user", "create", p.User.Name)
		s.reloadUsers("新增用户 " + p.User.Name)
		writeJSON(w, http.StatusOK, p.User)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	}
}

func (s *Server) handleUserItem(w http.ResponseWriter, r *http.Request) {
	if !s.guardScope(w, r) {
		return
	}
	if s.dispatchUserSubroute(w, r) {
		return
	}
	id, err := pathID(r, "/users/")
	if err != nil {
		badRequest(w, err)
		return
	}
	switch r.Method {
	case http.MethodPut:
		var p userPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			badRequest(w, err)
			return
		}
		var cur model.User
		if err := s.db.First(&cur, id).Error; err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "用户不存在"})
			return
		}
		p.User.Id = id
		p.User.PlanId, p.User.ActivateDays = cur.PlanId, cur.ActivateDays
		if p.PlanIdSet != nil {
			p.User.PlanId = *p.PlanIdSet
		}
		if p.ActivateDaysSet != nil {
			p.User.ActivateDays = *p.ActivateDaysSet
		}
		if err := s.validateUser(&p.User); err != nil {
			badRequest(w, err)
			return
		}
		if err := s.planBelongs(p.User.PlanId, cur.ResellerId); err != nil {
			badRequest(w, err)
			return
		}
		refs := lineRefsOf(p.LineIds, p.LineRefs)
		if rid := scope(r); rid > 0 {
			if err := s.checkResellerUser(rid, id, &p.User, refs); err != nil {
				badRequest(w, err)
				return
			}
			p.ExtIds = nil
			p.ExtNoGroupIds = nil
		}
		// 启停:表单里的开关和库里不一样才算手动决定;一样时按自动规则——超量 / 到期被停的人,配额或到期改回范围内就自动启用
		if p.User.Enabled != cur.Enabled {
			p.User.DisabledReason = ""
			if !p.User.Enabled {
				p.User.DisabledReason = model.DisabledManual
			}
		} else {
			p.User.DisabledReason = cur.DisabledReason
			p.User.Up, p.User.Down = cur.Up, cur.Down
			autoEnable(&p.User, time.Now().Unix())
		}
		// 凭据与累计流量不经由表单覆盖;用户字段与分配一个事务
		refs = s.normalizeRefs(refs)
		if err := s.checkRefHides(refs); err != nil {
			badRequest(w, err)
			return
		}
		err := s.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&model.User{}).Where("id = ?", id).Select(
				"name", "enabled", "disabled_reason", "volume", "expiry", "auto_reset", "reset_days",
				"next_reset", "device_limit", "speed_up", "speed_down", "remark", "desc", "plan_id", "activate_days",
			).Updates(p.User).Error; err != nil {
				return err
			}
			if err := moveUserStats(tx, cur.Name, p.User.Name); err != nil {
				return err
			}
			if err := writeUserLineRefs(tx, id, refs); err != nil {
				return err
			}
			if scope(r) > 0 { // 外部节点只由主面板分配:代理改用户时原样留着(以前会把主面板给这个用户的外部节点清空)
				return nil
			}
			return writeUserExts(tx, id, p.ExtIds, p.ExtNoGroupIds)
		})
		if err != nil {
			badRequest(w, err)
			return
		}
		s.audit(r, "user", "update", p.User.Name)
		s.reloadUsers("修改用户 " + p.User.Name)
		if p.User.PlanId != cur.PlanId {
			s.rulesNow() // 换了套餐,按套餐选人的规则要立刻重新判
		}
		writeJSON(w, http.StatusOK, p.User)
	case http.MethodDelete:
		var u model.User
		if err := s.db.First(&u, id).Error; err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "用户不存在"})
			return
		}
		if err := s.deleteUser(u, s.actor(r)); err != nil {
			badRequest(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	}
}

func (s *Server) validateUser(u *model.User) error {
	u.Name = strings.TrimSpace(u.Name)
	if u.Name == "" {
		return errors.New("用户名不能为空")
	}
	if strings.ContainsAny(u.Name, "/?#& ") {
		return errors.New("用户名不能包含空格或 / ? # & (它是订阅地址的一部分)")
	}
	if u.DeviceLimit < 0 || u.SpeedUp < 0 || u.SpeedDown < 0 {
		return errors.New("设备数与限速不能为负")
	}
	if u.ActivateDays < 0 {
		return errors.New("首次连接后的天数不能为负")
	}
	if u.ActivateDays > model.MaxDays || u.ResetDays > model.MaxDays {
		return errDaysTooMany
	}
	if u.ActivateDays > 0 {
		u.Expiry = 0 // 两者互斥:填了"首次连接后 N 天",到期日要等连上才有
	}
	dup := s.db.Model(&model.User{}).Where("name = ?", u.Name)
	if u.Id != 0 {
		dup = dup.Where("id != ?", u.Id)
	}
	var n int64
	dup.Count(&n)
	if n > 0 {
		return errors.New("用户名已存在")
	}
	return nil
}

// deleteUser 删除用户及其线路/外部节点关联,踢下线并热更新数据面。
func (s *Server) deleteUser(u model.User, actor string) error {
	err := s.db.Transaction(func(tx *gorm.DB) error {
		carryUsage(tx, u) // 代理的用户:删之前把用量结转到代理头上,免得删号洗额度
		if err := tx.Delete(&model.User{}, u.Id).Error; err != nil {
			return err
		}
		for _, t := range []interface{}{&model.UserLine{}, &model.UserLineNode{}, &model.UserLineHide{}, &model.UserExt{}, &model.LimitState{}} {
			if err := tx.Where("user_id = ?", u.Id).Delete(t).Error; err != nil {
				return err
			}
		}
		return dropUserStats(tx, u.Name)
	})
	if err != nil {
		return err
	}
	s.run.KickUser(u.Name)
	s.auditAs(actor, "user", "delete", u.Name)
	s.reloadUsers("删除用户 " + u.Name)
	return nil
}

// localNodeName 本机在服务器列表里的名称,用于给线路名加服务器后缀(如 "香港1-高带宽")。
func (s *Server) localNodeName() string {
	var n model.Node
	if err := s.db.Where("is_local = ?", true).First(&n).Error; err != nil {
		return ""
	}
	return n.Name
}

// onlineLines 汇总某用户每个在线 IP 正在使用的线路:本机来自连接跟踪器,副机来自它们的上报,
// 线路名一律带上服务器后缀,面板上就能看出这台设备连的是哪台服务器的哪条线路。
func (s *Server) onlineLines(user, localName string, local, remote map[string]map[string][]string) map[string][]string {
	out := map[string][]string{}
	for ip, lines := range local[user] {
		for _, l := range lines {
			if localName != "" {
				l += "-" + localName
			}
			out[ip] = append(out[ip], l)
		}
	}
	for ip, lines := range remote[user] {
		out[ip] = append(out[ip], lines...)
	}
	for ip := range out {
		sort.Strings(out[ip])
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// userExtMap 整表关联一次查出来,列表渲染时按用户取,避免 N+1。
func (s *Server) userExtMap() map[uint][]uint {
	var rows []model.UserExt
	s.db.Order("user_id asc, ext_id asc").Find(&rows)
	out := map[uint][]uint{}
	for _, r := range rows {
		out[r.UserId] = append(out[r.UserId], r.ExtId)
	}
	return out
}

// userExtNoGroupMap 关了「单独成组」的分配,按用户分组(与 userExtMap 同一张表)。
func (s *Server) userExtNoGroupMap() map[uint][]uint {
	var rows []model.UserExt
	s.db.Where("no_group = 1").Order("user_id asc, ext_id asc").Find(&rows)
	out := map[uint][]uint{}
	for _, r := range rows {
		out[r.UserId] = append(out[r.UserId], r.ExtId)
	}
	return out
}

// setUserLines 老写法:整条线路(全部服务器)。
func (s *Server) setUserLines(userID uint, lineIds []uint) error {
	return s.setUserLineRefs(userID, lineRefsOf(lineIds, nil))
}

// generateCredentials 为新用户生成全部协议的凭据。
func generateCredentials(name string) json.RawMessage {
	b, _ := json.Marshal(creds.Generate(name))
	return b
}

// ---- 设置 ----

// panelSettings 设置接口能写的键:设置页各分组、角色开关、备份页与日志页的保留期。
// 两步验证、外部 API 令牌、配对令牌、ACME 账户这类键各有专门的接口(带各自的校验),这里一律不收 ——
// 否则拿到会话就能绕过"关闭两步验证要密码 + 验证码"。设置页加字段时要同步加到这里(测试会核对)。
var panelSettings = setOf(
	"webDomain", "timezone", "webListen", "webPort", "webPath", "webCertFile", "webKeyFile", "trustedProxies",
	"subListen", "subPort", "subPath", "subCertFile", "subKeyFile", "subDomain", "subProfileTitle", "subUpdates",
	"subUseUserName", "subEncode", "subShowNotice", "subInsecure", "subServerAddr", "extRefreshMinutes",
	"subAutoFormat", "subClashExt", "subClashDefaultGroups", "subSingboxExt", "blockBT", "supportOnline", "tgBot", "webhookUrl", "webhookSecret",
	"resellerEnabled", "resellerListen", "resellerPort", "resellerPath", "resellerCertFile", "resellerKeyFile",
	"subPageEnabled", "subShareEnabled", "subPageBrand", "subPageTitle", "subPageSupport", "subPageBuyURL", "subPageNotice",
	"tgEnabled", "tgToken", "tgChatId", "tgProxy", "tgOnLogin", "tgOnUserDisabled", "tgOnUserExpiring", "tgExpiringDays",
	"tgOnQuota", "tgQuotaPercent", "tgOnRuleLimit", "tgOnUpstream", "tgOnUpstreamFollow", "tgOnCore", "tgOnReach", "tgOnCert", "tgDaily", "tgDailyHour",
	"upstreamCheckMinutes", "upstreamCheckFailThreshold", "reachAuto", "reachMinutes", "reachToken", reach.SkipKey,
	"certFile", "keyFile", "upstreamTestUrl", "statsBucketSeconds", "trafficAge", "allowPrivate",
	"nodeMode", "backupHour", "backupKeep", "backupTelegram", "subLogAge", "auditAge",
	"fwAutoBan", "fwAutoAllow", "rewardEnabled", "attnMute", "camoEnabled", "camoTemplate", "camoPorts", "camoRedirect",
	"uiConcise", "uiNavHidden",
	// 概览「开始使用」点了「跳过」(用户 11-23:必做的几步也能全部跳过、不再提醒):存在面板里,换浏览器、换电脑都一样
	"guideSkipped",
)

// hiddenSettings 不发给浏览器的密钥:前端用不到,各自的页面走专门接口(管理员页、配对信息、证书页)。
var hiddenSettings = setOf("totpSecret", "apiToken", "nodeToken", "acmeAccountKey", "acmeCfToken",
	// 流量奖励的面板私钥和它的内部状态:活动页走专门接口(reward_api.go)
	"rewardKey", "rewardLast", "rewardDonation", "rewardRemind", "rewardAddress", "rewardBoundAt",
	// 页面伪装的种子:前端用不到(预览走 camo 接口)
	"camoSeed")

// maskedSettings 设置页上要显示"已填"的密钥:只发掩码,原样提交回来的掩码表示不改,清空表示删除。
var maskedSettings = setOf("tgToken", "reachToken", "webhookSecret")

const secretMask = "********"

func setOf(keys ...string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	rid := scope(r)
	if rid > 0 && r.Method != http.MethodGet {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权限"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		var rows []model.Setting
		s.db.Find(&rows)
		out := map[string]string{}
		for _, row := range rows {
			if hiddenSettings[row.Key] || ha.Hidden(row.Key) { // 容灾的键一律不发(签名私钥、集群密钥、Cloudflare 令牌……),走专用接口
				continue
			}
			if maskedSettings[row.Key] && row.Value != "" {
				row.Value = secretMask
			}
			out[row.Key] = row.Value
		}
		if rid > 0 { // 代理只需要这几项来渲染界面
			out = map[string]string{"timezone": out["timezone"], "subUpdates": out["subUpdates"]}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, out)
	case http.MethodPost:
		var in map[string]string
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			badRequest(w, err)
			return
		}
		for k, v := range in {
			if !panelSettings[k] {
				badRequest(w, fmt.Errorf("设置项 %q 不能在这里修改", k))
				return
			}
			if maskedSettings[k] && v == secretMask {
				delete(in, k) // 原样提交回来的掩码 = 不改
			}
			if model.BoolSettings[k] { // 开关一律存成 true / false,前后端同一个判法
				nv, ok := model.NormBoolSetting(v)
				if !ok {
					badRequest(w, fmt.Errorf("设置项 %q 只能是 true 或 false", k))
					return
				}
				in[k] = nv
			}
		}
		if err := s.validateListens(in); err != nil { // 监听地址本机绑不上:同样会让订阅当场断、面板重启后起不来(审计 A3)
			badRequest(w, err)
			return
		}
		if err := s.validatePorts(in); err != nil { // 端口写错会导致重启后打不开,先拦下
			badRequest(w, err)
			return
		}
		if err := validateSubTemplates(in); err != nil {
			badRequest(w, err)
			return
		}
		if err := validatePageTextChange(in["subPageNotice"], s.setting("subPageNotice"), in["subPageSupport"], s.setting("subPageSupport")); err != nil {
			badRequest(w, err)
			return
		}
		var hints []string // 存得下、但要让管理员知道的事,设置页按代码显示对应文案
		if v, ok := in["subClashExt"]; ok && sub.ClashTemplateDisablesIPv6(v) {
			hints = append(hints, "clashIPv6") // 有 IPv6 节点时订阅会把它改成 true,否则 mihomo 连不上这些节点
		}
		// 关着「Clash 自动生成默认策略组」,模板(没写就是内置模板)却还用着 Proxy / Auto:订阅里仍会生成用到的组。
		// 只在这次动了这两项之一时看,别的设置保存时不打扰
		_, dg := in["subClashDefaultGroups"]
		_, ct := in["subClashExt"]
		if dg || ct {
			off, tmpl := s.setting("subClashDefaultGroups"), s.setting("subClashExt")
			if dg {
				off = in["subClashDefaultGroups"]
			}
			if ct {
				tmpl = in["subClashExt"]
			}
			if strings.EqualFold(off, "false") && len(sub.ClashTemplateNeedsDefaultGroups(tmpl)) > 0 {
				hints = append(hints, "clashGroupsRef")
			}
		}
		if v, ok := in["webDomain"]; ok && strings.Contains(v, "*") {
			badRequest(w, errors.New("面板域名不能写泛域名,要填具体的访问地址,如 hk.example.com"))
			return
		}
		if v, ok := in["subDomain"]; ok { // 订阅地址里的主机名(换主机后随主机身份迁来的也在这里改)
			d, err := normSubDomain(v)
			if err != nil {
				badRequest(w, err)
				return
			}
			in["subDomain"] = d
		}
		if v, ok := in["webhookUrl"]; ok && strings.TrimSpace(v) != "" {
			if u, err := url.Parse(strings.TrimSpace(v)); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				badRequest(w, errors.New("Webhook 地址要是完整的 http(s) 网址"))
				return
			}
		}
		if v, ok := in["trustedProxies"]; ok { // 受信任的反向代理:写错的地址当场拦下,存规范化后的写法
			_, norm, err := parseTrustedProxies(v)
			if err != nil {
				badRequest(w, err)
				return
			}
			in["trustedProxies"] = norm
		}
		if v, ok := in["attnMute"]; ok { // 概览里关掉的提醒类别(用户 N14):只留认得出的写法,逗号分隔
			in["attnMute"] = normAttnMute(v)
		}
		if v, ok := in["uiNavHidden"]; ok { // 侧栏里隐藏的栏目(用户 11-21):写法同上;「设置」不能隐藏
			in["uiNavHidden"] = normNavHidden(v)
		}
		if v, ok := in["camoTemplate"]; ok { // 页面伪装的样式(用户 N2):空 = 自动(按本机种子挑),redirect = 跳转到管理员自己的网站
			t, err := normCamoTemplate(v)
			if err != nil {
				badRequest(w, err)
				return
			}
			in["camoTemplate"] = t
		}
		if v, ok := in["camoRedirect"]; ok { // 跳转的网址:存规整后的写法
			in["camoRedirect"] = ""
			if strings.TrimSpace(v) != "" {
				_, norm, err := camo.ParseRedirect(v)
				if err != nil {
					badRequest(w, err)
					return
				}
				in["camoRedirect"] = norm
			}
		}
		// 只在这次改了这两项时才查:库里已经是「跳转 + 没有网址」(命令行改出来的,运行时会退回自动挑的伪装站)时,
		// 不能让改时区之类无关的保存也被这一条拦下(审查 F-B2)
		_, camoT := in["camoTemplate"]
		_, camoR := in["camoRedirect"]
		if (camoT || camoR) && s.settingOr(in, "camoTemplate") == runner.CamoRedirectMode && strings.TrimSpace(s.settingOr(in, "camoRedirect")) == "" {
			badRequest(w, errors.New("选了「跳转到我的网站」,要填跳转的网址"))
			return
		}
		if v, ok := in["reachMinutes"]; ok && strings.TrimSpace(v) != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err != nil || n < reach.MinMinutes || n > reach.MaxMinutes {
				badRequest(w, fmt.Errorf("大陆连通巡检间隔要在 %d 到 %d 分钟之间", reach.MinMinutes, reach.MaxMinutes))
				return
			}
		}
		// 不巡检的服务器:只收数字 id;已经不存在的服务器去掉(id 以后可能被新加的服务器用上,不能让它一来就「不巡检」)
		var reachUnwatch []uint
		if v, ok := in[reach.SkipKey]; ok {
			ids, bad := reach.ParseSkip(v)
			if bad {
				badRequest(w, errors.New("不巡检的服务器要写成服务器编号,用逗号分开"))
				return
			}
			var have []uint
			if len(ids) > 0 {
				if err := s.db.Model(&model.Node{}).Where("id IN ?", ids).Order("id asc").Pluck("id", &have).Error; err != nil {
					badRequest(w, err)
					return
				}
			}
			in[reach.SkipKey] = reach.FormatSkip(have)
			old, _ := reach.ParseSkip(s.setting(reach.SkipKey))
			was := map[uint]bool{}
			for _, id := range old {
				was[id] = true
			}
			for _, id := range have {
				if !was[id] {
					reachUnwatch = append(reachUnwatch, id)
				}
			}
		}
		roleChanged := false
		// 切主副角色和主机容灾(审计中危):开过容灾的集群(纪元 ≥ 1)别的副机只认带纪元的主机。
		//   - 副机改成主机:它没有纪元,别的副机会一律拒收,整个集群卡住 —— 拒绝,指明该走的路(设为主机 / 等接任 / ha reset);
		//   - 主机改成副机:和菜单一样先清掉本机的容灾状态,不然新主机发来的请求会被它当成旧主机拒掉。
		var haLeave bool
		if v, ok := in["nodeMode"]; ok && s.run != nil {
			toNode := strings.EqualFold(strings.TrimSpace(v), "true")
			if h := s.haSvc(); h != nil && h.Epoch() > 0 && toNode != s.run.IsNode() {
				if !toNode {
					badRequest(w, errors.New("这个集群开过主机容灾,别的副机只认带纪元的主机:把这台直接改成主机,它们会一律拒收,整个集群卡住。换主机请在主机的容灾设置里对这台用「设为主机」;主机已经没了就等备用接任(或在备用的面板上点接任)。确实要让这台脱离原来的集群单独当主机,先在这台执行 m-ui ha reset(其它副机也要各自执行一遍)再切"))
					return
				}
				haLeave = true
			}
		}
		// 面板 / 订阅 / 代理面板的监听设置,存之前记下:真变了的保存后当场在进程里换(见 panel_switch.go)
		listenKeys := []string{"webListen", "webPort", "webCertFile", "webKeyFile", "subListen", "subPort", "subCertFile", "subKeyFile",
			"resellerEnabled", "resellerListen", "resellerPort", "resellerPath", "resellerCertFile", "resellerKeyFile"}
		oldListen := map[string]string{}
		for _, k := range listenKeys {
			oldListen[k] = s.setting(k)
		}
		oldDomain := s.setting("webDomain")
		oldAllowPrivate := s.setting("allowPrivate")
		oldBlockBT := s.setting("blockBT")
		oldShare := s.setting("subShareEnabled")
		oldTestURL := s.setting("upstreamTestUrl")
		note := ""
		if v, ok := in["nodeMode"]; ok && strings.EqualFold(strings.TrimSpace(v), "true") && !strings.EqualFold(s.setting("nodeMode"), "true") {
			// 切成副机后本机的线路 / 用户 / 上游会被主机的快照整表替换:先留一份备份,别静默丢数据
			if bf, err := s.run.CreateBackupFile(); err != nil {
				logger.Warning("切换副机前备份失败: ", err)
				note = "切换前备份失败:" + err.Error()
			} else {
				note = "已先备份到 " + bf.Name + "(本机现有线路 / 用户 / 上游会被主机下发的配置替换)"
			}
		}
		if v, ok := in["nodeMode"]; ok && strings.TrimSpace(v) != s.setting("nodeMode") {
			roleChanged = true
		}
		// 这次改的设置在一个事务里写,每一步都查错:有一项写不进(库被锁太久、磁盘满)就整笔不存、回错误,
		// 不会只存了一部分还回「成功」(审计 L2)。事务里只用 tx。
		if err := s.db.Transaction(func(tx *gorm.DB) error {
			for k, v := range in {
				v = strings.TrimSpace(v)
				if k == "webDomain" && v != oldDomain && v != "" {
					// 本机服务器记录的域名跟着面板域名走(用户没单独改过时)
					if err := tx.Model(&model.Node{}).Where("is_local = ? AND (domain = ? OR domain = '')", true, oldDomain).Update("domain", v).Error; err != nil {
						return err
					}
				}
				if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"value"})}).
					Create(&model.Setting{Key: k, Value: v}).Error; err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			logger.Warning("保存设置失败,整笔没存: ", err)
			badRequest(w, fmt.Errorf("保存设置失败,这次的修改一项都没存上: %w", err))
			return
		}
		if roleChanged {
			logger.Info("面板角色已切换为: ", s.role())
			if haLeave {
				if err := s.haSvc().LeaveCluster(); err != nil {
					logger.Warning("切成副机时清掉本机的主机容灾状态失败: ", err)
				}
			}
		}
		if s.setting("upstreamTestUrl") != oldTestURL && s.syncGroupTestURL() && s.run != nil {
			s.reloadUpstreams("测试地址改了")
		}
		v1, ok1 := in["allowPrivate"]
		v2, ok2 := in["blockBT"]
		if (ok1 && strings.TrimSpace(v1) != oldAllowPrivate) || (ok2 && strings.EqualFold(strings.TrimSpace(v2), "true") != strings.EqualFold(oldBlockBT, "true")) {
			s.reloadAll("私网访问 / 屏蔽 BT 开关") // 路由规则变了,只能整体重载
		} else if v, ok := in["subShareEnabled"]; ok && strings.TrimSpace(v) != oldShare {
			s.reloadUsers("临时共享开关") // 关掉时已有的共享凭据要立刻从数据面撤下
		}
		if len(reachUnwatch) > 0 && s.run != nil && s.run.Reach() != nil {
			s.run.Reach().Unwatch(reachUnwatch) // 刚取消巡检的:以前留下的结果和告警基线不留
		}
		keys := make([]string, 0, len(in))
		for k := range in {
			keys = append(keys, k)
		}
		s.audit(r, "settings", "update", keys)
		for _, k := range keys {
			if strings.HasPrefix(k, "camo") && s.run != nil {
				s.run.CamoApply() // 页面伪装:下一条连接就按新设置,80 / 443 当场对账(不等缓存和半分钟一次的对账)
				break
			}
		}
		resp := map[string]interface{}{"ok": "1", "role": s.role()}
		// 监听设置改了的当场生效,不用重启 m-ui:面板 1.5 秒后换监听(回复里带新地址,页面等它能连上就跳过去),
		// 订阅服务与代理面板直接重启各自的监听
		changed := func(ks ...string) bool {
			for _, k := range ks {
				if s.setting(k) != oldListen[k] {
					return true
				}
			}
			return false
		}
		if changed("webListen", "webPort", "webCertFile", "webKeyFile") {
			if sw := s.planPanelSwitch(1500 * time.Millisecond); sw != nil {
				resp["panelSwitch"] = sw
			} else if s.run != nil && s.run.IsNode() {
				note = strings.TrimPrefix(note+";副机的面板端口、证书改了要重启 m-ui 才生效:先到主机服务器页把这台的 API 地址改成新地址,再重启", ";")
			}
		}
		// 订阅 / 代理面板用新设置起不来:把这几项改回原来的、按原样起回去,不让服务就此停着
		// (以前订阅就此停着,所有人的订阅当场断;库里留着起不来的设置,下次重启整个进程退出 —— 审计 A3)
		revert := func(keys ...string) error {
			back := map[string]string{}
			for _, k := range keys {
				back[k] = oldListen[k]
			}
			return s.run.SetSettings(back)
		}
		if s.run != nil && changed("subListen", "subPort", "subCertFile", "subKeyFile") { // 订阅路径每次请求现读,改了不用重启
			if err := s.run.RestartSub(); err != nil {
				msg := ";订阅服务没能用新设置启动(" + err.Error() + "),已改回原来的设置"
				if rerr := revert("subListen", "subPort", "subCertFile", "subKeyFile"); rerr != nil {
					msg = ";订阅服务没能用新设置启动(" + err.Error() + "),改回原设置也失败: " + rerr.Error()
				} else if err2 := s.run.RestartSub(); err2 != nil {
					msg += ",但按原设置也没起来: " + err2.Error()
				}
				note = strings.TrimPrefix(note+msg, ";")
			}
		}
		if s.run != nil && changed("resellerEnabled", "resellerListen", "resellerPort", "resellerPath", "resellerCertFile", "resellerKeyFile") {
			_ = s.StopReseller()
			if err := s.StartReseller(); err != nil {
				msg := ";代理面板没能用新设置启动(" + err.Error() + "),已改回原来的设置"
				if rerr := revert("resellerEnabled", "resellerListen", "resellerPort", "resellerPath", "resellerCertFile", "resellerKeyFile"); rerr != nil {
					msg = ";代理面板没能用新设置启动(" + err.Error() + "),改回原设置也失败: " + rerr.Error()
				} else if err2 := s.StartReseller(); err2 != nil {
					msg += ",但按原设置也没起来: " + err2.Error()
				}
				note = strings.TrimPrefix(note+msg, ";")
			}
		}
		if note != "" {
			resp["note"] = note
		}
		if len(hints) > 0 {
			resp["hints"] = hints
		}
		writeJSON(w, http.StatusOK, resp)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	}
}

// normAttnMute 概览里关掉的提醒类别:类别名由前端定(web/assets/js/attnmute.js),这里只留小写字母和数字写的(有 v6)、去重,最多 40 个。
func normAttnMute(v string) string {
	seen := map[string]bool{}
	var out []string
	for _, x := range strings.Split(v, ",") {
		x = strings.ToLower(strings.TrimSpace(x))
		if x == "" || len(x) > 20 || seen[x] || len(out) >= 40 || strings.Trim(x, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
			continue
		}
		seen[x] = true
		out = append(out, x)
	}
	return strings.Join(out, ",")
}

// normNavHidden 侧栏里隐藏的栏目:页面名的写法同 normAttnMute(页面名由前端定),去掉「设置」—— 它不能隐藏,
// 不然藏了就再也找不到改回来的地方(页面地址直接打开虽然还在,但没人记得)。
func normNavHidden(v string) string {
	var out []string
	for _, x := range strings.Split(normAttnMute(v), ",") {
		if x != "" && x != "settings" {
			out = append(out, x)
		}
	}
	return strings.Join(out, ",")
}

// normSubDomain 订阅域名:空 = 用面板域名(再没有用公网 IP);否则只收一个具体的域名(不带 http://、端口、路径,不能是泛域名)。
func normSubDomain(v string) (string, error) {
	d := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(v), "."))
	if d == "" {
		return "", nil
	}
	if len(d) > 253 || strings.ContainsAny(d, "*/:@?# ") || !strings.Contains(d, ".") || net.ParseIP(d) != nil {
		return "", errors.New("订阅域名只填一个具体的域名(如 sub.example.com),不带 http://、端口和路径;用 IP 的留空")
	}
	for _, label := range strings.Split(d, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", errors.New("订阅域名只填一个具体的域名(如 sub.example.com),不带 http://、端口和路径;用 IP 的留空")
		}
		for _, r := range label {
			if !(r == '-' || r == '_' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
				return "", errors.New("订阅域名只填一个具体的域名(如 sub.example.com),不带 http://、端口和路径;用 IP 的留空")
			}
		}
	}
	return d, nil
}

// maxSubTemplate 订阅模板的长度上限:模板随快照发给每台副机,订阅每次都要解析一遍。
const maxSubTemplate = 128 << 10

// validateSubTemplates 模板写坏了,订阅就出不来(客户端全部更新失败),保存时先拦。
func validateSubTemplates(in map[string]string) error {
	if v := strings.TrimSpace(in["subClashExt"]); v != "" {
		if len(v) > maxSubTemplate {
			return errors.New("Clash 模板太长了,上限 128 KB")
		}
		var doc map[string]interface{}
		if err := yaml.Unmarshal([]byte(v), &doc); err != nil {
			return fmt.Errorf("Clash 模板不是合法的 YAML: %w", err)
		}
		if doc == nil {
			return errors.New("Clash 模板要是一份 YAML 配置(键值对)")
		}
	}
	if v := strings.TrimSpace(in["subSingboxExt"]); v != "" {
		if len(v) > maxSubTemplate {
			return errors.New("sing-box 模板太长了,上限 128 KB")
		}
		var doc map[string]interface{}
		if err := json.Unmarshal([]byte(v), &doc); err != nil {
			return fmt.Errorf("sing-box 模板不是合法的 JSON: %w", err)
		}
		if doc == nil {
			return errors.New("sing-box 模板要是一份 JSON 配置(键值对)")
		}
	}
	return nil
}

// handleSubTemplates GET /sub-templates:订阅模板的现成写法(设置页模板框上面的选择框用,见 sub/presets.go)。
// clash / singbox 两项是内置模板的正文,老的调用方还在用,留着。
func (s *Server) handleSubTemplates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]interface{}{"clash": sub.DefaultClashTemplate(), "singbox": sub.DefaultSingBoxTemplate(), "presets": sub.Presets()})
}

// validatePorts 校验这次提交后的面板 / 订阅 / 代理面板端口:必须是 1-65535 且互不相同。
// 端口填错要等重启才发现,那时面板已经起不来,只能进 SSH 用 m-ui set 救,所以在这里拦。
func (s *Server) validatePorts(in map[string]string) error {
	ports := map[string]struct {
		label string
		def   int
	}{
		"webPort":      {"面板", 2053},
		"subPort":      {"订阅", 2056},
		"resellerPort": {"代理面板", 2054},
	}
	got := map[string]int{}
	for key, meta := range ports {
		raw, ok := in[key]
		if !ok {
			raw = s.setting(key)
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			got[key] = meta.def
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%s端口 %q 不合法,应为 1-65535", meta.label, raw)
		}
		got[key] = n
	}
	// 这次保存之后哪些端口真的会监听:代理面板关着、或本机是副机(副机不起代理面板,见 StartReseller)都不占端口
	activeAfter := map[string]bool{
		"webPort": true, "subPort": true,
		"resellerPort": resellerListens(s.settingOr(in, "resellerEnabled"), s.settingOr(in, "nodeMode")),
	}
	activeBefore := map[string]bool{
		"webPort": true, "subPort": true,
		"resellerPort": resellerListens(s.setting("resellerEnabled"), s.setting("nodeMode")),
	}
	keys := []string{"webPort", "subPort", "resellerPort"} // 固定顺序:报错稳定
	seen := map[int]string{}
	for _, key := range keys {
		if !activeAfter[key] {
			continue
		}
		n := got[key]
		if other, dup := seen[n]; dup {
			return fmt.Errorf("%s与%s的端口都是 %d,不能重复", ports[other].label, ports[key].label, n)
		}
		seen[n] = key
	}
	// 只有"这次改了"或"这次才开始监听"的端口才需要查占用;没动的端口不能让时区、通知、切换角色这类无关保存失败
	var changed []string
	for _, key := range keys {
		if !activeAfter[key] {
			continue
		}
		_, submitted := in[key]
		if (submitted && got[key] != s.settingInt(key, ports[key].def)) || !activeBefore[key] {
			changed = append(changed, key)
		}
	}
	// 反方向也要拦:把面板/订阅端口改成某条线路正在用的端口,同样会起不来。先于 bind 探测点名线路(探测只会说"被别的程序占用")。
	// 只看部署在本机的线路(含"全部服务器",也含停用的——端口给它留着):只在别的服务器上的线路不占本机端口(I3)
	if len(changed) > 0 {
		lineByPort := s.localLinesByPort()
		for _, key := range changed {
			if name, dup := lineByPort[got[key]]; dup {
				return fmt.Errorf("%s端口 %d 已被线路 %q 占用,换一个", ports[key].label, got[key], name)
			}
		}
	}
	// 开着主机容灾、全量接管:订阅端口随主机身份迁到接任的那台,副机上的线路占着它就起不来(见 ha/takeoverports.go)
	if h := s.haSvc(); h != nil {
		for _, key := range changed {
			if key != "subPort" {
				continue
			}
			if cs := h.SubPortConflicts(got[key]); len(cs) > 0 {
				return fmt.Errorf("开着主机容灾、全量接管:订阅端口 %d 被副机上的线路占着(接任后那台要用它提供订阅),换一个或先改那些线路的端口 —— %s", got[key], ha.ConflictList(cs))
			}
		}
	}
	// 端口有改动时,确认本机没有别的程序占着(没改的不测:占着它的就是自己)。
	// 页面伪装占着 80 / 443 的话先让出来(两分钟内不再去占,保存成功后按「面板在用」不再占)
	for _, key := range changed {
		if s.run != nil {
			s.run.CamoReleasePort(got[key])
		}
		if !portBindable(got[key]) {
			return fmt.Errorf("%s端口 %d 已被本机其它程序占用,换一个", ports[key].label, got[key])
		}
	}
	return nil
}

// resellerListens 代理面板会不会监听:关掉了(resellerEnabled=false)或本机是副机(nodeMode=true)都不监听。
// 与 StartReseller 的判断保持一致。
func resellerListens(enabled, nodeMode string) bool {
	return !strings.EqualFold(strings.TrimSpace(enabled), "false") && !strings.EqualFold(strings.TrimSpace(nodeMode), "true")
}

// localServicePorts 本机当前会监听的服务端口(面板 / 订阅 / 代理面板)。
func (s *Server) localServicePorts() []struct {
	label string
	port  int
} {
	out := []struct {
		label string
		port  int
	}{
		{"面板", s.settingInt("webPort", 2053)},
		{"订阅", s.settingInt("subPort", 2056)},
	}
	if resellerListens(s.setting("resellerEnabled"), s.setting("nodeMode")) {
		out = append(out, struct {
			label string
			port  int
		}{"代理面板", s.settingInt("resellerPort", 2054)})
	}
	if p := int(s.legacyAgentPort.Load()); p > 0 { // 面板跟着主机走以后,原来的面板端口还在接 agent 请求
		out = append(out, struct {
			label string
			port  int
		}{"面板(原来的)", p})
	}
	return out
}

// checkLocalServicePorts 线路部署到本机(含"全部服务器")时,端口不能和本机面板 / 订阅 / 代理面板相同。
func (s *Server) checkLocalServicePorts(line model.Line) error {
	if !render.LineOnNode(line, s.localNodeID()) {
		return nil
	}
	for _, p := range s.localServicePorts() {
		if line.Port == p.port {
			return fmt.Errorf("端口 %d 已被%s占用,换一个", line.Port, p.label)
		}
	}
	return nil
}

// defaultServicePorts 副机还没上报端口(老版本 / 主机刚重启还没收到报告)时按安装默认值避让。
var defaultServicePorts = []model.ServicePort{{Label: "面板", Port: 2053}, {Label: "订阅", Port: 2056}}

// checkServicePorts 线路部署到的每台服务器上,端口都不能和那台机器的面板 / 订阅(/ 代理面板)相同:
// 本机按本机设置;副机按它上报的端口;没上报的副机按安装默认值 + 主机自己的端口避让(保持修复前的保守口径)。
// 开着主机容灾时还不能占副机接任后要用的端口(见 checkTakeoverPorts)。
func (s *Server) checkServicePorts(line model.Line) error {
	if err := s.checkLocalServicePorts(line); err != nil {
		return err
	}
	if err := s.checkTakeoverPorts(line); err != nil {
		return err
	}
	var nodes []model.Node
	s.db.Select("id, name, is_local, service_ports").Where("is_local = ?", false).Order("sort asc, id asc").Find(&nodes)
	for _, n := range nodes {
		if !render.LineOnNode(line, n.Id) {
			continue
		}
		var ports []model.ServicePort
		if len(n.ServicePorts) == 0 || json.Unmarshal(n.ServicePorts, &ports) != nil || len(ports) == 0 {
			ports = append([]model.ServicePort{}, defaultServicePorts...)
			for _, p := range s.localServicePorts() {
				ports = append(ports, model.ServicePort{Label: p.label, Port: p.port})
			}
		}
		for _, p := range ports {
			if line.Port == p.Port {
				return fmt.Errorf("端口 %d 已被服务器「%s」的%s占用,换一个", line.Port, n.Name, p.Label)
			}
		}
	}
	return nil
}

// checkHTTP01Port 线路要新占 TCP 80(新建或改端口)时,部署范围里有服务器的证书靠 HTTP 验证自动续期的,拒绝并点名。
// 只走 UDP 的 hy2 / tuic 不占 TCP 80。
func (s *Server) checkHTTP01Port(line *model.Line) error {
	if line.Port != 80 || render.UDPOnly(line.Protocol) || !s.portChanged(line) {
		return nil
	}
	var nodes []model.Node
	s.db.Select("id", "name", "is_local", "certs").Order("sort asc, id asc").Find(&nodes)
	if len(nodes) == 0 { // 还没有服务器记录(全新库):只看本机证书库
		nodes = []model.Node{{IsLocal: true}}
	}
	for _, n := range nodes {
		if !render.LineOnNode(*line, n.Id) {
			continue
		}
		if cert := s.http01CertOn(n); cert != "" {
			return fmt.Errorf("80 端口要留给证书续期:服务器「%s」上的证书 %s 用 HTTP 验证自动续期,每次续期都要临时占用 80 端口。线路换个端口,或者把那张证书改用 DNS 验证重新签发", n.Name, cert)
		}
	}
	return nil
}

// http01CertOn 这台服务器上靠 HTTP 验证自动续期的一张证书(没有返回空):本机查证书库,副机看它报上来的清单
// (老版本副机不报验证方式,当作没有)。
func (s *Server) http01CertOn(n model.Node) string {
	if n.IsLocal {
		var name string
		s.db.Model(&model.Cert{}).Select("name").Where("source = ? AND auto_renew = ? AND (method = ? OR method = '') AND name NOT LIKE ?", "acme", true, "http", "*.%").Order("name asc").Limit(1).Scan(&name)
		return name
	}
	var list []model.CertBrief
	if len(n.Certs) == 0 || json.Unmarshal(n.Certs, &list) != nil {
		return ""
	}
	for _, b := range list {
		if b.Source == "acme" && b.AutoRenew && (b.Method == "http" || b.Method == "") {
			return b.Name
		}
	}
	return ""
}

// localLinesByPort 部署在本机(含"全部服务器")的线路:端口 → 线路名。停用的也算(端口给它留着)。
func (s *Server) localLinesByPort() map[int]string {
	self := s.localNodeID()
	var lines []model.Line
	s.db.Select("id, name, port, node_ids").Order("sort asc, id asc").Find(&lines)
	out := map[int]string{}
	for _, l := range lines {
		if !render.LineOnNode(l, self) {
			continue
		}
		if _, ok := out[l.Port]; !ok {
			out[l.Port] = l.Name
		}
	}
	return out
}

// settingOr 取这次提交里的值,没提交就取库里的。
func (s *Server) settingOr(in map[string]string, key string) string {
	if v, ok := in[key]; ok {
		return v
	}
	return s.setting(key)
}

// lineOnPort 返回占着同一端口的另一条线路名;没有返回空。
func (s *Server) lineOnPort(line *model.Line) string {
	// 端口只在同一台服务器上才会撞:主机的 443 和只部署在副机 B 的 443 互不相干。
	// 空 NodeIds = 全部服务器,和任何线路都算有交集。
	var others []model.Line
	s.db.Select("id, name, port, node_ids").Where("port = ? AND id <> ?", line.Port, line.Id).Find(&others)
	if len(others) == 0 {
		return ""
	}
	var nodes []model.Node
	s.db.Select("id, name").Order("sort asc, id asc").Find(&nodes)
	for _, o := range others {
		if where := linesSharedNode(*line, o, nodes); where != "" {
			return "「" + o.Name + "」(两条线路都部署在 " + where + ")"
		}
	}
	return ""
}

// usesUDP 主要靠 UDP 的协议(端口跳跃转的是 UDP)。
func usesUDP(protocol string) bool {
	return protocol == "hysteria2" || protocol == "tuic" || protocol == "shadowsocks"
}

// hopCovering 部署范围有交集的别的 hysteria2 线路里,端口跳跃范围盖住了 line.Port 的那条:返回它的名字与范围。
func (s *Server) hopCovering(line *model.Line) (string, string) {
	var others []model.Line
	s.db.Where("protocol = ? AND id <> ?", "hysteria2", line.Id).Find(&others)
	var nodes []model.Node
	s.db.Select("id, name").Order("sort asc, id asc").Find(&nodes)
	for _, o := range others {
		var oo struct {
			PortHopping string `json:"port_hopping"`
		}
		if json.Unmarshal(o.Options, &oo) != nil || oo.PortHopping == "" {
			continue
		}
		if a, b, err := hop.ParseRange(oo.PortHopping); err == nil && line.Port >= a && line.Port <= b && linesSharedNode(*line, o, nodes) != "" {
			return o.Name, oo.PortHopping
		}
	}
	return "", ""
}

// linesSharedNode 两条线路都部署到的第一台服务器名;没有交集返回空串。
// 还没有服务器记录时按范围直接比:任一方是"全部"或 id 有交集即冲突。
func linesSharedNode(a, b model.Line, nodes []model.Node) string {
	if len(nodes) == 0 {
		if len(a.NodeIds) == 0 || len(b.NodeIds) == 0 {
			return "全部服务器"
		}
		var ia, ib []uint
		_ = json.Unmarshal(a.NodeIds, &ia)
		_ = json.Unmarshal(b.NodeIds, &ib)
		for _, x := range ia {
			for _, y := range ib {
				if x == y {
					return "服务器 #" + strconv.Itoa(int(x))
				}
			}
		}
		return ""
	}
	for _, n := range nodes {
		if render.LineOnNode(a, n.Id) && render.LineOnNode(b, n.Id) {
			return n.Name
		}
	}
	return ""
}

// localNodeID 本机在 nodes 表里的 id(0 = 还没有本机记录)。
func (s *Server) localNodeID() uint {
	var n model.Node
	if s.db.Select("id").Where("is_local = ?", true).First(&n).Error != nil {
		return 0
	}
	return n.Id
}

// portChanged 这次保存是否动了线路端口(新建视为动过)。
// 端口没变的编辑不做占用检测,否则运行中的数据面自己占着自己,会误报冲突。
func (s *Server) portChanged(line *model.Line) bool {
	if line.Id == 0 {
		return true
	}
	var cur model.Line
	if s.db.Select("port").First(&cur, line.Id).Error != nil {
		return true
	}
	return cur.Port != line.Port
}

func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	var req struct{ Username, OldPassword, NewPassword string }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		badRequest(w, err)
		return
	}
	if len(req.NewPassword) < 6 {
		badRequest(w, errors.New("新密码至少 6 位"))
		return
	}
	// 改的是当前登录的这个管理员:库里若还留着旧版重置密码时多出来的 admin 行,First() 会改错人
	var admin model.Admin
	q := s.db
	if who := s.actor(r); who != "" {
		q = q.Where("username = ?", who)
	}
	if err := q.First(&admin).Error; err != nil {
		badRequest(w, err)
		return
	}
	if !checkPassword(req.OldPassword, admin.Password) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "原密码错误"})
		return
	}
	actor := s.actor(r)
	hashed, err := hashPassword(req.NewPassword)
	if err != nil {
		badRequest(w, err)
		return
	}
	updates := map[string]interface{}{"password": hashed}
	if u := strings.TrimSpace(req.Username); u != "" {
		updates["username"] = u
	}
	// Compare-and-set prevents an older concurrent request from overwriting a
	// password that was reset from the menu or another browser.
	result := s.db.Model(&model.Admin{}).Where("id = ? AND password = ?", admin.Id, admin.Password).Updates(updates)
	if result.Error != nil {
		badRequest(w, result.Error)
		return
	}
	if result.RowsAffected != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "账号状态已变化,请重新登录"})
		return
	}
	// Changing an administrator password revokes every old browser session;
	// the UI already logs out after a successful change.
	s.invalidateAdminSessions(admin.Username)
	s.run.SetSetting("adminDefault", "false") // 默认密码提示解除
	s.auditAs(actor, "admin", "password", admin.Username)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

// ---- 订阅访问日志 ----

func (s *Server) handleSubLogs(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 1000 {
		limit = v
	}
	q := s.db.Model(&model.SubLog{}).Order("ts desc").Limit(limit)
	if user := r.URL.Query().Get("user"); user != "" {
		q = q.Where("user = ?", user)
	}
	var logs []model.SubLog
	q.Find(&logs)
	writeJSON(w, http.StatusOK, logs)
}

// ---- 重载 ----

func (s *Server) handleReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	if err := s.run.ReloadAll(); err != nil {
		badRequest(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
}

// reloadAll 在线路/上游变更后重建数据面;失败只记日志,数据已落库。
func (s *Server) reloadAll(reason string) {
	if s.run == nil { // 测试里没有数据面
		return
	}
	safe.Go("web.reloadAll", func() {
		if err := s.run.ReloadAll(); err != nil {
			logger.Warning(reason, " 后重载数据面失败: ", err)
			return
		}
		logger.Info(reason, ",数据面已重载")
	})
}

// reloadUsers 用户变更走热更新,不断开其他用户连接。
// reloadUpstreams 上游变化:只热换出站,不重启数据面(失败时 runner 自动回退全量重载)。
func (s *Server) reloadUpstreams(reason string) {
	safe.Go("web.reloadUpstreams", func() {
		if err := s.run.ReloadUpstreams(); err != nil {
			logger.Warning(reason, " 后更新上游失败: ", err)
			return
		}
		logger.Info(reason, ",上游已更新")
	})
}

func (s *Server) reloadUsers(reason string) {
	if s.run == nil { // 测试里没有数据面
		return
	}
	safe.Go("web.reloadUsers", func() {
		if err := s.run.ReloadUsers(); err != nil {
			logger.Warning(reason, " 后热更新用户失败: ", err)
			return
		}
		logger.Info(reason, ",用户已热更新")
	})
}

// checkTakeoverPorts 开着主机容灾:线路部署到的副机上,端口不能占它接任后要用的(它自己的代理面板端口,
// 选了全量接管时还有主机的订阅端口),不然接任时那个服务起不来、订阅地址会变(见 ha/takeoverports.go)。
// 只走 UDP 的线路和这些 TCP 服务不冲突。
func (s *Server) checkTakeoverPorts(line model.Line) error {
	h := s.haSvc()
	if h == nil || s.run.IsNode() || render.UDPOnly(line.Protocol) {
		return nil
	}
	var nodes []model.Node
	s.db.Select("id, name").Where("is_local = ?", false).Order("sort asc, id asc").Find(&nodes)
	for _, n := range nodes {
		if !render.LineOnNode(line, n.Id) {
			continue
		}
		for _, p := range h.TakeoverPorts(n.Id) {
			if line.Port != p.Port {
				continue
			}
			if p.What == ha.TakeoverPanel {
				return fmt.Errorf("开着主机容灾、全量接管:端口 %d 是主机的面板端口,服务器「%s」接任后要用它提供面板和外部 API,换一个", line.Port, n.Name)
			}
			if p.What == ha.TakeoverSub {
				return fmt.Errorf("开着主机容灾、全量接管:端口 %d 是订阅端口,服务器「%s」接任后要用它提供订阅,换一个", line.Port, n.Name)
			}
			return fmt.Errorf("开着主机容灾:端口 %d 是服务器「%s」的代理面板端口,它接任后要用,换一个", line.Port, n.Name)
		}
	}
	return nil
}
