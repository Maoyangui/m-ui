package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/hub"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/render"
	"github.com/Maoyangui/m-ui/safe"
	"github.com/Maoyangui/m-ui/stats"

	"github.com/skip2/go-qrcode"
	"gorm.io/gorm"
)

// ---- 审计 ----

// audit 记录一次面板操作(谁、对什么、做了什么)。
func (s *Server) audit(r *http.Request, key, action string, obj interface{}) {
	s.auditAs(s.actor(r), key, action, obj)
}

// auditAs 以指定操作人记录(外部 API 调用记为 api)。
func (s *Server) auditAs(actor, key, action string, obj interface{}) {
	b, _ := json.Marshal(obj)
	if actor == "" {
		actor = "?"
	}
	s.db.Create(&model.Change{DateTime: time.Now().Unix(), Actor: actor, Key: key, Action: action, Obj: b})
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 1000 {
		limit = v
	}
	q := s.db.Model(&model.Change{}).Order("id desc").Limit(limit)
	if key := r.URL.Query().Get("key"); key != "" {
		q = q.Where("key = ?", key)
	}
	// actor=human:只要人做的操作(管理员、代理、Telegram、外部 API),
	// 不要定时任务批量写的(model.JobActors),概况的「最近操作」用。按名单排除:以前按「以 Job 结尾」(SQLite 的 LIKE 还不分大小写)
	// 会把名字以 job 结尾的管理员、代理也藏掉
	if r.URL.Query().Get("actor") == "human" {
		q = q.Where("actor NOT IN ?", model.JobActors)
	}
	var rows []model.Change
	q.Find(&rows)
	writeJSON(w, http.StatusOK, rows)
}

// ---- 流量时序 ----

// handleStats 返回某对象(或某类对象合计)最近 N 小时的上/下行时序,按桶下采样。
//
//	GET /api/stats?resource=user|line|upstream[&tag=名称]&hours=24
//
// tag 为空时把该类全部对象合计,用于概览总流量。
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	resource := r.URL.Query().Get("resource")
	dbResource := map[string]string{"user": "user", "line": "inbound", "upstream": "outbound"}[resource]
	if dbResource == "" {
		badRequest(w, fmt.Errorf("resource 需为 user/line/upstream"))
		return
	}
	tag := r.URL.Query().Get("tag")
	if rid := scope(r); rid > 0 { // 代理只能查自己用户的曲线
		if resource != "user" || !s.resellerUserNames(rid)[tag] {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "无权限"})
			return
		}
	}
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	// 桶宽:前端可指定 bucket(秒,如 300/3600/21600/86400)得到整齐的时段柱,起点按查看者时区
	// (tz=分钟偏移,浏览器传入;缺省用面板时区)对齐;未指定时最多 240 个点。聚合在 stats 包,落地页共用。
	bucket, _ := strconv.Atoi(r.URL.Query().Get("bucket"))
	loc := s.panelLocation()
	if tz, err := strconv.Atoi(r.URL.Query().Get("tz")); err == nil && tz >= -14*60 && tz <= 14*60 {
		loc = time.FixedZone("viewer", tz*60)
	}
	writeJSON(w, http.StatusOK, stats.Series(s.db, dbResource, tag, hours, int64(bucket), s.settingInt("statsBucketSeconds", 60), loc))
}

// ---- 在线 ----

func (s *Server) handleOnlines(w http.ResponseWriter, r *http.Request) {
	o := s.run.Onlines()
	// 在线用户 = 现在数得出在线来源的(和下面的设备数同一份数据,见 liveOnlineUsers 上面的说明)
	allIPs := s.onlineIPsAll()
	users := usersWithIPs(allIPs)
	counts := s.run.ConnCounts()
	// 线路和上游的在线灯:本机的加上各台副机的(主机自己不跑线路时,只看本机永远是灰的)。
	// 线路:最近有真实流量、而且有用户连着才亮(用户 N4)。只看入站字节的话,REALITY / AnyTLS 把认证不过的探测
	// 转给伪装站,这些字节也记在这条入站上 —— 灯亮着,点开却一个人都没有。「有用户连着」和线路详情的在线名单同一个来源。
	lines := filterNames(mergeIPs(o.Lines, s.run.Hub().RemoteOnlineLines()), s.linesWithUsers())
	// 上游:按真实出站字节,本机的加上各台副机报上来的(用户 N5)。以前把在线线路的默认上游都算在用,
	// 流量按分流规则走了直连或别的上游时也亮。巡检测上游是直接在出站上拨号,不经路由,不算进这里。
	ups := mergeIPs(o.Upstreams, s.run.Hub().RemoteOnlineUpstreams())
	if rid := scope(r); rid > 0 { // 代理只看自己的用户、授权给自己的线路;上游是主面板的布局,一概不给
		mine := s.resellerUserNames(rid)
		users = filterNames(users, mine)
		for name := range counts {
			if !mine[name] {
				delete(counts, name)
			}
		}
		lines, ups = s.grantedLineNames(rid, lines), []string{}
	}
	out := map[string]interface{}{
		"users": users, "lines": lines, "upstreams": ups, "connCounts": counts,
		"devices": onlineDevices(users, allIPs, s.relayIPs()),
	}
	if scope(r) == 0 { // 主面板与副机面板:在线的代理名下用户 → 代理名(用户页只列直属用户,概况的链接据此指到代理;副机库里同样有代理和归属)
		out["owners"] = s.onlineOwners(users)
	}
	writeJSON(w, http.StatusOK, out)
}

