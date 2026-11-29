// Package brand 统一放置项目标识与联系方式:logo(轻量 SVG)、作者 Telegram、打赏地址。
// 面板、订阅落地页、"建议 / 支持"页都从这里取,改一处即可全站生效。
package brand

import (
	_ "embed"
	"encoding/base64"
	"net/http"
)

//go:embed logo.svg
var SVG []byte

// DataURI 内联形式,给无法引用静态文件的页面(订阅落地页)做标签图标。
var DataURI = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(SVG)

const (
	Name     = "m-ui"
	Telegram = "yangweii"                           // 作者 Telegram 用户名(不含 @)
	Tron     = "TDoUMF4nF244o5GZvBBwX5t9axvnSoP1Cm" // 打赏地址:TRON(TRX / USDT-TRC20)
	RepoPath = "Maoyangui/m-ui"                     // GitHub 仓库 owner/name;换仓库改这里(deploy/install.sh 的 REPO 与 go.mod 模块路径另改)
	Repo     = "https://github.com/" + RepoPath
	Site     = "https://maoyangui.github.io/m-ui/" // 文档 / 介绍站(GitHub Pages)
	// HelpURL 帮助说明站(仓库里的 help-site/,部署在 Cloudflare Pages):面板的「帮助说明」打开它。
	// 换地址时前端 web/assets/js/app.js 的 HELP_BASE、web/assets/index.html 里两个初始链接一起改(测试会核对)。
	HelpURL = "https://help.godusevpn.org/"
	// DonateTopic 功德箱留名用的 ntfy 主题(公开的,只有点"留名"时才发;到账与否由 deploy/donors 核对)
	DonateTopic = "m-ui-gongde-c7e2d14f"
	// PingURL 统计运行中的面板数:每天下载一次这个空文件,GitHub 的下载计数涨多少就是多少台(见 runner/ping.go)
	PingURL = Repo + "/releases/download/stats/ping"
	// RewardAPI 流量奖励的登记服务(deploy/reward):登记了地址的面板向它上报累计流量、提交留名捐赠时也找它。
	// 没登记地址的面板不碰它,只读本仓库 rewards 分支上的公开账本(见 runner/reward.go)。
	RewardAPI = "https://reward.godusevpn.org/v1"
	// SubscriptionURL godusevpn 节点订阅(流量奖励的奖池来自它的订单;活动页里写明并链过去)
	SubscriptionURL = "https://godusevpn.org/subscription/"
)

// TelegramURL 点击即可打开对话。
const TelegramURL = "https://t.me/" + Telegram

// TelegramGroup 交流群(公开群的用户名,不含 @);TelegramGroupURL 点击即可打开群聊。
const (
	TelegramGroup    = "godusevpncn"
	TelegramGroupURL = "https://t.me/" + TelegramGroup
)

// ServeLogo 输出 logo.svg,允许浏览器缓存一天。
func ServeLogo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(SVG)
}
