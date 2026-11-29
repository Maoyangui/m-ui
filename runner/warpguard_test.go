package runner

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
)

func TestWarpMemLimit(t *testing.T) {
	for _, c := range []struct {
		setting string
		total   int
		want    int
	}{
		{"", 512, 220},   // 小内存机器:不低于 220(它刚起来 110 上下,跑起来 120)
		{"", 1956, 391},  // 2G:五分之一
		{"", 8192, 1024}, // 大内存:封顶 1024
		{"", 0, 220},     // 读不到内存
		{"600", 1956, 600},
		{"100", 1956, 150}, // 设得比它起步占用还低:抬到 150
		{"off", 1956, 0},
		{"false", 1956, 0},
		{"-1", 1956, 0},
		{"0", 1956, 391},
		{"abc", 1956, 391},
	} {
		if got := WarpMemLimitMB(c.setting, c.total); got != c.want {
			t.Errorf("WarpMemLimitMB(%q, %d) = %d,要 %d", c.setting, c.total, got, c.want)
		}
	}
}

// 看护:不是面板装的 WARP 不管;内存没超不动;超了重启一次,冷却期内不重复;关掉看护后不重启。
func TestWarpGuardRestartsOnMemory(t *testing.T) {
	r := newCamoRunner(t)
	oldRSS, oldRestart, oldManaged, oldTotal := warpRSS, warpRestart, warpManaged, warpTotalMB
	t.Cleanup(func() { warpRSS, warpRestart, warpManaged, warpTotalMB = oldRSS, oldRestart, oldManaged, oldTotal })
	rss, restarts, managed := 120, 0, false
	warpRSS = func() int { return rss }
	warpRestart = func() error { restarts++; return nil }
	warpManaged = func() bool { return managed }
	warpTotalMB = func() int { return 1956 } // 上限 391
	now := time.Unix(1_800_000_000, 0)

	rss = 5000
	r.warpGuardOnce(now)
	if restarts != 0 || r.WarpGuard().LimitMB != 0 {
		t.Fatalf("不是面板装的 WARP 不管: %d %+v", restarts, r.WarpGuard())
	}
	managed, rss = true, 120
	r.warpGuardOnce(now)
	if st := r.WarpGuard(); restarts != 0 || st.RssMB != 120 || st.LimitMB != 391 {
		t.Fatalf("没超不动,状态要有: %d %+v", restarts, st)
	}
	rss = 392
	r.warpGuardOnce(now)
	if st := r.WarpGuard(); restarts != 1 || st.Restarts != 1 || st.LastRestart != now.Unix() {
		t.Fatalf("超了重启一次: %d %+v", restarts, st)
	}
	r.warpGuardOnce(now.Add(10 * time.Minute))
	if restarts != 1 {
		t.Fatalf("冷却期内不重复重启: %d", restarts)
	}
	r.warpGuardOnce(now.Add(31 * time.Minute))
	if restarts != 2 || r.WarpGuard().Restarts != 2 {
		t.Fatalf("冷却过了还超着:再重启: %d", restarts)
	}
	mustSet(t, r, "warpMaxMemMb", "off")
	r.warpGuardOnce(now.Add(3 * time.Hour))
	if restarts != 2 || r.WarpGuard().LimitMB != 0 {
		t.Fatalf("关了看护不重启: %d %+v", restarts, r.WarpGuard())
	}
	mustSet(t, r, "warpMaxMemMb", "2000")
	r.warpGuardOnce(now.Add(4 * time.Hour))
	if restarts != 2 || r.WarpGuard().LimitMB != 2000 {
		t.Fatalf("自己设的上限: %d %+v", restarts, r.WarpGuard())
	}
}

