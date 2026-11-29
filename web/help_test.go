package web

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/Maoyangui/m-ui/brand"
)

// 帮助说明页(仓库的 help-site/,部署在帮助站)放的是写给新手的使用说明,界面上的名字必须和面板一字不差:
// 正文里每个界面名都写成 <b data-k="i18n 键">文字</b>,这里逐个对照 i18n.js 里同语言的原文;
// 只在待合并功能里才有的键要放在 data-pending 范围内(键还不存在时跳过,合并后自动参与核对)。
// data-lit 标的是界面里写死、不走 i18n 的文字(如快速添加的预设名),要在指定的前端文件里原样出现。
func TestHelpPageUINamesMatchI18n(t *testing.T) {
	dicts := helpI18n(t)
	for _, lang := range []string{"zh", "en"} {
		doc := helpDoc(t, lang)
		checked, pending := 0, 0
		helpWalk(doc, nil, func(n *html.Node, anc []*html.Node) {
			if key, ok := attrOf(n, "data-k"); ok {
				text := nodeText(n)
				want, found := dicts[lang][key]
				switch {
				case !found && helpPending(n, anc):
					pending++
				case !found:
					t.Errorf("%s.html:界面名「%s」对应的键 %s 在 i18n.js 里没有", lang, text, key)
				case text != want:
					t.Errorf("%s.html:键 %s 写成了「%s」,界面上是「%s」", lang, key, text, want)
				default:
					checked++
				}
			}
			if src, ok := attrOf(n, "data-lit"); ok {
				b, err := fs.ReadFile(assets, "assets/"+src)
				if err != nil {
					t.Errorf("%s.html:data-lit 指向的 %s 读不到:%v", lang, src, err)
				} else if !bytes.Contains(b, []byte(nodeText(n))) {
					t.Errorf("%s.html:「%s」不在 %s 里", lang, nodeText(n), src)
				}
			}
		})
		if checked < 300 {
			t.Errorf("%s.html 只核对到 %d 个界面名,解析可能出了问题", lang, checked)
		}
		t.Logf("%s.html:核对 %d 个界面名,%d 个属于待合并功能、键还不存在", lang, checked, pending)
	}
}

// 页内链接都有落点;管理员视图和代理视图(?view=reseller)里看得见的链接都不能指向这个视图里藏起来的内容;
// 中英两份的章节 id、顺序与视图归属完全一致(切换语言时停在同一节);不加载任何外部资源。
func TestHelpPageStructure(t *testing.T) {
	var outline [2][]string
	for i, lang := range []string{"zh", "en"} {
		doc := helpDoc(t, lang)
		ids := map[string][]*html.Node{} // id → 祖先链(含自己)
		type link struct {
			href  string
			chain []*html.Node
		}
		var links []link
		helpWalk(doc, nil, func(n *html.Node, anc []*html.Node) {
			chain := append(append([]*html.Node{}, anc...), n)
			if id, ok := attrOf(n, "id"); ok {
				if _, dup := ids[id]; dup {
					t.Errorf("%s.html:id %s 重复", lang, id)
				}
				ids[id] = chain
			}
			if href, ok := attrOf(n, "href"); ok && strings.HasPrefix(href, "#") && href != "#top" {
				links = append(links, link{href, chain})
			}
			if cls, _ := attrOf(n, "class"); n.Data == "section" && (cls == "chap" || cls == "sec") {
				id, _ := attrOf(n, "id")
				if id == "" {
					t.Errorf("%s.html:有章节没有 id", lang)
				}
				scope, _ := attrOf(n, "data-scope")
				outline[i] = append(outline[i], id+":"+scope)
			}
			for _, a := range []string{"src", "href"} {
				v, _ := attrOf(n, a)
				if (n.Data == "script" || n.Data == "link" || n.Data == "img") && helpExternal.MatchString(v) {
					t.Errorf("%s.html 加载了外部资源:%s", lang, v)
				}
			}
		})
		for _, l := range links {
			target, ok := ids[strings.TrimPrefix(l.href, "#")]
			if !ok {
				t.Errorf("%s.html:链接 %s 没有落点", lang, l.href)
				continue
			}
			for _, view := range []string{"admin", "reseller"} {
				if helpVisible(l.chain, view) && !helpVisible(target, view) {
					t.Errorf("%s.html:%s 视图里链接 %s 指向看不见的内容", lang, view, l.href)
				}
			}
		}
	}
	if strings.Join(outline[0], ",") != strings.Join(outline[1], ",") {
		t.Errorf("中英两份帮助的章节不一致\nzh: %v\nen: %v", outline[0], outline[1])
	}
	if len(outline[0]) < 60 {
		t.Errorf("章节太少(%d),解析可能出了问题", len(outline[0]))
	}
	for _, f := range []string{"help.css", "help.js"} {
		b, err := os.ReadFile(filepath.Join("..", "help-site", f))
		if err != nil {
			t.Fatal(err)
		}
		if regexp.MustCompile(`(?i)(url\(\s*['"]?(https?:)?//|@import|fetch\(|XMLHttpRequest)`).Match(b) {
			t.Errorf("%s 不能请求外部资源或网络", f)
		}
	}
}