// linesWithUsers 现在有用户连着的线路名:本机的「用户 → 源 IP → 线路」,加上还在服务器列表里的各台副机报上来的同一份
// (和线路详情的在线名单同一个来源,见 collectLineOnlines)。
func (s *Server) linesWithUsers() map[string]bool {
	var ids []uint
	s.db.Model(&model.Node{}).Pluck("id", &ids)
	return linesWithUsersFrom(s.run.OnlineIPLines(), s.run.Hub().RemoteIPLinesRaw(), ids)
}

// linesWithUsersFrom 见 linesWithUsers;known 是还在列表里的服务器(已删的服务器留下的旧报告不算)。
func linesWithUsersFrom(local map[string]map[string][]string, remote map[uint]map[string]map[string][]string, known []uint) map[string]bool {
	out := map[string]bool{}
	add := func(m map[string]map[string][]string) {
		for _, ipLines := range m {
			for _, lines := range ipLines {
				for _, l := range lines {
					out[l] = true
				}
			}
		}
	}
	add(local)
	ok := make(map[uint]bool, len(known))
	for _, id := range known {
		ok[id] = true
	}
	for id, m := range remote {
		if ok[id] {
			add(m)
		}
	}
	return out
}

// onlineDevices 在线用户 → 设备数(本机与副机的源 IP 合并,IPv4 一个地址一台、IPv6 按 /64 算,和设备数限制同一口径)。
// 概况按它给在线名单排序、标数字;只算传进来的这些用户(代理作用域已经只剩名下的)。
// 中转入口的来源(relay,中转机的地址)不算设备;只经中转在线的算 1(见 onlineDeviceCount)。
func onlineDevices(users []string, ips map[string][]string, relay map[string]bool) map[string]int {
	out := make(map[string]int, len(users))
	for _, u := range users {
		if n := onlineDeviceCount(ips[u], relay); n > 0 {
			out[u] = n
		}
	}
	return out
}

// grantedLineNames 只留授权给该代理的线路名。
func (s *Server) grantedLineNames(rid uint, names []string) []string {
	var granted []string
	s.db.Model(&model.Line{}).Where("id IN (SELECT line_id FROM reseller_lines WHERE reseller_id = ?)", rid).Pluck("name", &granted)
	return filterNames(names, setOf(granted...))
}

// filterNames 只保留属于该代理的名字。
func filterNames(all []string, mine map[string]bool) []string {
	out := make([]string, 0, len(all))
	for _, n := range all {
		if mine[n] {
			out = append(out, n)
		}
	}
	return out
}

