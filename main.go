package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Maoyangui/m-ui/backup"
	"github.com/Maoyangui/m-ui/certutil"
	"github.com/Maoyangui/m-ui/core"
	"github.com/Maoyangui/m-ui/database"
	"github.com/Maoyangui/m-ui/importer"
	"github.com/Maoyangui/m-ui/render"
	"github.com/Maoyangui/m-ui/runner"
	"github.com/Maoyangui/m-ui/selfupdate"
	"github.com/Maoyangui/m-ui/web"
)

func init() {
	web.Version = version
	runner.Version = version
	runner.SetPanelStarter(func(r *runner.Runner) error {
		return web.NewServer(r).Start()
	})
}

var version = "0.1.1"

func usage() {
	fmt.Println("m-ui", version)
	fmt.Println()
	fmt.Println("不带参数运行 m-ui 进入管理菜单(查看地址账号 / 一键体检 / 重置密码 / 改端口 / 备份还原 / 更新 / 卸载)。")
	fmt.Println("面板打不开、节点连不上:先跑 m-ui doctor。")
	fmt.Println()
	fmt.Println("子命令:")
	rows := [][2]string{
		{"run [-db 路径]", "启动面板(主/副角色由设置 nodeMode 决定)"},
		{"menu", "管理菜单(同不带参数)"},
		{"info [-db 路径]", "打印面板地址与账号"},
		{"doctor [-db 路径]", "一键体检:服务、端口、面板与数据面、证书、域名解析、防火墙、磁盘(只读;有问题时退出码 1)"},
		{"status", "一行状态:服务、角色、版本、面板地址"},
		{"logs [-n 行数] [-e] [-f]", "看日志:最近 N 行 / 只看报错(-e)/ 实时跟随(-f)"},
		{"restart | stop | start", "重启 / 停止 / 启动服务(要 root)"},
		{"update [--force]", "更新到最新版(同菜单里的更新:先备份,新版起不来自动回滚;--force = 已是最新也重装)"},
		{"import -from <旧面板.db> [-to m-ui.db]", "从旧面板数据库迁移(兼容导入)"},
		{"backup -db <m-ui.db> [-out zip]", "生成备份(含证书)"},
		{"restore -db <m-ui.db> -from <zip|db>", "还原备份(服务停止时执行)"},
		{"selfsign -hosts <域名,IP>", "生成自签证书"},
		{"init -db <m-ui.db> [-admin-user 名] [-tls …]", "首次安装:建库,设好管理员和 HTTPS(安装脚本用;库已存在时拒绝)"},
		{"check-domain <域名>", "签证书前先看:域名是不是解析到这台、80 端口空不空"},
		{"passwd -db <m-ui.db> [-password 新密码]", "重置管理员密码"},
		{"set -db <m-ui.db> key=value ...", "写入设置(如 webPort=3053 nodeMode=true)"},
		{"render -db <m-ui.db>", "打印并校验 sing-box 配置"},
		{"ha status|takeover|set-master|pause|resume", "主机容灾与设为主机(要 root,见 m-ui ha)"},
		{"firewall status|open|undo|pause|resume", "本机防火墙:放开系统防火墙、暂停面板规则(要 root)"},
		{"unban <IP|网段> | --all", "把来源移出黑名单(要 root)"},
		{"verify-release <SHA256SUMS> <SHA256SUMS.sig>", "用内置的发布者公钥核对一份校验清单的签名"},
		{"version", "显示版本"},
	}
	for _, r := range rows {
		fmt.Printf("  m-ui %-42s %s\n", r[0], r[1])
	}
}

