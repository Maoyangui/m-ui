package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/hub"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/safe"
)

// ---- 服务器页的「检查更新 / 立即更新」(用户 2026-11-29) ----
//
// 以前每台机器只能各自登录、各自点更新(或者 ssh 上去跑安装脚本)。现在主机的服务器页一个按钮:
//   检查更新 → 主机问每一台(连同自己):现在什么版本、最新是哪个、能不能自己更新;
//   有新版本 → 按钮变「立即更新」,弹框里勾要升的(默认全勾)→ 先升副机,副机都起来了再升本机。
// 每台做的还是面板里「一键更新」那一次事务(升级前备份、下载校验验签、新版本起不来自动换回),只是由主机来点。
// 程序只从发布页下载、要过签名校验:主机(或拿到配对令牌的人)只能让副机「升到官方最新版」,塞不了别的程序。
//
// 副机上的接口 agent/update(主机带着配对令牌来调):
//   POST {action:"check"}   现查一次 → updateState
//   POST {action:"run"}     开始更新(异步:下载校验要一会儿,成了自己重启)→ updateState
//   POST {action:"status"}  看进度(只读内存,不去问发布页)→ updateState
// 0.8.3 之前的副机没有这个接口(404):主机上显示「这台要先自己升一次」。

// updateState 一台机器的更新状态。
type updateState struct {
	Current   string `json:"current"`         // 现在运行的版本(带 v)
	Latest    string `json:"latest"`          // 发布页上最新的(带 v);没查到为空
	HasUpdate bool   `json:"hasUpdate"`       // 有新版本
	CanUpdate bool   `json:"canUpdate"`       // 这台能不能自己更新(systemd 托管、以 root 运行)
	Updating  bool   `json:"updating"`        // 正在下载 / 换程序 / 等重启
	Error     string `json:"error,omitempty"` // 检查失败的原因,或上一次由主机发起的更新为什么没成
	// RolledBack 上一次升级的新版本没起来、换回旧程序了(说明文字);空 = 没有。RolledBackAt 是那一次的时间:
	// 主机发起更新前先记下它,之后看到变了才算「这一次回滚了」(以前留下的那条不算)
	RolledBack   string `json:"rolledBack,omitempty"`
	RolledBackAt int64  `json:"rolledBackAt,omitempty"`
}

var (
	remoteUpdMu      sync.Mutex
	remoteUpdPending bool   // 主机发起的更新已经开始、还没有结果(成功的话一直为真,直到进程重启)
	remoteUpdErr     string // 上一次由主机发起的更新为什么没成
)

// localUpdateState 本机的更新状态。force = 现在就去问一次发布页;否则只读已有的结果(不发请求:看进度时一秒几次,也不该卡在网络上)。
func (s *Server) localUpdateState(force bool) updateState {
	var info struct {
		Latest    string
		HasUpdate bool
		Err       string
	}
	if force {
		got := s.checkUpdate(true)
		info.Latest, info.HasUpdate, info.Err = got.Latest, got.HasUpdate, got.Err
	} else {
		updateMu.Lock()
		info.Latest, info.HasUpdate = updateInfo.Latest, updateInfo.HasUpdate
		updateMu.Unlock()
	}
	updateMu.Lock()
	busy := updating
	updateMu.Unlock()
	remoteUpdMu.Lock()
	pending, last := remoteUpdPending, remoteUpdErr
	remoteUpdMu.Unlock()
	st := updateState{
		Current: "v" + strings.TrimPrefix(Version, "v"), Latest: info.Latest, HasUpdate: info.HasUpdate,
		CanUpdate: canSelfUpdate(), Updating: busy || pending, Error: info.Err,
	}
	if st.Error == "" {
		st.Error = last
	}
	if up := s.lastUpgrade(); up != nil && up.RolledBack {
		st.RolledBack, st.RolledBackAt = up.Message, up.At
		if st.RolledBack == "" {
			st.RolledBack = "新版本没有正常启动,已换回 " + up.From
		}
	}
	return st
}

// handleAgentUpdate 副机:主机派来的检查 / 更新 / 看进度。
func (s *Server) handleAgentUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	switch req.Action {
	case "check":
		writeJSON(w, http.StatusOK, s.localUpdateState(true))
	case "status", "":
		writeJSON(w, http.StatusOK, s.localUpdateState(false))
	case "run":
		if err := s.startRemoteUpdate(); err != nil {
			badRequest(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.localUpdateState(false))
	default:
		badRequest(w, errors.New("不认识的操作"))
	}
}