// mergeIPs 合并两组字符串并去重(顺序:a 在前)。
func mergeIPs(a, b []string) []string {
	if len(b) == 0 {
		if a == nil {
			return []string{}
		}
		return a
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range b {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// handleStatsTop GET /stats/top?hours=24&limit=10:按用户聚合的流量排行。
func (s *Server) handleStatsTop(w http.ResponseWriter, r *http.Request) {
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours <= 0 || hours > 24*90 {
		hours = 24
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	since := time.Now().Unix() - int64(hours)*3600
	type row struct {
		Tag   string `json:"name"`
		Up    int64  `json:"up"`
		Down  int64  `json:"down"`
		Owner string `json:"owner,omitempty"` // 代理名下的用户:所属代理(主面板的用户页不列他们)
		Gone  bool   `json:"gone,omitempty"`  // 用户已经删了(流量记录还在)
	}
	var rows []row
	s.db.Raw(`SELECT tag, COALESCE(SUM(CASE WHEN direction = 1 THEN traffic ELSE 0 END),0) AS up,
		COALESCE(SUM(CASE WHEN direction = 0 THEN traffic ELSE 0 END),0) AS down
		FROM stats WHERE resource = 'user' AND date_time > ? GROUP BY tag ORDER BY (up + down) DESC LIMIT ?`, since, limit).Scan(&rows)
	if rows == nil {
		rows = []row{}
	}
	if len(rows) > 0 { // 概况点名字要去对地方:代理名下的去代理页,删掉的不给链接
		names := make([]string, len(rows))
		for i, x := range rows {
			names[i] = x.Tag
		}
		type who struct{ Name, Owner string }
		var ws []who
		s.db.Raw(`SELECT u.name AS name, COALESCE(r.name, '') AS owner FROM users u LEFT JOIN resellers r ON r.id = u.reseller_id WHERE u.name IN ?`, names).Scan(&ws)
		by := make(map[string]string, len(ws))
		for _, x := range ws {
			by[x.Name] = x.Owner
		}
		for i := range rows {
			owner, ok := by[rows[i].Tag]
			rows[i].Owner, rows[i].Gone = owner, !ok
		}
	}
	writeJSON(w, http.StatusOK, rows)
}

// ---- 最近入站连接(客户端"连不上"时用来判断包有没有到服务器)----
// 数据面的连接跟踪器在每次入站连接时记一笔(源 IP × 线路,带认证到的用户),这里直接取;
// 以前是每 5 秒拿正则扫 3000 行日志,副机每次上报也扫一遍。

type recentConn = hub.RecentConn

// recentConns 本机最近入站连接(最近的在前,最多 limit 条)。
func (s *Server) recentConns(limit int) []recentConn {
	if s.run == nil {
		return nil
	}
	return s.run.RecentConns(limit)
}

// recentFails 本机"到了但没过握手 / 认证"的来源。
func (s *Server) recentFails(limit int) []recentConn {
	if s.run == nil {
		return nil
	}
	return s.run.RecentFails(limit)
}

// handleRecentConns 本机 + 各副机最近入站连接,最近的在前;每条带服务器 id(nodeId)和来源的地址族(family:v4 / v6),
// 多服务器时还带服务器名。带 ?fails=1 时后面再接上"到了但没过握手 / 认证"的来源(failed 字段非空,单独限量,刷不掉前面的);
// 不带时和以前一样只有通过认证的(含被设备数拒的)。
//
// 多服务器时按服务器公平取(fairMerge):超过上限时每台先留自己最近的一条,其余按时间补满 —— 一台有扫描噪声、连接特别多的服务器
// 挤不掉别的服务器最近那条(以前混在一起按时间取前 N 条,安静的那台服务器上用户刚试过的那条可能整条看不到),
// 别的服务器几天前的旧记录也挤不掉忙的那台刚产生的记录。
func (s *Server) handleRecentConns(w http.ResponseWriter, r *http.Request) {
	withFails := r.URL.Query().Get("fails") == "1"
	remote, remoteFails := s.run.Hub().RemoteConns(), []recentConn(nil)
	if withFails {
		remoteFails = s.run.Hub().RemoteConnFails()
	}
	var self model.Node
	s.db.Where("is_local = ?", true).First(&self)
	// 多服务器:有别的启用服务器,或副机报来了记录(刚停用的那台在宽限期内还会报)。副机自己的面板只有它自己,不标服务器名
	multi := len(remote) > 0 || len(remoteFails) > 0
	if !multi && !s.run.IsNode() {
		var others int64
		s.db.Model(&model.Node{}).Where("is_local = ? AND enabled = ?", false, true).Count(&others)
		multi = others > 0
	}
	out := fairMerge(s.recentConns(100), remote, self, multi, 100)
	if withFails {
		fails := fairMerge(s.recentFails(50), remoteFails, self, multi, 50)
		guessFailUsers(fails, out, s.onlineIPsAll())
		out = append(out, fails...)
	}
	writeJSON(w, http.StatusOK, out)
}

// guessFailUsers 握手 / 认证没过的来源认不出是谁,但 IP 往往就是某个用户的设备(换了订阅没更新、时间不对、网络抖了一下):
// 同一个 IP 上现在在线的、或刚连成功过的用户只有一个时,把名字带上(UserGuess = true,界面上注明是按 IP 对的)。
// 对上不止一个人(同一个出口 IP 后面有几个用户)就不猜。
func guessFailUsers(fails, ok []recentConn, online map[string][]string) {
	if len(fails) == 0 {
		return
	}
	byIP := map[string]string{} // IP → 用户名;"" = 不止一个
	note := func(ip, user string) {
		if ip == "" || user == "" {
			return
		}
		user = strings.TrimSuffix(user, model.ShareSuffix)
		if cur, seen := byIP[ip]; seen && cur != user {
			byIP[ip] = ""
			return
		}
		byIP[ip] = user
	}
	for u, ips := range online {
		for _, ip := range ips {
			note(ip, u)
		}
	}
	for _, c := range ok {
		if c.Failed == "" {
			note(c.IP, c.User)
		}
	}
	for i := range fails {
		if fails[i].User == "" {
			if u := byIP[fails[i].IP]; u != "" {
				fails[i].User, fails[i].UserGuess = u, true
			}
		}
	}
}

// fairMerge 本机的记录标上服务器 id(多服务器时还有名字),和副机的(hub 已标好)合在一起,每条按来源 IP 标地址族;
// 超过 limit 条时先给每台服务器留它最近的一条(最近有记录的服务器先留),剩下的名额按时间补满;结果按最近时间排
// (和概览的 web/assets/js/fair.js 同一个办法)。不严格按服务器轮流取:跟踪器只按条数淘汰、不按时间过期,
// 安静的服务器上留着几天前的旧记录,轮流取会让它们挤掉忙的那台几分钟前的连接。
func fairMerge(local, remote []recentConn, self model.Node, multi bool, limit int) []recentConn {
	all := make([]recentConn, 0, len(local)+len(remote))
	for _, c := range local {
		c.NodeId = self.Id
		if multi {
			c.Server = self.Name
		}
		all = append(all, c)
	}
	all = append(all, remote...)
	for i := range all {
		all[i].Family = ipFamily(all[i].IP)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Ts > all[j].Ts })
	if len(all) <= limit {
		return all
	}
	keep, seen, n := make([]bool, len(all)), map[uint]bool{}, 0
	for i, c := range all { // 按时间从新到旧:每台第一次出现的那条就是它最近的
		if n < limit && !seen[c.NodeId] {
			seen[c.NodeId], keep[i] = true, true
			n++
		}
	}
	for i := range all {
		if n < limit && !keep[i] {
			keep[i] = true
			n++
		}
	}
	out := make([]recentConn, 0, limit)
	for i, c := range all {
		if keep[i] {
			out = append(out, c)
		}
	}
	return out
}

// ipFamily 来源 IP 是 IPv4 还是 IPv6(IPv4 映射地址按 IPv4)。
func ipFamily(ip string) string {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	switch {
	case err != nil:
		return ""
	case a.Unmap().Is4():
		return "v4"
	}
	return "v6"
}

// ---- 日志 ----

// handleLogs 面板与内嵌 sing-box 的最近日志(内存环形缓冲):
// GET 读取;POST {enabled} 打开/关闭记录(数据面 log 随之启停);DELETE ?kind=core|sub|audit 清空对应日志。
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var in struct {
			Enabled string `json:"enabled"`
			Level   string `json:"level"` // 数据面级别:warn(默认)| info | debug | error;空 = 不改
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			badRequest(w, err)
			return
		}
		on := in.Enabled != "false"
		s.run.SetSetting("logEnabled", strconv.FormatBool(on))
		if lv := strings.ToLower(strings.TrimSpace(in.Level)); lv != "" {
			switch lv {
			case "warn", "info", "debug", "error":
				s.run.SetSetting("coreLogLevel", lv)
			default:
				badRequest(w, errors.New("数据面日志级别只能是 warn / info / debug / error"))
				return
			}
		}
		logger.SetEnabled(on)
		s.run.SetLogEnabled(on) // 数据面日志级别运行时调整,不重启、不断线
		s.audit(r, "logs", map[bool]string{true: "enable", false: "disable"}[on], in.Level)
		writeJSON(w, http.StatusOK, map[string]interface{}{"enabled": on, "level": s.setting("coreLogLevel")})
		return
	case http.MethodDelete:
		kind := r.URL.Query().Get("kind")
		switch kind {
		case "core":
			logger.Clear()
		case "sub":
			s.db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.SubLog{})
		case "audit":
			s.db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.Change{})
		default:
			badRequest(w, fmt.Errorf("kind 须为 core / sub / audit"))
			return
		}
		s.audit(r, "logs", "clear:"+kind, nil)
		writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
		return
	}
	count := 200
	if v, err := strconv.Atoi(r.URL.Query().Get("count")); err == nil && v > 0 && v <= 2000 {
		count = v
	}
	level := r.URL.Query().Get("level")
	if level == "" {
		level = "info"
	}
	lines := logger.GetLogs(count, level)
	if lines == nil {
		lines = []string{} // 清空后返回 [] 而不是 null
	}
	writeJSON(w, http.StatusOK, lines)
}