func main() {
	if len(os.Args) < 2 {
		runMenu()
		return
	}
	switch os.Args[1] {
	case "menu":
		runMenu()
	case "help", "-h", "--help":
		usage()
	case "info":
		fs := flag.NewFlagSet("info", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径")
		fs.Parse(os.Args[2:])
		printInstallSummary(*dbPath)
	case "init": // 安装脚本在第一次起服务之前调:建库,设好管理员和 HTTPS(见 initcmd.go)
		runInit(os.Args[2:])
	case "init-status":
		runInitStatus(os.Args[2:])
	case "check-domain":
		runCheckDomain(os.Args[2:])
	case "doctor":
		fs := flag.NewFlagSet("doctor", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径")
		fs.Parse(os.Args[2:])
		if runDoctor(*dbPath) > 0 {
			os.Exit(1)
		}
	case "status":
		fs := flag.NewFlagSet("status", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径")
		fs.Parse(os.Args[2:])
		fmt.Println(statusLine(*dbPath))
	case "logs":
		fs := flag.NewFlagSet("logs", flag.ExitOnError)
		n := fs.Int("n", 80, "最近多少行")
		errOnly := fs.Bool("e", false, "只看报错")
		follow := fs.Bool("f", false, "实时跟随(Ctrl+C 停)")
		fs.Parse(os.Args[2:])
		showLogs(*n, *errOnly, *follow)
	case "restart", "stop", "start":
		if err := requireRootFor("m-ui " + os.Args[1]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if os.Args[1] == "restart" {
			haPauseBefore(menuDBPath(), 5, "重启前")
		}
		systemctl(os.Args[1], "m-ui")
		if os.Args[1] != "stop" {
			time.Sleep(2 * time.Second)
		}
		fmt.Println("状态:", stateColored())
	case "update":
		fs := flag.NewFlagSet("update", flag.ExitOnError)
		force := fs.Bool("force", false, "已经是最新版也重新安装")
		fs.Parse(os.Args[2:])
		if err := requireRootFor("m-ui update"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		answer := "n" // 不在菜单里就没人可问:已是最新版时默认不重装
		if *force {
			answer = "y"
		}
		if err := selfUpdate(func(string) string { fmt.Println(); return answer }); err != nil {
			fmt.Fprintln(os.Stderr, "更新失败:", err)
			os.Exit(1)
		}
	case "verify-release": // m-ui verify-release <SHA256SUMS> <SHA256SUMS.sig>:用内置的发布者公钥核对校验清单的签名(发版流程发布前自检用)
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "用法: m-ui verify-release <SHA256SUMS> <SHA256SUMS.sig>")
			os.Exit(2)
		}
		sums, err := os.ReadFile(os.Args[2])
		if err == nil {
			var sig []byte
			if sig, err = os.ReadFile(os.Args[3]); err == nil {
				err = selfupdate.VerifySums(sums, sig)
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "签名没有通过:", err)
			os.Exit(1)
		}
		fmt.Println("签名校验通过")
	case "version", "-v", "--version":
		fmt.Println("m-ui", version)
	case "health-url":
		// 安装脚本用:按库里的设置(含监听地址)打印健康检查地址,只读;库不在就什么也不打印
		fs := flag.NewFlagSet("health-url", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径")
		fs.Parse(os.Args[2:])
		if u := localPanelURL(*dbPath); u != "" {
			fmt.Println(u)
		}
	case "upgrade-watch":
		// 升级守护:面板一键更新后由 systemd-run 在服务之外拉起;等新版本健康,起不来就自动回滚。
		// 只做健康检查与文件替换,不改数据库,不初始化内核。
		p := selfupdate.ParseArgs(os.Args[2:])
		// 老版本发起的升级只会让守护连 127.0.0.1,面板只监听某个地址时连不上、误判回滚:按库里的监听地址纠正(只读)
		if s, err := settingsRO(p.DBPath); err == nil {
			p.URL = selfupdate.WithListen(p.URL, s["webListen"])
		}
		st, err := selfupdate.Watch(p, os.Stdout)
		if err != nil {
			fmt.Fprintln(os.Stderr, "upgrade-watch:", err)
			if st.Healthy {
				os.Exit(1) // 回滚成功:面板是好的,但这次更新没成
			}
			os.Exit(2) // 回滚也没救回来,需要人工介入
		}
	case "import":
		fs := flag.NewFlagSet("import", flag.ExitOnError)
		from := fs.String("from", "", "旧面板数据库路径(只读打开,绝不修改源文件)")
		to := fs.String("to", menuDBPath(), "生成的 m-ui 数据库路径")
		order := fs.String("order", "", "线路排序文件:每行一个线路名,可选")
		title := fs.String("title", "", "订阅 Profile-Title,可选")
		force := fs.Bool("force", false, "目标已存在时覆盖")
		usersOnly := fs.Bool("users-only", false, "只把旧库的用户并入已有 m-ui 库(名称/启停/配额/到期/用量),线路与设置不动")
		noAssign := fs.Bool("no-assign", false, "users-only 时不给新用户分配现有线路")
		fs.Parse(os.Args[2:])
		if *from == "" {
			fmt.Fprintln(os.Stderr, "缺少 -from 参数")
			fs.Usage()
			os.Exit(2)
		}
		if *usersOnly {
			if err := requireDB(*to); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			db, err := database.Open(*to)
			if err != nil {
				fmt.Fprintln(os.Stderr, "打开 m-ui 数据库失败:", err)
				os.Exit(1)
			}
			sum, err := importer.ImportUsersOnly(*from, db, !*noAssign)
			database.Close(db)
			if err != nil {
				fmt.Fprintln(os.Stderr, "导入失败:", err)
				os.Exit(1)
			}
			fmt.Printf("用户导入完成:新增 %d,更新 %d,分配线路 %d", sum.Created, sum.Updated, sum.Assigned)
			if len(sum.Skipped) > 0 {
				fmt.Printf(",跳过 %v", sum.Skipped)
			}
			fmt.Println()
			fmt.Println("m-ui 正在运行时请执行 systemctl restart m-ui,让数据面加载新用户")
			return
		}
		if err := importer.Run(*from, *to, *order, *title, *force); err != nil {
			fmt.Fprintln(os.Stderr, "导入失败:", err)
			os.Exit(1)
		}
	case "backup":
		fs := flag.NewFlagSet("backup", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径(默认取 systemd 单元里的,没有则 /etc/m-ui/m-ui.db)")
		out := fs.String("out", "", "输出 zip 路径(默认 m-ui-<时间>.zip)")
		fs.Parse(os.Args[2:])
		if err := requireDB(*dbPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if *out == "" {
			*out = "m-ui-" + time.Now().Format("20060102-150405") + ".zip"
		}
		meta, err := runBackupMeta(*dbPath, *out)
		if err != nil {
			fmt.Fprintln(os.Stderr, "备份失败:", err)
			os.Exit(1)
		}
		fmt.Println("备份已写入:", *out)
		if len(meta.CertsUnreadable) > 0 {
			fmt.Printf("注意:库里引用的 %d 个证书文件读不出来,没打进备份:%s\n", len(meta.CertsUnreadable), strings.Join(meta.CertsUnreadable, "、"))
		}
	case "restore":
		fs := flag.NewFlagSet("restore", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径(默认取 systemd 单元里的,没有则 /etc/m-ui/m-ui.db)")
		from := fs.String("from", "", "备份文件(zip 或 .db)")
		fs.Parse(os.Args[2:])
		if *from == "" {
			fmt.Fprintln(os.Stderr, "缺少 -from 参数")
			os.Exit(2)
		}
		if err := runRestore(*dbPath, *from, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "set":
		fs := flag.NewFlagSet("set", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径(默认取 systemd 单元里的,没有则 /etc/m-ui/m-ui.db)")
		fs.Parse(os.Args[2:])
		if err := requireDB(*dbPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if fs.NArg() == 0 {
			fmt.Fprintln(os.Stderr, "用法: m-ui set -db <m-ui.db> key=value [key=value ...]   例: webPort=3053 nodeMode=true")
			os.Exit(2)
		}
		kv := map[string]string{}
		for _, a := range fs.Args() {
			k, v, ok := strings.Cut(a, "=")
			if !ok || k == "" {
				fmt.Fprintln(os.Stderr, "参数需为 key=value:", a)
				os.Exit(2)
			}
			kv[k] = v
		}
		if err := runner.SetSettings(*dbPath, kv); err != nil {
			fmt.Fprintln(os.Stderr, "写入失败:", err)
			os.Exit(1)
		}
		fmt.Printf("已写入 %d 项设置(运行中的 m-ui 需重启生效)\n", len(kv))
	case "passwd":
		fs := flag.NewFlagSet("passwd", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径(默认取 systemd 单元里的,没有则 /etc/m-ui/m-ui.db)")
		user := fs.String("user", "", "管理员用户名(留空 = 库里现有的管理员;库里没有管理员时创建 admin)")
		pw := fs.String("password", "", "新密码(留空则随机生成并打印)")
		fs.Parse(os.Args[2:])
		if err := requireDB(*dbPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		who, newPw, err := runner.ResetPassword(*dbPath, *user, *pw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "重置失败:", err)
			os.Exit(1)
		}
		_ = runner.SetSettings(*dbPath, map[string]string{"adminDefault": "false", "totpEnabled": "false", "totpSecret": ""})
		fmt.Printf("管理员 %s 密码已更新: %s(两步验证已一并关闭)\n", who, newPw)
	case "selfsign":
		fs := flag.NewFlagSet("selfsign", flag.ExitOnError)
		hosts := fs.String("hosts", "", "域名或 IP,逗号分隔(必填)")
		cert := fs.String("cert", "cert/main.crt", "证书输出路径")
		key := fs.String("key", "cert/main.key", "私钥输出路径")
		days := fs.Int("days", 365, "有效天数")
		fs.Parse(os.Args[2:])
		if *hosts == "" {
			fmt.Fprintln(os.Stderr, "缺少 -hosts 参数")
			fs.Usage()
			os.Exit(2)
		}
		if err := certutil.GenerateSelfSigned(strings.Split(*hosts, ","), *cert, *key, *days); err != nil {
			fmt.Fprintln(os.Stderr, "自签失败:", err)
			os.Exit(1)
		}
		fmt.Println("自签证书已生成:", *cert, *key)
	case "render":
		fs := flag.NewFlagSet("render", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径(默认取 systemd 单元里的,没有则 /etc/m-ui/m-ui.db)")
		out := fs.String("out", "", "配置输出文件(默认打印到标准输出)")
		validate := fs.Bool("validate", true, "用 sing-box 解析校验渲染结果")
		fs.Parse(os.Args[2:])
		if err := requireDB(*dbPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := runRender(*dbPath, *out, *validate); err != nil {
			fmt.Fprintln(os.Stderr, "渲染失败:", err)
			os.Exit(1)
		}
	case "ha":
		runHA(os.Args[2:])
	case "firewall", "fw":
		runFirewall(os.Args[2:])
	case "unban":
		runUnban(os.Args[2:])
	case "pause-takeover": // 安装 / 升级脚本重启服务前调用:主机开着容灾时暂停接任(不缩短已有的暂停)
		fs := flag.NewFlagSet("pause-takeover", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径")
		fs.Parse(os.Args[2:])
		n, err := strconv.Atoi(fs.Arg(0))
		if err != nil || n <= 0 || n > 24*60 {
			fmt.Fprintln(os.Stderr, "用法:m-ui pause-takeover [-db 路径] <分钟>")
			os.Exit(2)
		}
		if err := requireDB(*dbPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		haPauseBefore(*dbPath, n, "升级前")
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		dbPath := fs.String("db", menuDBPath(), "m-ui 数据库路径(默认取 systemd 单元里的,没有则 /etc/m-ui/m-ui.db)")
		fs.Parse(os.Args[2:])
		if err := runner.Run(*dbPath); err != nil {
			fmt.Fprintln(os.Stderr, "启动失败:", err)
			os.Exit(1)
		}
	default:
		usage()
		os.Exit(2)
	}
}

// requireDB 备份 / 改设置 / 重置密码 / 渲染都必须对着已存在的库:database.Open 会顺手建一个空库,
// 在错误目录里跑 m-ui backup 就会备份一个空库、m-ui passwd 会在空库里建管理员,而且不报错。
func requireDB(path string) error {
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return fmt.Errorf("数据库不存在: %s(用 -db 指定;服务安装的默认位置是 /etc/m-ui/m-ui.db)", path)
	}
	return nil
}

func runBackup(dbPath, out string) error {
	_, err := runBackupMeta(dbPath, out)
	return err
}

// runBackupMeta 生成备份:设置里引用的证书(线路默认、面板、订阅、代理面板)与证书库里的每一张都打进去(见 backup.CertPaths)。
func runBackupMeta(dbPath, out string) (backup.Meta, error) {
	if err := requireDB(dbPath); err != nil {
		return backup.Meta{}, err
	}
	db, err := database.Open(dbPath)
	if err != nil {
		return backup.Meta{}, err
	}
	defer database.Close(db)
	f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // 备份里有全部用户凭据与证书私钥
	if err != nil {
		return backup.Meta{}, err
	}
	defer f.Close()
	return backup.CreateInMeta(db, backup.CertPaths(db), version, filepath.Dir(dbPath), f)
}

// runRestore m-ui restore:还原备份,如实说清楚库换了没有、旧库在哪、每个证书文件的去向(已还原 / 跳过及原因 / 还缺的)。
func runRestore(dbPath, from string, w io.Writer) error {
	sum, err := backup.Inspect(from)
	if err != nil {
		return fmt.Errorf("备份文件无效: %w", err)
	}
	rep, err := backup.Restore(dbPath, from)
	if !rep.DB {
		return fmt.Errorf("还原失败: %w", err)
	}
	old := "之前没有数据库"
	if rep.Bak != "" {
		old = "旧库保留为 " + rep.Bak
	}
	fmt.Fprintf(w, "已还原:%d 用户 / %d 线路 / %d 上游(%s)\n", sum.Users, sum.Lines, sum.Upstreams, old)
	for _, l := range rep.Lines() {
		fmt.Fprintln(w, l.Text)
	}
	if err != nil {
		return fmt.Errorf("还原没有全部完成(数据库已经换成备份里的了): %w", err)
	}
	return nil
}

func runRender(dbPath, out string, validate bool) error {
	db, err := database.Open(dbPath)
	if err != nil {
		return err
	}
	defer database.Close(db)
	raw, err := render.BuildConfig(db, runner.NodeCertOf(db)) // 和运行时同一套证书取法(certFile 优先,再是面板证书)
	if err != nil {
		return err
	}
	if validate {
		if err := core.ParseConfig(raw); err != nil {
			return fmt.Errorf("sing-box 校验失败: %w", err)
		}
		fmt.Fprintln(os.Stderr, "✅ sing-box 解析校验通过")
	}
	if out == "" {
		fmt.Println(string(raw))
	} else if err := os.WriteFile(out, raw, 0o600); err != nil {
		return err
	} else {
		fmt.Fprintln(os.Stderr, "配置已写入:", out)
	}
	return nil
}
