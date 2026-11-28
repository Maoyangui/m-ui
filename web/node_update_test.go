package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/selfupdate"
)

// stubUpdateEnv 把「问发布页」「执行更新」「这台能不能更新」换成测试里可控的,结束时连同包级的更新状态一起还原。
// 同一个进程里主机和副机共用这些包级状态:这些测试看的是协议(派到副机、怎么归类、进度怎么变),不是两台各自的版本。
type updateStub struct {
	mu      sync.Mutex
	latest  string // 发布页上的最新版;空 = 查不到
	checks  int32
	runs    int32
	release chan error // 执行更新时等它:送 nil = 成功,送错误 = 失败
}

func stubUpdateEnv(t *testing.T, latest string, can bool) *updateStub {
	t.Helper()
	st := &updateStub{latest: latest, release: make(chan error, 1)}
	oldCheck, oldRun := checkRelease, selfUpdateFn
	canUpdateOnce.Do(func() {})
	oldCan := canUpdateVal
	canUpdateVal = can
	reset := func() {
		updateMu.Lock()
		updateInfo, updating = selfupdate.Info{}, false
		updateMu.Unlock()
		remoteUpdMu.Lock()
		remoteUpdPending, remoteUpdErr = false, ""
		remoteUpdMu.Unlock()
	}
	reset()
	checkRelease = func(_ context.Context, cur string) (selfupdate.Info, error) {
		atomic.AddInt32(&st.checks, 1)
		st.mu.Lock()
		l := st.latest
		st.mu.Unlock()
		info := selfupdate.Info{Current: strings.TrimPrefix(cur, "v"), CheckedAt: time.Now().Unix()}
		if l == "" {
			return info, errors.New("连接 GitHub 失败: 测试里断着网")
		}
		info.Latest, info.HasUpdate = l, l != "v"+strings.TrimPrefix(cur, "v")
		return info, nil
	}
	selfUpdateFn = func(*Server) (map[string]interface{}, error) {
		atomic.AddInt32(&st.runs, 1)
		if err := <-st.release; err != nil {
			return nil, err
		}
		return map[string]interface{}{"ok": "1", "version": latest}, nil
	}
	t.Cleanup(func() {
		checkRelease, selfUpdateFn, canUpdateVal = oldCheck, oldRun, oldCan
		reset()
	})
	return st
}

func (st *updateStub) setLatest(v string) { st.mu.Lock(); st.latest = v; st.mu.Unlock() }

