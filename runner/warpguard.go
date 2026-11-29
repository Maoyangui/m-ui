package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/logger"
)

// ---- WARP 看护(用户反馈 2026-11-29:官方 WARP 跑久了 UDP 越来越多、内存越吃越多、硬盘也吃得多)----
//
// 实机量出来的(tests/n3/warp-load.sh):
//   1. 官方客户端的本地代理(SOCKS5)只收 TCP。线路走 WARP 上游时,用户的每一条 UDP(QUIC、DNS、游戏)数据面都去跟它要一次
//      UDP 转发,它每次都拒绝(CommandNotSupported)并各记一行日志 —— 一秒 40 条 UDP 时,它自己的日志一小时涨 20 MB,
//      journald 那边同样在涨。这就是「越来越多 UDP」和「硬盘吃得多」的来源。
//      → WARP 上游改成只走 TCP(出站上 network = tcp):UDP 在数据面这头直接拒掉,不再去敲 WARP。对用户没有变化(本来就不通)。
//   2. warp-svc 刚起来就占 110 MB;长期跑下来涨不涨和版本、流量有关,短时间量不出来。
//      → 这里每 5 分钟看一眼:超过上限就重启它(实测重启后 2 秒重新连上、端口恢复,设置都在);它的日志文件太大就截短。
// WARP 仍是官方客户端(用户要求保留);换成 wireproxy / 内核 WireGuard 要自己注册账号、管密钥,改动大,这一版不做。

const (
	warpGuardEvery    = 5 * time.Minute
	warpGuardCooldown = 30 * time.Minute // 两次自动重启之间至少隔这么久
	warpLogDir        = "/var/log/cloudflare-warp"
	warpLogMaxMB      = 64 // 单个日志文件超过这么大就截到只留最后 4 MB
	warpLogKeepMB     = 4
	warpSocksUnit     = "/etc/systemd/system/warp-socks5.service" // 面板「启用 WARP SOCKS5」装的单元:有它才看护
	warpMigratedKey   = "warpTcpOnlyDone"                         // WARP 上游改成只走 TCP 的一次性迁移做过了
)

// WarpGuardState 看护看到的状况(运维页显示)。
type WarpGuardState struct {
	RssMB       int   `json:"rssMb"`       // warp-svc 现在占的内存;0 = 没在跑 / 读不到
	LimitMB     int   `json:"limitMb"`     // 超过它自动重启;0 = 看护关着
	LogMB       int   `json:"logMb"`       // 它的日志目录现在多大
	Restarts    int   `json:"restarts"`    // 这次面板启动以来自动重启过几次
	LastRestart int64 `json:"lastRestart"` // 最近一次自动重启的时间
}

type warpGuard struct {
	mu sync.Mutex
	st WarpGuardState
}

// 以下几个给测试替换
var (
	warpRSS     = warpRSSMB
	warpRestart = func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, "systemctl", "restart", "warp-svc.service").Run()
	}
	warpManaged = func() bool { _, err := os.Stat(warpSocksUnit); return err == nil }
	warpTotalMB = func() int {
		b, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return 0
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "MemTotal:") {
				f := strings.Fields(l)
				if len(f) >= 2 {
					kb, _ := strconv.Atoi(f[1])
					return kb / 1024
				}
			}
		}
		return 0
	}
)

// warpRSSMB warp-svc 进程现在占的物理内存(MB);没在跑返回 0。
func warpRSSMB() int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "show", "-p", "MainPID", "--value", "warp-svc.service").Output()
	if err != nil {
		return 0
	}
	pid := strings.TrimSpace(string(out))
	if pid == "" || pid == "0" {
		return 0
	}
	b, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "VmRSS:") {
			f := strings.Fields(l)
			if len(f) >= 2 {
				kb, _ := strconv.Atoi(f[1])
				return kb / 1024
			}
		}
	}
	return 0
}

// WarpMemLimitMB 内存上限:设置 warpMaxMemMb(> 0 用它;"off" / 负数 = 不看护);没设时按机器内存算 ——
// 五分之一,不低于 220 MB、不高于 1024 MB。下限按实测定:它刚起来 110 MB 上下,走了几千条连接以后 120 MB;
// 1G 以下的小机器上原来的 300 MB 太松(用户反馈「之前会一直溢出」),220 MB 留了一倍的余量,又不至于刚起来就被重启。
func WarpMemLimitMB(setting string, totalMB int) int {
	v := strings.TrimSpace(strings.ToLower(setting))
	if v == "off" || v == "false" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil {
		if n < 0 {
			return 0
		}
		if n > 0 {
			if n < 150 {
				n = 150 // 比它刚起来的占用还低只会不停重启
			}
			return n
		}
	}
	limit := totalMB / 5
	if limit < 220 {
		limit = 220
	}
	if limit > 1024 {
		limit = 1024
	}
	return limit
}

// WarpGuard 看护现在看到的状况。
func (r *Runner) WarpGuard() WarpGuardState {
	g := &r.warpGuard
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.st
}

