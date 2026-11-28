package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Maoyangui/m-ui/acme"
	"github.com/Maoyangui/m-ui/logger"
	"github.com/Maoyangui/m-ui/runner"
)

// 首次安装用的三个子命令(安装脚本调;也可以手动跑):
//
//	m-ui init -db <库> [-admin-user 名] [-admin-pass 密码] [-tls selfsign|acme|none] [-domain 域名] [-email 邮箱]
//	    在一个还不存在的库上建库,设好管理员和 HTTPS。密码也可以放在环境变量 MUI_ADMIN_PASS 里(不进进程列表)。
//	m-ui init-status -db <库>
//	    首装时要的那张域名证书签得怎么样了:第一行是 pending / ok / failed / none,第二行是域名或失败原因。
//	m-ui check-domain <域名>
//	    签证书之前先看一眼:域名是不是解析到这台、80 端口空不空。有问题时每行一条,退出码 1;没问题不输出,退出码 0。

func runInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	dbPath := fs.String("db", "/etc/m-ui/m-ui.db", "m-ui 数据库路径(必须还不存在)")
	user := fs.String("admin-user", os.Getenv("MUI_ADMIN_USER"), "管理员用户名(留空 = admin)")
	pass := fs.String("admin-pass", os.Getenv("MUI_ADMIN_PASS"), "管理员密码(留空 = admin,面板会提醒修改)")
	tls := fs.String("tls", "", "面板 HTTPS:selfsign 自签(默认)/ acme 给域名签正式证书 / none 不用 HTTPS")
	domain := fs.String("domain", "", "域名(-tls acme 时必填;给了域名而没写 -tls 就按 acme)")
	email := fs.String("email", "", "签证书用的邮箱(可不填)")
	fs.Parse(args)
	logger.QuietInfo() // 建库时的提示性日志不打到终端上(结果在下面一行一项地给)
	mode := *tls
	if mode == "" && strings.TrimSpace(*domain) != "" {
		mode = runner.BootTLSACME
	}
	res, err := runner.Init(*dbPath, runner.InitOptions{AdminUser: *user, AdminPass: *pass, TLS: mode, Domain: *domain, Email: *email})
	if err != nil {
		fmt.Fprintln(os.Stderr, "初始化失败:", err)
		if res.AdminUser == "" { // 库都没建成
			os.Exit(1)
		}
	}
	// 给安装脚本看的:一行一项,键=值
	fmt.Println("admin=" + res.AdminUser)
	fmt.Println("defaultPass=" + map[bool]string{true: "1", false: "0"}[res.DefaultPass])
	fmt.Println("tls=" + res.TLS)
	if len(res.Hosts) > 0 {
		fmt.Println("hosts=" + strings.Join(res.Hosts, ","))
	}
	if res.Fingerprint != "" {
		fmt.Println("fingerprint=" + res.Fingerprint)
	}
	if res.Domain != "" {
		fmt.Println("domain=" + res.Domain)
	}
}

func runInitStatus(args []string) {
	fs := flag.NewFlagSet("init-status", flag.ExitOnError)
	dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径")
	fs.Parse(args)
	if err := requireDB(*dbPath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	state, detail, err := runner.BootStatus(*dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(state)
	if detail != "" {
		fmt.Println(detail)
	}
}

// domainProblems 给这个域名签证书(HTTP 验证)之前本机查得出来的问题,每条一句;没有问题返回空。
func domainProblems(res acme.PrecheckResult) []string {
	var out []string
	if res.PublicIP == "" {
		out = append(out, "没测到这台服务器的公网 IP(出不去网?),没法核对域名解析")
	} else if !res.DNSOk {
		seen := map[string]bool{}
		var got []string
		for _, v := range res.Resolved {
			if !seen[v] {
				seen[v] = true
				got = append(got, v)
			}
		}
		sort.Strings(got)
		out = append(out, fmt.Sprintf("域名现在解析到 %s,这台服务器是 %s —— 要先把解析指到这台(刚改的解析要等几分钟才生效)", strings.Join(got, " / "), res.PublicIP))
	}
	if res.Cloudflare {
		out = append(out, "解析像是开着 Cloudflare 代理(橙色云):HTTP 验证过不去,先在 Cloudflare 里把它改成「仅 DNS」(灰色云)")
	}
	if res.WrongAAAA != "" {
		out = append(out, fmt.Sprintf("域名有一条 AAAA 记录 %s 不是这台的 IPv6:证书机构优先走 IPv6 验证,会失败 —— 删掉它或改成这台的 IPv6", res.WrongAAAA))
	}
	if strings.HasPrefix(res.Port80, "busy") {
		out = append(out, "80 端口被别的程序占着(HTTP 验证要临时用它):先停掉占用它的程序(nginx / apache / caddy …)")
	}
	return out
}

func runCheckDomain(args []string) {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		fmt.Fprintln(os.Stderr, "用法: m-ui check-domain <域名>")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	problems := domainProblems(acme.Precheck(ctx, strings.ToLower(strings.TrimSpace(args[0]))))
	for _, p := range problems {
		fmt.Println(p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}
