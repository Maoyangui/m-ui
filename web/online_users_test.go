package web

import "testing"

// 在线灯的口径(用户 2026-11-29):有在线来源的才算在线 —— 来源列表空了(设备表已经把它放掉)就不算,不再多亮两分钟。
func TestUsersWithIPs(t *testing.T) {
	got := usersWithIPs(map[string][]string{"b": {"1.1.1.1"}, "gone": {}, "a": {"2001:db8::1", "2.2.2.2"}, "none": nil})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("只该有带在线来源的用户,按名字排好: %v", got)
	}
	if got := usersWithIPs(nil); got == nil || len(got) != 0 {
		t.Fatalf("没有人在线时给空数组(不是 null): %#v", got)
	}
}
