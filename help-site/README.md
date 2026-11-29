# m-ui 帮助站(help.godusevpn.org)

面板右上角「帮助说明」打开的就是这里。0.8.3 起帮助页不再随面板内嵌:改说明不用等面板发版。

- `zh.html` / `en.html`:帮助正文。界面上的名字都写成 `<b data-k="i18n 键">文字</b>`,`web/help_test.go` 逐个对照
  `web/assets/js/i18n.js`;两种语言的章节 id、顺序要一致(面板按页面跳到对应章节,见 `web/assets/js/app.js` 的 `HELP_ANCHOR`)。
- `help.css` / `help.js`:版式(顶栏的内容和下面几栏同宽居中;够宽时三栏:目录 | 正文 | 右边的「本章内容」)、浅色 / 深色切换
  (默认跟系统,手动选的记在浏览器里)、页内搜索、代理面板视图(`?view=reseller`)。
- `support.js`:右下角的「m-ui AI 客服」。由订阅站的客服小窗生成(界面、用法一样),回答由 `https://godusevpn.org/api/support/` 给;
  后台没打开「帮助页」这个渠道时页面上什么都不加。代理面板视图不出入口。
- `logo.svg`:和 `brand/logo.svg` 同一个文件(测试会核对)。
- `_headers`:响应头(安全策略只放行自己和订阅站的接口;HSTS)。用 http:// 打开时页面最前面的一句脚本会换成 https(静态托管不替人转)。

- `404.html`:地址不对时的那一页;`.assetsignore`:不上传的文件(这份说明)。

部署(Cloudflare 的静态托管,项目名 `m-ui-help`,域名 `help.godusevpn.org`;配置在 `deploy/help-site.wrangler.jsonc`):

```bash
npx wrangler deploy -c deploy/help-site.wrangler.jsonc
```

域名的解析和证书由 Cloudflare 按配置里的 `routes` 自动配好。改了帮助页就重新部署一次;`support.js` 是生成的,订阅站的小窗改了以后要重新生成再部署。

换域名时一起改:`brand/brand.go` 的 `HelpURL`、`web/assets/js/app.js` 的 `HELP_BASE`、`web/assets/index.html` 里两个初始链接、`_headers`、
`deploy/help-site.wrangler.jsonc` 的 `routes`,以及订阅站那边认的来源(`HELP_ORIGIN`,默认就是这个域名)。