// startRemoteUpdate 开始一次由主机发起的更新:先确认能更新、真有新版本,然后在后台跑(下载校验要一会儿),成了自己重启。
// 已经在更新了就直接算成功(主机那边重复点、网络重试都不该报错)。
func (s *Server) startRemoteUpdate() error {
	updateMu.Lock()
	busy, cached := updating, updateInfo
	updateMu.Unlock()
	remoteUpdMu.Lock()
	pending := remoteUpdPending
	remoteUpdMu.Unlock()
	if busy || pending {
		return nil
	}
	if !canSelfUpdate() {
		return errCannotUpdate
	}
	if !cached.HasUpdate { // 没查过、或上次查的时候还没有:现查一次(最长 20 秒)
		if info := s.checkUpdate(true); !info.HasUpdate {
			if info.Err != "" {
				return errors.New(info.Err)
			}
			return errUpToDate
		}
	}
	remoteUpdMu.Lock()
	if remoteUpdPending { // 检查的那几秒里另一个请求已经开始了
		remoteUpdMu.Unlock()
		return nil
	}
	remoteUpdPending, remoteUpdErr = true, ""
	remoteUpdMu.Unlock()
	safe.Go("web.remoteUpdate", func() {
		res, err := selfUpdateFn(s)
		if err != nil {
			remoteUpdMu.Lock()
			remoteUpdPending = false
			if !errors.Is(err, errUpdating) { // 面板上有人同时点了更新:那一次在跑,不算这一次失败
				remoteUpdErr = err.Error()
			}
			remoteUpdMu.Unlock()
			logger.Warning("主机发起的更新没成: ", err)
			return
		}
		// 成功:不清「进行中」—— 到重启之前主机来问都还是「更新中」,不会看到「没在更新、版本也没变」的一瞬间
		s.auditAs("master", "panel", "update", res["version"])
		s.run.ScheduleRestart(800 * time.Millisecond)
	})
	return nil
}

// nodeUpdateView 服务器页更新弹框里的一行。
type nodeUpdateView struct {
	Id      uint   `json:"id"`
	Name    string `json:"name"`
	IsLocal bool   `json:"isLocal"`
	updateState
	// Old 这台副机的版本太旧,没有远程更新的接口(要先自己升一次);Offline 连不上;Disabled 已停用(没去问)
	Old      bool `json:"old,omitempty"`
	Offline  bool `json:"offline,omitempty"`
	Disabled bool `json:"disabled,omitempty"`
}

// handleNodesUpdate POST /nodes-update {action:"check"|"status"|"run", ids:[…]}(主机;副机面板上没有这个按钮)。
//
//	check   问每一台服务器(连同本机)现查一次;停用的不问
//	status  看 ids 这几台的进度(弹框里轮询)
//	run     让 ids 里的**副机**开始更新。本机不在这里更新:页面等副机都好了,再走面板自己的「一键更新」
//	        (本机一重启面板就断了,要用那一套「等面板回来」的流程)
func (s *Server) handleNodesUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
		return
	}
	var req struct {
		Action string `json:"action"`
		Ids    []uint `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		badRequest(w, err)
		return
	}
	if req.Action != "check" && req.Action != "status" && req.Action != "run" {
		badRequest(w, errors.New("不认识的操作"))
		return
	}
	var nodes []model.Node
	q := s.db.Order("is_local desc, sort asc, id asc")
	if req.Action != "check" {
		if len(req.Ids) == 0 {
			badRequest(w, errors.New("没有选服务器"))
			return
		}
		q = q.Where("id IN ?", req.Ids)
	}
	if err := q.Find(&nodes).Error; err != nil {
		badRequest(w, err)
		return
	}
	out := make([]nodeUpdateView, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		out[i] = nodeUpdateView{Id: n.Id, Name: n.Name, IsLocal: n.IsLocal}
		if n.IsLocal {
			out[i].updateState = s.localUpdateState(req.Action == "check")
			continue
		}
		if !n.Enabled {
			out[i].Disabled = true
			continue
		}
		wg.Add(1)
		safe.Go2("web.nodesUpdate", i, n, func(i int, n model.Node) {
			defer wg.Done()
			raw, err := s.run.Hub().Update(n, req.Action)
			if err != nil {
				switch msg, replied := hub.ReplyMessage(err); {
				case hub.IsNotFound(err):
					out[i].Old = true
				case replied: // 副机自己回的原因(已是最新、这台不支持一键更新……):不是连不上
					out[i].Error = msg
				default:
					out[i].Offline, out[i].Error = true, err.Error()
				}
				return
			}
			var st updateState
			if json.Unmarshal(raw, &st) != nil || st.Current == "" {
				out[i].Error = "这台的回复读不出来"
				return
			}
			out[i].updateState = st
		})
	}
	wg.Wait()
	if req.Action == "run" {
		names := make([]string, 0, len(out))
		for _, v := range out {
			if !v.IsLocal && v.Updating {
				names = append(names, v.Name)
			}
		}
		if len(names) > 0 {
			s.audit(r, "node", "upgrade", names)
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"nodes": out})
}