// ---- 用户子操作:reset / kick / qr / sub ----

// dispatchUserSubroute 处理 /users/{id}/plan|change|plan-ops|reset|kick|rotate|share|qr|sub。返回 true 表示已处理。
// 主面板与代理面板共用;代理面板进来之前 guardScope 已核对过用户归属。
func (s *Server) dispatchUserSubroute(w http.ResponseWriter, r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	idx := strings.LastIndex(path, "/users/")
	if idx < 0 {
		return false
	}
	rest := strings.Split(path[idx+len("/users/"):], "/")
	if len(rest) == 1 {
		switch rest[0] {
		case "bulk":
			s.handleUsersBulk(w, r)
			return true
		case "batch":
			s.handleUsersBatch(w, r)
			return true
		case "export":
			s.handleUsersExport(w, r)
			return true
		}
		return false
	}
	if len(rest) != 2 {
		return false
	}
	id, err := strconv.ParseUint(rest[0], 10, 64)
	if err != nil {
		return false
	}
	var u model.User
	if err := s.db.First(&u, uint(id)).Error; err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "用户不存在"})
		return true
	}
	switch rest[1] {
	case "plan":
		if r.Method != http.MethodPost {
			break
		}
		s.handleUserPlan(w, r, u)
		return true
	case "change": // 换套餐(立即替换 / 叠加 / 按价值折算),dryRun 即预览
		if r.Method != http.MethodPost {
			break
		}
		s.handleUserChange(w, r, u)
		return true
	case "plan-ops": // 套餐记录
		if r.Method != http.MethodGet {
			break
		}
		s.writePlanOps(w, r, u, scope(r))
		return true
	case "reset":
		if r.Method != http.MethodPost {
			break
		}
		if err := s.resetUsage(s.db, u.Id); err != nil { // 超量被停的自动恢复;手动停的不动
			badRequest(w, err)
			return true
		}
		s.audit(r, "user", "reset", u.Name)
		s.reloadUsers("重置用户流量 " + u.Name)
		writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
		return true
	case "kick":
		if r.Method != http.MethodPost {
			break
		}
		// 本机 + 所有副机;部分副机失联也回 200,失败数在 failed 里。代理看不到副机地址与错误原文
		res := s.run.KickUserAll(u.Name)
		if scope(r) > 0 {
			res = res.Scrubbed()
		}
		s.audit(r, "user", "kick", u.Name)
		writeJSON(w, http.StatusOK, res)
		return true
	case "rotate": // 重置订阅链接:新随机地址 + 新凭据,收回临时共享,旧的立即失效
		if r.Method != http.MethodPost {
			break
		}
		nu, err := s.rotateUser(u)
		if err != nil {
			badRequest(w, err)
			return true
		}
		s.audit(r, "user", "rotate", u.Name)
		writeJSON(w, http.StatusOK, s.subLinks(nu))
		return true
	case "share":
		if r.Method != http.MethodDelete {
			break
		}
		if err := s.db.Model(&model.User{}).Where("id = ?", u.Id).
			Updates(map[string]interface{}{"share_token": "", "share_creds": nil, "share_at": 0}).Error; err != nil {
			badRequest(w, err)
			return true
		}
		s.audit(r, "user", "unshare", u.Name)
		safe.Go("web.dispatchUserSubroute", func() { // 先撤下共享凭据再断线,借用者已拉走的节点立刻失效
			if err := s.run.ReloadUsers(); err != nil {
				logger.Warning("撤下共享凭据失败: ", err)
				return
			}
			// 只断借用者:本人的连接与会话不动(以前调的是 KickUser,会把本人一起踢掉)
			logger.Info("已收回 ", u.Name, " 的临时共享,断开 ", s.run.KickShare(u.Name), " 条连接")
		})
		writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
		return true
	case "sub":
		writeJSON(w, http.StatusOK, s.subLinks(u))
		return true
	case "qr":
		links := s.subLinks(u)
		target := links["clash"]
		if r.URL.Query().Get("format") == "link" {
			target = links["link"]
		}
		png, err := qrcode.Encode(target, qrcode.Medium, 256)
		if err != nil {
			badRequest(w, err)
			return true
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(png)
		return true
	}
	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	return true
}

