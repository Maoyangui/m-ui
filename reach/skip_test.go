package reach

import (
	"reflect"
	"testing"

	"github.com/Maoyangui/m-ui/database/model"
)

func TestParseSkip(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []uint
		bad  bool
	}{
		{"", nil, false},
		{" 3, 1,3 ,,2 ", []uint{1, 2, 3}, false},
		{"7", []uint{7}, false},
		{"2,x,5", []uint{2, 5}, true},
		{"0,-1,4", []uint{4}, true},
		{"99999999999999999999", nil, true},
	} {
		got, bad := ParseSkip(c.in)
		if !reflect.DeepEqual(got, c.want) || bad != c.bad {
			t.Errorf("ParseSkip(%q) = %v %v,要 %v %v", c.in, got, bad, c.want, c.bad)
		}
		if !c.bad && FormatSkip(got) != FormatSkip(c.want) {
			t.Errorf("FormatSkip(%v) = %q", got, FormatSkip(got))
		}
	}
	if FormatSkip([]uint{1, 2, 30}) != "1,2,30" || FormatSkip(nil) != "" {
		t.Fatal("FormatSkip")
	}
}

// 设置里取消巡检的服务器:定时巡检和「检测全部」都不带它(不发请求、不占额度、不告警、不进提醒);
// 单独点那一台照样测,结果留在那一行、整轮巡检也不把它清掉;刚取消的把以前的结果清干净。
func TestSkipNodes(t *testing.T) {
	h := newHarness(t)
	h.targets = append(h.targets, Target{NodeId: 2, Name: "台湾", Host: "203.0.113.9", Port: 443, PortFrom: "line", PortLine: "anytls-443"})
	down := map[string]bool{"cm": false, "ct": false, "cu": false, "hk": true}
	h.api.set(down, down)
	h.mu.Lock()
	h.settings[SkipKey] = "2"
	h.mu.Unlock()
	reqs := func() int { h.api.mu.Lock(); defer h.api.mu.Unlock(); return len(h.api.requests) }
	has := func(id uint) bool {
		for _, r := range h.svc.View().Results {
			if r.NodeId == id {
				return true
			}
		}
		return false
	}

	h.runAuto(t)
	if !has(1) || has(2) {
		t.Fatalf("定时巡检只测没取消的: %+v", h.svc.View().Results)
	}
	if v := h.svc.View(); !reflect.DeepEqual(v.Skip, []uint{2}) {
		t.Fatalf("界面要知道哪几台不巡检: %v", v.Skip)
	}
	if h.alertCount() != 1 {
		t.Fatalf("只有 1 号告警: %d %v", h.alertCount(), h.alerts)
	}
	n1 := reqs()
	h.runManual(t) // 「检测全部」
	if has(2) {
		t.Fatal("「检测全部」也不带取消了的")
	}
	perServer := reqs() - n1 // 手动的一轮测一台用了几个请求
	if perServer <= 0 {
		t.Fatalf("手动一轮应当测了 1 号: %d", perServer)
	}

	// 点名测 2 号:照测;结果在界面上,但不进提醒、不告警
	h.runManual(t, 2)
	if r := latest(t, h, 2); r.Verdict != VerdictIPBlocked || r.Auto {
		t.Fatalf("单独测 2 号: %+v", r)
	}
	if bad := h.svc.Bad(); len(bad) != 1 || bad[0].NodeId != 1 {
		t.Fatalf("提醒里只有 1 号: %+v", bad)
	}
	if h.alertCount() != 1 {
		t.Fatalf("不巡检的不告警: %d", h.alertCount())
	}
	// 再来一整轮:2 号手动测出来的结果还在(整轮不带它,也不把它当成删掉了的服务器清掉)
	n2 := reqs()
	h.runManual(t)
	if !has(2) || reqs()-n2 != perServer {
		t.Fatalf("整轮之后 2 号的结果还在、这一轮只测了 1 号: has=%v 请求=%d(每台 %d)", has(2), reqs()-n2, perServer)
	}

	// 把 1 号也取消:它以前的结果、历史、库里的记录、提醒都不留
	h.mu.Lock()
	h.settings[SkipKey] = "1,2"
	h.mu.Unlock()
	h.svc.Unwatch([]uint{1})
	if has(1) || len(h.svc.Bad()) != 0 || len(h.svc.View().History[1]) != 0 {
		t.Fatalf("刚取消的清干净: %+v", h.svc.View())
	}
	var cnt int64
	h.svc.d.DB.Model(&model.ReachCheck{}).Where("node_id = ?", 1).Count(&cnt)
	if cnt != 0 {
		t.Fatalf("库里还有 %d 条", cnt)
	}
	h.svc.d.DB.Model(&model.ReachCheck{}).Where("node_id = ?", 2).Count(&cnt)
	if cnt == 0 {
		t.Fatal("别的服务器的记录不该动")
	}
	// 全都取消了:整轮什么也不测,但照常算跑过一轮(不然每分钟都以为该巡检了)
	n3 := reqs()
	h.runAuto(t)
	if reqs() != n3 || h.svc.View().LastRun == 0 {
		t.Fatalf("全取消后整轮不发请求: %d → %d", n3, reqs())
	}
	// 重新勾回 1 号:从头开始,第一次测出被墙照常告警
	h.mu.Lock()
	h.settings[SkipKey] = "2"
	h.mu.Unlock()
	h.runAuto(t)
	if !has(1) || h.alertCount() != 2 {
		t.Fatalf("勾回来之后照常巡检、告警: has=%v 告警=%d", has(1), h.alertCount())
	}
}