// 面板右上角的"帮助说明"按页面定位到章节(app.js 的 HELP_ANCHOR / HELP_ANCHOR_RESELLER):
// 每个落点在两份帮助里都要有,代理面板的落点还要在代理视图里看得见。
func TestHelpAnchorsFromPanel(t *testing.T) {
	js, err := fs.ReadFile(assets, "assets/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, view string }{{"HELP_ANCHOR", "admin"}, {"HELP_ANCHOR_RESELLER", "reseller"}} {
		m := regexp.MustCompile(`const ` + c.name + ` = \{([^}]*)\}`).FindSubmatch(js)
		if m == nil {
			t.Fatalf("app.js 里找不到 %s", c.name)
		}
		pairs := regexp.MustCompile(`(\w+): '([\w-]+)'`).FindAllSubmatch(m[1], -1)
		if len(pairs) < 4 {
			t.Fatalf("%s 解析出的页面太少", c.name)
		}
		for _, lang := range []string{"zh", "en"} {
			doc := helpDoc(t, lang)
			chains := map[string][]*html.Node{}
			helpWalk(doc, nil, func(n *html.Node, anc []*html.Node) {
				if id, ok := attrOf(n, "id"); ok {
					chains[id] = append(append([]*html.Node{}, anc...), n)
				}
			})
			for _, p := range pairs {
				chain, ok := chains[string(p[2])]
				if !ok {
					t.Errorf("%s.html 没有 %s 页对应的章节 #%s", lang, p[1], p[2])
				} else if !helpVisible(chain, c.view) {
					t.Errorf("%s.html:%s 页的落点 #%s 在%s视图里看不见", lang, p[1], p[2], c.view)
				}
			}
		}
	}
	if !strings.Contains(string(js), "'help.btn'") {
		t.Error("app.js 没用 help.btn 文案")
	}
}

