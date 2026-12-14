// Package ha 主机容灾与「设为主机」。
//
//   - 设为主机:对某台副机执行,把主机的全部数据与主机身份(订阅地址相关的设置与证书)经现有的服务器链接加密推过去,
//     它以新纪元接手、所有副机改听它,原来的主机自动变为普通副机。计划内换主机、全新 VPS 接手、原主机回来后重新当主机,
//     都是这一种操作。
//   - 主机容灾:开启后按服务器顺序排在前面的几台副机(备用)保存加密的数据副本;主机失联(多方证据 + 时间阈值)时
//     由排第一的备用接任为主机(先确认再接任,或自动接任),之后它就是主机,可以长期担任。原主机回来后自动变为副机。
//
// 两者都靠纪元(epoch)防脑裂:任何时刻副机只听一台主机。没开过容灾、也没换过主机的集群(纪元为 0)
// 主副机的请求、推送内容、修订号都和以前一样。
package ha

import "strings"

// 设置分两类:
//   - 本机设置:每台机器自己的监听、端口、路径、域名、证书、角色、同步状态、运维参数、容灾的本机状态。
//     不进副本;接任 / 设为主机时保留新主机自己的值,只有订阅地址相关的几项随主机身份迁移(见 identity.go)。
//   - 全局设置:其余全部(业务开关、通知、外部 API 令牌、两步验证、并账纪元……),随副本复制。
//
// 两张表都要显式列出:web 包的测试扫描源码里所有读写过的设置键,每个都必须归了类,新加设置时就得想清楚它属于哪边。

// localKeys 本机设置。
var localKeys = setOf(
	// 监听、端口、路径、域名、证书
	"webListen", "webPort", "webPath", "webDomain", "webCertFile", "webKeyFile",
	"certFile", "keyFile", "certSource",
	"subListen", "subPort", "subPath", "subCertFile", "subKeyFile", "subDomain",
	"resellerListen", "resellerPort", "resellerPath", "resellerCertFile", "resellerKeyFile",
	// 本机前面挂的反向代理(各台机器各自的部署)
	"trustedProxies",
	// 本机探测值
	"publicIp", "publicIp6",
	// 角色、同步与待处理状态
	"nodeMode", "nodeToken", "agentLedgerEpoch", "agentLedgerFresh", "userReloadPending", "secureReloadPending", "subRestartPending",
	// 运维参数
	"warpPort", "logEnabled", "coreLogLevel", "backupDir", "statsPingAt",
	// WARP 看护的内存上限(各台机器内存不一样);Reality 偷自己那个回环站点的端口(每台自己挑的)
	"warpMaxMemMb", "realitySelfPort",
	// 首次安装时填的域名(启动后签一次证书就清掉)和那一轮的结果:是这台机器自己的事,带进副本的话备用机重启会去签主机的域名
	"bootAcmeDomain", "bootAcmeResult",
	// 防火墙里各台各自的:「放开系统防火墙」的记录(哪种防火墙、做了什么、备份在哪,撤销时照着还原)、
	// m-ui 在系统防火墙里加过哪些放行、命令行暂停面板规则、主机实际连过来的地址
	"fwOpened", "fwAllowed", "fwPaused", "fwPeers",
	// 页面伪装的种子:每台各自生成,伪装站各不一样(所有面板长得一样的话伪装站本身就成了指纹)
	"camoSeed",
	// 容灾的本机状态
	KeyEpoch, KeyRole, KeyMasterId, KeyMasterPub, KeySignKey, KeyVote, KeyGrant, KeyState, KeyNotify, KeyPeerKey,
	KeyDemoted, KeyBecame, KeyFreezeUntil, KeySwitch, KeyIncoming, KeyReplicaSeq, KeyStandbyList,
	KeyNotices, KeyCmd, KeyCmdResult, KeyDnsChanged, KeyDropPending, KeySelfLedger,
)

// localPrefixes 按前缀归为本机的设置:hub*(主副机同步的本机状态)、ops*(运维页)、acme*(证书签发)。
var localPrefixes = []string{"hub", "ops", "acme"}

