package web

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/notify"
	"github.com/Maoyangui/m-ui/passkey"
)

// ---- 管理员的通行密钥(Passkey / WebAuthn)(用户 2026-11-29) ----
//
// 绑定:管理员页两步验证那张卡片里,输一次当前密码 → 浏览器弹出指纹 / 面容 / 安全密钥 → 存下公钥。
// 登录:登录页点「用通行密钥登录」→ 浏览器让人选一把、验证本人 → 直接进面板,不用输密码和两步验证码
//   (通行密钥本身就是「设备 + 本人验证」两样,所以要求认证器必须验证用户)。
//
// 浏览器的规矩决定了它只在「域名 + 正式证书的 https」下能用:IP 地址、自签证书、http 都不行(本机 localhost 除外)。
// 通行密钥绑在面板的域名上:面板换了域名,旧的那些就用不了,要重新绑(删掉的不影响别的登录方式)。
//
// 凭据是「可发现」的(residentKey required):登录时不用先报用户名、服务端也不用把凭据 id 发给没登录的人。

const (
	passkeyMax     = 10              // 一个管理员最多绑几把
	passkeyChalTTL = 5 * time.Minute // 一次挑战码的有效期
	passkeyChalMax = 2000            // 同时最多存多少个没用掉的挑战码(登录页谁都能要,封顶)
	passkeyNameMax = 40
)

// pkChallenge 一次没用掉的挑战码。login = 登录用的(谁都能要);否则是绑定用的,只认发给它的那个会话。
type pkChallenge struct {
	challenge []byte
	exp       time.Time
	login     bool
	session   string // 绑定:发起的会话(令牌的键)
	rpID      string
	origin    string
}

type pkStore struct {
	mu sync.Mutex
	m  map[string]pkChallenge
}

func (p *pkStore) put(c pkChallenge) string {
	id := randomB64(18)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string]pkChallenge{}
	}
	now := time.Now()
	for k, v := range p.m {
		if now.After(v.exp) {
			delete(p.m, k)
		}
	}
	if len(p.m) >= passkeyChalMax { // 还满着:把最早到期的一个挤掉
		oldest, at := "", time.Time{}
		for k, v := range p.m {
			if oldest == "" || v.exp.Before(at) {
				oldest, at = k, v.exp
			}
		}
		delete(p.m, oldest)
	}
	p.m[id] = c
	return id
}

// take 取出并作废(一个挑战码只能用一次)。
func (p *pkStore) take(id string) (pkChallenge, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.m[id]
	if !ok {
		return pkChallenge{}, false
	}
	delete(p.m, id)
	if time.Now().After(c.exp) {
		return pkChallenge{}, false
	}
	return c, true
}

func randomB64(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return passkey.B64.EncodeToString(b)
}

// passkeyRP 这次请求下通行密钥能不能用;能用就给出依赖方 id(面板的域名)和来源(https://主机[:端口])。
// 不能用时 reason 是给页面看的代码:http(没走 https)/ ip(用 IP 地址访问的)。
func passkeyRP(r *http.Request) (rpID, origin, reason string) {
	host := r.Host
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.ToLower(strings.Trim(name, "[]"))
	local := name == "localhost"
	https := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	if !https && !local {
		return "", "", "http"
	}
	if net.ParseIP(name) != nil || (!local && !strings.Contains(name, ".")) {
		return "", "", "ip"
	}
	scheme := "https"
	if !https {
		scheme = "http" // 只有 localhost 走得到这里
	}
	return name, scheme + "://" + host, ""
}

// currentAdmin 现在登录着的那个管理员。
func (s *Server) currentAdmin(r *http.Request) (model.Admin, error) {
	var admin model.Admin
	q := s.db
	if who := s.actor(r); who != "" {
		q = q.Where("username = ?", who)
	}
	if err := q.First(&admin).Error; err != nil {
		return admin, errors.New("读不到管理员账号")
	}
	return admin, nil
}

func (s *Server) passkeyList(adminID uint) []model.Passkey {
	var rows []model.Passkey
	s.db.Where("admin_id = ?", adminID).Order("id asc").Find(&rows)
	return rows
}