// 代理面板的登录页还没有 status,只能靠接口的 401 认出自己是代理面板(「帮助说明」要打开代理视图,见
// web/jstest/helplink.test.mjs):代理面板的 401 带 scope=reseller,不论是没带会话还是会话无效;主面板的 401 不带。
func TestUnauthorizedTellsResellerPanel(t *testing.T) {
	s := &Server{sessions: map[string]session{}}
	ok := func(w http.ResponseWriter, r *http.Request) { t.Fatal("没登录不该放行") }
	call := func(h http.HandlerFunc, cookie *http.Cookie) map[string]interface{} {
		r := httptest.NewRequest(http.MethodGet, "http://x/app/api/status", nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("应 401,得 %d", w.Code)
		}
		var body map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	for _, c := range []*http.Cookie{nil, {Name: resellerCookie, Value: "no-such-session"}} {
		if b := call(s.rauth(ok), c); b["scope"] != "reseller" || b["error"] == nil || b["error"] == "" {
			t.Fatalf("代理面板的 401 要带 scope=reseller 和错误文字,得 %v", b)
		}
	}
	if b := call(s.auth(ok), nil); b["scope"] != nil {
		t.Fatalf("主面板的 401 不该带 scope,得 %v", b)
	}
	// 「未登录」的 401 每次都明说是不是自签证书(这里走的是 http:false);登录页靠「带没带这一项」区分登录失败的 401
	if b := call(s.auth(ok), nil); b["selfSigned"] != false {
		t.Fatalf("主面板的 401 要带 selfSigned(布尔),得 %v", b)
	}
}

// 帮助页 0.8.3 起不随面板内嵌:源文件在仓库的 help-site/(部署到 brand.HelpURL)。面板里不再有 help/ 目录;
// 面板路径下的老地址跳到帮助站(书签不至于 404),只跳到固定的那个站点,不是谁给个参数就往哪跳;
// 前端的 HELP_BASE、登录页和右上角两个初始链接都和 brand.HelpURL 一致;帮助站自带的图标就是面板的图标。
func TestHelpMovedToHelpSite(t *testing.T) {
	if _, err := fs.Stat(assets, "assets/help"); err == nil {
		t.Fatal("面板里不该再内嵌 help/ 目录(帮助页在 help-site/)")
	}
	for _, name := range []string{"zh.html", "en.html", "index.html", "help.css", "help.js", "support.js", "logo.svg", "_headers"} {
		if _, err := os.Stat(filepath.Join("..", "help-site", name)); err != nil {
			t.Errorf("help-site/%s 不在: %v", name, err)
		}
	}
	h := helpRedirect("/app/help/")
	to := func(target string) string {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusFound {
			t.Fatalf("%s 应 302,得 %d", target, w.Code)
		}
		return w.Header().Get("Location")
	}
	for target, want := range map[string]string{
		"/app/help/zh.html":                              brand.HelpURL + "zh.html",
		"/app/help/en.html?view=reseller":                brand.HelpURL + "en.html?view=reseller",
		"/app/help/":                                     brand.HelpURL,
		"/app/help/index.html?lang=en":                   brand.HelpURL + "?lang=en",
		"/app/help/help.css":                             brand.HelpURL,
		"/app/help/..%2f..%2fetc":                        brand.HelpURL,
		"/app/help/zh.html?x=" + strings.Repeat("a", 80): brand.HelpURL + "zh.html",
	} {
		if got := to(target); got != want {
			t.Errorf("%s → %s,应为 %s", target, got, want)
		}
		if got := to(target); !strings.HasPrefix(got, brand.HelpURL) {
			t.Errorf("%s 跳到了帮助站之外: %s", target, got)
		}
	}
	js, err := fs.ReadFile(assets, "assets/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(js, []byte("export const HELP_BASE = '"+brand.HelpURL+"';")) {
		t.Errorf("app.js 的 HELP_BASE 要和 brand.HelpURL(%s)一致", brand.HelpURL)
	}
	index, err := fs.ReadFile(assets, "assets/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(index, []byte(`href="`+brand.HelpURL+`zh.html" target="_blank" rel="noopener"`)); n != 2 {
		t.Errorf("index.html 里登录页和右上角两个帮助链接的初始地址要指向帮助站,找到 %d 个", n)
	}
	if bytes.Contains(index, []byte(`href="help/`)) {
		t.Error("index.html 里还有指向内嵌帮助页的相对链接")
	}
	logo, err := os.ReadFile(filepath.Join("..", "help-site", "logo.svg"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(logo, []byte("\r\n"), []byte("\n")), bytes.ReplaceAll(brand.SVG, []byte("\r\n"), []byte("\n"))) {
		t.Error("help-site/logo.svg 要和 brand/logo.svg 是同一个图标")
	}
	for _, lang := range []string{"zh", "en"} {
		b, err := os.ReadFile(filepath.Join("..", "help-site", lang+".html"))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(`"../`)) {
			t.Errorf("help-site/%s.html 里还有指向面板目录的相对地址(../)", lang)
		}
		if !bytes.Contains(b, []byte(`<script src="support.js" defer></script>`)) {
			t.Errorf("help-site/%s.html 没有带上客服入口的脚本", lang)
		}
	}
}

// ---- 小工具 ----

var helpExternal = regexp.MustCompile(`^(?i)(https?:)?//`)

func helpDoc(t *testing.T, lang string) *html.Node {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "help-site", lang+".html"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// helpWalk 深度优先走一遍元素,回调里带上祖先链(不含自己)。
func helpWalk(n *html.Node, anc []*html.Node, fn func(n *html.Node, anc []*html.Node)) {
	if n.Type == html.ElementNode {
		fn(n, anc)
		anc = append(anc, n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		helpWalk(c, anc, fn)
	}
}

func attrOf(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func helpPending(n *html.Node, anc []*html.Node) bool {
	for _, x := range append(append([]*html.Node{}, anc...), n) {
		if _, ok := attrOf(x, "data-pending"); ok {
			return true
		}
	}
	return false
}

// helpVisible 这条祖先链(含元素自己)在某个视图里看不看得见:管理员视图藏 data-scope="reseller",代理视图藏 data-scope="admin"。
func helpVisible(chain []*html.Node, view string) bool {
	hidden := map[string]string{"admin": "reseller", "reseller": "admin"}[view]
	for _, x := range chain {
		if s, ok := attrOf(x, "data-scope"); ok {
			for _, f := range strings.Fields(s) {
				if f == hidden {
					return false
				}
			}
		}
	}
	return true
}

// helpI18n 从 i18n.js 取出 zh / en 两个字典:字典里只有字符串字面量的"键: 值"对,按出现顺序两两配对即可
// (单双引号都有,转义只有 \' \" \\ \n 这几种)。
func helpI18n(t *testing.T) map[string]map[string]string {
	t.Helper()
	b, err := fs.ReadFile(assets, "assets/js/i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	out := map[string]map[string]string{}
	for _, name := range []string{"zh", "en"} {
		head := "const " + name + " = {"
		i := strings.Index(src, head)
		if i < 0 {
			t.Fatalf("i18n.js 里找不到 %s", head)
		}
		j := strings.Index(src[i:], "\n};")
		if j < 0 {
			t.Fatalf("i18n.js 的 %s 字典没有结尾", name)
		}
		body := src[i+len(head) : i+j]
		var lits []string
		for k := 0; k < len(body); k++ {
			q := body[k]
			if q != '\'' && q != '"' {
				continue
			}
			var s strings.Builder
			for k++; k < len(body) && body[k] != q; k++ {
				if body[k] == '\\' && k+1 < len(body) {
					k++
					if body[k] == 'n' {
						s.WriteByte('\n')
					} else {
						s.WriteByte(body[k])
					}
					continue
				}
				s.WriteByte(body[k])
			}
			lits = append(lits, s.String())
		}
		if len(lits)%2 != 0 || len(lits) < 2000 {
			t.Fatalf("i18n.js 的 %s 字典解析出 %d 个字符串,格式可能变了", name, len(lits))
		}
		m := map[string]string{}
		for k := 0; k < len(lits); k += 2 {
			m[lits[k]] = lits[k+1]
		}
		out[name] = m
	}
	return out
}

// 帮助站的版式(用户 2026-11-29 看图后改的):顶栏的内容包在 .head-in 里(和下面几栏同宽、一起居中),顶栏有浅色 / 深色切换,
// 正文右边有「本章内容」一栏;手动选了主题时浏览器自带的部件也跟着,404 页也认。两种语言都要有,按钮的提示各写各的。
// 位置对不对、点了有没有用,由测试机上三种浏览器的走查来量;这里只保证这些东西没被改丢。
func TestHelpSiteLayoutAndThemeSwitch(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "help-site", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	has := func(name, body string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("help-site/%s 里没有 %s", name, want)
			}
		}
	}
	for lang, tips := range map[string][2]string{"zh": {"切换到浅色", "切换到深色"}, "en": {"Switch to light", "Switch to dark"}} {
		page := read(lang + ".html")
		has(lang+".html", page,
			`<header class="head"><div class="head-in">`,
			`id="theme-btn" data-to-light="`+tips[0]+`" data-to-dark="`+tips[1]+`"`,
			`<aside class="rail" id="rail"`, `id="rail-chap"`, `id="rail-list"`)
		// 右栏是导航,不是正文:要在 <main> 外面(客服手册和页内搜索都只取 <main> 里的字)
		if strings.Index(page, `<aside class="rail"`) < strings.LastIndex(page, "</main>") {
			t.Errorf("help-site/%s.html 的右栏要放在 </main> 之后", lang)
		}
	}
	has("help.css", read("help.css"),
		`.head-in {`, `max-width: var(--page-w)`,
		`:root[data-theme="light"] { color-scheme: light; }`, `color-scheme: dark;`,
		`@media (min-width: 1360px)`, `container: doc / inline-size`)
	has("help.js", read("help.js"), `localStorage.setItem('m-ui-theme'`, `function renderRail(`)
	has("404.html", read("404.html"), `localStorage.getItem('m-ui-theme')`)
}