// warpGuardOnce 看一眼:内存超了就重启 warp-svc(冷却期内不重复),日志太大就截短。
func (r *Runner) warpGuardOnce(now time.Time) {
	g := &r.warpGuard
	if !warpManaged() {
		g.mu.Lock()
		g.st = WarpGuardState{Restarts: g.st.Restarts, LastRestart: g.st.LastRestart}
		g.mu.Unlock()
		return
	}
	limit := WarpMemLimitMB(r.setting("warpMaxMemMb"), warpTotalMB())
	rss := warpRSS()
	logMB := trimWarpLogs(warpLogDir)
	g.mu.Lock()
	g.st.RssMB, g.st.LimitMB, g.st.LogMB = rss, limit, logMB
	last := g.st.LastRestart
	g.mu.Unlock()
	if limit <= 0 || rss <= limit || (last > 0 && now.Unix()-last < int64(warpGuardCooldown/time.Second)) {
		return
	}
	logger.Warning("WARP 占用内存 ", rss, " MB,超过上限 ", limit, " MB:自动重启 warp-svc(走 WARP 的连接会断一下,几秒后恢复)")
	err := warpRestart()
	g.mu.Lock()
	g.st.Restarts++
	g.st.LastRestart = now.Unix()
	g.mu.Unlock()
	if err != nil {
		logger.Warning("重启 warp-svc 失败: ", err)
		return
	}
	if r.notifier != nil {
		r.notifier.Event("tgOnCore", fmt.Sprintf("🟡 <b>WARP 已自动重启</b>\n占用内存 %d MB,超过上限 %d MB。走 WARP 的连接断了几秒。", rss, limit))
	}
}

func (r *Runner) warpGuardLoop(stop <-chan struct{}) {
	first := time.NewTimer(2 * time.Minute)
	defer first.Stop()
	select {
	case <-first.C:
	case <-stop:
		return
	}
	r.warpTcpOnlyMigrate()
	r.warpGuardOnce(time.Now())
	t := time.NewTicker(warpGuardEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			r.warpGuardOnce(time.Now())
		case <-stop:
			return
		}
	}
}

// trimWarpLogs 把 WARP 自己的日志文件里太大的截短(只留最后几 MB,原地改写:写它的服务不用重启),返回目录现在多大(MB)。
func trimWarpLogs(dir string) int {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".txt") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		size := info.Size()
		if size > warpLogMaxMB<<20 {
			if kept, err := keepTail(filepath.Join(dir, e.Name()), warpLogKeepMB<<20); err == nil {
				logger.Info("WARP 的日志 ", e.Name(), " 有 ", size>>20, " MB,已截短到最后 ", warpLogKeepMB, " MB")
				size = kept
			}
		}
		total += size
	}
	return int(total >> 20)
}

// keepTail 只留文件的最后 n 字节:读出尾巴,截断,写回去(同一个 inode,正开着它追加写的进程接着写在后面)。
func keepTail(path string, n int64) (int64, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= n {
		return st.Size(), err
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, st.Size()-n); err != nil && err != io.EOF {
		return 0, err
	}
	if i := strings.IndexByte(string(buf), '\n'); i >= 0 && i < len(buf)-1 {
		buf = buf[i+1:] // 从一整行开始
	}
	if err := f.Truncate(0); err != nil {
		return 0, err
	}
	if _, err := f.WriteAt(buf, 0); err != nil {
		return 0, err
	}
	return int64(len(buf)), nil
}

// WarpUpstreamOptions 面板建的 WARP 上游:指向本机的 SOCKS5,只走 TCP(官方客户端的本地代理不收 UDP,见文件开头)。
func WarpUpstreamOptions(port int) json.RawMessage {
	b, _ := json.Marshal(map[string]interface{}{"server": "127.0.0.1", "server_port": port, "network": "tcp"})
	return b
}

// warpTcpOnlyMigrate 老版本建的 WARP 上游(名叫 warp、socks、指向 127.0.0.1、没写 network)补上只走 TCP。只做一次
// (做过记一个标记):以后管理员自己把这一项去掉的,不再替他加回来。副机的上游表是主机快照带来的,不在副机上改。
func (r *Runner) warpTcpOnlyMigrate() {
	if r.IsNode() || r.setting(warpMigratedKey) != "" {
		return
	}
	var up model.Upstream
	if err := r.db.Where("name = ? AND type = ?", "warp", "socks").Limit(1).Find(&up).Error; err != nil {
		return
	}
	changed := false
	if up.Id != 0 {
		var o map[string]interface{}
		if json.Unmarshal(up.Options, &o) == nil && o["server"] == "127.0.0.1" {
			if _, has := o["network"]; !has {
				o["network"] = "tcp"
				b, _ := json.Marshal(o)
				if err := r.db.Model(&model.Upstream{}).Where("id = ?", up.Id).Update("options", json.RawMessage(b)).Error; err != nil {
					logger.Warning("WARP 上游改成只走 TCP 没存上(下次启动再试): ", err)
					return
				}
				changed = true
			}
		}
	}
	if err := r.setSetting(warpMigratedKey, "1"); err != nil {
		return
	}
	if changed {
		logger.Info("WARP 上游已改成只走 TCP:官方 WARP 的本地代理不收 UDP,以前每条 UDP 都去敲它一次、被拒一次、记一行日志")
		if err := r.ReloadUpstreams(); err != nil {
			logger.Warning("WARP 上游改成只走 TCP 后重载上游失败: ", err)
		}
	}
}
