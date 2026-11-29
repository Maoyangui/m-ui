package web

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Maoyangui/m-ui/database"
	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/passkey/pktest"
	"github.com/Maoyangui/m-ui/runner"
)

// 管理员页 0.8.3 的三样:已登录设备(能踢)、登录日志、通行密钥。都走真的处理函数(登录 → Cookie → 带着 Cookie 调接口)。

const (
	pkHost   = "panel.example.com:2053"
	pkOrigin = "https://panel.example.com:2053"
	pkRP     = "panel.example.com"
)

func loginFeatureServer(t *testing.T) *Server {
	t.Helper()
	run, err := runner.New(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		run.Stop()
		_ = database.Close(run.DB())
	})
	credCacheTTL = 0
	return NewServer(run)
}

// lfReq 造一个请求:host 上的 https(tlsOn)、带 Cookie、带浏览器标识;POST 带同源的 Origin。
func lfReq(method, host, path, body, cookie, ua string, tlsOn bool) *http.Request {
	scheme := "http"
	if tlsOn {
		scheme = "https"
	}
	r := httptest.NewRequest(method, scheme+"://"+host+path, strings.NewReader(body))
	r.Host = host
	if tlsOn {
		r.TLS = &tls.ConnectionState{}
	}
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", scheme+"://"+host)
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	}
	if ua != "" {
		r.Header.Set("User-Agent", ua)
	}
	return r
}

func lfDo(h http.HandlerFunc, r *http.Request) (int, map[string]interface{}, string) {
	w := httptest.NewRecorder()
	h(w, r)
	var out map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	cookie := ""
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			cookie = c.Value
		}
	}
	return w.Code, out, cookie
}

func lfLogin(t *testing.T, s *Server, user, pass, ua string) string {
	t.Helper()
	code, out, cookie := lfDo(s.handleLogin, lfReq("POST", pkHost, "/app/api/login", `{"username":"`+user+`","password":"`+pass+`"}`, "", ua, true))
	if code != 200 || cookie == "" {
		t.Fatalf("登录应成功: %d %v", code, out)
	}
	return cookie
}