// subBase 订阅地址前缀(scheme://host:port/path/);整表渲染时算一次即可。
// publicHost 本机公网地址;测试里没有数据面时退回设置里的域名。
func (s *Server) publicHost() string {
	if s.run == nil {
		return s.setting("webDomain")
	}
	return s.run.PublicHost()
}

func (s *Server) subBase() string {
	scheme := "http"
	if s.setting("subCertFile") != "" && s.setting("subKeyFile") != "" {
		scheme = "https"
	}
	host := s.publicHost() // 订阅域名 → 面板域名 → 公网 IP(无域名自签场景就是 IP:端口)
	if host == "" {
		host = "<服务器IP或域名>"
	}
	return fmt.Sprintf("%s://%s%s", scheme, model.URLHost(scheme, host, s.settingInt("subPort", 2056)), s.subPath())
}

// subKey 订阅地址里代表这个用户的那一段:主面板用户是用户名,代理建的用户是随机令牌。
func subKey(u model.User) string {
	if u.SubToken != "" {
		return u.SubToken
	}
	return u.Name
}

// subLinks 组装用户的订阅地址(链接格式与 clash 格式)。
func (s *Server) subLinks(u model.User) map[string]string {
	root := s.subBase()
	base := root + subKey(u)
	out := map[string]string{"link": base, "clash": base + "?format=clash", "json": base + "?format=json"}
	if u.ShareToken != "" {
		out["share"] = root + u.ShareToken // 用户自助生成的临时共享地址
	}
	return out
}

