package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/ops"
	"github.com/Maoyangui/m-ui/runner"
)

func (s *Server) warpPort() int { return s.settingInt("warpPort", 40000) }

// 系统信息要跑 warp-cli / journalctl / timedatectl 并经 SOCKS5 外连一次 Cloudflare 验证出口,
// 页面每次刷新都来一遍太重:缓存 30 秒,点"刷新"或任务跑完才重新采集。
var (
	opsMu     sync.Mutex
	opsAt     time.Time
	opsPort   int
	opsCached ops.Info
)

func (s *Server) opsInfo(ctx context.Context, fresh bool) ops.Info {
	port := s.warpPort()
	opsMu.Lock()
	if !fresh && port == opsPort && time.Since(opsAt) < 30*time.Second {
		info := opsCached
		opsMu.Unlock()
		return info
	}
	opsMu.Unlock()
	info := ops.Collect(ctx, port, s.run.DataDir())
	opsMu.Lock()
	opsAt, opsPort, opsCached = time.Now(), port, info
	opsMu.Unlock()
	return info
}

func invalidateOpsInfo() {
	opsMu.Lock()
	opsAt = time.Time{}
	opsMu.Unlock()
}

// handleOps GET /ops:系统信息 + 任务列表 + 任务状态
func (s *Server) handleOps(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var warpUp model.Upstream
	hasWarp := s.db.Where("name = ?", "warp").First(&warpUp).Error == nil
	sysctl := s.setting("opsSysctl")
	if strings.TrimSpace(sysctl) == "" {
		sysctl = ops.DefaultSysctl
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"info":         s.opsInfo(ctx, r.URL.Query().Get("fresh") == "1"),
		"tasks":        ops.Tasks,
		"status":       s.ops.Status(),
		"warpPort":     s.warpPort(),
		"warpUpstream": hasWarp,
		"warpGuard":    s.run.WarpGuard(), // 看护看到的:占多少内存、超过多少自动重启、日志多大、自动重启过几次
		"disk":         s.run.DiskStat(),  // 磁盘占用的明细(清理磁盘那一栏用;读不到为 null)
		"params": map[string]interface{}{
			"swapGb": s.settingInt("opsSwapGb", 2), "noFile": s.settingInt("opsNoFile", ops.DefaultNoFile),
			"sysctl": sysctl, "defaultSysctl": ops.DefaultSysctl, "defaultNoFile": ops.DefaultNoFile,
			"journalMb": s.settingInt("opsJournalMb", ops.DefaultJournalMB), "journalDays": s.settingInt("opsJournalDays", ops.DefaultJournalDays),
		},
	})
}

