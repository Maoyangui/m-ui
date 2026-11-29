package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/logger"
)

// ---- 管理员页:已登录设备、登录日志(用户 2026-11-29) ----
//
// 已登录设备:面板里现在有效的管理员会话,每个带登录时的来源 IP、浏览器、登录时间、最近一次活动;能把别的设备踢出去。
// 登录日志:历史上每一次登录(成功的、失败的),时间 / IP / 浏览器,只留最近 model.AdminLoginKeep 条。

const (
	maxUALen       = 300         // 浏览器标识最长存多少个字符(再长的截掉:谁都能随便写)
	sessionSeenGap = time.Minute // 「最近活动」多久落一次库(每个请求都写的话就是每个请求多一次写库)
	loginListMax   = 200         // 登录日志一次最多给多少条
)

func clipUA(r *http.Request) string {
	return clipText(strings.TrimSpace(r.UserAgent()), maxUALen)
}

// clipText 截到最多 n 个字节,不留半个字(这些值谁都能随便写,要原样进库、进页面)。
func clipText(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "")
}

// newSessionFrom 建一个管理员会话,记下从哪登录的(r 为空 = 测试里直接建的,不记)。via:password / passkey。
func (s *Server) newSessionFrom(user string, r *http.Request, via string) string {
	token := s.newSessionToken(user)
	maxAge := time.Duration(s.settingInt("sessionMaxAge", 0)) * time.Minute
	if maxAge <= 0 {
		maxAge = 7 * 24 * time.Hour
	}
	now := time.Now()
	sess := session{user: user, exp: now.Add(maxAge), created: now.Unix(), seen: now.Unix(), seenSaved: now.Unix(), via: via}
	if r != nil {
		sess.ip, sess.ua = clientIP(r), clipUA(r)
	}
	s.putSession(token, sess)
	return token
}

// touchSession 记一下这个会话刚刚用过(「最近活动」):内存里每次都更新,库里隔 sessionSeenGap 才写一次。
func (s *Server) touchSession(token string) {
	now := time.Now().Unix()
	s.mu.Lock()
	sess, ok := s.sessions[token]
	if !ok {
		s.mu.Unlock()
		return
	}
	// 距上次落库够久了才写库(拿内存里刚更新的时间比的话,一直在用的会话永远「不够久」,库里就一直是登录那一刻)
	stale := now-sess.seenSaved >= int64(sessionSeenGap/time.Second)
	if now != sess.seen || stale {
		sess.seen = now
		if stale {
			sess.seenSaved = now
		}
		s.sessions[token] = sess
	}
	s.mu.Unlock()
	if stale && s.db != nil {
		s.db.Model(&model.Session{}).Where("token = ?", sessionKey(token)).Update("seen_at", now)
	}
}

// sessionView 「已登录设备」里的一行。Id 是会话在库里的键(令牌的哈希)的前 24 位:够认出是哪一个,拿它也登录不了。
type sessionView struct {
	Id        string `json:"id"`
	IP        string `json:"ip"`
	UA        string `json:"ua"`
	Via       string `json:"via"`
	CreatedAt int64  `json:"createdAt"`
	SeenAt    int64  `json:"seenAt"`
	Exp       int64  `json:"exp"`
	Current   bool   `json:"current"`
}

func sessionID(key string) string {
	if len(key) > 24 {
		return key[:24]
	}
	return key
}

// adminSessions 现在有效的管理员会话:当前这个排最前,其余按最近活动倒序。
// 库里的是事实(别的监听、重启前建的都在里面),「最近活动」以内存里更新的为准(库里隔一分钟才写)。
func (s *Server) adminSessions(curToken string) []sessionView {
	now := time.Now().Unix()
	var rows []model.Session
	if s.db != nil {
		s.db.Where("reseller = ? AND exp > ?", 0, now).Find(&rows)
	}
	seen := map[string]int64{}
	s.mu.Lock()
	for tok, sess := range s.sessions {
		if sess.reseller == 0 {
			seen[sessionKey(tok)] = sess.seen
		}
	}
	s.mu.Unlock()
	cur := ""
	if curToken != "" {
		cur = sessionKey(curToken)
	}
	out := make([]sessionView, 0, len(rows))
	for _, r := range rows {
		v := sessionView{Id: sessionID(r.Token), IP: r.IP, UA: r.UA, Via: r.Via, CreatedAt: r.CreatedAt, SeenAt: r.SeenAt, Exp: r.Exp, Current: r.Token == cur}
		if t := seen[r.Token]; t > v.SeenAt {
			v.SeenAt = t
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Current != out[b].Current {
			return out[a].Current
		}
		return out[a].SeenAt > out[b].SeenAt
	})
	return out
}

