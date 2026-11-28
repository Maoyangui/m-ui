package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/hub"
	"github.com/Maoyangui/m-ui/realityscan"
	"github.com/Maoyangui/m-ui/render"
	"github.com/Maoyangui/m-ui/runner"
)

// ---- 服务器自己的 Reality 握手目标(runner/reality_node.go;用户 2026-11-29)----
//
// 主机(服务器页 → 更多 → Reality 握手目标):
//   GET  nodes/{id}/reality                现在设的、这台能不能偷自己、扫描进度 / 结果、这台上哪些 Reality 线路跟着走
//   POST nodes/{id}/reality {action:"scan", wide}      让这台扫自己的网段
//   POST nodes/{id}/reality {action:"check", server}   从这台实际连一次这个站点(和线路表单里的「检测」同一套条件)
//   PUT  nodes/{id}/reality {mode, site}   保存:""(跟线路)/ site(站点)/ self(偷自己)
// 副机(主机带配对令牌来调):agent/reality  GET 状态;POST {action: scan | check}
// 0.8.3 之前的副机没有这个接口(404):这台设不了,页面上说清要先升级 —— 所以设得上的服务器一定认这两个字段。

// nodeRealityState 一台服务器自己答的那部分。
type nodeRealityState struct {
	Self runner.RealitySelf      `json:"self"`
	Scan runner.RealityScanState `json:"scan"`
}

func (s *Server) localRealityState() nodeRealityState {
	return nodeRealityState{Self: s.run.RealitySelfState(), Scan: s.run.RealityScan()}
}

