package web

import (
	"net/http"
	"strings"

	"github.com/Maoyangui/m-ui/brand"
)

// helpRedirect 帮助页 0.8.3 起不再内嵌在面板里(搬到了帮助站 brand.HelpURL,源文件在仓库的 help-site/)。
// 面板路径下原来的 help/zh.html、help/en.html 跳过去:书签、别处贴过的链接不至于 404。只认这几个文件名,
// 别的一律到帮助站首页;查询参数(?view=reseller、?lang=)原样带上,#锚点 浏览器自己会带。
func helpRedirect(prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		to := brand.HelpURL
		switch name := strings.TrimPrefix(r.URL.Path, prefix); name {
		case "zh.html", "en.html":
			to += name
		}
		if q := r.URL.RawQuery; q != "" && len(q) <= 64 && !strings.ContainsAny(q, "\r\n") {
			to += "?" + q
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, to, http.StatusFound)
	}
}