func TestSignedInDevicesAndLoginLog(t *testing.T) {
	s := loginFeatureServer(t)
	admin := s.auth(s.handleAdmin)
	uaA := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"
	uaB := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/18.1 Safari/605.1.15"

	// 输错一次密码:失败的也进登录日志
	if code, _, _ := lfDo(s.handleLogin, lfReq("POST", pkHost, "/app/api/login", `{"username":"admin","password":"nope"}`, "", uaA, true)); code != 401 {
		t.Fatalf("错密码应 401,得 %d", code)
	}
	a := lfLogin(t, s, "admin", "admin", uaA)
	time.Sleep(1100 * time.Millisecond) // 两次登录不在同一秒:「上次登录」按时间分得出先后
	b := lfLogin(t, s, "admin", "admin", uaB)

	// 已登录设备:两台,当前这台排第一并标着 current,浏览器标识记下了
	code, out, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/sessions", "", a, uaA, true))
	if code != 200 {
		t.Fatalf("sessions: %d %v", code, out)
	}
	list := out["sessions"].([]interface{})
	if len(list) != 2 {
		t.Fatalf("应有 2 台已登录设备,得 %d: %v", len(list), list)
	}
	first, second := list[0].(map[string]interface{}), list[1].(map[string]interface{})
	if first["current"] != true || second["current"] == true || first["ua"] != uaA || second["ua"] != uaB {
		t.Fatalf("当前设备应排第一、各自的浏览器标识要对: %v", list)
	}
	if first["createdAt"].(float64) == 0 || first["via"] != "password" || len(first["id"].(string)) != 24 {
		t.Fatalf("会话的登录时间 / 方式 / id 不对: %v", first)
	}
	idB := second["id"].(string)

	// admin/info:B 看到的「上次登录」是 A 那一次(不是自己这一次),已登录设备数 2
	_, info, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/info", "", b, uaB, true))
	if info["sessions"].(float64) != 2 {
		t.Fatalf("info.sessions 应为 2: %v", info["sessions"])
	}
	prev, _ := info["prevLogin"].(map[string]interface{})
	if prev == nil || prev["at"].(float64) >= second["createdAt"].(float64) {
		t.Fatalf("B 的上次登录应是更早的 A 那一次: %v(B 登录于 %v)", prev, second["createdAt"])
	}
	// A 之后 B 又登录了:A 看到的「上次登录」就是 B 那一次(不是自己的那一次,正是该让人看见的)
	_, infoA, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/info", "", a, uaA, true))
	prevA, _ := infoA["prevLogin"].(map[string]interface{})
	if prevA == nil || prevA["at"].(float64) < second["createdAt"].(float64) {
		t.Fatalf("A 之后 B 登录过:A 的上次登录应是 B 那一次: %v(B 登录于 %v)", infoA["prevLogin"], second["createdAt"])
	}

	// 不能踢自己;踢一个不存在的报错
	idA := first["id"].(string)
	if code, _, _ := lfDo(admin, lfReq("POST", pkHost, "/app/api/admin/sessions/kick", `{"id":"`+idA+`"}`, a, uaA, true)); code != 400 {
		t.Fatalf("踢自己应被拒,得 %d", code)
	}
	if code, _, _ := lfDo(admin, lfReq("POST", pkHost, "/app/api/admin/sessions/kick", `{"id":"000000000000000000000000"}`, a, uaA, true)); code != 400 {
		t.Fatalf("踢不存在的应报错,得 %d", code)
	}
	// A 把 B 踢出去:B 的 Cookie 立刻失效,换一个 Server(等于重启)也找不回来
	if code, out, _ := lfDo(admin, lfReq("POST", pkHost, "/app/api/admin/sessions/kick", `{"id":"`+idB+`"}`, a, uaA, true)); code != 200 || out["kicked"].(float64) != 1 {
		t.Fatalf("踢 B: %d %v", code, out)
	}
	if s.validSession(b) {
		t.Fatal("被踢的会话应失效")
	}
	if (&Server{db: s.db}).validSession(b) {
		t.Fatal("被踢的会话不该再从库里找回来")
	}
	if !s.validSession(a) {
		t.Fatal("踢别人不该影响自己")
	}
	if code, _, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/sessions", "", b, uaB, true)); code != 401 {
		t.Fatalf("被踢的设备再调接口应 401,得 %d", code)
	}

	// 踢出其它全部:再登两台,一起踢掉,只剩自己
	c := lfLogin(t, s, "admin", "admin", uaB)
	d := lfLogin(t, s, "admin", "admin", "curl/8.5.0")
	if code, out, _ := lfDo(admin, lfReq("POST", pkHost, "/app/api/admin/sessions/kick", `{"all":true}`, a, uaA, true)); code != 200 || out["kicked"].(float64) != 2 {
		t.Fatalf("踢出其它全部: %d %v", code, out)
	}
	if s.validSession(c) || s.validSession(d) || !s.validSession(a) {
		t.Fatal("踢出其它全部之后只该剩当前这台")
	}

	// 登录日志:新的在前;1 次失败 + 4 次成功;失败那条记着原因和输入的用户名
	_, logs, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/logins?limit=50", "", a, uaA, true))
	rows := logs["logins"].([]interface{})
	if len(rows) != 5 || logs["total"].(float64) != 5 {
		t.Fatalf("登录日志应有 5 条,得 %d", len(rows))
	}
	last := rows[len(rows)-1].(map[string]interface{})
	if last["ok"] != false || last["note"] != "password" || last["user"] != "admin" || last["ua"] != uaA {
		t.Fatalf("最早的一条应是那次输错密码: %v", last)
	}
	newest := rows[0].(map[string]interface{})
	if newest["ok"] != true || newest["ua"] != "curl/8.5.0" {
		t.Fatalf("最新的一条应是 curl 那次登录: %v", newest)
	}
	// 分页:limit=2 → 2 条 + more;before 接着取
	_, p1, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/logins?limit=2", "", a, uaA, true))
	r1 := p1["logins"].([]interface{})
	if len(r1) != 2 || p1["more"] != true {
		t.Fatalf("第一页应 2 条且还有更多: %v", p1)
	}
	before := strconv.Itoa(int(r1[1].(map[string]interface{})["id"].(float64)))
	_, p2, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/logins?limit=10&before="+before, "", a, uaA, true))
	if r2 := p2["logins"].([]interface{}); len(r2) != 3 || p2["more"] != false {
		t.Fatalf("第二页应 3 条、没有更多: %v", p2)
	}
	// 没登录的看不了
	if code, _, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/logins", "", "", uaA, true)); code != 401 {
		t.Fatalf("没登录应 401,得 %d", code)
	}
}

