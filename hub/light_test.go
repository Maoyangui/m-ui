package hub

import (
	"encoding/json"
	"testing"

	"github.com/Maoyangui/m-ui/database/model"
)

func TestTrimSnapshotForLightNode(t *testing.T) {
	snap := Snapshot{
		Revision: "rev-123",
		Nodes: []model.Node{
			{Id: 1, Name: "master", IsLocal: true},
			{Id: 2, Name: "light-hk", Light: true},
			{Id: 3, Name: "other-us"},
		},
		Lines: []model.Line{
			{Id: 10, Name: "all", Enabled: true},
			{Id: 11, Name: "hk-only", NodeIds: json.RawMessage(`[2]`), Enabled: true},
			{Id: 12, Name: "us-only", NodeIds: json.RawMessage(`[3]`), Enabled: true},
			{Id: 13, Name: "us-via-hk", NodeIds: json.RawMessage(`[3]`), Forwards: json.RawMessage(`[{"id":1,"via":2,"to":3,"port":9000}]`), Enabled: true},
		},
		Users: []model.User{
			{Id: 1, Name: "u-hk"},
			{Id: 2, Name: "u-us"},
			{Id: 3, Name: "u-scoped-us"},
		},
		UserLines: []model.UserLine{
			{UserId: 1, LineId: 11},
			{UserId: 2, LineId: 12},
			{UserId: 3, LineId: 10},
		},
		UserLineNodes: []model.UserLineNode{
			{UserId: 3, LineId: 10, NodeId: 3}, // 只允许连节点 3,不应下发给节点 2
		},
		Exts:      []model.ExtNode{{Id: 1, Name: "big-sub", Value: "huge"}},
		UserExts:  []model.UserExt{{UserId: 1, ExtId: 1}},
		Logos:     []model.PageLogo{{ResellerId: 0, Data: []byte("png")}},
		Resellers: []model.Reseller{{Id: 1, Name: "r1"}},
		FwRules: []model.FwRule{
			{Id: 1, NodeIds: json.RawMessage(`[2]`)},
			{Id: 2, NodeIds: json.RawMessage(`[3]`)},
			{Id: 3}, // 全部服务器
		},
		LimitStates: []model.LimitState{
			{UserId: 1, RuleId: 1},
			{UserId: 2, RuleId: 1},
		},
		Settings: map[string]string{
			"allowPrivate": "true",
			"subClashExt":  "big-template-yaml",
		},
	}

	got := trimSnapshotForLightNode(snap, 2)
	if got.Revision != "rev-123" {
		t.Fatalf("Revision 应保持不变, 实际 %q", got.Revision)
	}
	if len(got.Exts) != 0 || len(got.UserExts) != 0 || len(got.Logos) != 0 || len(got.Resellers) != 0 {
		t.Fatalf("轻量快照不应包含 Exts/UserExts/Logos/Resellers")
	}
	// 线路应含 10(全部)、11(hk-only)、13(经 2 中转),不含 12(us-only)
	if len(got.Lines) != 3 {
		t.Fatalf("期望保留 3 条线路, 实际 %d: %+v", len(got.Lines), got.Lines)
	}
	for _, l := range got.Lines {
		if l.Id == 12 {
			t.Fatalf("us-only 线路不应下发给轻量节点 2")
		}
	}
	// 用户只应含 u-hk (id=1); u-us 在节点 3, u-scoped-us 被收窄到节点 3
	if len(got.Users) != 1 || got.Users[0].Id != 1 {
		t.Fatalf("期望只保留用户 1, 实际 %+v", got.Users)
	}
	if len(got.LimitStates) != 1 || got.LimitStates[0].UserId != 1 {
		t.Fatalf("期望只保留用户 1 的限速状态, 实际 %+v", got.LimitStates)
	}
	if len(got.FwRules) != 2 {
		t.Fatalf("期望保留 2 条防火墙规则(节点 2 + 全部), 实际 %d", len(got.FwRules))
	}
	if got.Settings["allowPrivate"] != "true" {
		t.Fatalf("应保留 allowPrivate 设置")
	}
	if _, ok := got.Settings["subClashExt"]; ok {
		t.Fatalf("不应下发 subClashExt 订阅模板给轻量节点")
	}
}
