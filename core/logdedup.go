package core

import (
	"regexp"
	"strconv"
	"time"

	"github.com/sagernet/sing-box/log"
)

// 数据面的告警 / 错误日志里,同一句话短时间内反复出现的只记前几条,其余的数个数,一分钟后补一行「还有 N 次」。
//
// 为什么:有些错误是「每条连接一行」的 —— 线路走 WARP 上游时用户的每一条 UDP 都被拒一次、记一行
// (实机 20 条 UDP / 秒 → 面板自己的 journald 一分钟 1200 行);上游挂了、端口被扫的时候也一样。日志量跟着流量走,
// 硬盘和 journald 被同一句话填满,真正要看的反而被冲掉。前几条已经说明了是什么事,后面的只要知道次数。
// 只管 warn / error:info / debug 是管理员特意调出来看每条连接的,不动。
//
// 「同一句话」:去掉每条连接都不一样的部分(连接编号和耗时、来源端口)之后相同。来源 IP 不去掉 ——
// 不同地址的握手失败各算各的,排查扫描的时候还看得出是谁。

const (
	logDedupWindow = time.Minute
	logDedupKeep   = 3   // 每个窗口里同一句话记前几条
	logDedupMaxKey = 512 // 记着的句子上限(超了就整表清掉重新来,宁可多记几条)
)

var (
	logConnID = regexp.MustCompile(`\[\d+ [0-9.]+m?s\] ?`)                                // [1386828820 29ms]
	logIPPort = regexp.MustCompile(`(\d{1,3}(?:\.\d{1,3}){3}|\[[0-9a-fA-F:]+\]):\d{1,5}`) // 1.2.3.4:5678、[2001:db8::1]:5678 → 去掉端口
)

type dedupEntry struct {
	first time.Time
	n     int
	level log.Level
	tag   string
	msg   string // 最近一条的原文(汇总那一行带着它)
}

type logDedup struct {
	seen map[string]*dedupEntry
	emit func(level log.Level, tag, msg string) // 补「还有 N 次」那一行用;nil = emitLog(测试里换掉)
}

func (d *logDedup) out(e *dedupEntry) {
	if d.emit != nil {
		d.emit(e.level, e.tag, summaryLine(e))
		return
	}
	emitLog(e.level, e.tag, summaryLine(e))
}

func dedupKey(level log.Level, tag, msg string) string {
	msg = logConnID.ReplaceAllString(msg, "")
	msg = logIPPort.ReplaceAllString(msg, "$1")
	return strconv.Itoa(int(level)) + "|" + tag + "|" + msg
}

// add 来了一条:返回要不要照常记。now 由调用方给(测试里走假时间)。
func (d *logDedup) add(now time.Time, level log.Level, tag, msg string) bool {
	if level != log.LevelWarn && level != log.LevelError {
		return true
	}
	if d.seen == nil {
		d.seen = map[string]*dedupEntry{}
	}
	key := dedupKey(level, tag, msg)
	e, ok := d.seen[key]
	if !ok || now.Sub(e.first) >= logDedupWindow {
		if ok && e.n > logDedupKeep {
			d.out(e) // 上一个窗口里省掉的,换窗口时补一行
		}
		if !ok && len(d.seen) >= logDedupMaxKey {
			d.flush(now.Add(logDedupWindow)) // 句子太多:把欠着的汇总都补上,清表
		}
		d.seen[key] = &dedupEntry{first: now, n: 1, level: level, tag: tag, msg: msg}
		return true
	}
	e.n++
	e.msg = msg
	return e.n <= logDedupKeep
}

// flush 把到了一分钟的句子里省掉的次数补记一行,并忘掉它们。日志空闲时由写日志的那个循环定时调。
func (d *logDedup) flush(now time.Time) {
	for k, e := range d.seen {
		if now.Sub(e.first) < logDedupWindow {
			continue
		}
		if e.n > logDedupKeep {
			d.out(e)
		}
		delete(d.seen, k)
	}
}

func summaryLine(e *dedupEntry) string {
	return "(同样的日志过去一分钟还有 " + strconv.Itoa(e.n-logDedupKeep) + " 条,已省略)" + e.msg
}