// 登录日志只留最近 AdminLoginKeep 条
func TestLoginLogIsCapped(t *testing.T) {
	s := loginFeatureServer(t)
	base := time.Now().Unix() - int64(model.AdminLoginKeep) - 3600 // 都在保留时间(默认 7 天)以内,只测条数上限
	rows := make([]model.AdminLogin, 0, model.AdminLoginKeep+35)
	for i := 0; i < model.AdminLoginKeep+35; i++ {
		rows = append(rows, model.AdminLogin{At: base + int64(i), User: "admin", IP: "198.51.100.1", OK: true, Via: "password"})
	}
	if err := s.db.CreateInBatches(rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ { // 每记 20 条清一次
		s.noteLogin(lfReq("POST", pkHost, "/app/api/login", "", "", "ua", true), "admin", true, "password", "")
	}
	var n int64
	s.db.Model(&model.AdminLogin{}).Count(&n)
	if n > model.AdminLoginKeep+20 || n < model.AdminLoginKeep {
		t.Fatalf("登录日志应保持在 %d 条上下,得 %d", model.AdminLoginKeep, n)
	}
	var oldest model.AdminLogin
	s.db.Order("id asc").First(&oldest)
	if oldest.At < base+35 {
		t.Fatalf("最老的应当被清掉了,最老一条 at=%d", oldest.At)
	}
}

func TestPasskeyBindAndLogin(t *testing.T) {
	s := loginFeatureServer(t)
	admin := s.auth(s.handleAdmin)
	cookie := lfLogin(t, s, "admin", "admin", "ua")
	begin := func(pass, ck string) (int, map[string]interface{}) {
		code, out, _ := lfDo(admin, lfReq("POST", pkHost, "/app/api/admin/passkey/begin", `{"password":"`+pass+`"}`, ck, "ua", true))
		return code, out
	}
	finish := func(ck, sid, name, cd, att string) (int, map[string]interface{}) {
		body, _ := json.Marshal(map[string]string{"sid": sid, "name": name, "clientDataJSON": cd, "attestationObject": att})
		code, out, _ := lfDo(admin, lfReq("POST", pkHost, "/app/api/admin/passkey/finish", string(body), ck, "ua", true))
		return code, out
	}
	challengeOf := func(out map[string]interface{}) (string, string) {
		pk := out["publicKey"].(map[string]interface{})
		return out["sid"].(string), pk["challenge"].(string)
	}

	// 密码不对不给绑;用 IP 访问、http 访问都不给绑,并说明原因
	if code, _ := begin("wrong", cookie); code != 401 {
		t.Fatalf("密码不对应 401,得 %d", code)
	}
	if code, out, _ := lfDo(admin, lfReq("POST", "203.0.113.9:2053", "/app/api/admin/passkey/begin", `{"password":"admin"}`, cookie, "ua", true)); code != 400 || !strings.Contains(out["error"].(string), "域名") {
		t.Fatalf("IP 访问应被拒并说明要域名: %d %v", code, out)
	}
	if code, out, _ := lfDo(admin, lfReq("POST", pkHost, "/app/api/admin/passkey/begin", `{"password":"admin"}`, cookie, "ua", false)); code != 400 || !strings.Contains(out["error"].(string), "https") {
		t.Fatalf("http 访问应被拒并说明要 https: %d %v", code, out)
	}

	// 正常绑定
	a := pktest.New()
	code, out := begin("admin", cookie)
	if code != 200 {
		t.Fatalf("begin: %d %v", code, out)
	}
	pk := out["publicKey"].(map[string]interface{})
	if pk["rp"].(map[string]interface{})["id"] != pkRP || pk["attestation"] != "none" ||
		pk["authenticatorSelection"].(map[string]interface{})["userVerification"] != "required" ||
		pk["authenticatorSelection"].(map[string]interface{})["residentKey"] != "required" {
		t.Fatalf("创建凭据的参数不对: %v", pk)
	}
	sid, ch := challengeOf(out)
	cd, att := a.Register(ch, pkOrigin, pkRP)
	if code, out := finish(cookie, sid, "我的笔记本", cd, att); code != 200 || len(out["passkeys"].([]interface{})) != 1 {
		t.Fatalf("finish: %d %v", code, out)
	}
	// 同一个 sid 再交一次:挑战码只能用一次
	if code, _ := finish(cookie, sid, "again", cd, att); code != 400 {
		t.Fatalf("挑战码重复使用应被拒,得 %d", code)
	}
	// 同一把认证器再绑一次:凭据 id 唯一
	_, out2 := begin("admin", cookie)
	sid2, ch2 := challengeOf(out2)
	cd2, att2 := a.Register(ch2, pkOrigin, pkRP)
	if code, out := finish(cookie, sid2, "dup", cd2, att2); code != 400 || !strings.Contains(out["error"].(string), "已经绑定过") {
		t.Fatalf("同一把通行密钥重复绑定应被拒: %d %v", code, out)
	}
	// 别的会话拿这个 sid 来交:不认
	other := lfLogin(t, s, "admin", "admin", "ua2")
	_, out3 := begin("admin", cookie)
	sid3, ch3 := challengeOf(out3)
	b := pktest.New()
	cd3, att3 := b.Register(ch3, pkOrigin, pkRP)
	if code, _ := finish(other, sid3, "x", cd3, att3); code != 400 {
		t.Fatalf("别的会话用这个挑战码应被拒,得 %d", code)
	}
	// 钓鱼站来的回应(来源不对)不认
	_, out4 := begin("admin", cookie)
	sid4, ch4 := challengeOf(out4)
	cd4, att4 := b.Register(ch4, "https://panel.example.com.evil.test", pkRP)
	if code, out := finish(cookie, sid4, "x", cd4, att4); code != 400 || !strings.Contains(out["error"].(string), "不是面板的地址") {
		t.Fatalf("来源不对应被拒: %d %v", code, out)
	}
	// 没验证用户(没按指纹)的不认
	_, out5 := begin("admin", cookie)
	sid5, ch5 := challengeOf(out5)
	noUV := pktest.New()
	noUV.UV = false
	cd5, att5 := noUV.Register(ch5, pkOrigin, pkRP)
	if code, _ := finish(cookie, sid5, "x", cd5, att5); code != 400 {
		t.Fatalf("没验证用户应被拒,得 %d", code)
	}

	// 登录页:这个域名下绑过才显示按钮;别的域名、http、IP 都不显示
	avail := func(host string, tlsOn bool) bool {
		_, out, _ := lfDo(s.handlePasskeyLogin, lfReq("GET", host, "/app/api/login/passkey", "", "", "ua", tlsOn))
		return out["available"] == true
	}
	if !avail(pkHost, true) || avail("other.example.com:2053", true) || avail(pkHost, false) || avail("203.0.113.9:2053", true) {
		t.Fatal("登录页的通行密钥按钮:只该在绑过的域名 + https 下出现")
	}

	// 开着两步验证:通行密钥登录不用验证码(它自己就是两样)
	if err := s.run.SetSettings(map[string]string{"totpEnabled": "true", "totpSecret": "JBSWY3DPEHPK3PXP"}); err != nil {
		t.Fatal(err)
	}
	loginBegin := func() (string, string) {
		code, out, _ := lfDo(s.handlePasskeyLogin, lfReq("POST", pkHost, "/app/api/login/passkey/begin", `{}`, "", "ua-pk", true))
		if code != 200 {
			t.Fatalf("login begin: %d %v", code, out)
		}
		pk := out["publicKey"].(map[string]interface{})
		if pk["rpId"] != pkRP || pk["userVerification"] != "required" || pk["allowCredentials"] != nil {
			t.Fatalf("取凭据的参数不对(不该带凭据 id 列表): %v", pk)
		}
		return out["sid"].(string), pk["challenge"].(string)
	}
	loginFinish := func(sid, id, cd, ad, sig string) (int, string) {
		body, _ := json.Marshal(map[string]string{"sid": sid, "id": id, "clientDataJSON": cd, "authenticatorData": ad, "signature": sig})
		code, _, ck := lfDo(s.handlePasskeyLogin, lfReq("POST", pkHost, "/app/api/login/passkey/finish", string(body), "", "ua-pk", true))
		return code, ck
	}
	lsid, lch := loginBegin()
	id, lcd, lad, lsig := a.Assert(lch, pkOrigin, pkRP)
	code, pkCookie := loginFinish(lsid, id, lcd, lad, lsig)
	if code != 200 || pkCookie == "" || !s.validSession(pkCookie) {
		t.Fatalf("通行密钥登录应成功(开着两步验证也不用验证码): %d", code)
	}
	sess, _ := s.getSession(pkCookie)
	if sess.via != "passkey" || sess.ua != "ua-pk" {
		t.Fatalf("会话应记着是通行密钥登录的: %+v", sess)
	}
	// 同一份回应再交一次(重放):挑战码已作废
	if code, _ := loginFinish(lsid, id, lcd, lad, lsig); code != 401 {
		t.Fatalf("重放应 401,得 %d", code)
	}
	// 新的挑战码配旧的签名:验不过
	lsid2, _ := loginBegin()
	if code, _ := loginFinish(lsid2, id, lcd, lad, lsig); code != 401 {
		t.Fatalf("旧签名配新挑战码应 401,得 %d", code)
	}
	// 钓鱼站签出来的:来源不对
	lsid3, lch3 := loginBegin()
	id3, cd3b, ad3, sig3 := a.Assert(lch3, "https://evil.test", pkRP)
	if code, _ := loginFinish(lsid3, id3, cd3b, ad3, sig3); code != 401 {
		t.Fatalf("来源不对应 401,得 %d", code)
	}
	// 没绑过的密钥
	lsid4, lch4 := loginBegin()
	id4, cd4b, ad4, sig4 := pktest.New().Assert(lch4, pkOrigin, pkRP)
	if code, _ := loginFinish(lsid4, id4, cd4b, ad4, sig4); code != 401 {
		t.Fatalf("没绑过的通行密钥应 401,得 %d", code)
	}
	// 同步型(计数一直 0)可以反复登录;带计数的要一直涨
	lsid5, lch5 := loginBegin()
	id5, cd5b, ad5, sig5 := a.Assert(lch5, pkOrigin, pkRP)
	if code, _ := loginFinish(lsid5, id5, cd5b, ad5, sig5); code != 200 {
		t.Fatalf("计数为 0 的再登录一次应成功,得 %d", code)
	}
	a.Count = 7
	lsid6, lch6 := loginBegin()
	id6, cd6, ad6, sig6 := a.Assert(lch6, pkOrigin, pkRP)
	if code, _ := loginFinish(lsid6, id6, cd6, ad6, sig6); code != 200 {
		t.Fatalf("计数涨到 7 应成功,得 %d", code)
	}
	a.Count = 3
	lsid7, lch7 := loginBegin()
	id7, cd7, ad7, sig7 := a.Assert(lch7, pkOrigin, pkRP)
	if code, _ := loginFinish(lsid7, id7, cd7, ad7, sig7); code != 401 {
		t.Fatalf("计数倒退应 401,得 %d", code)
	}

	// 登录日志里:通行密钥的成功记 via=passkey,失败记 note=passkey
	var okN, failN int64
	s.db.Model(&model.AdminLogin{}).Where("ok = ? AND via = ?", true, "passkey").Count(&okN)
	s.db.Model(&model.AdminLogin{}).Where("ok = ? AND note = ?", false, "passkey").Count(&failN)
	if okN != 3 || failN != 5 {
		t.Fatalf("登录日志:通行密钥成功应 3 条、失败 5 条,得 %d / %d", okN, failN)
	}

	// 删除要密码;删掉后不能再登录,登录页的按钮也没了
	var row model.Passkey
	s.db.First(&row)
	del := func(pass string) int {
		code, _, _ := lfDo(admin, lfReq("POST", pkHost, "/app/api/admin/passkey/delete", `{"id":`+strconv.Itoa(int(row.Id))+`,"password":"`+pass+`"}`, cookie, "ua", true))
		return code
	}
	if del("wrong") != 401 {
		t.Fatal("删除时密码不对应 401")
	}
	if del("admin") != 200 {
		t.Fatal("删除应成功")
	}
	lsid8, lch8 := loginBegin()
	id8, cd8, ad8, sig8 := a.Assert(lch8, pkOrigin, pkRP)
	if code, _ := loginFinish(lsid8, id8, cd8, ad8, sig8); code != 401 {
		t.Fatalf("删掉的通行密钥不该还能登录,得 %d", code)
	}
	if avail(pkHost, true) {
		t.Fatal("一把都没有了,登录页不该再显示通行密钥按钮")
	}
}

// 通行密钥的失败也计入登录限流:连着失败就先挡 5 分钟
func TestPasskeyLoginIsRateLimited(t *testing.T) {
	s := loginFeatureServer(t)
	for i := 0; i < 12; i++ {
		code, _, _ := lfDo(s.handlePasskeyLogin, lfReq("POST", pkHost, "/app/api/login/passkey/finish", `{"sid":"x","id":"AAAA","clientDataJSON":"AA","authenticatorData":"AA","signature":"AA"}`, "", "ua", true))
		if code == http.StatusTooManyRequests {
			return
		}
	}
	t.Fatal("连续失败应触发限流(429)")
}