// globalKeys 全局设置(随副本复制)。
var globalKeys = setOf(
	"timezone", "allowPrivate", "blockBT", "supportOnline",
	"upstreamTestUrl", "upstreamCheckMinutes", "upstreamCheckFailThreshold",
	"subProfileTitle", "subEncode", "subShowNotice", "subClashExt", "subClashDefaultGroups", "subClashExtGroupType", "subSingboxExt", "subAutoFormat", "subUpdates",
	"subUseUserName", "subPageEnabled", "subPageTitle", "subPageSupport", "subPageNotice", "subShareEnabled",
	"subPageBuyURL", "subPageBrand", "extRefreshMinutes",
	// 决定订阅内容的三项(节点地址用域名还是 IP、带不带"允许不安全"、订阅口限速):换主机后用户拿到的订阅要和以前一样
	"subServerAddr", "subInsecure", "subRateLimit",
	"tgEnabled", "tgToken", "tgChatId", "tgProxy", "tgApiBase", "tgBot", "tgOnLogin", "tgOnUserDisabled", "tgOnUserExpiring",
	"tgExpiringDays", "tgOnQuota", "tgQuotaPercent", "tgOnRuleLimit", "tgOnUpstream", "tgOnUpstreamFollow", "tgOnCore", "tgOnReach", "tgOnCert",
	"tgDaily", "tgDailyHour", "webhookUrl", "webhookSecret", "notifyOnce",
	"reachAuto", "reachMinutes", "reachToken", "reachSkipNodes",
	// WARP 上游改成只走 TCP 的一次性迁移做过了(上游表是全局的,接任的那台不用再做一遍)
	"warpTcpOnlyDone",
	"statsBucketSeconds", "trafficAge", "subLogAge", "auditAge",
	"resellerEnabled", "backupHour", "backupKeep", "backupTelegram",
	"totpEnabled", "totpSecret", "apiEnabled", "apiToken", "apiIpAllow", "apiIpList", "adminDefault", "sessionMaxAge", "adminLoginKeepDays",
	// 防火墙:自动拉黑(默认关)、系统防火墙开着时自动放行 m-ui 的端口(默认开,随快照发给副机)
	"fwAutoBan", "fwAutoAllow",
	// 流量奖励:开关、登记的地址、面板身份(签上报用的私钥)、提醒收起时的积分数、最近一次上报的结果、正在等到账的那笔捐赠。
	// 都跟着主机走:接任、换机之后还是同一个面板、同一个地址(累计值在 reward_counters 表里,副本同样带着)
	"rewardEnabled", "rewardAddress", "rewardBoundAt", "rewardKey", "rewardRemind", "rewardLast", "rewardDonation",
	// 页面伪装:开关、样式、要不要也放在 80 / 443(随主机同步;种子是本机的)
	"camoEnabled", "camoTemplate", "camoPorts", "camoRedirect",
	// 概览里关掉的提醒类别(用户 N14):管理员的偏好,接任后的新主机照旧
	"attnMute",
	// 界面:简洁模式、侧栏里隐藏的栏目(用户 11-21)、跳过了「开始使用」(用户 11-23):同样是管理员的偏好
	"uiConcise", "uiNavHidden", "guideSkipped",
	// 容灾的全局设置
	KeyMode, KeyStandbys, KeyReplicaMinutes, KeyConfirmMinutes, KeyAutoMinutes, KeyRankStepMinutes,
	KeyWitness, KeyClusterKey, KeyPauseUntil, KeyDnsToken, KeyDnsNames, KeyAllowPlain, KeyTakeSub, KeyDnsProvider,
	// 失联的原主机:设为主机之后新主机也得记得它,它回来时才会自动变为副机
	KeyFormer,
)

// globalPrefixes 按前缀归为全局的设置:主机记下的各副机账本纪元、钉住的备用公钥。
var globalPrefixes = []string{"ledgerEpoch:", KeyPubPrefix}

