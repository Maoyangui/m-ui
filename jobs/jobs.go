// Package jobs 是数据面的"收账与执法"定时任务:
//
//   - stats(10s):把内存计数器的增量写进用户表(累计流量、最近在线)与流量时序表,
//     并维护"当前在线"的用户/线路/上游列表
//   - deplete(1m):周期重置到期的用户清零并解禁;超量或过期的用户禁用并即时踢线
//   - cleanup(24h):删除超过保留天数的流量时序
//
// 副机(nodeMode)只收账不执法:增量写入本机单调账本 AgentCounter,由主机回收后统一判定。
package jobs

import (
	"encoding/json"
	"fmt"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Maoyangui/m-ui/core"
	"github.com/Maoyangui/m-ui/database/model"
	"github.com/Maoyangui/m-ui/logger"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Deps 是任务需要的外部能力,以函数注入避免与 runner 互相依赖。
type Deps struct {
	DB          *gorm.DB
	Box         func() *core.Box // 数据面实例;未运行时返回 nil
	ReloadUsers func() error     // 用户表变更后热更新入站并踢线
	IsNode      func() bool      // 是否副机
	Setting     func(string) string
	Notify      func(text string) // 用户被禁用时的通知(可为 nil)
	LocalRatio  func() float64    // 本机流量倍率(可为 nil = 1);只在主机计费路径生效,副机账本保持原始值
	Forget      func(key string)  // 清掉通知去重键(用量清零后要允许再次告警;可为 nil)
	Rules       func()            // 主机:限速规则判定(时段 / 突发),每轮统计之后跑;可为 nil
	NodeQuota   func()            // 主机:服务器流量额度的判定(用完 / 到期 / 重置,见 web/node_quota.go);并账后和每分钟各跑一次;可为 nil
	ApplyLimits func()            // 重新下发限速(副机按到期时间解除规则限速后调用);可为 nil
	// 「用户 × 线路」的用量(勾了「忽略部分线路」的突发规则用,见 linemeter.go):LineMeterOn 这一轮要不要记,
	// LineIDs 线路名(入站 tag)→ 线路 id;都可为 nil(= 不记)
	LineMeterOn func() bool
	LineIDs     func() map[string]uint
}

// Onlines 是最近一个统计周期内有流量经过的对象。
type Onlines struct {
	Users     []string `json:"users"`
	Lines     []string `json:"lines"`
	Upstreams []string `json:"upstreams"`
}

type Scheduler struct {
	d       Deps
	mu      sync.Mutex
	statsMu sync.Mutex // 串行化统计取数,也保护重载前的显式冲刷
	// 用户 / 线路 / 上游最近一次有流量的时间(unix 秒):在线名单按 OnlineWindow 取
	seenUsers, seenLines, seenUps map[string]int64
	stop                          chan struct{}
	wg                            sync.WaitGroup
	// deadResellers 上一轮判定为"不可用"(停用 / 到期 / 额度用尽)的代理集合。到期是时间自然到的,没人保存过任何东西,
	// 数据面不会自己重载,所以每轮比对这个集合,变了就重载一次;deadInit 为假表示还没有上一轮
	deadResellers map[uint]bool
	deadInit      bool
	// expired 副机上一轮看到的已到期用户 / 代理(见 expireLocal);expiredInit 为假表示还没有上一轮
	expired     map[string]bool
	expiredInit bool
	// depleteMu 串行化每分钟的配额判定与并账后的即时判定;kick 是即时判定的触发(容量 1,多次触发合成一次)
	depleteMu sync.Mutex
	kick      chan struct{}
	// ledgerFails 流量记账(主机:用户用量;副机:本机账本)连续失败的轮数,成功一次清零。副机随报告上报给主机
	ledgerFails atomic.Int64
	// meter 「用户 × 线路」的累计(见 linemeter.go)
	meter lineMeter
}

// LedgerFailures 流量记账连续失败了几轮(0 = 正常)。失败期间这段流量还在数据面的内存里,进程重启就丢了。
func (s *Scheduler) LedgerFailures() int { return int(s.ledgerFails.Load()) }

// FlushStats synchronously persists the current data-plane counters. Runner
// calls this immediately before replacing a Box so traffic collected since the
// last 10-second tick is not discarded with the old instance.
func (s *Scheduler) FlushStats() (ok bool) {
	ok = true
	defer func() {
		if v := recover(); v != nil {
			ok = false
			logger.Warning("定时任务 统计 异常: ", v, " | ", string(debug.Stack()))
		}
	}()
	return s.runStatsResult()
}

// FlushStatsBox persists counters from a specific (usually just stopped) Box.
// This lets Runner drain the old data plane after closing it, when no new
// traffic can race the final snapshot.
func (s *Scheduler) FlushStatsBox(box *core.Box) (ok bool) {
	if box == nil {
		return true
	}
	ok = true
	defer func() {
		if v := recover(); v != nil {
			ok = false
			logger.Warning("定时任务 统计 异常: ", v, " | ", string(debug.Stack()))
		}
	}()
	return s.runStatsForBox(box)
}

// ResellerUsed 代理已用流量:名下用户的全时用量之和 + 结转 - 主面板重置基线。
// 用全时用量是关键——代理自己重置 / 续费 / 周期清零都只是把 up/down 挪进 total_*,额度不会因此回血。
func ResellerUsed(db *gorm.DB, rs model.Reseller) int64 {
	var live int64
	db.Model(&model.User{}).Where("reseller_id = ?", rs.Id).
		Select("COALESCE(SUM(up + down + total_up + total_down),0)").Scan(&live)
	used := live + rs.UsedCarried - rs.UsedBase
	if used < 0 {
		return 0
	}
	return used
}

// ResellerDepleted 代理的流量额度是否已用尽(0 = 不限)。
func ResellerDepleted(db *gorm.DB, rs model.Reseller) bool {
	return rs.Volume > 0 && ResellerUsed(db, rs) >= rs.Volume
}

// RefreshReseller 立刻重算一个代理的额度用尽标志(改额度 / 重置流量后调用,不用等下一分钟);返回是否变化。
func RefreshReseller(db *gorm.DB, id uint) bool {
	var rs model.Reseller
	if err := db.First(&rs, id).Error; err != nil {
		return false
	}
	depleted := ResellerDepleted(db, rs)
	if depleted == rs.Depleted {
		return false
	}
	db.Model(&model.Reseller{}).Where("id = ?", id).Update("depleted", depleted)
	return true
}

func New(d Deps) *Scheduler {
	return &Scheduler{d: d, stop: make(chan struct{}), kick: make(chan struct{}, 1)}
}

func (s *Scheduler) Start() {
	s.loop("统计", 10*time.Second, func() { s.runStats(); s.KickDeplete() })
	s.loop("配额判定", time.Minute, s.runDeplete)
	s.loop("日志清理", time.Hour, s.runCleanup) // 每小时一轮:选了"保留 1 天"时不用等到明天才生效
	s.loop("限速规则", 10*time.Second, s.runRules)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			select {
			case <-s.kick:
				runSafely("超量判定", s.depleteNow)
			case <-s.stop:
				return
			}
		}
	}()
	logger.Info("定时任务已启动:统计 10s / 限速规则 10s / 配额判定 1m(并账后即时判定超量与到期) / 日志清理 1h")
}