// kickSessions 把管理员会话踢出去:id 非空 = 这一个;id 为空 = 除了 keep(当前会话)以外的全部。返回踢掉几个。
func (s *Server) kickSessions(id, keep string) int {
	keepKey := ""
	if keep != "" {
		keepKey = sessionKey(keep)
	}
	match := func(key string) bool {
		if key == keepKey {
			return false
		}
		return id == "" || sessionID(key) == id
	}
	n := 0
	if s.db != nil {
		var rows []model.Session
		s.db.Where("reseller = ?", 0).Find(&rows)
		for _, r := range rows {
			if match(r.Token) {
				if s.db.Where("token = ?", r.Token).Delete(&model.Session{}).Error == nil {
					n++
				}
			}
		}
	}
	s.mu.Lock()
	for tok, sess := range s.sessions {
		if sess.reseller == 0 && match(sessionKey(tok)) {
			delete(s.sessions, tok)
		}
	}
	s.mu.Unlock()
	return n
}

// handleAdminSessions GET /admin/sessions:已登录设备。
func (s *Server) handleAdminSessions(w http.ResponseWriter, r *http.Request) {
	cur := ""
	if c, err := r.Cookie(sessionCookie); err == nil {
		cur = c.Value
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"sessions": s.adminSessions(cur)})
}