func (s *Server) handleOpsSub(w http.ResponseWriter, r *http.Request) {
	action := strings.TrimPrefix(r.URL.Path, innerBase+"api/ops/")
	switch action {
	case "status":
		writeJSON(w, http.StatusOK, s.ops.Status())
	case "run":
		if r.Method != http.MethodPost {
			break
		}
		var req struct {
			Task        string `json:"task"`
			Port        int    `json:"port"`
			SwapGB      int    `json:"swapGb"`
			NoFile      int    `json:"noFile"`
			Sysctl      string `json:"sysctl"`
			JournalMB   int    `json:"journalMb"`
			JournalDays int    `json:"journalDays"`
			OpsAgent    bool   `json:"opsAgent"` // 清理磁盘时一并停用谷歌云 Ops Agent
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			badRequest(w, err)
			return
		}
		// 先校验再落库:以前 70000 这种端口照样写进设置,脚本悄悄改用 40000 安装,首次建的 warp 上游却指向 70000(审计 MB05)
		if req.Port < 0 || req.Port > 65535 {
			badRequest(w, errors.New("WARP 端口要在 1-65535 之间"))
			return
		}
		if strings.TrimSpace(req.Sysctl) != "" {
			if _, err := ops.ValidateSysctl(req.Sysctl); err != nil {
				badRequest(w, err)
				return
			}
		}
		if req.Port > 0 {
			s.run.SetSetting("warpPort", itoa(req.Port))
		}
		// 记住用户的参数,下次打开页面沿用
		if req.SwapGB > 0 {
			s.run.SetSetting("opsSwapGb", itoa(req.SwapGB))
		}
		if req.NoFile > 0 {
			s.run.SetSetting("opsNoFile", itoa(req.NoFile))
		}
		if req.JournalMB > 0 {
			s.run.SetSetting("opsJournalMb", itoa(req.JournalMB))
		}
		if req.JournalDays > 0 {
			s.run.SetSetting("opsJournalDays", itoa(req.JournalDays))
		}
		if strings.TrimSpace(req.Sysctl) != "" {
			s.run.SetSetting("opsSysctl", req.Sysctl)
		}
		task := req.Task
		jm, jd := req.JournalMB, req.JournalDays
		if jm <= 0 {
			jm = ops.DefaultJournalMB
		}
		if jd <= 0 {
			jd = ops.DefaultJournalDays
		}
		err := s.ops.Start(task, ops.Params{Port: s.warpPort(), SwapGB: req.SwapGB, NoFile: req.NoFile, Sysctl: req.Sysctl,
			JournalMB: jm, JournalDays: jd, OpsAgent: req.OpsAgent}, func(ok bool, err error) {
			invalidateOpsInfo() // 任务改了系统状态,下次打开页面要重新采集
			s.run.ForgetDiskStat()
			if ok {
				logger.Info("运维任务完成: ", task)
				if task == "warp-enable" {
					s.ensureWarpUpstream()
				}
			} else {
				logger.Warning("运维任务失败: ", task, " ", err)
			}
			s.run.Notifier().Event("tgOnCore", opsResultText(task, ok, err))
		})
		if err != nil {
			badRequest(w, err)
			return
		}
		s.audit(r, "ops", "run:"+task, map[string]interface{}{"port": s.warpPort(), "swapGb": req.SwapGB})
		writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
	case "cancel":
		if r.Method != http.MethodPost {
			break
		}
		s.ops.Cancel()
		s.audit(r, "ops", "cancel", nil)
		writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
	case "warp-upstream":
		if r.Method != http.MethodPost {
			break
		}
		created, err := s.ensureWarpUpstream()
		if err != nil {
			badRequest(w, err)
			return
		}
		s.audit(r, "ops", "warp-upstream", created)
		writeJSON(w, http.StatusOK, map[string]interface{}{"ok": "1", "created": created})
	case "warp-check":
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		state, ip, loc, colo := ops.CheckExit(ctx, s.warpPort())
		writeJSON(w, http.StatusOK, map[string]string{"exit": state, "ip": ip, "loc": loc, "colo": colo})
	default:
		http.NotFound(w, r)
	}
}

// ensureWarpUpstream 确保存在名为 warp 的 socks 上游指向 127.0.0.1:<warpPort>。
func (s *Server) ensureWarpUpstream() (bool, error) {
	port := s.warpPort()
	var up model.Upstream
	if err := s.db.Where("name = ?", "warp").First(&up).Error; err == nil {
		// 改了 WARP 端口再重新启用:上游还指着旧端口,走 WARP 的线路全断,「检测出口」用新端口却显示正常(审计 MB05)。
		// 只跟着改指向本机 127.0.0.1 的;管理员自己改成别的地址的不动
		var o map[string]interface{}
		if up.Type != "socks" || json.Unmarshal(up.Options, &o) != nil || o["server"] != "127.0.0.1" {
			return false, nil
		}
		if p, _ := o["server_port"].(float64); int(p) == port {
			return false, nil
		}
		o["server_port"] = port
		b, _ := json.Marshal(o)
		if err := s.db.Model(&up).Update("options", b).Error; err != nil {
			return false, err
		}
		if err := s.run.ReloadUpstreams(); err != nil {
			return false, errors.New("上游端口已改,但数据面重载失败: " + err.Error())
		}
		return false, nil
	}
	// 只走 TCP:官方 WARP 的本地代理不收 UDP,让数据面自己拒掉,别每条 UDP 都去敲它一次(见 runner/warpguard.go)
	up = model.Upstream{Name: "warp", Type: "socks", Options: runner.WarpUpstreamOptions(port)}
	if err := s.db.Create(&up).Error; err != nil {
		return false, err
	}
	if err := s.run.ReloadAll(); err != nil {
		return true, errors.New("上游已创建,但数据面重载失败: " + err.Error())
	}
	return true, nil
}

func opsResultText(task string, ok bool, err error) string {
	if ok {
		return "🟢 <b>运维任务完成</b>:" + task
	}
	msg := ""
	if err != nil {
		msg = "\n" + err.Error()
	}
	return "🔴 <b>运维任务失败</b>:" + task + msg
}

func itoa(n int) string { return strconv.Itoa(n) }