// WARP 的日志:超过 64 MB 的截到只留最后 4 MB(从一整行开始、原文件原地改写),小的不动。
func TestTrimWarpLogs(t *testing.T) {
	dir := t.TempDir()
	line := []byte(strings.Repeat("x", 199) + "\n")
	big := filepath.Join(dir, "cfwarp_service_log.txt")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < (65<<20)/len(line); i++ {
		f.Write(line)
	}
	f.WriteString("the very last line\n")
	f.Close()
	small := filepath.Join(dir, "cfwarp_service_dex.txt")
	os.WriteFile(small, bytes.Repeat([]byte("s"), 3<<20), 0o644)
	other := filepath.Join(dir, "conf.json")
	os.WriteFile(other, bytes.Repeat([]byte("j"), 70<<20), 0o644)
	// 另一个进程正开着它追加写
	app, _ := os.OpenFile(big, os.O_WRONLY|os.O_APPEND, 0)
	defer app.Close()

	total := trimWarpLogs(dir)
	st, _ := os.Stat(big)
	if st.Size() > 4<<20 || st.Size() < 3<<20 {
		t.Fatalf("大日志截到约 4 MB: %d", st.Size())
	}
	b, _ := os.ReadFile(big)
	if !bytes.HasSuffix(b, []byte("the very last line\n")) || b[0] != 'x' || bytes.IndexByte(b, '\n') != 199 {
		t.Fatalf("留下的是尾巴,而且从一整行开始: 开头 %q", b[:20])
	}
	if s2, _ := os.Stat(small); s2.Size() != 3<<20 {
		t.Fatal("小的不动")
	}
	if s3, _ := os.Stat(other); s3.Size() != 70<<20 {
		t.Fatal("不是 .txt 的不动")
	}
	if total < 6 || total > 8 {
		t.Fatalf("返回日志现在多大(MB): %d", total)
	}
	app.WriteString("appended after trim\n")
	b, _ = os.ReadFile(big)
	if !bytes.HasSuffix(b, []byte("the very last line\nappended after trim\n")) {
		t.Fatal("开着它追加写的进程接着写在后面")
	}
	if trimWarpLogs(filepath.Join(dir, "nope")) != 0 {
		t.Fatal("目录不存在返回 0")
	}
}

// 老版本建的 WARP 上游补上只走 TCP,只做一次;不是指向本机的、管理员自己去掉的不动;副机不改(上游表是主机发的)。
func TestWarpTcpOnlyMigrate(t *testing.T) {
	r := newCamoRunner(t)
	netOf := func(name string) interface{} {
		var up model.Upstream
		if err := r.db.Where("name = ?", name).First(&up).Error; err != nil {
			t.Fatal(err)
		}
		var o map[string]interface{}
		json.Unmarshal(up.Options, &o)
		return o["network"]
	}
	r.db.Create(&model.Upstream{Name: "warp", Type: "socks", Options: []byte(`{"server":"127.0.0.1","server_port":40000}`)})
	r.db.Create(&model.Upstream{Name: "other", Type: "socks", Options: []byte(`{"server":"127.0.0.1","server_port":1080}`)})
	r.warpTcpOnlyMigrate()
	if netOf("warp") != "tcp" || netOf("other") != nil {
		t.Fatalf("只改名叫 warp 的那一个: warp=%v other=%v", netOf("warp"), netOf("other"))
	}
	if r.setting(warpMigratedKey) == "" {
		t.Fatal("做过要记标记")
	}
	// 管理员自己把这一项去掉了:不再加回来
	r.db.Model(&model.Upstream{}).Where("name = ?", "warp").Update("options", []byte(`{"server":"127.0.0.1","server_port":40000}`))
	r.warpTcpOnlyMigrate()
	if netOf("warp") != nil {
		t.Fatal("只迁移一次")
	}
	// 新建的 WARP 上游本来就带
	var o map[string]interface{}
	json.Unmarshal(WarpUpstreamOptions(40001), &o)
	if o["network"] != "tcp" || o["server"] != "127.0.0.1" || o["server_port"] != float64(40001) {
		t.Fatalf("新建的: %v", o)
	}

	// 另一台:WARP 上游被管理员改成指向别的机器 → 不动,但照样记标记
	r2 := newCamoRunner(t)
	r2.db.Create(&model.Upstream{Name: "warp", Type: "socks", Options: []byte(`{"server":"10.0.0.9","server_port":40000}`)})
	r2.warpTcpOnlyMigrate()
	var up model.Upstream
	r2.db.Where("name = ?", "warp").First(&up)
	if strings.Contains(string(up.Options), "network") || r2.setting(warpMigratedKey) == "" {
		t.Fatalf("指向别的机器的不动: %s", up.Options)
	}
	// 副机:不改
	r3 := newCamoRunner(t)
	mustSet(t, r3, "nodeMode", "true")
	r3.db.Create(&model.Upstream{Name: "warp", Type: "socks", Options: []byte(`{"server":"127.0.0.1","server_port":40000}`)})
	r3.warpTcpOnlyMigrate()
	r3.db.Where("name = ?", "warp").First(&up)
	if strings.Contains(string(up.Options), "network") || r3.setting(warpMigratedKey) != "" {
		t.Fatalf("副机不改、不记标记: %s", up.Options)
	}
}