// handleAdminPasskey 分发 /admin/passkey/*(已登录)。
func (s *Server) handleAdminPasskey(w http.ResponseWriter, r *http.Request, action string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	admin, err := s.currentAdmin(r)
	if err != nil {
		badRequest(w, err)
		return
	}
	switch action {
	case "begin":
		s.passkeyBegin(w, r, admin)
	case "finish":
		s.passkeyFinish(w, r, admin)
	case "delete":
		s.passkeyDelete(w, r, admin)
	default:
		http.NotFound(w, r)
	}
}

// passkeyBegin POST /admin/passkey/begin {password}:核对当前密码,发一份「创建凭据」的参数。
// 要密码:加一把通行密钥等于给账号加一种长期有效的登录方式,不能只凭一个登录着的会话就加上(别人借用了没锁屏的浏览器)。
func (s *Server) passkeyBegin(w http.ResponseWriter, r *http.Request, admin model.Admin) {
	var req struct{ Password string }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		badRequest(w, err)
		return
	}
	rpID, origin, reason := passkeyRP(r)
	if reason == "http" {
		badRequest(w, errors.New("通行密钥要求面板走 https:先在「证书」页给面板用上正式证书"))
		return
	}
	if reason != "" {
		badRequest(w, errors.New("通行密钥只能在域名下用:请用面板的域名(配正式证书)打开面板再绑定"))
		return
	}
	if !checkPassword(req.Password, admin.Password) {
		time.Sleep(300 * time.Millisecond)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "当前密码不对"})
		return
	}
	have := s.passkeyList(admin.Id)
	if len(have) >= passkeyMax {
		badRequest(w, fmt.Errorf("最多绑定 %d 把通行密钥,先删掉不用的", passkeyMax))
		return
	}
	challenge := make([]byte, 32)
	rand.Read(challenge)
	c, _ := r.Cookie(sessionCookie)
	sid := s.pk.put(pkChallenge{challenge: challenge, exp: time.Now().Add(passkeyChalTTL), session: sessionKey(c.Value), rpID: rpID, origin: origin})
	exclude := make([]map[string]string, 0, len(have))
	for _, p := range have {
		if p.RPID == rpID { // 同一把认证器在这个域名下已经绑过的:浏览器会提示「已经绑过了」
			exclude = append(exclude, map[string]string{"type": "public-key", "id": p.CredID})
		}
	}
	params := make([]map[string]interface{}, 0, len(passkey.Algs))
	for _, a := range passkey.Algs {
		params = append(params, map[string]interface{}{"type": "public-key", "alg": a})
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"sid": sid,
		"publicKey": map[string]interface{}{
			"challenge": passkey.B64.EncodeToString(challenge),
			"rp":        map[string]string{"id": rpID, "name": "m-ui · " + rpID},
			// 用户句柄:只是让认证器区分账号用的,不放任何能认出人的东西
			"user":                   map[string]string{"id": passkey.B64.EncodeToString([]byte("m-ui-admin-" + strconv.FormatUint(uint64(admin.Id), 10))), "name": admin.Username, "displayName": admin.Username},
			"pubKeyCredParams":       params,
			"excludeCredentials":     exclude,
			"authenticatorSelection": map[string]string{"residentKey": "required", "userVerification": "required"},
			"attestation":            "none",
			"timeout":                int(passkeyChalTTL / time.Millisecond),
		},
	})
}