// handleAdminSessionKick POST /admin/sessions/kick {id} 踢一个;{all:true} 踢掉其它全部。当前这个会话踢不掉(要退出就点退出登录)。
func (s *Server) handleAdminSessionKick(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Id  string `json:"id"`
		All bool   `json:"all"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		badRequest(w, err)
		return
	}
	req.Id = strings.TrimSpace(req.Id)
	if req.Id == "" && !req.All {
		badRequest(w, errors.New("要踢出哪个设备"))
		return
	}
	cur := ""
	if c, err := r.Cookie(sessionCookie); err == nil {
		cur = c.Value
	}
	if req.Id != "" && cur != "" && sessionID(sessionKey(cur)) == req.Id {
		badRequest(w, errors.New("这是你现在用的设备;要退出请点右上角的「退出登录」"))
		return
	}
	id := req.Id
	if req.All {
		id = ""
	}
	n := s.kickSessions(id, cur)
	if n == 0 && !req.All {
		badRequest(w, errors.New("这个设备已经不在登录状态了"))
		return
	}
	s.audit(r, "admin", "session:kick", n)
	logger.Info("管理员踢出了 ", n, " 个已登录设备,操作来自 ", clientIP(r))
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": "1", "kicked": n})
}

// ---- 登录日志的保留时间 ----
// 登录日志在面板上不能删(没有「清空」「删除」):进了面板的人抹不掉自己是怎么进来的那一条。只能选多久以后自动删除:
// 1 / 3 / 7 / 30 天,或者不自动删除(0);没设过 = 7 天(用户 2026-11-29 定)。改这一项本身进操作审计。
// 另有条数上限 model.AdminLoginKeep。
const adminLoginKeepKey = "adminLoginKeepDays"

var adminLoginKeepChoices = []int{1, 3, 7, 30, 0}

const adminLoginKeepDefault = 7

// adminLoginKeepDays 现在的保留天数;0 = 不按时间删。
func (s *Server) adminLoginKeepDays() int {
	v := strings.TrimSpace(s.setting(adminLoginKeepKey))
	if v == "" {
		return adminLoginKeepDefault
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return adminLoginKeepDefault
	}
	for _, c := range adminLoginKeepChoices {
		if c == n {
			return n
		}
	}
	return adminLoginKeepDefault
}

// purgeAdminLogins 把超过保留时间的登录日志删掉(定时清理、记新日志、看日志、改保留时间时都调)。
func (s *Server) purgeAdminLogins(now time.Time) {
	if s.db == nil {
		return
	}
	if days := s.adminLoginKeepDays(); days > 0 {
		if err := s.db.Where("at < ?", now.Unix()-int64(days)*86400).Delete(&model.AdminLogin{}).Error; err != nil {
			logger.Warning("清理过期的登录日志失败: ", err)
		}
	}
}

// handleAdminLoginsKeep POST /admin/logins/keep {days}:改登录日志多久以后自动删除(1 / 3 / 7 / 30;0 = 不自动删除)。选了就生效。
func (s *Server) handleAdminLoginsKeep(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Days *int `json:"days"`
	}
	bad := errors.New("登录日志的自动删除只能选 1 天、3 天、7 天、一个月或不自动删除")
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Days == nil {
		badRequest(w, bad)
		return
	}
	ok := false
	for _, c := range adminLoginKeepChoices {
		if c == *req.Days {
			ok = true
		}
	}
	if !ok {
		badRequest(w, bad)
		return
	}
	if err := s.run.SetSetting(adminLoginKeepKey, strconv.Itoa(*req.Days)); err != nil {
		badRequest(w, err)
		return
	}
	s.purgeAdminLogins(time.Now())
	s.audit(r, "admin", "logins:keep", *req.Days)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": "1", "keepDays": *req.Days})
}

// noteLogin 记一条登录日志(成功或失败)。user 是登录用的用户名;note 是失败的原因(成功为空)。
// 写不进去不影响登录本身;超过上限时把最老的删掉。
func (s *Server) noteLogin(r *http.Request, user string, ok bool, via, note string) {
	if s.db == nil {
		return
	}
	user = clipText(user, 64)
	row := model.AdminLogin{At: time.Now().Unix(), User: user, IP: clientIP(r), UA: clipUA(r), OK: ok, Via: via, Note: note}
	if err := s.db.Create(&row).Error; err != nil {
		logger.Warning("记登录日志失败: ", err)
		return
	}
	// 每记 20 条清一次:过了保留时间的删掉,再只留最近 AdminLoginKeep 条
	if row.Id%20 == 0 {
		s.purgeAdminLogins(time.Now())
		var cut model.AdminLogin
		if s.db.Order("id desc").Offset(model.AdminLoginKeep).Limit(1).First(&cut).Error == nil {
			s.db.Where("id <= ?", cut.Id).Delete(&model.AdminLogin{})
		}
	}
}

// handleAdminLogins GET /admin/logins?limit=50&before=<id>:登录日志,新的在前。before 给上一页最后一条的 id 就是下一页。
func (s *Server) handleAdminLogins(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet { // 只许读:登录日志没有手动删除、清空的办法
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	s.purgeAdminLogins(time.Now()) // 看到的一定是保留时间以内的(定时清理隔一会儿才跑一次)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > loginListMax {
		limit = 50
	}
	q := s.db.Order("id desc").Limit(limit + 1)
	if before, _ := strconv.ParseUint(r.URL.Query().Get("before"), 10, 64); before > 0 {
		q = q.Where("id < ?", before)
	}
	var rows []model.AdminLogin
	q.Find(&rows)
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	var total int64
	s.db.Model(&model.AdminLogin{}).Count(&total)
	writeJSON(w, http.StatusOK, map[string]interface{}{"logins": rows, "more": more, "total": total,
		// 多久以后自动删除(0 = 不自动删除)、能选哪几档、最多留多少条:弹窗里的选择框和说明用
		"keepDays": s.adminLoginKeepDays(), "keepChoices": adminLoginKeepChoices, "max": model.AdminLoginKeep})
}

// prevLogin 「上次登录」:不算这个会话自己那一次的、最近一次成功登录(时间、来源)。卡片上要的是「除了我这一次,最近是谁、
// 从哪登录的」:没人在我之后登录,就是我之前的那一次;我之后别处又登录过,就是最新的那一次(正是该让人看见的)。
// 以前显示的 last_logins 一登录就被这一次覆盖了,多数时候看到的是自己。
// 登录日志里没有别的登录(刚升级上来、或这确实是第一次):返回 nil,页面退回显示 last_logins 那一条。
func (s *Server) prevLogin(user, curToken string) map[string]interface{} {
	if s.db == nil {
		return nil
	}
	var created int64
	if curToken != "" {
		if sess, ok := s.getSession(curToken); ok {
			created = sess.created
		}
	}
	var rows []model.AdminLogin
	s.db.Where("ok = ? AND user = ?", true, user).Order("id desc").Limit(2).Find(&rows)
	// 最新的那条是这个会话自己的(记在建会话之后,时间不早于会话的创建时间,而且它后面没有别的登录):跳过它。
	// 最新的两条都不早于这个会话 = 我之后别处又登录过:不跳,给最新的那条。
	if created > 0 && len(rows) > 0 && rows[0].At >= created && !(len(rows) > 1 && rows[1].At >= created) {
		rows = rows[1:]
	}
	if len(rows) == 0 {
		return nil
	}
	return map[string]interface{}{"at": rows[0].At, "ip": rows[0].IP, "via": rows[0].Via}
}
