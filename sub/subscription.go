package sub

import (
	"encoding/base64"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/Maoyangui/m-ui/brand"
	"github.com/Maoyangui/m-ui/database/model"
)

// Options 控制订阅输出(来自设置)。
type Options struct {
	ProfileTitle string // Profile-Title 头
	UpdateHours  int    // Profile-Update-Interval
	Encode       bool   // link 订阅是否 base64
	ShowNotice   bool   // 是否注入流量提示节点
	ClashTmpl    string // 自定义 clash 模板,空=内置
	// ClashDefaultGroups Clash 订阅是否生成默认 Proxy/Auto 策略组(设置 subClashDefaultGroups,默认开)。
	// 关掉后模板要自己写策略组与规则;模板还引用着它们时被引用的组仍会生成(见 defaultGroups)。
	ClashDefaultGroups bool
	// ClashExtGroupType 外部订阅生成的 Clash 策略组类型(设置 subClashExtGroupType):
	// "" / "select" 手动选择(默认)、"fallback" 断线自动切换、"url-test" 定时测速选最快。
	ClashExtGroupType string
	SingBoxTmpl        string  // 自定义 sing-box 模板,空=内置
	LegacyClash        bool    // 客户端是老内核 Clash:它不认识的协议不发(见 format.go)
	Entries            []Entry // 对外入口(单入口即一条)
	// Insecure 为 true 时链接带 insecure=1、clash 带 skip-cert-verify:
	// 服务端用自签证书(纯 IP 无域名)时客户端必须允许不安全才能连上。
	Insecure bool
	// External 分配给该用户的外部节点(分享链接 / 外部订阅解析结果),追加在本站节点之后。
	External []ExtItem
	// TZ 面板时区名(设置 timezone),落地页的日期按它显示。
	TZ string
	// Share 是否允许用户在订阅页自助生成临时共享地址(设置 subShareEnabled)。
	Share bool
	// LineNodes 用户在各线路上被收窄到的服务器(线路 id → 服务器 id 集合);没写的线路 = 全部服务器。
	LineNodes map[uint]map[uint]bool
	// LineHides 用户在各线路上不要的节点(见 model.UserLineHide);没写的线路 = 都要。
	LineHides LineHides
	// BuyURL 「选购 / 续费」地址,已按 buyURL(rs) 解析过(代理填了用代理的,否则用主面板的)。
	// 非空时随订阅发一个 Profile-Web-Page-Url 头,客户端就能在订阅卡片上摆一个续费入口。
	BuyURL string
	// Download 是浏览器在下载订阅(地址里写明了 ?format=,或者订阅页关着):文件名带上格式的后缀(.yaml / .json / .txt),
	// 不然存下来的文件没有扩展名,有的还被下载器起成「3.bin」。只给浏览器:Clash 系客户端拿这个文件名当配置名,
	// 带了后缀客户端里就显示成「名字.yaml」。
	Download bool
	// Shared 这是临时共享地址(借用者拉的)。借用者那一份里不能有任何看得出本人是谁的东西:m-ui 默认拿用户名当订阅地址,
	// 知道用户名就能拿到本人的永久订阅和凭据。标题不回落到本人的备注 / 用户名,用量头只给到期时间(审计 MB23)。
	Shared bool
}

// ExtItem 是一组外部节点。
type ExtItem struct {
	Name  string
	Links []string
	Clash []map[string]interface{}
	// NoGroup 这一组在 Clash 里不单独成组(分享链接,或用户的分配上关了「单独成组」);节点照常追加进 Proxy / Auto。
	NoGroup bool
}

// Result 是一份渲染好的订阅响应。
type Result struct {
	Body    string
	Headers map[string]string
}

// BuildLinkSub 生成分享链接订阅(可选 base64)。
func BuildLinkSub(user model.User, lines []model.Line, opt Options) Result {
	var out []string
	if opt.ShowNotice {
		out = append(out, noticeLinkURI(user))
	}
	out = append(out, GenerateLinksFor(user, lines, opt.Entries, opt.LineNodes, opt.LineHides)...)
	for _, e := range opt.External {
		out = append(out, e.Links...)
	}
	body := strings.Join(out, "\n")
	if opt.Encode {
		body = base64.StdEncoding.EncodeToString([]byte(body))
	}
	return Result{Body: body, Headers: headers(user, opt, "text/plain; charset=utf-8", ".txt")}
}

// BuildClashSub 生成 clash 订阅。
func BuildClashSub(user model.User, lines []model.Line, opt Options) (Result, error) {
	notice := ""
	if opt.ShowNotice {
		notice = noticeText(user)
	}
	external := opt.External
	if opt.LegacyClash {
		lines, external = legacyClashOnly(lines, external)
	}
	body, err := buildClash(user, lines, opt.Entries, opt.ClashTmpl, notice, external, opt.LineNodes, opt.ClashDefaultGroups, opt.ClashExtGroupType, opt.LineHides)
	if err != nil {
		return Result{}, err
	}
	return Result{Body: body, Headers: headers(user, opt, "text/yaml; charset=utf-8", ".yaml")}, nil
}

