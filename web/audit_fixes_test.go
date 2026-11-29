package web

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Maoyangui/m-ui/certutil"
	"github.com/Maoyangui/m-ui/database/model"
)

// 发版前全量审计查出来的几处(2026-11-29),各有一条测试钉住。

// 一直在用的会话,「最近活动」要隔一分钟落一次库。以前判断拿的是内存里刚更新的时间:每几秒一个请求的会话永远「不够久」,
// 库里一直停在登录那一刻,面板重启后「已登录设备」里写的就是几小时前。
func TestSessionSeenSavedWhileActive(t *testing.T) {
	s := loginFeatureServer(t)
	tok := s.newSessionFrom("admin", nil, "password")
	key := sessionKey(tok)
	seenAt := func() int64 {
		t.Helper()
		var row model.Session
		if err := s.db.Where("token = ?", key).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row.SeenAt
	}
	// 刚登录:紧接着的请求不写库
	s.db.Model(&model.Session{}).Where("token = ?", key).Update("seen_at", 1)
	s.touchSession(tok)
	if got := seenAt(); got != 1 {
		t.Fatalf("刚登录(刚落过库)时不该再写库,库里成了 %d", got)
	}
	// 3 秒前刚用过(内存里),库里上次落的是 2 分钟前:这一下要写库
	now := time.Now().Unix()
	s.mu.Lock()
	sess := s.sessions[tok]
	sess.seen, sess.seenSaved = now-3, now-120
	s.sessions[tok] = sess
	s.mu.Unlock()
	s.touchSession(tok)
	if got := seenAt(); got < now {
		t.Fatalf("一直在用的会话,距上次落库 2 分钟:应把最近活动写进库,库里还是 %d", got)
	}
	// 写过了:一分钟内不再写
	s.db.Model(&model.Session{}).Where("token = ?", key).Update("seen_at", 1)
	s.touchSession(tok)
	if got := seenAt(); got != 1 {
		t.Fatalf("刚落过库,一分钟内不该再写,库里成了 %d", got)
	}
}

// 浏览器标识、登录名是谁都能随便写的:按字节截断时不能留半个字。
func TestClipTextKeepsValidUTF8(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"abc", 10, "abc"},
		{"ab汉字", 3, "ab"}, // 「汉」三个字节,截在它的第一个字节上
		{"ab汉字", 5, "ab汉"},
		{"\xff\xfeab", 10, "ab"},
	} {
		got := clipText(c.in, c.n)
		if got != c.want || !utf8.ValidString(got) {
			t.Errorf("clipText(%q, %d) = %q,应为 %q", c.in, c.n, got, c.want)
		}
	}
}

// 管理员页的通行密钥:用域名打开、但面板用的是自签证书时,info 里带 passkeyCert,卡片上先提示;正式证书、IP 地址打开时不带。
func TestAdminInfoPasskeyCertHint(t *testing.T) {
	s := loginFeatureServer(t)
	dir := t.TempDir()
	self, selfKey := filepath.Join(dir, "self.crt"), filepath.Join(dir, "self.key")
	if err := certutil.GenerateSelfSigned([]string{"panel.example.com"}, self, selfKey, 30); err != nil {
		t.Fatal(err)
	}
	if err := s.run.SetSettings(map[string]string{"webCertFile": self, "webKeyFile": selfKey}); err != nil {
		t.Fatal(err)
	}
	cookie := lfLogin(t, s, "admin", "admin", "ua")
	admin := s.auth(s.handleAdmin)
	info := func(host string) map[string]interface{} {
		t.Helper()
		code, out, _ := lfDo(admin, lfReq("GET", host, "/app/api/admin/info", "", cookie, "ua", true))
		if code != http.StatusOK {
			t.Fatalf("admin/info: %d %v", code, out)
		}
		return out
	}
	if out := info(pkHost); out["passkeyWhy"] != "" || out["passkeyCert"] != "selfsigned" {
		t.Fatalf("域名 + 自签证书:应能点(passkeyWhy 空)并带 passkeyCert=selfsigned,得 why=%v cert=%v", out["passkeyWhy"], out["passkeyCert"])
	}
	// 用 IP 打开:原因已经是 ip,不再叠一条证书的提示
	if out := info("203.0.113.9:2053"); out["passkeyWhy"] != "ip" || out["passkeyCert"] != "" {
		t.Fatalf("IP 地址打开:why 应为 ip、不带 passkeyCert,得 why=%v cert=%v", out["passkeyWhy"], out["passkeyCert"])
	}
	// 换成机构签发的证书:不带
	issued := caSignedCert(t, dir, "issued.crt")
	if err := s.run.SetSettings(map[string]string{"webCertFile": issued, "webKeyFile": selfKey}); err != nil {
		t.Fatal(err)
	}
	selfSignedCache.Lock()
	selfSignedCache.m = map[string]selfSignedEntry{}
	selfSignedCache.Unlock()
	if out := info(pkHost); out["passkeyWhy"] != "" || out["passkeyCert"] != "" {
		t.Fatalf("域名 + 正式证书:不该带 passkeyCert,得 why=%v cert=%v", out["passkeyWhy"], out["passkeyCert"])
	}
}