// 服务器页「检查更新 / 立即更新」:主机问每一台(连同自己)、让选中的副机开始更新、看进度;
// 老版本副机(没有这个接口)、停用的、连不上的、副机自己拒绝的(不支持一键更新、已是最新)各归各类;本机不在这里更新。
func TestNodesUpdateRelay(t *testing.T) {
	st := stubUpdateEnv(t, "v99.0.0", true)
	master := newLDRunner(t, "master.db", nil)
	ms := NewServer(master)
	mdb := master.DB()
	const token = "update-agent-token-0123456789"
	node := newLDRunner(t, "node.db", map[string]string{"nodeMode": "true", "nodeToken": token})
	ns := NewServer(node)
	var restarts int32
	node.SetRestartFunc(func(time.Duration) { atomic.AddInt32(&restarts, 1) })
	mux := http.NewServeMux()
	mux.HandleFunc(innerBase+"api/agent/", ns.handleAgent)
	agentSrv := httptest.NewServer(mux)
	defer agentSrv.Close()
	oldSrv := httptest.NewServer(http.NotFoundHandler())
	defer oldSrv.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	goneURL := gone.URL
	gone.Close() // 端口已经关了:连不上
	a := model.Node{Name: "副机A", ApiUrl: agentSrv.URL + "/app/", Token: token, Enabled: true, Sort: 2}
	o := model.Node{Name: "旧版的", ApiUrl: oldSrv.URL + "/app/", Token: "x", Enabled: true, Sort: 3}
	off := model.Node{Name: "停用的", ApiUrl: agentSrv.URL + "/app/", Token: token, Enabled: true, Sort: 4}
	down := model.Node{Name: "连不上的", ApiUrl: goneURL + "/app/", Token: token, Enabled: true, Sort: 5}
	bad := model.Node{Name: "令牌不对的", ApiUrl: agentSrv.URL + "/app/", Token: "wrong-token-0123456789abcdef", Enabled: true, Sort: 6}
	for _, n := range []*model.Node{&a, &o, &off, &down, &bad} {
		if err := mdb.Create(n).Error; err != nil {
			t.Fatal(err)
		}
	}
	mdb.Model(&model.Node{}).Where("id = ?", off.Id).Update("enabled", false)
	var local model.Node
	mdb.Where("is_local = ?", true).First(&local)

	call := func(method, body string) (int, map[uint]nodeUpdateView, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		ms.handleNodesUpdate(rec, httptest.NewRequest(method, innerBase+"api/nodes-update", strings.NewReader(body)))
		var out struct {
			Nodes []nodeUpdateView `json:"nodes"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		by := map[uint]nodeUpdateView{}
		for _, v := range out.Nodes {
			by[v.Id] = v
		}
		return rec.Code, by, rec.Body.String()
	}
	ids := func(list ...uint) string {
		b, _ := json.Marshal(map[string]interface{}{"ids": list})
		return strings.TrimSuffix(strings.TrimPrefix(string(b), "{"), "}")
	}

	// ---- 请求本身 ----
	if code, _, _ := call(http.MethodGet, ""); code != http.StatusMethodNotAllowed {
		t.Fatalf("只认 POST: %d", code)
	}
	if code, _, body := call(http.MethodPost, `{"action":"wipe"}`); code != http.StatusBadRequest {
		t.Fatalf("不认识的操作要拒绝: %d %s", code, body)
	}
	for _, act := range []string{"run", "status"} {
		if code, _, body := call(http.MethodPost, `{"action":"`+act+`"}`); code != http.StatusBadRequest || !strings.Contains(body, "没有选服务器") {
			t.Fatalf("%s 不带服务器要拒绝: %d %s", act, code, body)
		}
	}

	// ---- 检查:每台各归各类 ----
	code, by, body := call(http.MethodPost, `{"action":"check"}`)
	if code != http.StatusOK || len(by) != 6 {
		t.Fatalf("检查: %d %s", code, body)
	}
	if v := by[local.Id]; !v.IsLocal || !v.HasUpdate || v.Latest != "v99.0.0" || !v.CanUpdate || v.Current != "v"+strings.TrimPrefix(Version, "v") {
		t.Fatalf("本机那一行: %+v", v)
	}
	if v := by[a.Id]; v.IsLocal || !v.HasUpdate || v.Latest != "v99.0.0" || !v.CanUpdate || v.Old || v.Offline || v.Disabled || v.Error != "" {
		t.Fatalf("副机 A 有新版本、能更新: %+v", v)
	}
	if v := by[o.Id]; !v.Old || v.Offline || v.HasUpdate || v.Error != "" {
		t.Fatalf("老版本副机(没有这个接口)单独归一类: %+v", v)
	}
	if v := by[off.Id]; !v.Disabled || v.Offline || v.Old || v.Current != "" {
		t.Fatalf("停用的不去问: %+v", v)
	}
	if v := by[down.Id]; !v.Offline || v.Error == "" || v.Old {
		t.Fatalf("连不上的: %+v", v)
	}
	if v := by[bad.Id]; v.Offline || v.Old || v.Error == "" || v.HasUpdate {
		t.Fatalf("令牌不对:副机自己回的拒绝,不算连不上: %+v", v)
	}
	if n := atomic.LoadInt32(&st.checks); n < 2 {
		t.Fatalf("检查要现问发布页(本机一次、副机一次): %d", n)
	}

	// ---- 看进度只读内存,不去问发布页 ----
	before := atomic.LoadInt32(&st.checks)
	if code, by, body := call(http.MethodPost, `{"action":"status",`+ids(a.Id, local.Id)+`}`); code != http.StatusOK || len(by) != 2 || !by[a.Id].HasUpdate || by[a.Id].Updating {
		t.Fatalf("看进度: %d %s", code, body)
	}
	if atomic.LoadInt32(&st.checks) != before {
		t.Fatal("看进度不该去问发布页")
	}

	// ---- 开始更新:只派给副机,本机不在这里更新;更新没成的原因带回来 ----
	code, by, body = call(http.MethodPost, `{"action":"run",`+ids(a.Id, o.Id, off.Id, local.Id)+`}`)
	if code != http.StatusOK || !by[a.Id].Updating || !by[o.Id].Old || !by[off.Id].Disabled {
		t.Fatalf("开始更新: %d %s", code, body)
	}
	waitFor(t, "副机开始执行更新", func() bool { return atomic.LoadInt32(&st.runs) == 1 })
	// 重复点(网络重试)不该再起一次,也不报错
	if code, by, body := call(http.MethodPost, `{"action":"run",`+ids(a.Id)+`}`); code != http.StatusOK || !by[a.Id].Updating || by[a.Id].Error != "" {
		t.Fatalf("更新中再点一次: %d %s", code, body)
	}
	if _, by, _ := call(http.MethodPost, `{"action":"status",`+ids(a.Id)+`}`); !by[a.Id].Updating {
		t.Fatalf("进行中: %+v", by[a.Id])
	}
	st.release <- errors.New("下载失败: 测试里断着网")
	waitFor(t, "失败的原因带回主机", func() bool {
		_, by, _ := call(http.MethodPost, `{"action":"status",`+ids(a.Id)+`}`)
		return !by[a.Id].Updating && strings.Contains(by[a.Id].Error, "下载失败")
	})
	if atomic.LoadInt32(&st.runs) != 1 || atomic.LoadInt32(&restarts) != 0 {
		t.Fatalf("只执行一次、失败不重启: 执行=%d 重启=%d", st.runs, restarts)
	}
	var changes []model.Change
	mdb.Where("key = ? AND action = ?", "node", "upgrade").Find(&changes)
	if len(changes) != 2 || !strings.Contains(string(changes[0].Obj), "副机A") || strings.Contains(string(changes[0].Obj), "旧版的") {
		t.Fatalf("主机的审计只记真派出去的那几台: %+v", changes)
	}

	// ---- 再来一次,成功:到重启之前主机看到的一直是「更新中」;副机的审计记着是主机发起的 ----
	if code, by, body := call(http.MethodPost, `{"action":"run",`+ids(a.Id)+`}`); code != http.StatusOK || !by[a.Id].Updating || by[a.Id].Error != "" {
		t.Fatalf("重新开始(上次的失败原因要清掉): %d %s", code, body)
	}
	waitFor(t, "第二次执行", func() bool { return atomic.LoadInt32(&st.runs) == 2 })
	st.release <- nil
	waitFor(t, "成功后安排重启", func() bool { return atomic.LoadInt32(&restarts) == 1 })
	if _, by, _ := call(http.MethodPost, `{"action":"status",`+ids(a.Id)+`}`); !by[a.Id].Updating || by[a.Id].Error != "" {
		t.Fatalf("成功后、重启前仍是更新中: %+v", by[a.Id])
	}
	var nc model.Change
	if err := node.DB().Where("key = ? AND action = ?", "panel", "update").Last(&nc).Error; err != nil || nc.Actor != "master" || !strings.Contains(string(nc.Obj), "v99.0.0") {
		t.Fatalf("副机的审计: %v %+v", err, nc)
	}

	// ---- 副机自己拒绝:不支持一键更新 / 已是最新 —— 是它回的原因,不算连不上 ----
	remoteUpdMu.Lock()
	remoteUpdPending = false // 相当于副机重启完了
	remoteUpdMu.Unlock()
	canUpdateVal = false
	if _, by, body := call(http.MethodPost, `{"action":"run",`+ids(a.Id)+`}`); by[a.Id].Offline || by[a.Id].Updating || !strings.Contains(by[a.Id].Error, "不支持一键更新") {
		t.Fatalf("这台不支持一键更新: %s", body)
	}
	canUpdateVal = true
	st.setLatest("v" + strings.TrimPrefix(Version, "v"))
	updateMu.Lock()
	updateInfo = selfupdate.Info{}
	updateMu.Unlock()
	if _, by, body := call(http.MethodPost, `{"action":"run",`+ids(a.Id)+`}`); by[a.Id].Offline || by[a.Id].Updating || !strings.Contains(by[a.Id].Error, "已是最新") {
		t.Fatalf("已是最新: %s", body)
	}
	st.setLatest("")
	if _, by, body := call(http.MethodPost, `{"action":"check"}`); by[a.Id].Offline || !strings.Contains(by[a.Id].Error, "GitHub") || by[a.Id].HasUpdate {
		t.Fatalf("副机查不到发布页:原因带回来: %s", body)
	}
	if atomic.LoadInt32(&st.runs) != 2 {
		t.Fatalf("被拒绝的几次都不该执行更新: %d", st.runs)
	}
}

// 副机面板上没有这个按钮:直接调接口也只读不写(和线路、用户一样由主机统一操作)。
func TestNodesUpdateMasterOnly(t *testing.T) {
	stubUpdateEnv(t, "v99.0.0", true)
	node := newLDRunner(t, "node.db", map[string]string{"nodeMode": "true", "nodeToken": "update-agent-token-0123456789"})
	ns := NewServer(node)
	rec := httptest.NewRecorder()
	ns.masterOnly(ns.handleNodesUpdate)(rec, httptest.NewRequest(http.MethodPost, innerBase+"api/nodes-update", strings.NewReader(`{"action":"check"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("副机上不给用: %d %s", rec.Code, rec.Body.String())
	}
	// 主机派来的不带令牌 / 令牌不对:拒绝
	for _, tok := range []string{"", "wrong-token-0123456789abcdef"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, innerBase+"api/agent/update", strings.NewReader(`{"action":"run"}`))
		if tok != "" {
			req.Header.Set("X-Agent-Token", tok)
		}
		ns.handleAgent(rec, req)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("令牌 %q 应被拒绝: %d %s", tok, rec.Code, rec.Body.String())
		}
	}
	remoteUpdMu.Lock()
	pending := remoteUpdPending
	remoteUpdMu.Unlock()
	if pending {
		t.Fatal("没过鉴权的请求不该开始更新")
	}
}

// 上一次升级回滚过:状态里带说明和那一次的时间(主机发起更新前先记下时间,之后变了才算这一次回滚)。
func TestLocalUpdateStateRolledBack(t *testing.T) {
	stubUpdateEnv(t, "v99.0.0", true)
	run := newLDRunner(t, "m.db", nil)
	s := NewServer(run)
	if st := s.localUpdateState(false); st.RolledBack != "" || st.RolledBackAt != 0 || st.HasUpdate || st.Latest != "" {
		t.Fatalf("没查过、没回滚过: %+v", st)
	}
	b, _ := json.Marshal(selfupdate.Status{At: 1234567, From: "v0.8.2", To: "v99.0.0", RolledBack: true, Healthy: true, Message: "新版本没有正常启动,已换回 v0.8.2"})
	if err := os.WriteFile(s.upgradeStatusPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	st := s.localUpdateState(true)
	if st.RolledBackAt != 1234567 || !strings.Contains(st.RolledBack, "已换回") || !st.HasUpdate {
		t.Fatalf("回滚过: %+v", st)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("等不到: %s", what)
}