// passkeyFinish POST /admin/passkey/finish {sid, name, clientDataJSON, attestationObject}:校验浏览器的回应,存下公钥。
func (s *Server) passkeyFinish(w http.ResponseWriter, r *http.Request, admin model.Admin) {
	var req struct {
		Sid, Name, ClientDataJSON, AttestationObject string
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		badRequest(w, err)
		return
	}
	c, _ := r.Cookie(sessionCookie)
	ch, ok := s.pk.take(req.Sid)
	if !ok || ch.login || ch.session != sessionKey(c.Value) {
		badRequest(w, errors.New("这次绑定已经过期了,请重新点「添加通行密钥」"))
		return
	}
	cd, err1 := passkey.Decode(req.ClientDataJSON)
	att, err2 := passkey.Decode(req.AttestationObject)
	if err1 != nil || err2 != nil {
		badRequest(w, errors.New("浏览器给的回应读不出来"))
		return
	}
	cred, err := passkey.VerifyRegistration(cd, att, ch.challenge, ch.origin, ch.rpID, true)
	if err != nil {
		badRequest(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if r := []rune(name); len(r) > passkeyNameMax {
		name = string(r[:passkeyNameMax])
	}
	if name == "" {
		name = "通行密钥 " + time.Now().In(s.panelLocation()).Format("01-02 15:04")
	}
	row := model.Passkey{AdminId: admin.Id, Name: name, CredID: passkey.B64.EncodeToString(cred.ID), RPID: ch.rpID,
		PublicKey: cred.PublicKey, Alg: cred.Alg, SignCount: cred.SignCount, Synced: cred.Synced, CreatedAt: time.Now().Unix()}
	if err := s.db.Create(&row).Error; err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			badRequest(w, errors.New("这把通行密钥已经绑定过了"))
			return
		}
		badRequest(w, err)
		return
	}
	s.audit(r, "admin", "passkey:add", name)
	s.run.Notifier().Event("tgOnLogin", "🔑 <b>管理员绑定了通行密钥</b>:"+notify.Esc(name)+"\nIP:"+notify.Esc(clientIP(r)))
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": "1", "passkeys": s.passkeyList(admin.Id)})
}

// passkeyDelete POST /admin/passkey/delete {id, password}:删一把(要当前密码)。
func (s *Server) passkeyDelete(w http.ResponseWriter, r *http.Request, admin model.Admin) {
	var req struct {
		Id       uint
		Password string
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		badRequest(w, err)
		return
	}
	if !checkPassword(req.Password, admin.Password) {
		time.Sleep(300 * time.Millisecond)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "当前密码不对"})
		return
	}
	var row model.Passkey
	if err := s.db.Where("id = ? AND admin_id = ?", req.Id, admin.Id).First(&row).Error; err != nil {
		badRequest(w, errors.New("没有这把通行密钥"))
		return
	}
	if err := s.db.Delete(&model.Passkey{}, row.Id).Error; err != nil {
		badRequest(w, err)
		return
	}
	s.audit(r, "admin", "passkey:delete", row.Name)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": "1", "passkeys": s.passkeyList(admin.Id)})
}

