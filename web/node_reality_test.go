package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/sub"
)

// 服务器自己的 Reality 握手目标:主机在服务器页给每台设(本机就地做,副机经 agent/reality 去问 / 去测),
// 保存前从那台实际连一次;老版本副机(没有这个接口)设不了;存下之后订阅里那台的节点带它的 SNI。
func TestNodeRealityAPI(t *testing.T) {
	oldCheck := nodeRealityCheck
	t.Cleanup(func() { nodeRealityCheck = oldCheck })
	var checked []string
	nodeRealityCheck = func(_ context.Context, server string) realityResult {
		checked = append(checked, server)
		switch server {
		case "shop.example.jp", "near.example.co.jp":
			return realityResult{Server: server, Port: 443, OK: true, Ms: 9}
		case "old.example.jp":
			return realityResult{Server: server, Port: 443, Error: "tls13"}
		case "h1.example.jp":
			return realityResult{Server: server, Port: 443, Error: "h2", Ms: 5}
		case "badcert.example.jp":
			return realityResult{Server: server, Port: 443, Error: "cert"}
		}
		return realityResult{Server: server, Port: 443, Error: "connect"}
	}
	master := newLDRunner(t, "master.db", nil)
	ms := NewServer(master)
	mdb := master.DB()
	const token = "reality-agent-token-0123456789"
	node := newLDRunner(t, "node.db", map[string]string{"nodeMode": "true", "nodeToken": token})
	ns := NewServer(node)
	mux := http.NewServeMux()
	mux.HandleFunc(innerBase+"api/agent/", ns.handleAgent)
	agentSrv := httptest.NewServer(mux)
	defer agentSrv.Close()
	oldSrv := httptest.NewServer(http.NotFoundHandler())
	defer oldSrv.Close()
	a := model.Node{Name: "副机A", ApiUrl: agentSrv.URL + "/app/", Token: token, Enabled: true, Sort: 2, PublicIP: "198.51.100.2"}
	o := model.Node{Name: "旧版的", ApiUrl: oldSrv.URL + "/app/", Token: "x", Enabled: true, Sort: 3, PublicIP: "198.51.100.3"}
	for _, n := range []*model.Node{&a, &o} {
		if err := mdb.Create(n).Error; err != nil {
			t.Fatal(err)
		}
	}
	var local model.Node
	mdb.Where("is_local = ?", true).First(&local)
	mdb.Model(&model.Node{}).Where("id = ?", local.Id).Update("public_ip", "198.51.100.1")
	// 两条 Reality 线路:一条跟服务器走,一条有没绑定服务器的自定义地址(不跟);还有一条证书模式的
	tlsRaw := `{"mode":"reality","reality":{"private_key":"aGVsbG8gd29ybGQgaGVsbG8gd29ybGQgaGVsbG8gd29ybGQ","public_key":"pk","short_ids":["ab"],"handshake_server":"www.microsoft.com"}}`
	for _, l := range []model.Line{
		{Name: "vr", Protocol: "vless", Port: 31001, Enabled: true, Tls: []byte(tlsRaw)},
		{Name: "vr-lb", Protocol: "vless", Port: 31002, Enabled: true, Tls: []byte(tlsRaw), Addrs: []byte(`[{"server":"lb.example.net"}]`)},
		{Name: "ss", Protocol: "shadowsocks", Port: 31003, Enabled: true, Options: []byte(`{"method":"2022-blake3-aes-128-gcm"}`)},
	} {
		l := l
		if err := mdb.Create(&l).Error; err != nil {
			t.Fatal(err)
		}
	}
	call := func(method string, id uint, body string) (int, map[string]interface{}, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		ms.handleNodeItem(rec, httptest.NewRequest(method, innerBase+"api/nodes/"+strconv.Itoa(int(id))+"/reality", strings.NewReader(body)))
		var out map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out, rec.Body.String()
	}
	reload := func(id uint) model.Node {
		var n model.Node
		mdb.First(&n, id)
		return n
	}

	// ---- 看 ----
	code, out, body := call(http.MethodGet, a.Id, "")
	if code != http.StatusOK || out["mode"] != "" || out["old"] != nil || out["error"] != nil {
		t.Fatalf("副机的状况: %d %s", code, body)
	}
	if self, _ := out["self"].(map[string]interface{}); self == nil || self["ok"] != false || self["why"] != "nocert" {
		t.Fatalf("副机没有正式证书:不能偷自己,原因带回来: %s", body)
	}
	if f, _ := out["follow"].([]interface{}); len(f) != 1 || f[0] != "vr" {
		t.Fatalf("跟这台走的 Reality 线路: %s", body)
	}
	if f, _ := out["fixed"].([]interface{}); len(f) != 1 || f[0] != "vr-lb" {
		t.Fatalf("不跟的(有没绑定服务器的自定义地址): %s", body)
	}
	if sc, _ := out["scan"].(map[string]interface{}); sc == nil || sc["running"] != false || sc["candidates"] == nil {
		t.Fatalf("扫描状态: %s", body)
	}
	if code, out, body := call(http.MethodGet, o.Id, ""); code != http.StatusOK || out["old"] != true {
		t.Fatalf("老版本副机:标出来: %d %s", code, body)
	}
	if code, out, body := call(http.MethodGet, local.Id, ""); code != http.StatusOK || out["old"] != nil || out["self"] == nil {
		t.Fatalf("本机就地看: %d %s", code, body)
	}

	// ---- 测一个站点:从那台连 ----
	if code, out, body := call(http.MethodPost, a.Id, `{"action":"check","server":"Shop.Example.JP."}`); code != http.StatusOK || out["ok"] != true || out["server"] != "shop.example.jp" {
		t.Fatalf("经副机检测: %d %s", code, body)
	}
	if code, _, body := call(http.MethodPost, a.Id, `{"action":"check","server":"https://x/y"}`); code != http.StatusBadRequest || !strings.Contains(body, "域名") {
		t.Fatalf("不是域名: %d %s", code, body)
	}
	if code, _, body := call(http.MethodPost, o.Id, `{"action":"check","server":"shop.example.jp"}`); code != http.StatusBadRequest || !strings.Contains(body, "0.8.3") {
		t.Fatalf("老版本副机:说清要先升级: %d %s", code, body)
	}
	if code, _, body := call(http.MethodPost, a.Id, `{"action":"wipe"}`); code != http.StatusBadRequest {
		t.Fatalf("不认识的操作: %d %s", code, body)
	}
	// 扫描:副机还不知道自己的公网地址 → 原因带回来(不是连不上)
	if code, _, body := call(http.MethodPost, a.Id, `{"action":"scan"}`); code != http.StatusBadRequest || !strings.Contains(body, "IPv4") {
		t.Fatalf("扫描的拒绝原因经主机带回: %d %s", code, body)
	}

	// ---- 存 ----
	for _, c := range []struct{ body, want string }{
		{`{"mode":"site","site":"old.example.jp"}`, "TLS 1.3"},
		{`{"mode":"site","site":"h1.example.jp"}`, "HTTP/2"},
		{`{"mode":"site","site":"badcert.example.jp"}`, "证书"},
		{`{"mode":"site","site":"gone.example.jp"}`, "连不上"},
		{`{"mode":"site","site":"not a domain"}`, "域名"},
		{`{"mode":"site","site":""}`, "域名"},
		{`{"mode":"self"}`, "正式的域名证书"},
		{`{"mode":"magic","site":"shop.example.jp"}`, "不认识"},
	} {
		if code, _, body := call(http.MethodPut, a.Id, c.body); code != http.StatusBadRequest || !strings.Contains(body, c.want) {
			t.Fatalf("%s 应被拒绝并说明 %q: %d %s", c.body, c.want, code, body)
		}
	}
	if n := reload(a.Id); n.RealityMode != "" || n.RealitySite != "" {
		t.Fatalf("被拒绝的保存不该留下东西: %+v", n)
	}
	if code, _, body := call(http.MethodPut, o.Id, `{"mode":"site","site":"shop.example.jp"}`); code != http.StatusBadRequest || !strings.Contains(body, "0.8.3") {
		t.Fatalf("老版本副机存不了: %d %s", code, body)
	}
	checked = nil
	code, out, body = call(http.MethodPut, a.Id, `{"mode":"site","site":" Shop.Example.JP "}`)
	if code != http.StatusOK || out["site"] != "shop.example.jp" || len(checked) != 1 || checked[0] != "shop.example.jp" {
		t.Fatalf("保存(先从那台连一次): %d %s %v", code, body, checked)
	}
	if n := reload(a.Id); n.RealityMode != "site" || n.RealitySite != "shop.example.jp" || n.RealitySNI() != "shop.example.jp" {
		t.Fatalf("存下了: %+v", n)
	}
	var ch model.Change
	if err := mdb.Where("key = ? AND action = ?", "node", "reality").Last(&ch).Error; err != nil || !strings.Contains(string(ch.Obj), "shop.example.jp") || !strings.Contains(string(ch.Obj), "副机A") {
		t.Fatalf("审计: %v %s", err, ch.Obj)
	}
	// 本机也设一个
	if code, _, body := call(http.MethodPut, local.Id, `{"mode":"site","site":"near.example.co.jp"}`); code != http.StatusOK {
		t.Fatalf("本机保存: %d %s", code, body)
	}

	// ---- 订阅跟着:各台带各自的 SNI;不跟的线路不变 ----
	entries := sub.EntriesFromNodes(mdb, "", "198.51.100.1", "", true)
	byNode := map[uint]string{}
	for _, e := range entries {
		byNode[e.NodeId] = e.RealitySNI
	}
	if byNode[local.Id] != "near.example.co.jp" || byNode[a.Id] != "shop.example.jp" || byNode[o.Id] != "" {
		t.Fatalf("订阅入口里的握手域名: %v", byNode)
	}

	// ---- 改回跟线路 ----
	if code, _, body := call(http.MethodPut, a.Id, `{"mode":"","site":"whatever.example.jp"}`); code != http.StatusOK {
		t.Fatalf("改回: %d %s", code, body)
	}
	if n := reload(a.Id); n.RealityMode != "" || n.RealitySite != "" {
		t.Fatalf("改回跟线路后两项都清空: %+v", n)
	}
	// 改服务器别的设置(名字、地址)不动握手目标
	if n := reload(local.Id); n.RealityMode != "site" || n.RealitySite != "near.example.co.jp" {
		t.Fatalf("本机的还在: %+v", n)
	}
	// 停用的服务器:能看、不能改
	mdb.Model(&model.Node{}).Where("id = ?", a.Id).Update("enabled", false)
	if code, _, body := call(http.MethodPut, a.Id, `{"mode":"site","site":"shop.example.jp"}`); code != http.StatusBadRequest || !strings.Contains(body, "停用") {
		t.Fatalf("停用的不能改: %d %s", code, body)
	}
	if code, out, _ := call(http.MethodGet, a.Id, ""); code != http.StatusOK || out["error"] == nil {
		t.Fatalf("停用的能看(不去问它): %d %v", code, out)
	}
	if code, _, _ := call(http.MethodDelete, local.Id, ""); code != http.StatusMethodNotAllowed {
		t.Fatalf("只认 GET / POST / PUT: %d", code)
	}
}

