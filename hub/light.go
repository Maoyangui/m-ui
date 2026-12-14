package hub

import (
	"encoding/json"

	"github.com/Maoyangui/m-ui/database/model"
)

// lightNodeSettings 轻量副机数据面与防火墙必需的同步设置(不含订阅模板、订阅页文案等)。
var lightNodeSettings = map[string]bool{
	"timezone":                   true,
	"allowPrivate":               true,
	"blockBT":                    true,
	"upstreamTestUrl":            true,
	"upstreamCheckMinutes":       true,
	"upstreamCheckFailThreshold": true,
	"fwAutoAllow":                true,
	"camoEnabled":                true,
	"camoTemplate":               true,
	"camoPorts":                  true,
	"camoRedirect":               true,
	LineMeterSetting:             true,
}

// trimSnapshotForLightNode 为轻量副机裁剪快照:
//   - 只保留部署到 nodeID(或以 nodeID 为面板中转入口)的线路;
//   - 只保留有权连到这些线路且允许使用 nodeID 的用户、分配与限速状态;
//   - 只保留作用于 nodeID 的防火墙规则与数据面必需设置;
//   - 清空外部订阅缓存(Exts/UserExts)、落地页图片(Logos)、代理表(Resellers/ResellerLines)与订阅隐藏表;
//   - 保持 Revision 与主机一致,使同步状态比对与「已同步」展示无需额外特判。
func trimSnapshotForLightNode(snap Snapshot, nodeID uint) Snapshot {
	out := snap
	out.Exts = []model.ExtNode{}
	out.UserExts = []model.UserExt{}
	out.Logos = []model.PageLogo{}
	out.Resellers = []model.Reseller{}
	out.ResellerLines = []model.ResellerLine{}
	out.ResellerLineNodes = []model.ResellerLineNode{}
	out.UserLineHides = nil

	// 1. 过滤线路:部署到本机,或本机作为非手动中转入口(Via == nodeID)
	keptLine := map[uint]bool{}
	lines := make([]model.Line, 0, len(snap.Lines))
	for _, l := range snap.Lines {
		if lineNeededOnNode(l, nodeID) {
			lines = append(lines, l)
			keptLine[l.Id] = true
		}
	}
	out.Lines = lines

	// 2. 过滤用户-线路范围与分配
	type ulKey struct{ u, l uint }
	scoped := map[ulKey]bool{}
	allowedOnNode := map[ulKey]bool{}
	for _, r := range snap.UserLineNodes {
		if !keptLine[r.LineId] {
			continue
		}
		k := ulKey{r.UserId, r.LineId}
		scoped[k] = true
		if r.NodeId == nodeID {
			allowedOnNode[k] = true
		}
	}

	keptUser := map[uint]bool{}
	keptUL := map[ulKey]bool{}
	userLines := make([]model.UserLine, 0, len(snap.UserLines))
	for _, ul := range snap.UserLines {
		if !keptLine[ul.LineId] {
			continue
		}
		k := ulKey{ul.UserId, ul.LineId}
		if scoped[k] && !allowedOnNode[k] {
			continue
		}
		userLines = append(userLines, ul)
		keptUser[ul.UserId] = true
		keptUL[k] = true
	}
	out.UserLines = userLines

	userLineNodes := make([]model.UserLineNode, 0, len(allowedOnNode))
	for _, r := range snap.UserLineNodes {
		if keptUL[ulKey{r.UserId, r.LineId}] && r.NodeId == nodeID {
			userLineNodes = append(userLineNodes, r)
		}
	}
	out.UserLineNodes = userLineNodes

	// 3. 只留有权连到本机的用户与对应限速状态
	users := make([]model.User, 0, len(keptUser))
	for _, u := range snap.Users {
		if keptUser[u.Id] {
			users = append(users, u)
		}
	}
	out.Users = users

	limits := make([]model.LimitState, 0, len(snap.LimitStates))
	for _, ls := range snap.LimitStates {
		if keptUser[ls.UserId] {
			limits = append(limits, ls)
		}
	}
	out.LimitStates = limits

	// 4. 只留作用于本机的防火墙规则
	fwRules := make([]model.FwRule, 0, len(snap.FwRules))
	for _, r := range snap.FwRules {
		if r.AppliesTo(nodeID) {
			fwRules = append(fwRules, r)
		}
	}
	out.FwRules = fwRules

	// 5. 只留数据面必需设置
	settings := make(map[string]string, len(lightNodeSettings))
	for k, v := range snap.Settings {
		if lightNodeSettings[k] {
			settings[k] = v
		}
	}
	out.Settings = settings
	out.MinNode = minNodeFor(out.Lines, out.Upstreams, nil)
	return out
}

func lineNeededOnNode(l model.Line, nodeID uint) bool {
	if lineDeployedOn(l.NodeIds, nodeID) {
		return true
	}
	if len(l.Forwards) > 0 {
		var fwds []model.LineForward
		if json.Unmarshal(l.Forwards, &fwds) == nil {
			for _, f := range fwds {
				if f.Via == nodeID && !f.Manual && !f.Off {
					return true
				}
			}
		}
	}
	return false
}

func lineDeployedOn(raw json.RawMessage, nodeID uint) bool {
	if len(raw) == 0 || nodeID == 0 {
		return true
	}
	var ids []uint
	if json.Unmarshal(raw, &ids) != nil || len(ids) == 0 {
		return true
	}
	for _, id := range ids {
		if id == nodeID {
			return true
		}
	}
	return false
}
