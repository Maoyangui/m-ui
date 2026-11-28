package hub

import (
	"path/filepath"
	"testing"

	"github.com/Maoyangui/m-ui/database"
	"github.com/Maoyangui/m-ui/database/model"
)

// 本机自己的 Reality 握手目标换了,副机要全量重载(Reality 入站的 server_name、握手转到哪儿都跟着变;只热更新用户表动不到入站)。
// 实机测出来的:改了副机的握手目标,它库里是新的、静态渲染也是新的,跑着的数据面还是旧的,带新 SNI 的客户端连不上。
// 别的服务器的握手目标换了不用重载本机;握手目标要进快照的修订号(不然主机根本不推)。
func TestApplySnapshotRealityTargetForcesReload(t *testing.T) {
	master, err := database.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close(master)
	node, err := database.Open(filepath.Join(t.TempDir(), "n.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close(node)
	setting := func(string) string { return "" }
	master.Create(&model.Node{Name: "主机", IsLocal: true, Enabled: true, Sort: 1})
	master.Create(&model.Node{Name: "副机", ApiUrl: "http://n", Token: "t", Enabled: true, Sort: 2})
	master.Create(&model.Node{Name: "另一台", ApiUrl: "http://o", Token: "t", Enabled: true, Sort: 3})
	master.Create(&model.Line{Name: "vr", Protocol: "vless", Port: 30443, Enabled: true,
		Tls: []byte(`{"mode":"reality","reality":{"private_key":"k","public_key":"p","short_ids":["ab"],"handshake_server":"www.microsoft.com"}}`)})
	rev := ""
	apply := func() bool {
		t.Helper()
		snap, err := BuildSnapshot(master, setting)
		if err != nil {
			t.Fatal(err)
		}
		rev = snap.Revision
		snap.SelfNodeId = 2
		lc, _, err := ApplySnapshot(node, snap)
		if err != nil {
			t.Fatal(err)
		}
		return lc
	}
	apply()
	if apply() {
		t.Fatal("原样再应用一次不该重载")
	}
	before := rev
	set := func(id uint, mode, site string) {
		t.Helper()
		if err := master.Model(&model.Node{}).Where("id = ?", id).Updates(map[string]interface{}{"reality_mode": mode, "reality_site": site}).Error; err != nil {
			t.Fatal(err)
		}
	}
	set(2, "site", "shop.example.jp")
	if !apply() {
		t.Fatal("本机的握手目标设上了:要全量重载")
	}
	if rev == before {
		t.Fatal("握手目标要进修订号,不然主机不会推")
	}
	var self model.Node
	node.First(&self, 2)
	if !self.IsLocal || self.RealityMode != "site" || self.RealitySite != "shop.example.jp" {
		t.Fatalf("副机库里本机这一行带着握手目标: %+v", self)
	}
	if apply() {
		t.Fatal("没再变:不该重载")
	}
	set(2, "site", "other.example.jp")
	if !apply() {
		t.Fatal("换了站点:要重载")
	}
	set(2, "self", "n2.example.com")
	if !apply() {
		t.Fatal("换了类型:要重载")
	}
	set(3, "site", "third.example.jp")
	if apply() {
		t.Fatal("别的服务器的握手目标换了:本机不用重载")
	}
	set(2, "", "")
	if !apply() {
		t.Fatal("改回跟线路:要重载")
	}
}