// 副机的面板只读:握手目标由主机统一设。主机派来的要带令牌。
func TestNodeRealityNodeSide(t *testing.T) {
	node := newLDRunner(t, "node.db", map[string]string{"nodeMode": "true", "nodeToken": "reality-agent-token-0123456789"})
	ns := NewServer(node)
	local := model.Node{Name: "这台副机", IsLocal: true, Enabled: true} // 副机库里的服务器表是主机快照带来的:这里放一行自己
	if err := node.DB().Create(&local).Error; err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	ns.handleNodeItem(rec, httptest.NewRequest(http.MethodPut, innerBase+"api/nodes/"+strconv.Itoa(int(local.Id))+"/reality", strings.NewReader(`{"mode":"site","site":"shop.example.jp"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("副机面板上不能改: %d %s", rec.Code, rec.Body.String())
	}
	for _, tok := range []string{"", "wrong-token-0123456789abcdef"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, innerBase+"api/agent/reality", strings.NewReader(`{"action":"scan"}`))
		if tok != "" {
			req.Header.Set("X-Agent-Token", tok)
		}
		ns.handleAgent(rec, req)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("令牌 %q 应被拒绝: %d %s", tok, rec.Code, rec.Body.String())
		}
	}
	if node.RealityScan().Running {
		t.Fatal("没过鉴权的请求不该开始扫描")
	}
}