// headers 组装订阅响应头(流量信息 + 更新周期 + 标题)。
//
// 标题里有中文时不能原样塞进 HTTP 头:头只能放 ASCII,客户端要么丢掉要么显示乱码
// (Shadowrocket 会回退成域名、Clash Verge 回退成用户名、nextin 用首个节点名)。
// 通行做法是 Profile-Title: base64:<UTF-8 的 base64>;再补一个 RFC 5987 的
// Content-Disposition 文件名,Clash 系客户端优先用它当配置名。
// SubTitle 是客户端里该显示的订阅名:订阅标题 → 备注 → 用户名。
// 响应头与落地页的一键导入都用它,免得两处叫法不一样。
func SubTitle(user model.User, opt Options) string {
	title := opt.ProfileTitle
	if opt.Shared {
		return pick(title, brand.Name) // 共享地址:不回落到本人的备注 / 用户名
	}
	if title == "" {
		title = user.Remark
	}
	if title == "" {
		title = user.Name
	}
	return title
}

func headers(user model.User, opt Options, contentType, ext string) map[string]string {
	title := SubTitle(user, opt)
	userinfo, fallback := fmt.Sprintf("upload=%d; download=%d; total=%d; expire=%d", user.Up, user.Down, user.Volume, user.Expiry), user.Name
	if opt.Shared { // 借用者看不到本人用量;到期时间留着,好知道节点什么时候停
		userinfo, fallback = fmt.Sprintf("expire=%d", user.Expiry), "shared"
	}
	h := map[string]string{
		"Content-Type":            contentType,
		"Subscription-Userinfo":   userinfo,
		"Profile-Update-Interval": fmt.Sprintf("%d", opt.UpdateHours),
		"Profile-Title":           encodeTitle(title),
		"Content-Disposition":     contentDisposition(title, fallback, downloadExt(opt, ext)),
	}
	// 「选购 / 续费」地址。Profile-Web-Page-Url 是 Clash 系客户端已有的约定头,
	// 佛跳墙拿它在订阅卡片上摆续费按钮,别的客户端会显示成「订阅主页」。
	// 值在 buyURL() 里已经限死 http(s);这里再挡一次控制字符,免得设置里粘进换行把响应头劈开。
	if u := headerSafe(opt.BuyURL); u != "" {
		h["Profile-Web-Page-Url"] = u
	}
	return h
}

// headerSafe 头里不能出现 CR / LF 之类的控制字符,有就整条不发。
func headerSafe(v string) string {
	v = strings.TrimSpace(v)
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return v
}

// encodeTitle 纯 ASCII 原样发,含非 ASCII 用 base64: 前缀。
func encodeTitle(title string) string {
	if isASCII(title) {
		return title
	}
	return "base64:" + base64.StdEncoding.EncodeToString([]byte(title))
}

// downloadExt 文件名要带的后缀:只有浏览器下载时才带(见 Options.Download)。
func downloadExt(opt Options, ext string) string {
	if !opt.Download {
		return ""
	}
	return ext
}

// contentDisposition 客户端(Shadowrocket、Clash Verge 等)拿这个头给订阅命名,浏览器下载时拿它当文件名。
// ext 是浏览器下载时追加的后缀(.yaml / .json / .txt,见 downloadExt);客户端拉订阅时为空,订阅名照旧不带后缀。
//
// 关键:标题含中文时**只发 filename*,不要再给 ASCII 的 filename=**。
// 有些客户端只认它遇到的第一个 filename=,会把那个回退名当订阅名
// (于是显示成用户名或 "subscription"),UTF-8 那份直接被忽略。
func contentDisposition(title, fallback, ext string) string {
	name := strings.TrimSpace(title)
	if name == "" {
		name = strings.TrimSpace(fallback)
	}
	if name == "" {
		name = "subscription"
	}
	// 名字本身已带同后缀时不再追加,免得变成 ces.yaml.yaml。
	if ext != "" && !strings.HasSuffix(name, ext) {
		name += ext
	}
	if isASCII(name) {
		return fmt.Sprintf("attachment;filename=%q", strings.Map(func(r rune) rune {
			if r == 34 || r == 92 || r < 32 {
				return -1
			}
			return r
		}, name))
	}
	// 分号后不留空格:有客户端按 ";" 切分后不去空格,匹配不到 " filename*=",
	// 于是回退成域名或用户名(Shadowrocket、Clash Verge 都踩这个)
	return "attachment;filename*=UTF-8''" + url.PathEscape(name)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 || s[i] < 32 {
			return false
		}
	}
	return true
}

// noticeText 生成流量提示节点名:00-勿选-流量:<已用>/<总量> 重置:<天>天
func noticeText(user model.User) string {
	used := formatGB(user.Up + user.Down)
	total := "不限GB"
	if user.Volume > 0 {
		total = formatGB(user.Volume) + "GB"
	}
	reset := "--天"
	if user.NextReset > 0 {
		left := user.NextReset - time.Now().Unix()
		days := int64(0)
		if left > 0 {
			days = int64(math.Ceil(float64(left) / 86400))
		}
		reset = fmt.Sprintf("%d天", days)
	}
	return fmt.Sprintf("00-勿选-流量:%s/%s 重置:%s", used, total, reset)
}

func formatGB(n int64) string {
	if n < 0 {
		n = 0
	}
	return fmt.Sprintf("%.1f", float64(n)/(1024*1024*1024))
}

// noticeLinkURI 把提示节点表示为一个 ss 占位链接(备注为提示文本)。
func noticeLinkURI(user model.User) string {
	name := noticeText(user)
	userinfo := base64.RawURLEncoding.EncodeToString([]byte("aes-128-gcm:dummy"))
	return fmt.Sprintf("ss://%s@127.0.0.1:1#%s", userinfo, url.QueryEscape(name))
}