// handleAgentReality 副机:主机派来的查状态 / 扫描 / 检测。
func (s *Server) handleAgentReality(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.localRealityState())
	case http.MethodPost:
		var req struct {
			Action string `json:"action"`
			Wide   bool   `json:"wide"`
			Server string `json:"server"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req)
		out, err := s.localRealityAction(r.Context(), req.Action, req.Wide, req.Server)
		if err != nil {
			badRequest(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	}
}

// localRealityAction 在本机做:scan 开始扫(回状态)、check 连一次(回 realityResult)。
func (s *Server) localRealityAction(ctx context.Context, action string, wide bool, server string) (interface{}, error) {
	switch action {
	case "scan":
		if err := s.run.RealityScanStart(wide); err != nil {
			return nil, err
		}
		return s.localRealityState(), nil
	case "check":
		server = normRealitySite(server)
		if !realityscan.UsableDomainLoose(server) {
			return nil, errors.New("握手目标要填域名,不带协议和端口")
		}
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		return nodeRealityCheck(cctx, server), nil
	}
	return nil, errors.New("不认识的操作")
}

// nodeRealityCheck 从本机连一次握手目标(测试里替换)。
var nodeRealityCheck = func(ctx context.Context, server string) realityResult { return checkRealityTarget(ctx, server, 443) }

func normRealitySite(v string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(v), "."))
}

// realityLinesOn 这台服务器上的 Reality 线路:跟这台握手目标走的、不跟的(有没绑定服务器的自定义地址,仍用线路里填的)。
func (s *Server) realityLinesOn(id uint) (follow, fixed []string) {
	var lines []model.Line
	s.db.Where("enabled = ?", true).Order("sort asc, id asc").Find(&lines)
	follow, fixed = []string{}, []string{}
	for _, l := range lines {
		if render.ParseTLS(l).Mode != "reality" || !render.LineOnNode(l, id) {
			continue
		}
		if render.RealityPerNode(l) {
			follow = append(follow, l.Name)
		} else {
			fixed = append(fixed, l.Name)
		}
	}
	return follow, fixed
}

// nodeRealityRemote 问副机;0.8.3 之前的(404)返回 old = true。
func (s *Server) nodeRealityRemote(node model.Node, method string, body interface{}, out interface{}) (old bool, err error) {
	raw, err := s.run.Hub().Reality(node, method, body)
	if err != nil {
		if hub.IsNotFound(err) {
			return true, nil
		}
		if msg, replied := hub.ReplyMessage(err); replied {
			return false, errors.New(msg)
		}
		return false, err
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return false, errors.New("这台的回复读不出来")
		}
	}
	return false, nil
}

var errRealityOld = errors.New("这台服务器的版本太旧,要先升级到 0.8.3 才能单独设握手目标")

func (s *Server) handleNodeReality(w http.ResponseWriter, r *http.Request, node model.Node) {
	if r.Method != http.MethodGet && s.role() == "node" { // 副机的面板只读:握手目标由主机统一设(存了也会被下一份快照盖掉)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": nodeReadOnly})
		return
	}
	if !node.IsLocal && !node.Enabled && r.Method != http.MethodGet {
		badRequest(w, errors.New("这台服务器已停用"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		resp := map[string]interface{}{"mode": node.RealityMode, "site": node.RealitySite}
		resp["follow"], resp["fixed"] = s.realityLinesOn(node.Id)
		var st nodeRealityState
		switch {
		case node.IsLocal:
			st = s.localRealityState()
		case !node.Enabled:
			resp["error"] = "这台服务器已停用"
		default:
			old, err := s.nodeRealityRemote(node, http.MethodGet, nil, &st)
			if old {
				resp["old"] = true
			} else if err != nil {
				resp["error"] = err.Error()
			}
		}
		resp["self"], resp["scan"] = st.Self, st.Scan
		if st.Scan.Candidates == nil {
			st.Scan.Candidates = []realityscan.Candidate{}
			resp["scan"] = st.Scan
		}
		writeJSON(w, http.StatusOK, resp)
	case http.MethodPost:
		var req struct {
			Action string `json:"action"`
			Wide   bool   `json:"wide"`
			Server string `json:"server"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req)
		if req.Action != "scan" && req.Action != "check" {
			badRequest(w, errors.New("不认识的操作"))
			return
		}
		if node.IsLocal {
			out, err := s.localRealityAction(r.Context(), req.Action, req.Wide, req.Server)
			if err != nil {
				badRequest(w, err)
				return
			}
			writeJSON(w, http.StatusOK, out)
			return
		}
		var out json.RawMessage
		old, err := s.nodeRealityRemote(node, http.MethodPost, req, &out)
		if old {
			err = errRealityOld
		}
		if err != nil {
			badRequest(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	case http.MethodPut:
		var req struct {
			Mode string `json:"mode"`
			Site string `json:"site"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			badRequest(w, err)
			return
		}
		mode, site := strings.TrimSpace(req.Mode), normRealitySite(req.Site)
		switch mode {
		case "":
			site = ""
		case "site":
			if !realityscan.UsableDomainLoose(site) {
				badRequest(w, errors.New("握手目标要填域名,不带协议和端口"))
				return
			}
			// 从这台实际连一次:连不上、不支持 TLS 1.3 / H2、证书对不上的站点存下去,这台的 Reality 线路就全断了
			var res realityResult
			if node.IsLocal {
				out, err := s.localRealityAction(r.Context(), "check", false, site)
				if err != nil {
					badRequest(w, err)
					return
				}
				res = out.(realityResult)
			} else {
				old, err := s.nodeRealityRemote(node, http.MethodPost, map[string]interface{}{"action": "check", "server": site}, &res)
				if old {
					err = errRealityOld
				}
				if err != nil {
					badRequest(w, err)
					return
				}
			}
			if !res.OK {
				badRequest(w, realityCheckError(res.Error))
				return
			}
		case "self":
			var st nodeRealityState
			if node.IsLocal {
				st = s.localRealityState()
			} else {
				old, err := s.nodeRealityRemote(node, http.MethodGet, nil, &st)
				if old {
					err = errRealityOld
				}
				if err != nil {
					badRequest(w, err)
					return
				}
			}
			if !st.Self.OK || st.Self.Domain == "" {
				badRequest(w, errors.New("这台服务器的线路默认证书不是正式的域名证书,不能用自己的域名当握手目标"))
				return
			}
			site = st.Self.Domain
		default:
			badRequest(w, errors.New("不认识的握手目标类型"))
			return
		}
		if mode == node.RealityMode && site == node.RealitySite {
			writeJSON(w, http.StatusOK, map[string]interface{}{"ok": "1", "mode": mode, "site": site})
			return
		}
		if err := s.db.Model(&model.Node{}).Where("id = ?", node.Id).Updates(map[string]interface{}{"reality_mode": mode, "reality_site": site}).Error; err != nil {
			badRequest(w, err)
			return
		}
		s.audit(r, "node", "reality", map[string]string{"name": node.Name, "mode": mode, "site": site})
		s.syncRelays() // 用这台上的 Reality 线路当上游的:SNI 跟着换
		s.reloadAll("改了 " + node.Name + " 的 Reality 握手目标")
		follow, fixed := s.realityLinesOn(node.Id)
		writeJSON(w, http.StatusOK, map[string]interface{}{"ok": "1", "mode": mode, "site": site, "follow": follow, "fixed": fixed})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不允许"})
	}
}

// realityCheckError 检测没过的原因(代码 → 一句话;代码见 checkRealityTarget)。
func realityCheckError(code string) error {
	switch code {
	case "tls13":
		return errors.New("这个站点不支持 TLS 1.3,当不了握手目标")
	case "h2":
		return errors.New("这个站点不支持 HTTP/2,当不了握手目标")
	case "cert":
		return errors.New("这个站点的证书和域名对不上,当不了握手目标")
	}
	return errors.New("从这台服务器连不上这个站点的 443 端口")
}