// IsLocal 这个设置是不是本机的(不进副本)。
func IsLocal(key string) bool {
	if localKeys[key] {
		return true
	}
	for _, p := range localPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// IsGlobal 这个设置是不是显式归为全局的。
func IsGlobal(key string) bool {
	if globalKeys[key] {
		return true
	}
	for _, p := range globalPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// Classified 归了类没有(测试用)。
func Classified(key string) bool { return IsLocal(key) || IsGlobal(key) }

// Hidden 设置接口不发给浏览器的容灾键:一律按 ha 前缀隐藏(里面有签名私钥、集群密钥、Cloudflare 令牌……),
// 容灾页走专用接口。
func Hidden(key string) bool { return strings.HasPrefix(key, "ha") }

func setOf(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// 容灾设置键。
const (
	// 全局(随副本复制)
	KeyMode            = "haMode"            // off | confirm(先确认再接任)| auto(自动接任)
	KeyStandbys        = "haStandbys"        // 备用台数 1–3,默认 2
	KeyReplicaMinutes  = "haReplicaMinutes"  // 定时副本间隔,默认 5
	KeyConfirmMinutes  = "haConfirmMinutes"  // 先确认再接任:失联多久发确认提示,默认 3
	KeyAutoMinutes     = "haAutoMinutes"     // 自动接任:失联多久接任,默认 10
	KeyRankStepMinutes = "haRankStepMinutes" // 备用 2 比备用 1 多等多久,默认 3
	KeyWitness         = "haWitness"         // 境外测点见证(Globalping),默认开
	KeyClusterKey      = "haClusterKey"      // 副机之间互相确认与投票的 HMAC 密钥
	KeyPauseUntil      = "haPauseUntil"      // 暂停接任到何时(unix 秒)
	KeyPubPrefix       = "haPub:"            // 钉住的备用公钥(haPub:<服务器 id>)
	KeyDnsToken        = "haDnsToken"        // Cloudflare 令牌(Zone.DNS:Edit),主机变更后自动改 DNS;不复用签证书的令牌
	KeyDnsNames        = "haDnsNames"        // 要跟着主机走的域名,逗号分隔
	KeyAllowPlain      = "haAllowPlain"      // 允许明文 http 链接的副机当备用(默认关)
	KeyTakeSub         = "haTakeSub"         // 接任时也接管订阅(订阅域名、端口、路径、证书,并改解析);空 = 老设置:配了 DNS 就算开
	KeyDnsProvider     = "haDnsProvider"     // 改解析用哪家:cloudflare(默认)| aliyun | dnspod(见 dnsapi 包)
	KeyFormer          = "haFormer"          // 失联的原主机,等它回来自动变为副机(全局:设为主机后新主机照样认得它)

	// 本机
	KeyEpoch       = "haEpoch"       // 本机纪元;0 = 没开过容灾、没换过主机
	KeyRole        = "haRole"        // "" | promoting(接任 / 设为主机进行中)| demoted(原主机回来后自动变成的副机,等新主机来接)
	KeyMasterId    = "haMasterId"    // 副机:当前纪元主机的服务器 id
	KeyMasterPub   = "haMasterPub"   // 副机:当前纪元主机的签名公钥
	KeySignKey     = "haSignKey"     // 主机:签名私钥
	KeyVote        = "haVote"        // 副机:本机投过的票
	KeyGrant       = "haGrant"       // 副机:设为主机时收到的交接标记
	KeyState       = "haState"       // 副机:最近一次收到的容灾状态
	KeyNotify      = "haNotify"      // 备用:加密的通知块(Telegram / Webhook 设置)
	KeyPeerKey     = "haPeerKey"     // 副机:从容灾状态里收到的集群密钥
	KeyDemoted     = "haDemoted"     // 原主机:什么时候、因为谁接任变成了副机
	KeyBecame      = "haBecame"      // 主机:本机怎么成为主机的(接任 / 设为主机)、原主机是谁
	KeyFreezeUntil = "haFreezeUntil" // 主机:设为主机进行中,写操作暂停到何时
	KeySwitch      = "haSwitch"      // 主机 / 已变为副机的原主机:设为主机的进度与结果
	KeyIncoming    = "haIncoming"    // 被设为主机的副机:收到的数据暂存到哪一步
	KeyReplicaSeq  = "haReplicaSeq"  // 主机:最近一份副本的序号(只增)
	KeyStandbyList = "haStandbyList" // 主机:上次算出的备用名单(刚启动、状态还没拉齐时先用它)
	KeyNotices     = "haNotices"     // 面板顶部的一次性提示
	KeyCmd         = "haCmd"         // 命令行交给运行中的服务的请求
	KeyCmdResult   = "haCmdResult"   // 上面请求的结果
	KeyDnsChanged  = "haDnsChanged"  // 最近一次自动改 DNS 的记录(原值、新值)
	KeyDropPending = "haDropPending" // 主机:停用 / 删除的副机还没确认删掉副本(连同地址、令牌,副本循环每轮重试)
	KeySelfLedger  = "haSelfLedger"  // 主机:设为主机交接途中本机流量另记的那本账的纪元(就是 model.SelfLedgerKey)
)

// 角色(haRole)。
const (
	RolePromoting = "promoting"
	RoleDemoted   = "demoted"
)

// 模式。
const (
	ModeOff     = "off"
	ModeConfirm = "confirm"
	ModeAuto    = "auto"
)

// MinVersion 认得纪元与容灾接口的最低版本:低于它的副机不能当备用、不能被设为主机,也不计入"原主机变为副机"的判定。
const MinVersion = "0.7.17"
