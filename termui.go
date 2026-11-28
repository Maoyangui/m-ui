package main

import (
	"fmt"
	"os"
	"strings"
)

// 终端里的排版(管理菜单、面板地址、安装完成的那一段共用)。
//
// 用户 2026-11-29:「终端里 m-ui 的菜单几乎都挤在一起没有间隙」。以前十八项分成十四行、一行塞好几项,行与行之间不留空。
// 现在:分组之间空一行,一项一格、两栏对齐,标题和正文分开;不画横线 —— 横线用的制表符在按中日韩宽度显示的终端里
// 一个算两格,一条线会折成两行。对齐按显示宽度算(汉字两格)。
// 颜色只在输出是终端、没设 NO_COLOR 时才用。

var (
	colorReset, colorBold, colorGreen, colorRed, colorCyan, colorYellow, colorGray string
)

func init() { setColors(colorWanted()) }

// colorWanted 输出是终端、没设 NO_COLOR、TERM 不是 dumb 才上色。
func colorWanted() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	st, err := os.Stdout.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func setColors(on bool) {
	if !on {
		colorReset, colorBold, colorGreen, colorRed, colorCyan, colorYellow, colorGray = "", "", "", "", "", "", ""
		return
	}
	colorReset, colorBold = "\033[0m", "\033[1m"
	colorGreen, colorRed, colorCyan, colorYellow, colorGray = "\033[32m", "\033[31m", "\033[36m", "\033[33m", "\033[90m"
}

// dispWidth 一段字在终端里占几格:汉字、全角标点、假名、谚文算两格,其余一格(不处理颜色转义,带颜色的先量再上色)。
func dispWidth(s string) int {
	w := 0
	for _, r := range s {
		switch {
		case r < 0x1100:
			w++
		case r <= 0x115f, r == 0x2329, r == 0x232a,
			r >= 0x2e80 && r <= 0xa4cf && r != 0x303f,
			r >= 0xac00 && r <= 0xd7a3,
			r >= 0xf900 && r <= 0xfaff,
			r >= 0xfe30 && r <= 0xfe6f,
			r >= 0xff00 && r <= 0xff60,
			r >= 0xffe0 && r <= 0xffe6,
			r >= 0x20000 && r <= 0x3fffd:
			w += 2
		default:
			w++
		}
	}
	return w
}

// padTo 右边补空格到 n 格宽(已经够宽的原样返回)。
func padTo(s string, n int) string {
	if d := n - dispWidth(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

// kvLine 「名字  值」一行:名字补到 label 格宽,前面空两格。
func kvLine(label int, name, value string) string {
	return "  " + colorGray + padTo(name, label) + colorReset + "  " + value
}

// menuItem 菜单里的一项。
type menuItem struct {
	Num  string
	Text string
}

// menuGroup 一组:标题 + 几项。
type menuGroup struct {
	Title string
	Items []menuItem
}

// menuLayout 主菜单:左右两栏,一行放两组(左一组、右一组),组与组之间空一行。
// 这里的编号改了,帮助页和 README 不用跟着改 —— 那里写的是项目的名字和对应的命令(m-ui doctor / logs / restart …)。
var menuLayout = [][2]menuGroup{
	{
		{"排查", []menuItem{{"1", "面板地址 / 账号"}, {"2", "一键体检"}, {"3", "查看日志"}}},
		{"服务", []menuItem{{"4", "重启"}, {"5", "停止"}, {"6", "启动"}, {"7", "更新到最新版"}}},
	},
	{
		{"登录", []menuItem{{"8", "重置管理员密码"}, {"9", "只关闭两步验证"}, {"10", "防火墙与黑名单"}}},
		{"设置", []menuItem{{"11", "端口 / 路径 / 监听地址"}, {"12", "生成自签证书"}, {"13", "重置全部设置"}}},
	},
	{
		{"数据", []menuItem{{"14", "立即备份"}, {"15", "还原备份"}}},
		{"多台", []menuItem{{"16", "主机 / 副机"}, {"17", "主机容灾 / 设为主机"}}},
	},
	{
		{"", []menuItem{{"18", "卸载 m-ui"}}},
		{"", []menuItem{{"0", "退出"}}},
	},
}

// menuColWidth 左栏的宽度(格):编号 + 文字 + 留白。两栏加起来不超过 76 格,80 列的终端放得下。
const menuColWidth = 38

// menuCell 一项的样子:编号右对齐占 4 格,后面两个空格,再是文字。
func menuCell(it menuItem) (plain, colored string) {
	num := strings.Repeat(" ", 4-len(it.Num)) + it.Num
	return num + "  " + it.Text, colorCyan + num + colorReset + "  " + it.Text
}

// menuLines 把主菜单排成一行行(带颜色)。单独成函数是为了测试能量每一行的宽度。
func menuLines() []string {
	var out []string
	for gi, pair := range menuLayout {
		if gi > 0 {
			out = append(out, "")
		}
		left, right := pair[0], pair[1]
		if left.Title != "" || right.Title != "" {
			out = append(out, "  "+colorBold+padTo(left.Title, menuColWidth)+colorReset+colorBold+right.Title+colorReset)
		}
		rows := len(left.Items)
		if len(right.Items) > rows {
			rows = len(right.Items)
		}
		for i := 0; i < rows; i++ {
			lp, lc := "", ""
			if i < len(left.Items) {
				lp, lc = menuCell(left.Items[i])
			}
			line := "  " + lc + strings.Repeat(" ", menuColWidth-dispWidth(lp))
			if i < len(right.Items) {
				_, rc := menuCell(right.Items[i])
				line += rc
			}
			out = append(out, strings.TrimRight(line, " "))
		}
	}
	return out
}

// clearScreen 重画菜单前把屏幕清掉(只清当前这一屏,往回翻还看得到之前的输出);输出不是终端时什么都不做。
func clearScreen() {
	if colorReset != "" {
		fmt.Print("\033[H\033[2J")
	}
}
