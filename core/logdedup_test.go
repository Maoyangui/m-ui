package core

import (
	"strings"
	"testing"
	"time"

	"github.com/sagernet/sing-box/log"
)

// 同一句告警 / 错误一分钟里只记前 3 条,其余的数个数,过了一分钟补一行「还有 N 条」;
// 连接编号、耗时、来源端口不同不算不同;来源 IP 不同各算各的;info / debug 不管。
func TestLogDedup(t *testing.T) {
	var sums []string
	d := logDedup{emit: func(_ log.Level, _ string, msg string) { sums = append(sums, msg) }}
	now := time.Unix(1_800_000_000, 0)
	kept := 0
	for i := 0; i < 1300; i++ {
		if d.add(now.Add(time.Duration(i)*50*time.Millisecond), log.LevelError, "", "router UDP is not supported by outbound: warp") {
			kept++
		}
	}
	// 每 50 毫秒一条、共 65 秒:第一分钟的 1200 条只记 3 条,到一分钟时补一行「还有 1197 条」并重新开始数(后面 100 条里再记 3 条)
	if kept != 3+3 || len(sums) != 1 || !strings.Contains(sums[0], "还有 1197 条") || !strings.HasSuffix(sums[0], "router UDP is not supported by outbound: warp") {
		t.Fatalf("同一句:记了 %d 条,汇总 %v", kept, sums)
	}
	// 只有连接编号 / 耗时 / 端口不同:算同一句
	d, sums = logDedup{emit: d.emit}, nil
	msgs := []string{
		"[1386828820 29ms] inbound/vless[VR]: process connection from 203.0.113.9:39476: TLS handshake: REALITY: processed invalid connection",
		"[4417 1.2s] inbound/vless[VR]: process connection from 203.0.113.9:40112: TLS handshake: REALITY: processed invalid connection",
		"[99 0ms] inbound/vless[VR]: process connection from 203.0.113.9:1: TLS handshake: REALITY: processed invalid connection",
		"[100 0ms] inbound/vless[VR]: process connection from 203.0.113.9:2: TLS handshake: REALITY: processed invalid connection",
		"[101 0ms] inbound/vless[VR]: process connection from [2001:db8::7]:5000: TLS handshake: REALITY: processed invalid connection",
		"[102 0ms] inbound/vless[VR]: process connection from 203.0.113.10:5000: TLS handshake: REALITY: processed invalid connection",
	}
	got := []bool{}
	for _, m := range msgs {
		got = append(got, d.add(now, log.LevelError, "", m))
	}
	want := []bool{true, true, true, false, true, true} // 第 4 条和前三条是同一句;换了来源 IP(v6、另一个 v4)各算各的
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 条: got %v want %v", i+1, got[i], want[i])
		}
	}
	// 级别不同、标签不同算不同的句子;info / debug 一律照记
	if !d.add(now, log.LevelWarn, "", msgs[0]) || !d.add(now, log.LevelError, "x", msgs[0]) {
		t.Fatal("级别 / 标签不同要分开算")
	}
	for i := 0; i < 50; i++ {
		if !d.add(now, log.LevelInfo, "", "inbound connection to example.com:443") || !d.add(now, log.LevelDebug, "", "dns: exchanged") {
			t.Fatal("info / debug 不省")
		}
	}
	// 日志停了:定时的 flush 把欠着的补上;没省过的不补
	sums = nil
	d.flush(now.Add(30 * time.Second))
	if len(sums) != 0 {
		t.Fatal("没到一分钟不补")
	}
	d.flush(now.Add(61 * time.Second))
	if len(sums) != 1 || !strings.Contains(sums[0], "还有 1 条") || len(d.seen) != 0 {
		t.Fatalf("到点补一行并清掉: %v(还记着 %d 句)", sums, len(d.seen))
	}
	// 句子太多:不无限占内存
	d2 := logDedup{emit: func(log.Level, string, string) {}}
	for i := 0; i < 5000; i++ {
		d2.add(now, log.LevelError, "", "unique message number "+strings.Repeat("x", i%7)+string(rune('a'+i%26))+time.Duration(i).String())
	}
	if len(d2.seen) > logDedupMaxKey {
		t.Fatalf("记着的句子超了上限: %d", len(d2.seen))
	}
}
