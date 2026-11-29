package web

import (
	"net/http"
	"testing"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
)

// 登录日志只能按时间自动删除(用户 2026-11-29:「登录日志不支持删除 只能设置 1 天 / 3 天 / 7 天 / 一个月自动删除或者不自动删除」
// 「默认 7 天自动删除 选择后即保存」):默认 7 天;只认 1 / 3 / 7 / 30 / 0(不删);选了当场把过期的删掉;没有手动删除的办法。
func TestAdminLoginsKeep(t *testing.T) {
	s := loginFeatureServer(t)
	cookie := lfLogin(t, s, "admin", "admin", "ua") // 这一次登录自己记 1 条
	admin := s.auth(s.handleAdmin)
	now, day := time.Now().Unix(), int64(86400)
	add := func(ageDays int64) {
		t.Helper()
		if err := s.db.Create(&model.AdminLogin{At: now - ageDays*day - 60, User: "admin", IP: "198.51.100.1", OK: true, Via: "password"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, age := range []int64{0, 2, 5, 10, 40} {
		add(age)
	}
	list := func() (total, keep float64) {
		t.Helper()
		code, out, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/logins?limit=50", "", cookie, "ua", true))
		if code != http.StatusOK {
			t.Fatalf("logins: %d %v", code, out)
		}
		if out["max"].(float64) != float64(model.AdminLoginKeep) || len(out["keepChoices"].([]interface{})) != 5 {
			t.Fatalf("要带条数上限和能选的五档: %v %v", out["max"], out["keepChoices"])
		}
		return out["total"].(float64), out["keepDays"].(float64)
	}
	set := func(body string) int {
		t.Helper()
		code, _, _ := lfDo(admin, lfReq("POST", pkHost, "/app/api/admin/logins/keep", body, cookie, "ua", true))
		return code
	}
	// 没设过 = 7 天:10 天、40 天前的在看的时候就已经删了(剩这次登录的 1 条 + 今天、2 天前、5 天前的)
	if total, keep := list(); keep != 7 || total != 4 {
		t.Fatalf("默认应是 7 天、剩 4 条,得 keep=%v total=%v", keep, total)
	}
	// 只认那五档
	for _, bad := range []string{`{}`, `{"days":2}`, `{"days":-1}`, `{"days":"7"}`, `{"days":365}`, `not json`} {
		if code := set(bad); code != http.StatusBadRequest {
			t.Fatalf("保留时间 %s 应被拒,得 %d", bad, code)
		}
	}
	if _, keep := list(); keep != 7 {
		t.Fatalf("被拒的请求不该改掉设置,得 %v", keep)
	}
	// 选 3 天:当场把 5 天前的删掉
	if code := set(`{"days":3}`); code != http.StatusOK {
		t.Fatalf("选 3 天应成功,得 %d", code)
	}
	var n int64
	s.db.Model(&model.AdminLogin{}).Count(&n)
	if n != 3 {
		t.Fatalf("选 3 天后库里应当场只剩 3 条,得 %d", n)
	}
	if total, keep := list(); keep != 3 || total != 3 {
		t.Fatalf("选 3 天后: keep=%v total=%v", keep, total)
	}
	// 不自动删除:再老的也留着
	if code := set(`{"days":0}`); code != http.StatusOK {
		t.Fatalf("选不自动删除应成功,得 %d", code)
	}
	add(400)
	s.purgeAdminLogins(time.Now())
	if total, keep := list(); keep != 0 || total != 4 {
		t.Fatalf("不自动删除时 400 天前的也该留着: keep=%v total=%v", keep, total)
	}
	// 选一个月:400 天前的删掉
	if code := set(`{"days":30}`); code != http.StatusOK {
		t.Fatalf("选一个月应成功,得 %d", code)
	}
	if total, keep := list(); keep != 30 || total != 3 {
		t.Fatalf("选一个月后: keep=%v total=%v", keep, total)
	}
	// 卡片上那一行的条数
	_, info, _ := lfDo(admin, lfReq("GET", pkHost, "/app/api/admin/info", "", cookie, "ua", true))
	if info["logins"].(float64) != 3 {
		t.Fatalf("admin/info 的 logins 应为 3,得 %v", info["logins"])
	}
	// 不能手动删:日志接口只许读;没有「清空」这类路由。试过之后日志还在
	for _, c := range []struct{ method, path string }{
		{"DELETE", "/app/api/admin/logins"}, {"POST", "/app/api/admin/logins"}, {"POST", "/app/api/admin/logins/clear"}, {"DELETE", "/app/api/admin/logins/1"},
	} {
		code, _, _ := lfDo(admin, lfReq(c.method, pkHost, c.path, "{}", cookie, "ua", true))
		if code < 400 {
			t.Fatalf("%s %s 不该成功(登录日志不能手动删),得 %d", c.method, c.path, code)
		}
	}
	s.db.Model(&model.AdminLogin{}).Count(&n)
	if n != 3 {
		t.Fatalf("试着删除之后日志应原样还在,得 %d 条", n)
	}
}