// handlePasskeyLogin 分发 /login/passkey[/begin|/finish](不用登录)。
//
//	GET  /login/passkey         {available}:登录页要不要显示「用通行密钥登录」(这个域名下绑过才显示)
//	POST /login/passkey/begin   发一份「取凭据」的参数
//	POST /login/passkey/finish  校验回应,建会话
func (s *Server) handlePasskeyLogin(w http.ResponseWriter, r *http.Request) {
	action := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, innerBase+"api/login/passkey"), "/")
	rpID, origin, reason := passkeyRP(r)
	if action == "" {
		ok := false
		if reason == "" {
			var n int64
			s.db.Model(&model.Passkey{}).Where("rp_id = ?", rpID).Count(&n)
			ok = n > 0
		}
		writeJSON(w, http.StatusOK, map[string]bool{"available": ok})
		return
	}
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
	if reason != "" {
		badRequest(w, errors.New("通行密钥只能在面板的域名(https)下用"))
		return
	}
	switch action {
	case "/begin":
		challenge := make([]byte, 32)
		rand.Read(challenge)
		sid := s.pk.put(pkChallenge{challenge: challenge, exp: time.Now().Add(passkeyChalTTL), login: true, rpID: rpID, origin: origin})
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"sid": sid,
			"publicKey": map[string]interface{}{
				"challenge": passkey.B64.EncodeToString(challenge), "rpId": rpID,
				"userVerification": "required", "timeout": int(passkeyChalTTL / time.Millisecond),
			},
		})
	case "/finish":
		s.passkeyLoginFinish(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) passkeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sid, Id, ClientDataJSON, AuthenticatorData, Signature string
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求格式错误"})
		return
	}
	reject := func(why string, err error) {
		time.Sleep(300 * time.Millisecond)
		logger.Warning("面板通行密钥登录失败(", why, "),来源 ", clientIP(r), " ", err)
		s.noteLoginFailure(s.sourceIP(r))
		s.noteLogin(r, "", false, "passkey", "passkey")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "通行密钥没有通过验证"})
	}
	ch, ok := s.pk.take(req.Sid)
	if !ok || !ch.login {
		reject("挑战码过期", nil)
		return
	}
	rawID, err := passkey.Decode(req.Id)
	if err != nil || len(rawID) == 0 {
		reject("凭据 id 读不出来", err)
		return
	}
	var row model.Passkey
	if err := s.db.Where("cred_id = ?", passkey.B64.EncodeToString(rawID)).First(&row).Error; err != nil {
		reject("没有这把通行密钥", nil)
		return
	}
	if row.RPID != ch.rpID { // 绑在别的域名下的(面板换过域名):在这个地址用不了。下面的校验(rpIdHash)也会拦住,这里先把原因记明白
		reject("这把通行密钥绑在别的域名下", nil)
		return
	}
	var admin model.Admin
	if err := s.db.First(&admin, row.AdminId).Error; err != nil {
		reject("通行密钥对应的管理员不在了", nil)
		return
	}
	cd, e1 := passkey.Decode(req.ClientDataJSON)
	ad, e2 := passkey.Decode(req.AuthenticatorData)
	sig, e3 := passkey.Decode(req.Signature)
	if e1 != nil || e2 != nil || e3 != nil {
		reject("回应读不出来", nil)
		return
	}
	count, err := passkey.VerifyAssertion(cd, ad, sig, ch.challenge, ch.origin, ch.rpID, row.PublicKey, row.Alg, row.SignCount, true)
	if err != nil {
		reject("校验没过", err)
		return
	}
	// 计数用「只增不减」的条件更新:两个请求同时拿同一个回应来,只有一个改得动(另一个算重放)
	res := s.db.Model(&model.Passkey{}).Where("id = ? AND sign_count = ?", row.Id, row.SignCount).
		Updates(map[string]interface{}{"sign_count": count, "last_used_at": time.Now().Unix(), "last_used_ip": clientIP(r)})
	if res.Error != nil || res.RowsAffected != 1 {
		reject("计数没更新上", res.Error)
		return
	}
	s.finishLogin(w, r, admin, "passkey")
}

// finishLogin 密码(+ 两步验证)或通行密钥都验过了:通知、建会话、写 Cookie、记日志。
func (s *Server) finishLogin(w http.ResponseWriter, r *http.Request, admin model.Admin, via string) {
	how := ""
	if via == "passkey" {
		how = "(通行密钥)"
	}
	s.run.Notifier().Event("tgOnLogin", "🔐 <b>面板登录</b>"+how+":"+notify.Esc(admin.Username)+"\nIP:"+notify.Esc(clientIP(r))+"\n"+time.Now().In(s.panelLocation()).Format("2006-01-02 15:04:05"))
	token := s.newSessionFrom(admin.Username, r, via)
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: s.setting("webCertFile") != "",
	})
	stamp := time.Now().In(s.panelLocation()).Format("2006-01-02 15:04:05") + " " + clientIP(r)
	s.db.Model(&model.Admin{}).Where("id = ?", admin.Id).Update("last_logins", stamp)
	s.guardOf().LoginOK(s.sourceIP(r)) // 登录成功过的来源 24 小时内不自动拉黑(自己人输错几次不该被关在门外)
	s.noteLogin(r, admin.Username, true, via, "")
	logger.Info("面板登录成功", how, ": ", admin.Username, " 来自 ", clientIP(r))
	writeJSON(w, http.StatusOK, map[string]string{"username": admin.Username})
}