// subPath 订阅路径,始终以 / 开头结尾(默认 /sub/)。
func (s *Server) subPath() string {
	p := strings.TrimSpace(s.setting("subPath"))
	if p == "" {
		p = "/sub/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// ---- 线路子操作:toggle ----

// dispatchLineSubroute 处理 /lines/{id}/toggle 和 /lines/{id}/node(见 line_node_api.go)。返回 true 表示已处理。
func (s *Server) dispatchLineSubroute(w http.ResponseWriter, r *http.Request) bool {
	if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/lines/nodes/online") {
		s.handleLineNodesOnline(w, r)
		return true
	}
	if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/lines/nodes") {
		s.handleLineNodesBatch(w, r)
		return true
	}
	if id, ok := lineNodeRoute(r.URL.Path); ok {
		s.handleLineNode(w, r, id)
		return true
	}
	if id, job, ok := lineReachRoute(r.URL.Path); ok {
		s.handleLineReach(w, r, id, job)
		return true
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	if !strings.HasSuffix(path, "/toggle") {
		return false
	}
	idx := strings.LastIndex(path, "/lines/")
	if idx < 0 {
		return false
	}
	id, err := strconv.ParseUint(strings.TrimSuffix(path[idx+len("/lines/"):], "/toggle"), 10, 64)
	if err != nil {
		return false
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return true
	}
	var line model.Line
	if err := s.db.First(&line, uint(id)).Error; err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "线路不存在"})
		return true
	}
	if !line.Enabled { // 启用前复核端口(理由见 handleLineBatch 的 enable)
		if err := render.CheckCombo(line); err != nil { // 协议和加密方式配不上的启用不了,先改(见 render/combo.go)
			badRequest(w, err)
			return true
		}
		if err := s.checkServicePorts(line); err != nil {
			badRequest(w, err)
			return true
		}
		if name := s.lineOnPort(&line); name != "" {
			badRequest(w, fmt.Errorf("端口 %d 已被线路%s占用,换一个", line.Port, name))
			return true
		}
		var nodes []model.Node
		s.db.Select("id, name").Order("sort asc, id asc").Find(&nodes)
		if err := s.forwardOnLinePort(line, s.forwardRefs(line.Id), nodes); err != nil {
			badRequest(w, err)
			return true
		}
	}
	if err := s.db.Model(&model.Line{}).Where("id = ?", line.Id).Update("enabled", !line.Enabled).Error; err != nil {
		badRequest(w, err)
		return true
	}
	action := "enable"
	if line.Enabled {
		action = "disable"
	}
	s.audit(r, "line", action, line.Name)
	s.reloadAll(action + " 线路 " + line.Name)
	if !line.Enabled { // 刚启用:它用的上游在它那几台服务器上先补测一次
		on := line
		on.Enabled = true
		s.recheckLineUpstreamsSoon(on)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": !line.Enabled})
	return true
}
