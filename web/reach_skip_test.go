package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/reach"
)

// 设置里「巡检的服务器」:存的是不巡检的那几台的编号。保存时规范化、去掉不存在的;刚取消的清掉以前的检测记录;
// 删掉服务器时从名单里去掉(编号以后可能被新加的服务器用上)。
func TestReachSkipSetting(t *testing.T) {
	run := newLDRunner(t, "m.db", nil)
	s := NewServer(run)
	db := run.DB()
	a := model.Node{Name: "副机A", ApiUrl: "https://a.example/app/", Token: "token-a-0123456789abcdef", Enabled: true, Sort: 2}
	b := model.Node{Name: "副机B", ApiUrl: "https://b.example/app/", Token: "token-b-0123456789abcdef", Enabled: true, Sort: 3}
	for _, n := range []*model.Node{&a, &b} {
		if err := db.Create(n).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uint{a.Id, b.Id} {
		if err := db.Create(&model.ReachCheck{NodeId: id, At: 1, Verdict: "ok", Detail: "{}"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	save := func(v string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{reach.SkipKey: v})
		rec := httptest.NewRecorder()
		s.handleSettings(rec, httptest.NewRequest(http.MethodPost, "http://x/app/api/settings", strings.NewReader(string(body))))
		return rec
	}
	checks := func(id uint) int64 {
		var n int64
		db.Model(&model.ReachCheck{}).Where("node_id = ?", id).Count(&n)
		return n
	}
	if rec := save("abc"); rec.Code != http.StatusBadRequest {
		t.Fatalf("不是编号要拒绝: %d %s", rec.Code, rec.Body.String())
	}
	if s.setting(reach.SkipKey) != "" || checks(a.Id) != 1 {
		t.Fatal("被拒绝的保存不该留下任何东西")
	}
	ia, ib := strconv.Itoa(int(a.Id)), strconv.Itoa(int(b.Id))
	if rec := save(" " + ib + ",99999, " + ib); rec.Code != http.StatusOK {
		t.Fatalf("保存: %d %s", rec.Code, rec.Body.String())
	}
	if got := s.setting(reach.SkipKey); got != ib {
		t.Fatalf("规范化、去掉不存在的服务器: %q", got)
	}
	if checks(b.Id) != 0 || checks(a.Id) != 1 {
		t.Fatalf("刚取消的清掉旧记录,别的不动: A=%d B=%d", checks(a.Id), checks(b.Id))
	}
	if v := run.Reach().View(); len(v.Skip) != 1 || v.Skip[0] != b.Id {
		t.Fatalf("界面拿到的名单: %v", v.Skip)
	}
	// 设置接口把它发给页面(不是隐藏键)
	rec := httptest.NewRecorder()
	s.handleSettings(rec, httptest.NewRequest(http.MethodGet, "http://x/app/api/settings", nil))
	var all map[string]string
	if json.Unmarshal(rec.Body.Bytes(), &all) != nil || all[reach.SkipKey] != ib {
		t.Fatalf("设置页读得到: %q", all[reach.SkipKey])
	}
	// 两台都取消,再删掉 B:名单里只剩 A
	if rec := save(ia + "," + ib); rec.Code != http.StatusOK || s.setting(reach.SkipKey) != ia+","+ib {
		t.Fatalf("两台都取消: %d %q", rec.Code, s.setting(reach.SkipKey))
	}
	del := httptest.NewRecorder()
	s.handleNodeItem(del, httptest.NewRequest(http.MethodDelete, innerBase+"api/nodes/"+ib, nil))
	if del.Code != http.StatusOK {
		t.Fatalf("删服务器: %d %s", del.Code, del.Body.String())
	}
	if got := s.setting(reach.SkipKey); got != ia {
		t.Fatalf("删掉的服务器要从名单里去掉: %q", got)
	}
	// 全选回来 = 清空
	if rec := save(""); rec.Code != http.StatusOK || s.setting(reach.SkipKey) != "" {
		t.Fatalf("清空: %d %q", rec.Code, s.setting(reach.SkipKey))
	}
}