// KickDeplete 用量刚并进来(本机统计、副机账本):尽快判一次超量 / 到期。不阻塞,多次触发合成一次。
func (s *Scheduler) KickDeplete() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Scheduler) Stop() {
	close(s.stop)
	s.wg.Wait()
}

// runSafely 兜住定时任务里的 panic:一个周期任务崩了不该把面板和数据面一起带走。
func runSafely(name string, fn func()) {
	defer func() {
		if v := recover(); v != nil {
			logger.Warning("定时任务 ", name, " 异常: ", v, " | ", string(debug.Stack()))
		}
	}()
	fn()
}

func (s *Scheduler) loop(name string, every time.Duration, fn func()) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				runSafely(name, fn)
			case <-s.stop:
				return
			}
		}
	}()
}

// OnlineWindow 最近多久有过流量,线路 / 上游的在线灯算亮。只看最近一个统计周期(10 秒)的话灯会一闪一闪;给一个窗口,显示才稳。
// 只用于显示。用户的在线灯和在线人数不看这里(0.8.3 起):它们按设备表里有没有在线来源算,和设备数同一个口径
// (见 web 的 liveOnlineUsers);线路的灯还要「有用户连着」才亮,实际也跟着设备表走。
const OnlineWindow = 120 * time.Second

// Onlines 返回在线对象:最近 OnlineWindow 内有过流量的用户、线路、上游。
func (s *Scheduler) Onlines() Onlines {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := time.Now().Add(-OnlineWindow).Unix()
	pick := func(m map[string]int64) []string {
		out := make([]string, 0, len(m))
		for k, at := range m {
			if at < cutoff {
				delete(m, k)
				continue
			}
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	return Onlines{Users: pick(s.seenUsers), Lines: pick(s.seenLines), Upstreams: pick(s.seenUps)}
}

// noteOnline 这一轮有流量的用户、线路、上游记上时间。调用方持有 s.mu。
func (s *Scheduler) noteOnline(o Onlines, now int64) {
	if s.seenUsers == nil {
		s.seenUsers, s.seenLines, s.seenUps = map[string]int64{}, map[string]int64{}, map[string]int64{}
	}
	for _, u := range o.Users {
		s.seenUsers[u] = now
	}
	for _, l := range o.Lines {
		s.seenLines[l] = now
	}
	for _, u := range o.Upstreams {
		s.seenUps[u] = now
	}
}

func (s *Scheduler) settingInt(key string, def int64) int64 {
	v, err := strconv.ParseInt(s.d.Setting(key), 10, 64)
	if err != nil {
		return def
	}
	return v
}

// ---- stats ----

func (s *Scheduler) runStats() {
	_ = s.runStatsResult()
}

func (s *Scheduler) runStatsResult() (ok bool) {
	return s.runStatsForBox(s.d.Box())
}

func (s *Scheduler) runStatsForBox(box *core.Box) (ok bool) {
	if box == nil {
		return true
	}
	return s.runStatsTracker(box.StatsTracker())
}

// userBytes 一个用户这一轮的上下行字节。
// userBytes 一个用户这一轮的原始字节;o* 是其中走了「单独设倍率的节点」的那部分(原始字节,已含在 up / down 里),
// x* 是这部分按各自节点的倍率乘好的字节。计费 = (up − oUp) × 服务器倍率 + xUp。
type userBytes struct{ up, down, oUp, oDown, xUp, xDown int64 }

// statsBatch 记账、时序每条 INSERT 的行数。SQLite 一条语句最多 32766 个变量:时序一行 5 个变量,
// 以前一轮的行一条 INSERT 写完,10 秒内三千多个双向有流量的用户就超限、整笔失败;失败的这批还留在内存里,
// 下一轮只多不少,从此每轮都失败 —— 副机账本停写,主机再也收不到这台的流量(审计 I4)。
const statsBatch = 1000

// nameBatch 按用户名 IN (...) 查询时每批的个数(同样是变量上限)。
const nameBatch = 500

// runStatsTracker 收一轮账:快照 → 记账 → 按快照原值从计数器里扣掉 → 记时序。拆出来是为了不起数据面也能测。
// 账本(主机:用户用量;副机:本机账本 AgentCounter)单独一笔事务先提交:计费只看它。时序只是图表,
// 另起一笔事务,写失败只告警 —— 以前两者在一个事务里,时序一失败账本跟着回滚,这段流量就一直记不上。
func (s *Scheduler) runStatsTracker(tracker *core.StatsTracker) (ok bool) {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	s.meterRound(tracker) // 「用户 × 线路」的用量:和记账无关,单独取走
	stats := tracker.SnapshotStats()
	now := time.Now().Unix()

	userTraffic := map[string]*userBytes{}
	var online Onlines
	seenIn, seenOut := map[string]bool{}, map[string]bool{}
	// 本机数据面这一轮收发的全部字节:各条线路的入站 + 经本机转的中转入口(中转不认用户,不在任何人的账本里)。
	// 服务器的流量额度按它算(见 model.LocalTotal)
	var inUp, inDown int64
	for _, st := range *stats {
		switch st.Resource {
		case "inbound":
			if !seenIn[st.Tag] {
				seenIn[st.Tag] = true
				online.Lines = append(online.Lines, st.Tag)
			}
			if st.Direction {
				inUp += st.Traffic
			} else {
				inDown += st.Traffic
			}
		case "outbound":
			if !seenOut[st.Tag] {
				seenOut[st.Tag] = true
				online.Upstreams = append(online.Upstreams, st.Tag)
			}
		case "user":
			t, ok := userTraffic[st.Tag]
			if !ok {
				t = &userBytes{}
				userTraffic[st.Tag] = t
				online.Users = append(online.Users, st.Tag)
			}
			if st.Direction {
				t.up += st.Traffic
			} else {
				t.down += st.Traffic
			}
		case core.StatUserX:
			// 走了单独设倍率的节点的那部分:数据面只记在这一行里(不在 "user" 行里重复),这里并回这个用户的总数,另记 o / x
			name, r, valid := core.SplitUserX(st.Tag)
			if !valid {
				continue
			}
			t, ok := userTraffic[name]
			if !ok {
				t = &userBytes{}
				userTraffic[name] = t
				online.Users = append(online.Users, name)
			}
			x := int64(float64(st.Traffic) * r)
			if st.Direction {
				t.up, t.oUp, t.xUp = t.up+st.Traffic, t.oUp+st.Traffic, t.xUp+x
			} else {
				t.down, t.oDown, t.xDown = t.down+st.Traffic, t.oDown+st.Traffic, t.xDown+x
			}
		}
	}
	s.mu.Lock()
	s.noteOnline(online, now)
	s.mu.Unlock()

	if len(*stats) == 0 {
		return true
	}

	ratio := 1.0
	if s.d.LocalRatio != nil {
		if r := s.d.LocalRatio(); r > 0 {
			ratio = r
		}
	}
	scale := func(v int64) int64 {
		if ratio == 1 {
			return v
		}
		return int64(float64(v) * ratio)
	}

	// 事务里只用 tx:一旦在事务体内再走 s.d.DB / 设置查询,就是向连接池要第二条连接,
	// 池子被自己占满时会死等。所有要读的东西都在开事务之前取好。
	isNode := s.d.IsNode()
	trafficAge := s.settingInt("trafficAge", 30)
	bucketSeconds := s.settingInt("statsBucketSeconds", 60)
	if bucketSeconds < 1 {
		bucketSeconds = 60
	}
	names := make([]string, 0, len(userTraffic))
	for name := range userTraffic {
		names = append(names, name)
	}
	sort.Strings(names) // 固定顺序写:并发的写者按同一顺序拿行,也方便排查

	if err := s.writeLedger(isNode, names, userTraffic, now, scale, inUp, inDown); err != nil {
		n := s.ledgerFails.Add(1)
		logger.Warning("流量记账失败(连续第 ", n, " 轮;这段流量留在内存里,下一轮再记): ", err)
		return false
	}
	s.ledgerFails.Store(0)
	// 账本已经提交:计数器立刻扣掉,时序再出什么错也不会让下一轮把同一段流量再记一遍账
	tracker.ConsumeStats(*stats)

	if trafficAge > 0 {
		if err := s.writeSeries(isNode, names, *stats, now-now%bucketSeconds, scale); err != nil {
			logger.Warning("流量时序落库失败(用量已经记账,只是图表里缺这一段): ", err)
		}
	}
	return true
}

// writeLedger 记账:副机写本机单调账本(批量 upsert,主机按游标回收);主机直接加到用户用量上,
// 「设为主机」交接途中同一笔事务里另记一本原始字节的账(见 model.SelfLedgerKey)。
//
// inUp / inDown 是本机数据面这一轮的全部字节:和账本同一笔事务加到本机的累计上(model.LocalTotal);主机再把自己这台的
// 累计并进它的本期用量(副机的由主机拉报告时并,见 hub)。同一笔事务:账本提交了才扣计数器,累计不会多记也不会漏记。
func (s *Scheduler) writeLedger(isNode bool, names []string, traffic map[string]*userBytes, now int64, scale func(int64) int64, inUp, inDown int64) error {
	if len(names) == 0 && inUp <= 0 && inDown <= 0 {
		return nil
	}
	raw := func() []model.AgentCounter {
		rows := make([]model.AgentCounter, 0, len(names))
		for _, name := range names {
			t := traffic[name]
			rows = append(rows, model.AgentCounter{UserName: name, Up: t.up, Down: t.down, OUp: t.oUp, ODown: t.oDown, XUp: t.xUp, XDown: t.xDown})
		}
		return rows
	}
	asNode := func(tx *gorm.DB) error {
		if len(names) > 0 {
			if err := model.AddAgentCounters(tx, raw(), statsBatch); err != nil {
				return err
			}
		}
		_, err := model.AddLocalTotal(tx, inUp, inDown, now)
		return err
	}
	if isNode {
		return s.d.DB.Transaction(asNode)
	}
	return s.d.DB.Transaction(func(tx *gorm.DB) error {
		// 本机这一刻正好变为副机(原主机让位、失联后被接任:换角色和清空 / 交接账本在同一笔事务里):这一轮按副机记进账本,
		// 不落进已经不再算数的用户用量
		var mode string
		if err := tx.Raw("SELECT value FROM settings WHERE key = ?", "nodeMode").Scan(&mode).Error; err != nil {
			return err
		}
		if strings.EqualFold(mode, "true") {
			return asNode(tx)
		}
		var real int64 // 流量奖励:这一轮本机上真实用户的原始字节(不乘倍率,面板内部的用户不算)
		for _, name := range names {
			t := traffic[name]
			if model.RewardCounted(name) {
				real += maxI64(t.up, 0) + maxI64(t.down, 0)
			}
			update := map[string]interface{}{"online_at": now}
			// 走了单独设倍率节点的那部分按节点自己的倍率(x 已经乘好),其余按本机的倍率
			if v := scale(t.up-t.oUp) + t.xUp; v > 0 {
				update["up"] = gorm.Expr("up + ?", v)
			}
			if v := scale(t.down-t.oDown) + t.xDown; v > 0 {
				update["down"] = gorm.Expr("down + ?", v)
			}
			if t.up > 0 || t.down > 0 {
				model.StartOnFirstUse(update, now)
			}
			if err := tx.Model(&model.User{}).Where("name = ?", name).Updates(update).Error; err != nil {
				return err
			}
		}
		if err := model.AddRewardBytes(tx, real, now); err != nil {
			return err
		}
		if err := model.AddSelfLedger(tx, raw(), statsBatch); err != nil {
			return err
		}
		// 本机数据面的累计,并进主机自己这台服务器的本期用量(和副机的报告走同一个并法:只计增量)。
		// 先拿加之前的数并一次:头一次见到这本账(刚升级、接任后是另一本)时,基线落在这一轮之前,这一轮的流量才计得进去 ——
		// 只在加完之后并的话,头一轮整笔都成了基线(实机上升级后跑的第一段 25 MB 一个字节没记上)。平时这一步游标没变,不写库。
		var self []uint
		if err := tx.Model(&model.Node{}).Where("is_local = ?", true).Limit(1).Pluck("id", &self).Error; err != nil {
			return err
		}
		if len(self) == 1 {
			before, err := model.ReadLocalTotal(tx)
			if err != nil {
				return err
			}
			if _, err := model.MergeNodeTotal(tx, self[0], before, now); err != nil {
				return err
			}
		}
		total, err := model.AddLocalTotal(tx, inUp, inDown, now)
		if err != nil {
			return err
		}
		if len(self) == 1 {
			if _, err := model.MergeNodeTotal(tx, self[0], total, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func maxI64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// writeSeries 流量时序:按桶累加,同一桶内多个周期合并为一行。
func (s *Scheduler) writeSeries(isNode bool, names []string, stats []model.Stats, bucket int64, scale func(int64) int64) error {
	return s.d.DB.Transaction(func(tx *gorm.DB) error {
		// 只给库里还在的用户记时序:删掉的用户在途流量落成孤儿行,以后同名的新用户会看到前人的历史(审计 MB28)
		alive := make(map[string]bool, len(names))
		for rest := names; len(rest) > 0; {
			k := min(len(rest), nameBatch)
			var have []string
			if err := tx.Model(&model.User{}).Where("name IN ?", rest[:k]).Pluck("name", &have).Error; err != nil {
				return err
			}
			for _, n := range have {
				alive[n] = true
			}
			rest = rest[k:]
		}
		// 复制一份再按倍率改写:stats 已经原样交给 ConsumeStats 扣过计数器,就地改会把缩放后的值扣进去 ——
		// 本机倍率不是 1 时计数器就漂了(倍率 2:多扣一倍、计数器变负、用户隔一轮从在线名单消失;倍率 0.5:余量下一轮重记)
		rows := make([]model.Stats, 0, len(stats))
		type userDir struct {
			name string
			up   bool
		}
		userAt := map[userDir]int{} // 同一个用户、同一方向只留一行:普通的和走了单独倍率节点的合在一起
		for _, row := range stats {
			ratio := 0.0 // 走了单独设倍率节点的那一行自带倍率
			if row.Resource == core.StatUserX {
				name, r, valid := core.SplitUserX(row.Tag)
				if !valid {
					continue
				}
				row.Resource, row.Tag, ratio = "user", name, r
			}
			if row.Resource == "user" && !alive[row.Tag] {
				continue
			}
			row.Id = 0
			row.DateTime = bucket
			if !isNode && row.Resource == "user" {
				// 用户维度按倍率记(与用量一致);线路/上游维度保持真实流量
				if ratio > 0 {
					row.Traffic = int64(float64(row.Traffic) * ratio)
				} else {
					row.Traffic = scale(row.Traffic)
				}
			}
			if row.Resource == "user" {
				k := userDir{row.Tag, row.Direction}
				if i, ok := userAt[k]; ok {
					rows[i].Traffic += row.Traffic
					continue
				}
				userAt[k] = len(rows)
			}
			rows = append(rows, row)
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "resource"}, {Name: "tag"}, {Name: "date_time"}, {Name: "direction"}},
			DoUpdates: clause.Assignments(map[string]interface{}{"traffic": gorm.Expr("stats.traffic + excluded.traffic")}),
		}).CreateInBatches(&rows, statsBatch).Error
	})
}

// runRules 主机每 10 秒判一轮限速规则(时段 / 突发)。单独一个循环而不是挂在统计后面:
// 没有流量时统计任务会提前返回,时段规则却照样要按时生效。副机不判,只执行主机下发的状态。
func (s *Scheduler) runRules() {
	if s.d.IsNode() || s.d.Rules == nil {
		return
	}
	s.d.Rules()
}

// expireLimitStates 副机:到期的突发限速状态自己删掉并重新下发限速。正常情况主机会先删并推快照,
// 这是主机失联时的兜底,免得一条 20 分钟的限速挂到主机回来为止。
func (s *Scheduler) expireLimitStates() {
	res := s.d.DB.Where("until > 0 AND until <= ?", time.Now().Unix()).Delete(&model.LimitState{})
	if res.RowsAffected > 0 && s.d.ApplyLimits != nil {
		logger.Info("规则限速到期,已解除 ", res.RowsAffected, " 条")
		s.d.ApplyLimits()
	}
}

// expireLocal 副机:用户 / 代理到期是时间自然到的,没人保存过任何东西 —— 代理到期不改快照修订号,主机要等 600 秒的
// 重推心跳才推(审计 M022);主机失联时什么都不推(M035)。数据面不会自己重载,到期的人就一直连得上。
// 每分钟看一次已到期的集合,出现新到期的就热更新用户表,渲染层按到期时间把他们撤下。不改库、不影响主机执法
// (用户 2026-09-29 拍板:副机失联过久时按本地到期时间自己停掉过期用户)。
func (s *Scheduler) expireLocal() {
	now := time.Now().Unix()
	var users, resellers []uint
	if err := s.d.DB.Model(&model.User{}).Where("enabled = ? AND expiry > 0 AND expiry <= ?", true, now).Pluck("id", &users).Error; err != nil {
		return
	}
	if err := s.d.DB.Model(&model.Reseller{}).Where("enabled = ? AND expiry > 0 AND expiry <= ?", true, now).Pluck("id", &resellers).Error; err != nil {
		return
	}
	cur := make(map[string]bool, len(users)+len(resellers))
	fresh := false
	for _, id := range users {
		k := fmt.Sprintf("u%d", id)
		cur[k], fresh = true, fresh || !s.expired[k]
	}
	for _, id := range resellers {
		k := fmt.Sprintf("r%d", id)
		cur[k], fresh = true, fresh || !s.expired[k]
	}
	first := !s.expiredInit
	s.expired, s.expiredInit = cur, true
	// 第一轮只记下:启动时的渲染已经按到期时间撤下了他们。集合缩小(续费、主机停用后推了快照)不用重载,快照应用时已重载
	if first || !fresh || s.d.ReloadUsers == nil {
		return
	}
	logger.Info("有用户或代理到期,按本机时间撤下(", len(users), " 个用户、", len(resellers), " 个代理已到期)")
	if err := s.d.ReloadUsers(); err != nil {
		logger.Warning("到期撤下时热更新用户表失败: ", err)
	}
}

// ---- deplete / reset ----

func (s *Scheduler) runDeplete() {
	if s.d.IsNode() {
		s.expireLimitStates() // 副机不执法,只按到期时间解除规则限速
		s.expireLocal()
		return
	}
	if s.d.NodeQuota != nil { // 到期、周期重置是时间自然到的,没有流量进来也要判
		runSafely("服务器额度判定", s.d.NodeQuota)
	}
	s.depleteMu.Lock()
	defer s.depleteMu.Unlock()
	now := time.Now().Unix()
	changed := false
	// 事务里只算、只写库;不可用集合写回内存、发通知、清告警去重都等提交成功之后。以前事务里就改了内存集合、发了通知,
	// 后面一步失败回滚后,这次代理到期的变化被永久漏掉(下一轮集合相同不再重载),通知发了审计却没了(审计 MB15)
	var notes, forgets []string
	var dead map[uint]bool

	err := s.d.DB.Transaction(func(tx *gorm.DB) error {
		notes, forgets, changed = nil, nil, false
		// 1) 周期重置:到期的清零并解禁;首次开启自动重置的用户初始化下次重置时间
		var resets []model.User
		if err := tx.Where("auto_reset = ? AND reset_days > 0 AND next_reset > 0 AND next_reset < ?", true, now).Find(&resets).Error; err != nil {
			return err
		}
		for _, u := range resets {
			updates := map[string]interface{}{
				"total_up":   gorm.Expr("total_up + up"),
				"total_down": gorm.Expr("total_down + down"),
				"up":         0,
				"down":       0,
				"next_reset": model.AddDays(now, u.ResetDays), // 重置周期封顶,不会绕成负数(那样就再也不重置,或者每分钟都重置)
			}
			if err := tx.Model(&model.User{}).Where("id = ?", u.Id).Updates(updates).Error; err != nil {
				return err
			}
			// 只解禁因超量被停的;手动停用的和到期的不动(以前是一律 enabled=true,手动停的人到点就复活)
			if err := tx.Model(&model.User{}).Where("id = ? AND enabled = ? AND disabled_reason = ?", u.Id, false, model.DisabledQuota).
				Updates(map[string]interface{}{"enabled": true, "disabled_reason": ""}).Error; err != nil {
				return err
			}
			forgets = append(forgets, "quota:"+u.Name) // 新周期从零开始,再到阈值要能再提醒
			record(tx, model.ActorResetJob, "user", "reset", u.Name)
			changed = true
		}
		if err := tx.Model(&model.User{}).
			Where("auto_reset = ? AND reset_days > 0 AND next_reset = 0", true).
			Update("next_reset", gorm.Expr("? + MIN(reset_days, ?) * 86400", now, model.MaxDays)).Error; err != nil { // 乘之前封顶:溢出会存成 REAL
			return err
		}

		// 1.5) 代理:额度用尽只在代理行上打 depleted 标记(渲染与订阅据此把他名下用户整体撤下),用户行不动;
		// 到期 / 停用同样在渲染层拦。这里只负责察觉"不可用集合"的变化并触发一次重载,以及发通知。
		var resellers []model.Reseller
		if err := tx.Find(&resellers).Error; err != nil {
			return err
		}
		dead = map[uint]bool{}
		for _, rs := range resellers {
			depleted := ResellerDepleted(tx, rs)
			if depleted != rs.Depleted {
				if err := tx.Model(&model.Reseller{}).Where("id = ?", rs.Id).Update("depleted", depleted).Error; err != nil {
					return err
				}
				var n int64
				tx.Model(&model.User{}).Where("reseller_id = ?", rs.Id).Count(&n)
				if depleted {
					record(tx, model.ActorDepleteJob, "reseller", "depleted", rs.Name)
					logger.Info("代理 ", rs.Name, " 流量用尽,名下 ", n, " 个用户已从数据面撤下")
					notes = append(notes, fmt.Sprintf("⛔ <b>代理流量用尽</b>:%s(名下 %d 个用户已停止服务,补量后自动恢复)", escapeHTML(rs.Name), n))
				} else {
					record(tx, model.ActorDepleteJob, "reseller", "restored", rs.Name)
					logger.Info("代理 ", rs.Name, " 额度恢复,名下 ", n, " 个用户已恢复服务")
				}
				changed = true
			}
			if !rs.Enabled || depleted || (rs.Expiry > 0 && rs.Expiry < now) {
				dead[rs.Id] = true
			}
		}
		if s.deadInit {
			for id := range dead {
				if !s.deadResellers[id] {
					changed = true // 新变得不可用(典型是到期):数据面要撤下他的用户
					for _, rs := range resellers {
						if rs.Id == id && rs.Enabled && !rs.Depleted && rs.Expiry > 0 && rs.Expiry < now {
							record(tx, model.ActorDepleteJob, "reseller", "expired", rs.Name)
							notes = append(notes, fmt.Sprintf("⛔ <b>代理已到期</b>:%s(名下用户已停止服务)", escapeHTML(rs.Name)))
						}
					}
				}
			}
			for id := range s.deadResellers {
				if !dead[id] {
					changed = true // 续期 / 重新启用:用户要回到数据面
				}
			}
		}

		// 2) 超量 / 过期 → 禁用
		disabled, err := s.disableDepleted(tx, now)
		if err != nil {
			return err
		}
		if len(disabled) > 0 {
			notes = append(notes, disabled...)
			changed = true
		}
		return nil
	})
	if err != nil {
		logger.Warning("配额判定失败: ", err)
		return
	}
	s.deadResellers, s.deadInit = dead, true
	s.afterCommit(notes, forgets)
	if changed && s.d.ReloadUsers != nil {
		if err := s.d.ReloadUsers(); err != nil {
			logger.Warning("配额判定后热更新失败: ", err)
		}
	}
}

// afterCommit 事务提交后才发通知、清告警去重(Forget 会写库,不能在事务里调)。
func (s *Scheduler) afterCommit(notes, forgets []string) {
	if s.d.Notify != nil {
		for _, n := range notes {
			s.d.Notify(n)
		}
	}
	if s.d.Forget != nil {
		for _, k := range forgets {
			s.d.Forget(k)
		}
	}
}

// depletedCond 超量或已到期、还启用着的用户。
const depletedCond = "enabled = ? AND ((volume > 0 AND up + down >= volume) OR (expiry > 0 AND expiry < ?))"

// depleteNow 并账后的即时判定:只做「超量 / 到期 → 停用」。以前只靠每分钟一轮,统计 10 秒 + 拉账 5 秒 + 等判定
// 最长 60 秒 + 下发,超量后最长约 80 秒才断,高速下载能多用几百 MB(审计 MB10)。没有该停的人时只是一条只读查询,
// 不占写锁;周期重置、代理额度仍归每分钟那一轮。
func (s *Scheduler) depleteNow() {
	if s.d.IsNode() {
		return
	}
	// 服务器的流量额度:用量刚并进来,马上判一次(自己串行、自己记日志;放在用户的判定之前:它可能要停一台服务器)
	if s.d.NodeQuota != nil {
		runSafely("服务器额度判定", s.d.NodeQuota)
	}
	s.depleteMu.Lock()
	defer s.depleteMu.Unlock()
	now := time.Now().Unix()
	var due int64
	if err := s.d.DB.Model(&model.User{}).Where(depletedCond, true, now).Count(&due).Error; err != nil || due == 0 {
		return
	}
	var disabled []string
	err := s.d.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		disabled, err = s.disableDepleted(tx, now)
		return err
	})
	if err != nil {
		logger.Warning("超量判定失败: ", err)
		return
	}
	s.afterCommit(disabled, nil)
	if len(disabled) > 0 && s.d.ReloadUsers != nil {
		if err := s.d.ReloadUsers(); err != nil {
			logger.Warning("超量判定后热更新失败: ", err)
		}
	}
}

// disableDepleted 把超量 / 到期的用户停用并记下原因(补量 / 延期时只有这些原因会自动恢复),
// 返回每人一条的通知文案(提交后再发)。
func (s *Scheduler) disableDepleted(tx *gorm.DB, now int64) ([]string, error) {
	var depleted []model.User
	if err := tx.Where(depletedCond, true, now).Find(&depleted).Error; err != nil {
		return nil, err
	}
	notes := make([]string, 0, len(depleted))
	for _, u := range depleted {
		reason, why := model.DisabledQuota, "流量用尽"
		if u.Expiry > 0 && u.Expiry < now {
			reason, why = model.DisabledExpired, "已到期"
		}
		if err := tx.Model(&model.User{}).Where("id = ?", u.Id).
			Updates(map[string]interface{}{"enabled": false, "disabled_reason": reason}).Error; err != nil {
			return nil, err
		}
		record(tx, model.ActorDepleteJob, "user", "disable:"+reason, u.Name)
		logger.Info("用户 ", u.Name, " 已禁用(", reason, ")")
		notes = append(notes, fmt.Sprintf("⛔ <b>用户已禁用</b>:%s(%s)", escapeHTML(u.Name), why))
	}
	return notes, nil
}

// ---- cleanup ----

// runCleanup 按各自的保留天数清理:流量时序、订阅访问日志、审计日志;套餐记录固定留一年。
// 三者分开设置 —— 订阅日志以前跟着"流量记录保留"走,想把日志收到 1 天就会把流量图的历史一起删掉。
func (s *Scheduler) runCleanup() {
	now := time.Now()
	// 流量时序
	if days := s.settingInt("trafficAge", 30); days > 0 {
		cutoff := now.AddDate(0, 0, -int(days)).Unix()
		if err := s.d.DB.Where("date_time < ?", cutoff).Delete(&model.Stats{}).Error; err != nil {
			logger.Warning("清理流量时序失败: ", err)
		}
	}
	// 48 小时之前的分钟级样本并成小时桶:图表最细的 5 分钟桶只看最近 1 小时,再往前按小时够用。
	// 不并的话几百个活跃用户一个月就是上千万行,库文件和每次拉图都跟着胖
	if err := RollupStats(s.d.DB, now.Add(-48*time.Hour).Unix()); err != nil {
		logger.Warning("合并流量时序失败: ", err)
	}
	// 订阅访问日志:没设过就沿用"流量记录保留"的天数(与老版本行为一致),0 = 不自动清理
	subDays := s.settingInt("trafficAge", 30)
	if v := s.d.Setting("subLogAge"); v != "" {
		subDays = s.settingInt("subLogAge", subDays)
	}
	if subDays > 0 {
		cutoff := now.AddDate(0, 0, -int(subDays)).Unix()
		if err := s.d.DB.Where("ts < ?", cutoff).Delete(&model.SubLog{}).Error; err != nil {
			logger.Warning("清理订阅日志失败: ", err)
		}
	}
	// 订阅端口对公网开放,每个请求(含 404)记一行:再压一道总量上限,免得被刷爆磁盘
	trim(s.d.DB, &model.SubLog{}, 200000, "订阅日志")
	// 审计日志:默认 0 = 不自动清理(保持老版本行为),设了天数才按天清
	if days := s.settingInt("auditAge", 0); days > 0 {
		cutoff := now.AddDate(0, 0, -int(days)).Unix()
		if err := s.d.DB.Where("date_time < ?", cutoff).Delete(&model.Change{}).Error; err != nil {
			logger.Warning("清理审计日志失败: ", err)
		}
	}
	trim(s.d.DB, &model.Change{}, 200000, "审计日志")
	// 套餐记录(兼外部 API 的幂等键):固定保留一年,和清空审计日志无关;条数按作用域各自封顶
	cutoff := now.AddDate(0, 0, -model.PlanOpKeepDays).Unix()
	if err := s.d.DB.Where("created_at < ?", cutoff).Delete(&model.PlanOp{}).Error; err != nil {
		logger.Warning("清理套餐记录失败: ", err)
	}
	trimPlanOps(s.d.DB, model.PlanOpMaxRows)
	pruneAPIKeyLogs(s.d.DB, now)
}

// pruneAPIKeyLogs 外部 API 的调用日志:每把密钥按自己选的天数清(没选过 = 默认天数),每把最多留 APILogMaxRows 条;
// 密钥已经删掉的(删密钥时没删干净、代理被删)整份删。
func pruneAPIKeyLogs(db *gorm.DB, now time.Time) {
	var keys []model.ApiKey
	if err := db.Select("id, log_days").Find(&keys).Error; err != nil {
		logger.Warning("清理外部 API 调用日志失败: ", err)
		return
	}
	ids := make([]uint, 0, len(keys))
	for _, k := range keys {
		ids = append(ids, k.Id)
		cutoff := now.AddDate(0, 0, -model.APILogDays(k.LogDays)).Unix()
		if err := db.Where("key_id = ? AND at < ?", k.Id, cutoff).Delete(&model.ApiKeyLog{}).Error; err != nil {
			logger.Warning("清理外部 API 调用日志失败: ", err)
			return
		}
		var n int64
		db.Model(&model.ApiKeyLog{}).Where("key_id = ?", k.Id).Count(&n)
		if n > model.APILogMaxRows {
			db.Exec("DELETE FROM api_key_logs WHERE key_id = ? AND id <= (SELECT id FROM api_key_logs WHERE key_id = ? ORDER BY id DESC LIMIT 1 OFFSET ?)", k.Id, k.Id, model.APILogMaxRows)
		}
	}
	q := db.Where("key_id > 0")
	if len(ids) > 0 {
		q = q.Where("key_id NOT IN ?", ids)
	}
	if err := q.Delete(&model.ApiKeyLog{}).Error; err != nil {
		logger.Warning("清理外部 API 调用日志失败: ", err)
	}
}

// trimPlanOps 套餐记录按作用域(reseller_id:0 = 主面板,否则是那个代理)各留最新的 keep 条。
// 以前按全表裁:一个代理刷够 10 万条,主面板和别的代理一年内的记录、幂等键就被挤掉了,商城重试时又会重复加时。
func trimPlanOps(db *gorm.DB, keep int64) {
	var over []struct {
		ResellerId uint
		N          int64
	}
	if err := db.Model(&model.PlanOp{}).Select("reseller_id, COUNT(*) AS n").Group("reseller_id").
		Having("COUNT(*) > ?", keep).Scan(&over).Error; err != nil {
		logger.Warning("裁剪套餐记录失败: ", err)
		return
	}
	for _, o := range over {
		var cut uint64
		db.Model(&model.PlanOp{}).Where("reseller_id = ?", o.ResellerId).Order("id desc").Offset(int(keep)).Limit(1).Pluck("id", &cut)
		if cut == 0 {
			continue
		}
		if err := db.Where("reseller_id = ? AND id <= ?", o.ResellerId, cut).Delete(&model.PlanOp{}).Error; err != nil {
			logger.Warning("裁剪套餐记录失败: ", err)
		}
	}
}

// RollupStats 把 before 之前、不在整点上的时序行并入所在小时的桶(同键累加),再删掉原始行。
// 唯一键是 (resource, tag, date_time, direction),小时桶就是 date_time 落在整点的那一行。
func RollupStats(db *gorm.DB, before int64) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO stats (date_time, resource, tag, direction, traffic)
			SELECT date_time - date_time % 3600, resource, tag, direction, SUM(traffic) FROM stats
			WHERE date_time < ? AND date_time % 3600 <> 0 GROUP BY 1, 2, 3, 4
			ON CONFLICT(resource, tag, date_time, direction) DO UPDATE SET traffic = stats.traffic + excluded.traffic`, before).Error; err != nil {
			return err
		}
		return tx.Exec("DELETE FROM stats WHERE date_time < ? AND date_time % 3600 <> 0", before).Error
	})
}

// trim 按总量上限裁掉最旧的行(时间设置之外的兜底,免得某一类日志被刷爆磁盘)。
func trim(db *gorm.DB, tbl interface{}, keep int64, what string) {
	var n int64
	db.Model(tbl).Count(&n)
	if n <= keep {
		return
	}
	var cut uint64
	db.Model(tbl).Order("id desc").Offset(int(keep)).Limit(1).Pluck("id", &cut)
	if cut > 0 {
		if err := db.Where("id <= ?", cut).Delete(tbl).Error; err != nil {
			logger.Warning("裁剪", what, "失败: ", err)
		}
	}
}

func escapeHTML(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// record 写一条审计记录(任务发起的变更)。
func record(tx *gorm.DB, actor, key, action string, obj interface{}) {
	b, _ := json.Marshal(obj)
	tx.Create(&model.Change{DateTime: time.Now().Unix(), Actor: actor, Key: key, Action: action, Obj: b})
}
