#!/usr/bin/env bash
# m-ui 安装/升级脚本(Linux amd64/arm64,systemd)
#
#   bash install.sh [latest | vX.Y.Z | 二进制/压缩包路径 | 下载 URL] [--db /etc/m-ui/m-ui.db] [--restore backup.zip] [--import 旧面板.db]
#                   [--admin-user 名] [--admin-pass 密码] [--domain 域名 | --self-signed | --http]
#                   [--open-firewall | --keep-firewall] [--yes]
#   bash install.sh --dry-run              只打印会做什么(装到哪、写哪些文件、默认端口),不改任何东西
#   bash install.sh --uninstall [--purge]  停止并删除服务与程序;不带 --purge 时保留 /etc/m-ui(数据库、证书、备份)
#   bash install.sh --verify-sums <SHA256SUMS> [<SHA256SUMS.sshsig>] [<SHA256SUMS.sig>]
#                                          只核对一份校验清单是不是发布者签的(核对自己下载的安装包时用),不安装任何东西
#
#   不带来源参数 = 从 GitHub Releases 安装最新版(自动识别 amd64 / arm64)。
#
# 幂等:重复执行即升级二进制并重启;数据库与证书不动。
#
# 首次安装会问几个问题(升级不问、不动),下载校验完一次问完,答完就不用再守着:
#   1. 管理员用户名、密码 —— 直接回车 = admin / admin(登录后面板会提醒改)。
#   2. 面板 HTTPS —— 直接回车 = 自签证书(没有域名也能用,浏览器第一次打开会提示不受信任);输入域名 = 签正式证书
#      (域名要已经解析到这台、80 端口能从外面连进来;签不下来就先用自签,原因会说明)。证书默认用在面板、代理面板、线路上;
#      正式证书还用在订阅上(自签的不用在订阅上:客户端拉订阅时校验证书,自签的会更新失败)。之后都能在面板「证书」页改。
#   3. 系统防火墙 —— 这台机器上要是有系统自带的防火墙在拦入站(ufw、firewalld、Oracle 等镜像带的 iptables 规则),
#      云厂商控制台放行了端口、外面照样连不上:回车 / y 放开(可逆,先备份),n 保留(m-ui 用到的端口会自动在它那里放行)。
# 这些问题只认键盘上真的敲进来的回答,不设超时、不会自己跳过。
#   - 没有终端可问(cloud-init、CI):全部按默认(admin / admin、自签证书、放开防火墙)。
#   - 不想被问:--yes(没用参数给的都按默认),或者用参数直接给:--admin-user / --admin-pass / --domain / --self-signed / --http /
#     --open-firewall / --keep-firewall(环境变量 MUI_ADMIN_USER / MUI_ADMIN_PASS / MUI_DOMAIN / MUI_TLS=selfsign|none /
#     MUI_OPEN_FIREWALL=1 / MUI_KEEP_FIREWALL=1 / MUI_YES=1 同样有效)。
#   - 经 sudo 的管道运行(curl … | sudo bash)时,新版 sudo 可能不把键盘输入传给脚本:开头会先请你按一次回车确认,
#     收不到就不往下装,并告诉你换哪条命令(bash <(curl …) 或 sudo bash -c "$(curl …)")。
#
# 放开防火墙是可逆的:改之前的规则备份在数据目录的 fw-backup-<时间>/,m-ui firewall undo 或面板「防火墙」页随时恢复。
# 升级带回滚(与面板里的一键更新同一套语义):旧程序留作 m-ui.prev,先用旧程序做一份升级前备份;
# 新版本 90 秒内没把面板服务起来就换回旧程序,旧程序也起不来再还原那份备份。回滚结果写进
# <数据目录>/upgrade-status.json,面板会在页面顶部提示。
set -euo pipefail

# ---- 更新包签名 ----
# v0.8.1 起的 Release 里,校验清单 SHA256SUMS 带发布者的签名(同一把 Ed25519 钥匙签两种写法):
#   SHA256SUMS.sshsig  SSH 签名格式,用 ssh-keygen -Y verify 验(OpenSSH 8.1 起有)
#   SHA256SUMS.sig     64 字节签名的 base64,面板内更新用它;这里在没有新 ssh-keygen 时用 OpenSSL 3 验
# 只比 SHA256SUMS 防不了被换:能换掉程序的人同样能换掉那份清单。公钥和面板内更新内置的是同一把(selfupdate/sign.go)。
# 两种工具都没有的老系统验不了签名:提示一句,只做 SHA256 校验(面板内更新不受影响,它自己验)。
RELEASE_KEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIApvcuQzwhE4aH+lWEisKYQnKMJRWsi1Z4idd3DFsCru"
RELEASE_KEY_PEM="-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEACm9y5DPCEThof6VYSKwphCcowlFayLVniJ13cMWwKu4=
-----END PUBLIC KEY-----"

# signed_release <标签>:这个版本发布时带不带签名(v0.8.1 起都带)
signed_release() {
  local v="${1#v}"
  [ "$(printf '%s\n' "0.8.1" "$v" | sort -V | head -n1)" = "0.8.1" ]
}

# verify_sums <SHA256SUMS 文件> [<.sshsig 文件>] [<.sig 文件>]
#   返回 0 = 签名验过;1 = 验不过(不是发布者签的,或文件被动过);2 = 验不了(没给签名文件,或这台系统没有能验的工具)
verify_sums() {
  local sums="$1" sshsig="${2:-}" rawsig="${3:-}" tmp help=""
  # ssh-keygen 有没有 -Y verify:看它的用法说明(先收进变量再比:它打印用法时退出码不是 0,开着 pipefail 直接接管道会被当成失败)
  if [ -n "$sshsig" ] && [ -s "$sshsig" ] && command -v ssh-keygen >/dev/null 2>&1; then help="$(ssh-keygen -? 2>&1 || true)"; fi
  if [[ "$help" == *"-Y verify"* ]]; then
    tmp="$(mktemp)"
    printf 'm-ui-release %s\n' "$RELEASE_KEY" > "$tmp"
    if ssh-keygen -Y verify -f "$tmp" -I m-ui-release -n m-ui-release -s "$sshsig" < "$sums" >/dev/null 2>&1; then rm -f "$tmp"; return 0; fi
    rm -f "$tmp"; return 1
  fi
  if [ -n "$rawsig" ] && [ -s "$rawsig" ] && command -v openssl >/dev/null 2>&1 && openssl version 2>/dev/null | grep -Eq '^OpenSSL ([3-9]|[1-9][0-9])\.'; then
    tmp="$(mktemp -d)"
    printf '%s\n' "$RELEASE_KEY_PEM" > "$tmp/pub.pem"
    if base64 -d "$rawsig" > "$tmp/sig.bin" 2>/dev/null && openssl pkeyutl -verify -pubin -inkey "$tmp/pub.pem" -rawin -in "$sums" -sigfile "$tmp/sig.bin" >/dev/null 2>&1; then rm -rf "$tmp"; return 0; fi
    rm -rf "$tmp"; return 1
  fi
  return 2
}

# bash install.sh --verify-sums <SHA256SUMS> [<SHA256SUMS.sshsig>] [<SHA256SUMS.sig>]
#   只用上面这套办法验一下本地的文件(发版流程发布前自检、排查时用),不安装任何东西。退出码同 verify_sums。
if [ "${1:-}" = "--verify-sums" ]; then
  [ -n "${2:-}" ] && [ -f "$2" ] || { echo "用法: bash install.sh --verify-sums <SHA256SUMS> [<SHA256SUMS.sshsig>] [<SHA256SUMS.sig>]"; exit 2; }
  rc=0; verify_sums "$2" "${3:-}" "${4:-}" || rc=$?
  case "$rc" in
    0) echo "签名校验通过";;
    1) echo "签名校验失败:不是发布者签的,或文件被动过";;
    *) echo "验不了:没给签名文件,或这台系统没有能验的工具(需要 OpenSSH 8.1+ 的 ssh-keygen,或 OpenSSL 3+)";;
  esac
  exit "$rc"
fi

# ---- 终端里的样子 ----
# 分段留空行、每段一个标题、正文缩进四格;不画横线(制表符在按中日韩宽度显示的终端里一个算两格,一条线会折行),
# 标记只用 ASCII(+ 完成、! 注意、x 失败):VNC / 串口控制台的字体里常常没有 ✔ 这类符号。
# 颜色只在输出是终端、没设 NO_COLOR 时才用。
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-dumb}" != "dumb" ]; then
  R=$'\033[0m'; B=$'\033[1m'; G=$'\033[32m'; E=$'\033[31m'; Y=$'\033[33m'; C=$'\033[36m'; D=$'\033[90m'
else
  R=""; B=""; G=""; E=""; Y=""; C=""; D=""
fi
head1() { printf '\n  %s%s%s\n' "$B$C" "$1" "$R"; }     # 开头的大标题
step()  { printf '\n  %s%s%s\n' "$B" "$1" "$R"; }         # 一段的标题
ok()    { printf '    %s+%s %s\n' "$G" "$R" "$1"; }
line()  { printf '    %s\n' "$1"; }
dim()   { printf '    %s%s%s\n' "$D" "$1" "$R"; }
warn()  { printf '    %s! %s%s\n' "$Y" "$1" "$R"; }
bad()   { printf '    %sx %s%s\n' "$E" "$1" "$R"; }
die()   { printf '\n  %sx %s%s\n\n' "$E" "$1" "$R" >&2; exit 1; }

REPO="${M_UI_REPO:-Maoyangui/m-ui}" # GitHub 仓库 owner/name;换仓库改这里或设环境变量 M_UI_REPO
RAW_URL="https://raw.githubusercontent.com/$REPO/main/deploy/install.sh"
SRC=""
if [ $# -gt 0 ] && [[ "$1" != --* ]]; then SRC="$1"; shift; fi
DB="/etc/m-ui/m-ui.db"
RESTORE=""
IMPORT=""
DRY=0
UNINSTALL=0
PURGE=0
YES=0; [ "${MUI_YES:-}" = "1" ] && YES=1
FW="ask" # 系统防火墙:ask 问一句 / open 不问直接放开 / keep 不问、保留
[ "${MUI_OPEN_FIREWALL:-}" = "1" ] && FW="open"
[ "${MUI_KEEP_FIREWALL:-}" = "1" ] && FW="keep"
# 首次安装的三样:管理员用户名 / 密码、面板 HTTPS。*_SET=1 表示用参数或环境变量给过了,不再问
ADMIN_USER="${MUI_ADMIN_USER:-}"; USER_SET=0; [ -n "$ADMIN_USER" ] && USER_SET=1
ADMIN_PASS="${MUI_ADMIN_PASS:-}"; PASS_SET=0; [ -n "$ADMIN_PASS" ] && PASS_SET=1
DOMAIN="${MUI_DOMAIN:-}"; EMAIL="${MUI_EMAIL:-}"
TLS="" ; TLS_SET=0 # selfsign 自签 / acme 给域名签正式证书 / none 不用 HTTPS
case "${MUI_TLS:-}" in selfsign|none) TLS="$MUI_TLS"; TLS_SET=1;; esac
[ -n "$DOMAIN" ] && { TLS="acme"; TLS_SET=1; }
need_val() { [ $# -ge 2 ] && [ -n "$2" ] || { echo "参数 $1 后面要跟一个值"; exit 2; }; }
while [ $# -gt 0 ]; do
  case "$1" in
    --open-firewall) FW="open"; shift;;
    --keep-firewall) FW="keep"; shift;;
    --yes|-y) YES=1; shift;;
    --admin-user) need_val "$@"; ADMIN_USER="$2"; USER_SET=1; shift 2;;
    --admin-pass) need_val "$@"; ADMIN_PASS="$2"; PASS_SET=1; shift 2;;
    --domain) need_val "$@"; DOMAIN="$2"; TLS="acme"; TLS_SET=1; shift 2;;
    --email) need_val "$@"; EMAIL="$2"; shift 2;;
    --self-signed) TLS="selfsign"; DOMAIN=""; TLS_SET=1; shift;;
    --http) TLS="none"; DOMAIN=""; TLS_SET=1; shift;;
    --db) need_val "$@"; DB="$2"; shift 2;;
    --restore) need_val "$@"; RESTORE="$2"; shift 2;;
    --import) need_val "$@"; IMPORT="$2"; shift 2;;
    --dry-run) DRY=1; shift;;
    --uninstall) UNINSTALL=1; shift;;
    --purge) PURGE=1; shift;;
    *) echo "未知参数 $1"; exit 2;;
  esac
done
BIN=/usr/local/bin/m-ui
DATA_DIR="$(dirname "$DB")"

# 卸载:与面板菜单里的"卸载"一致 —— 停服务、删单元与程序;数据目录默认保留,--purge 才删
if [ "$UNINSTALL" = 1 ]; then
  [ "$DRY" = 1 ] || [ "$(id -u)" -eq 0 ] || { echo "请以 root 运行"; exit 1; }
  if [ "$DRY" = 1 ]; then
    echo "[dry-run] 将执行:systemctl disable --now m-ui;删除 /etc/systemd/system/m-ui.service 与 $BIN(以及 .prev / .failed),以及运维页写过的 journald / sysctl / service override 文件"
    [ "$PURGE" = 1 ] && echo "[dry-run] --purge:同时删除 $DATA_DIR(数据库、证书、备份)" || echo "[dry-run] 保留 $DATA_DIR(数据库、证书、备份)"
    exit 0
  fi
  systemctl disable --now m-ui 2>/dev/null || true
  rm -f /etc/systemd/system/m-ui.service
  systemctl daemon-reload 2>/dev/null || true
  rm -f "$BIN" "$BIN.prev" "$BIN.failed"
  # 运维页写过的系统文件:journald 上限、内核参数、服务的句柄上限 override
  rm -f /etc/systemd/journald.conf.d/99-m-ui.conf /etc/sysctl.d/99-m-ui-tune.conf
  rm -rf /etc/systemd/system/m-ui.service.d
  systemctl daemon-reload 2>/dev/null || true
  if [ "$PURGE" = 1 ]; then rm -rf "$DATA_DIR"; echo "m-ui 已卸载,数据目录 $DATA_DIR 已删除"; else echo "m-ui 已卸载;数据目录 $DATA_DIR 已保留(数据库、证书、备份),重新安装即可恢复"; fi
  exit 0
fi

if [ "$DRY" = 1 ]; then
  echo "[dry-run] 不会修改任何文件。检查环境:"
  [ "$(id -u)" -eq 0 ] && echo "  root:是" || echo "  root:否(真正安装需要 root)"
  command -v systemctl >/dev/null && echo "  systemd:有" || echo "  systemd:无(真正安装需要 systemd)"
  command -v curl >/dev/null && echo "  curl:有" || echo "  curl:无(真正安装需要 curl)"
else
  [ "$(id -u)" -eq 0 ] || die "请以 root 运行(sudo -i 之后再执行,或在命令前加 sudo)"
  command -v systemctl >/dev/null || die "需要 systemd"
  command -v curl >/dev/null || die "需要 curl"
fi

# 这次是不是首次安装、要不要问首装的那几个问题(还原备份 / 导入旧库的:账号和证书跟着库来,不问)
FRESH=0; [ -f "$DB" ] || FRESH=1
SETUP=0; [ "$FRESH" = 1 ] && [ -z "$RESTORE" ] && [ -z "$IMPORT" ] && SETUP=1

# ---- 提问:只认键盘上真的敲进来的回答 ----
# 问答都走 /dev/tty(脚本本身可能是从管道读进来的,标准输入不是键盘);不设超时,没人回答就一直等。
# 没有终端(cloud-init、CI)或者给了 --yes:不问,按默认。
TTY=0
if { : </dev/tty; } 2>/dev/null && { : >/dev/tty; } 2>/dev/null; then TTY=1; fi
ASK=0; [ "$TTY" = 1 ] && [ "$YES" = 0 ] && [ "$DRY" = 0 ] && ASK=1
tsay() { printf '%s\n' "$*" >/dev/tty; }
# tty_flush 丢掉之前留在输入缓冲里的按键(粘贴命令时多带的换行、等下载时按过的回车):不然下面一读就读到它,
# 等于替人回答了(用户 11-21 在 Oracle Ubuntu 24.04 上遇到过)。逐个字符读,0.2 秒内没有新的就停
tty_flush() { while IFS= read -r -s -t 0.2 -n 1 _ </dev/tty 2>/dev/null; do :; done; }
# ask <变量名> <提示>:读一行(去掉首尾空白)。终端断开(读不到)= 中止,此时什么都还没改
ask() {
  local __name="$1" __ans=""
  printf '%s' "$2" >/dev/tty
  IFS= read -r __ans </dev/tty || { printf '\n' >/dev/tty; die "终端断开了,安装中止(什么都没改)"; }
  __ans="${__ans#"${__ans%%[![:space:]]*}"}"; __ans="${__ans%"${__ans##*[![:space:]]}"}"
  printf -v "$__name" '%s' "$__ans"
}
# ask_secret <变量名> <提示>:同上,输入不显示(密码);不去首尾空白
ask_secret() {
  local __name="$1" __ans=""
  printf '%s' "$2" >/dev/tty
  IFS= read -r -s __ans </dev/tty || { printf '\n' >/dev/tty; die "终端断开了,安装中止(什么都没改)"; }
  printf '\n' >/dev/tty
  printf -v "$__name" '%s' "$__ans"
}
# tty_confirm:经 sudo 的管道运行(curl … | sudo bash、sudo bash install.sh | tee)时,新版 sudo 给命令另开一个终端,
# 键盘输入可能传不进来 —— 那样后面的问题只能干等。先请人按一次回车:30 秒内收到 = 传得进来,照常问;
# 收不到就不往下装(这时什么都还没改),告诉他换哪条命令。只在这一种情况下才有这一步和这个时限。
tty_confirm() {
  [ -n "${SUDO_USER:-}" ] && { [ ! -t 0 ] || [ ! -t 1 ]; } || return 0
  tsay ""
  tsay "  ${B}先确认一下键盘输入传得进来${R}(这次是经 sudo 的管道运行的,有的系统上传不进来)"
  tty_flush
  printf '    请按一下回车: ' >/dev/tty
  if IFS= read -r -t 30 _ </dev/tty; then return 0; fi
  tsay ""
  tsay ""
  tsay "  ${E}x 没有收到键盘输入,安装没有开始(什么都没改)。${R}"
  tsay "    请换下面任意一条命令重新运行(可以直接复制):"
  tsay ""
  tsay "      sudo bash -c \"\$(curl -fsSL $RAW_URL)\""
  tsay "      sudo -i 之后:bash <(curl -fsSL $RAW_URL)"
  tsay ""
  tsay "    不想回答问题、全部用默认值(admin / admin、自签证书、放开系统防火墙):在原来的命令后面加 -s -- --yes"
  tsay "      curl -fsSL $RAW_URL | sudo bash -s -- --yes"
  tsay ""
  exit 3
}

# ---- 升级事务用的三个小函数(和 selfupdate 包里的 upgrade-watch 同一套判断)----

# 面板在本机的地址:端口、路径、是否 HTTPS 都按数据库里的设置来;取不到就为空,健康检查退化为"服务持续 active"
panel_url() {
  # 纯 IPv6 机器的地址带方括号(http://[2001:db8::1]:2053/app/),主机部分整段换成 127.0.0.1
  NO_COLOR=1 "$1" info -db "$DB" 2>/dev/null | grep -oE 'https?://[][A-Za-z0-9.:/_-]+' | head -1 | sed -E 's#^(https?://)(\[[^]/]*\]|[^]/:[]+)(:[0-9]+)?#\1127.0.0.1\3#' || true
}

# healthy <秒数>:服务 active 且面板首页回 2xx/3xx;没有地址时要求连续 8 秒 active 且期间没被 systemd 自动拉起过
healthy() {
  local i code nr0
  nr0="$(systemctl show -p NRestarts --value m-ui 2>/dev/null || echo 0)"
  for i in $(seq 1 "$1"); do
    if systemctl is-active --quiet m-ui; then
      if [ -n "${HEALTH_URL:-}" ]; then
        code="$(curl -ks -o /dev/null -w '%{http_code}' --max-time 3 "$HEALTH_URL" 2>/dev/null || echo 000)"
        if [ "$code" -ge 200 ] 2>/dev/null && [ "$code" -lt 400 ]; then
          # 首页会应答只说明进程活着;api/health(只对本机开放)还看数据面把线路都起来了没有,503 = 没起来
          hc="$(curl -ks -o /dev/null -w '%{http_code}' --max-time 3 "${HEALTH_URL%/}/api/health" 2>/dev/null || echo 000)"
          [ "$hc" = 503 ] || return 0
        fi
      elif [ "$i" -ge 8 ] && [ "$(systemctl show -p NRestarts --value m-ui 2>/dev/null || echo 0)" = "$nr0" ]; then
        return 0
      fi
    fi
    sleep 1
  done
  return 1
}

# write_status <rolledBack> <dbRestored> <healthy> <message>:结果文件,面板读到"回滚过"会在页面顶部提示
write_status() {
  printf '{"at":%s,"from":"v%s","to":"v%s","ok":false,"rolledBack":%s,"dbRestored":%s,"healthy":%s,"backup":"%s","failed":"%s","message":"%s"}\n' \
    "$(date +%s)" "${OLDVER:-?}" "${NEWVER:-?}" "$1" "$2" "$3" "${BK:-}" "$BIN.failed" "$4" > "$DATA_DIR/upgrade-status.json" 2>/dev/null || true
  printf '%s v%s → v%s rolledBack=%s dbRestored=%s healthy=%s %s\n' "$(date -Is)" "${OLDVER:-?}" "${NEWVER:-?}" "$1" "$2" "$3" "$4" >> "$DATA_DIR/upgrade.log" 2>/dev/null || true
}

# 不带来源 / latest / vX.Y.Z:从 GitHub Releases 取对应架构的压缩包
if [ -z "$SRC" ] || [ "$SRC" = "latest" ] || [[ "$SRC" == v[0-9]* ]]; then
  ARCH="$(uname -m)"
  case "$ARCH" in
    x86_64|amd64) ARCH=amd64;;
    aarch64|arm64) ARCH=arm64;;
    *) die "不支持的架构: $ARCH(仅 amd64 / arm64)";;
  esac
  if [ -z "$SRC" ] || [ "$SRC" = "latest" ]; then
    # 先走 releases/latest 的重定向拿标签(不经 API,无限流);拿不到再查 API。
    # 两句末尾的 || true 不能少:脚本开着 set -e 和 pipefail,curl 一报错(GitHub 临时 5xx / 429、超时)这句赋值就会带着
    # curl 的退出码让整个脚本退出,后一条路和下面那句说明都走不到(实际出过:CI 的安装测试在这里卡两分钟后以 22 退出)
    TAG="$(curl -fsSL --connect-timeout 10 --max-time 30 -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest" 2>/dev/null | sed -n 's#.*/tag/##p' || true)"
    if [ -z "$TAG" ]; then
      TAG="$(curl -fsSL --connect-timeout 10 --max-time 30 -H "User-Agent: m-ui-install" ${GITHUB_TOKEN:+-H "Authorization: Bearer $GITHUB_TOKEN"} "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null | grep -o '"tag_name": *"[^"]*"' | head -1 | cut -d'"' -f4 || true)"
    fi
    [ -n "$TAG" ] || die "无法从 GitHub 获取最新版本(网络不通、还没有 Release,或仓库为私有;私有仓库请设置 GITHUB_TOKEN,或直接传压缩包路径 / 下载地址)"
  else
    TAG="$SRC"
  fi
  SRC="https://github.com/$REPO/releases/download/$TAG/m-ui-linux-$ARCH.tar.gz"
  SUMS="https://github.com/$REPO/releases/download/$TAG/SHA256SUMS"
fi

if [ "$DRY" = 1 ]; then
  if [ "$FRESH" = 1 ]; then echo "安装 m-ui${TAG:+ $TAG}${ARCH:+ ($ARCH)}"; else echo "升级 m-ui${TAG:+ $TAG}${ARCH:+ ($ARCH)}"; fi
  echo "[dry-run] 计划:"
  echo "  来源:$SRC"
  [ -n "${SUMS:-}" ] && echo "  校验:$SUMS(SHA256 不一致则中止)"
  echo "  程序:$BIN(已存在则覆盖,先停服务)"
  echo "  数据:$DB;目录 $DATA_DIR、$DATA_DIR/cert、$DATA_DIR/backups(已存在的数据库、证书不动)"
  echo "  服务:/etc/systemd/system/m-ui.service(root 运行 m-ui run -db $DB,Restart=always),然后 systemctl enable --now m-ui"
  echo "  端口:面板 2053/tcp 路径 /app/,订阅 2056/tcp,代理面板 2054/tcp(首次安装的默认值,面板里可改)"
  if [ "$FRESH" = 0 ]; then
    echo "  这是升级:账号、证书、设置都不动;旧程序留作 $BIN.prev,先做升级前备份到 $DATA_DIR/backups/pre-upgrade-*.zip(只留最近两份);"
    echo "          新版本 90 秒内起不来就自动换回旧程序,仍起不来再还原那份备份,结果写 $DATA_DIR/upgrade-status.json"
    echo "  系统防火墙:升级不问、不动"
  else
    if [ "$SETUP" = 1 ]; then
      echo "  首次安装会问(直接回车用默认;没有终端、或加 --yes 时全部按默认):"
      echo "    管理员用户名 / 密码:默认 admin / admin(登录后面板会提醒改);--admin-user / --admin-pass 直接给"
      echo "    面板 HTTPS:默认自签证书(没有域名也能用);--domain 域名 = 签正式证书(签不下来先用自签);--http = 不用 HTTPS"
      echo "      证书用在面板、代理面板、线路上;正式证书还用在订阅上(自签的不用在订阅上:客户端拉订阅会校验证书)"
    fi
    case "$FW" in
      open) echo "  系统防火墙:要是有 ufw / firewalld / 镜像自带的 iptables 规则在拦入站,直接放开(可逆,先备份;m-ui firewall undo 恢复)";;
      keep) echo "  系统防火墙:保留不动;m-ui 用到的端口会自动在它那里放行";;
      *) echo "  系统防火墙:要是有 ufw / firewalld / 镜像自带的 iptables 规则在拦入站,会问要不要放开(回车 / y = 放开,n = 保留;没有终端、或加 --yes 时按放开算)";;
    esac
  fi
  echo "  不会碰:系统里已有的 sing-box / xray 等程序与它们的配置、其它服务"
  [ -n "$RESTORE" ] && echo "  还原备份:$RESTORE → $DB"
  [ -n "$IMPORT" ] && echo "  导入旧面板库:$IMPORT → $DB"
  exit 0
fi

if [ "$FRESH" = 1 ]; then head1 "安装 m-ui${TAG:+ $TAG}"; else head1 "升级 m-ui${TAG:+ $TAG}"; fi
# 首次安装、后面有问题要问的:先确认键盘输入传得进来(只有经 sudo 的管道运行才有这一步),传不进来就别白下载。
# 要问的都用参数给过了(账号、HTTPS、防火墙)就没有这一步
NEED_Q=0
if [ "$SETUP" = 1 ] && { [ "$USER_SET" = 0 ] || [ "$PASS_SET" = 0 ] || [ "$TLS_SET" = 0 ]; }; then NEED_Q=1; fi
if [ "$FRESH" = 1 ] && [ "$FW" = "ask" ]; then NEED_Q=1; fi
if [ "$NEED_Q" = 1 ] && [ "$ASK" = 1 ]; then tty_confirm; fi

step "下载与校验"
TMP="$(mktemp)"
case "$SRC" in
  http://*|https://*) dim "$SRC"; curl -fL --progress-bar "$SRC" -o "$TMP" || { rm -f "$TMP"; die "下载失败(网络不通,或这个版本没有这台机器架构的安装包)"; };;
  *) cp "$SRC" "$TMP";;
esac
# 官方 Release:先验校验清单的签名(v0.8.1 起的版本),再用清单比 SHA256,通不过就不装
# (能拦住 SHA256SUMS 这个请求的人也能换掉二进制,所以取不到摘要、取不到签名同样中止;
#  确实需要绕过时显式 MUI_SKIP_VERIFY=1)
if [ -n "${SUMS:-}" ] && [ "${MUI_SKIP_VERIFY:-}" != "1" ]; then
  if command -v sha256sum >/dev/null; then SUM="sha256sum"
  elif command -v shasum >/dev/null; then SUM="shasum -a 256"
  else rm -f "$TMP"; die "没有 sha256sum,无法校验下载内容,已中止(装 coreutils 后重试)"; fi
  VDIR="$(mktemp -d)"
  curl -fsSL "$SUMS" -o "$VDIR/SHA256SUMS" 2>/dev/null || { rm -rf "$TMP" "$VDIR"; die "取不到这个版本的 SHA256SUMS,无法校验,已中止"; }
  if signed_release "${TAG:-}"; then
    curl -fsSL "$SUMS.sshsig" -o "$VDIR/sshsig" 2>/dev/null || rm -f "$VDIR/sshsig"
    curl -fsSL "$SUMS.sig" -o "$VDIR/sig" 2>/dev/null || rm -f "$VDIR/sig"
    # 两种签名文件每个版本都发:缺哪一个都中止 —— 不然把这台系统验得了的那一种拿掉,就退成「验不了、只比 SHA256」了
    if [ ! -s "$VDIR/sshsig" ] || [ ! -s "$VDIR/sig" ]; then
      rm -rf "$TMP" "$VDIR"; die "取不到这个版本的签名(SHA256SUMS.sig / SHA256SUMS.sshsig),无法确认它是发布者发的,已中止"
    fi
    VRC=0; verify_sums "$VDIR/SHA256SUMS" "$VDIR/sshsig" "$VDIR/sig" || VRC=$?
    case "$VRC" in
      0) ok "签名校验通过";;
      1) rm -rf "$TMP" "$VDIR"; die "签名校验失败:这个版本的校验清单不是发布者签的(或下载被动过),已中止";;
      *) warn "这台系统没有能验签名的工具(需要 OpenSSH 8.1+ 的 ssh-keygen,或 OpenSSL 3+),这次只做 SHA256 校验";;
    esac
  fi
  # 清单一行是「摘要  文件名」;文件名前带 * 的写法(sha256sum 的二进制标记)也认,和面板内更新一样
  WANT="$(awk -v f="m-ui-linux-$ARCH.tar.gz" '{ n = $2; sub(/^\*/, "", n); if (NF == 2 && n == f) { print tolower($1); exit } }' "$VDIR/SHA256SUMS")"
  rm -rf "$VDIR"
  [ -n "$WANT" ] || { rm -f "$TMP"; die "这个版本的 SHA256SUMS 里没有 m-ui-linux-$ARCH.tar.gz,无法校验,已中止"; }
  GOT="$($SUM "$TMP" | awk '{print $1}')"
  [ "$WANT" = "$GOT" ] || { rm -f "$TMP"; die "校验失败:下载的文件与 Release 的 SHA256 不一致,已中止"; }
  ok "SHA256 校验通过"
fi
# Releases 里是 tar.gz(内含单文件 m-ui),也接受裸二进制
if file "$TMP" 2>/dev/null | grep -qi gzip || [[ "$SRC" == *.tar.gz ]]; then
  EXTRACT="$(mktemp -d)"
  # 只解出 m-ui 这一个成员:压缩包里就算有 ../ 之类的路径也不会落到别处
  tar -xzf "$TMP" -C "$EXTRACT" m-ui || { rm -rf "$EXTRACT"; rm -f "$TMP"; die "压缩包里没有 m-ui"; }
  mv "$EXTRACT/m-ui" "$TMP"
  rm -rf "$EXTRACT"
fi
chmod 0700 "$TMP" # 临时文件只给 root 执行
"$TMP" version >/dev/null || { rm -f "$TMP"; die "二进制无法执行(架构不符?)"; }
NEWVER="$("$TMP" version 2>/dev/null | awk '{print $2}' || true)"
ok "安装包可用:m-ui ${NEWVER:-}"

# ---- 首次安装:把要问的一次问完 ----
FW_KIND=""
if [ "$FRESH" = 1 ]; then
  FW_KIND="$("$TMP" firewall detect 2>/dev/null | head -1 || true)" # 空 = 没有在拦入站的系统防火墙
fi
if [ "$SETUP" = 1 ] && [ "$ASK" = 1 ] && { [ "$USER_SET" = 0 ] || [ "$PASS_SET" = 0 ] || [ "$TLS_SET" = 0 ]; }; then
  tsay ""
  tsay "  ${B}首次安装设置${R}"
  tsay "    ${D}直接回车 = 用方括号里的默认值;这几样以后都能在面板里改${R}"
  tty_flush
  if [ "$USER_SET" = 0 ]; then
    tsay ""
    while :; do
      ask ADMIN_USER "    管理员用户名 [admin]: "
      [ -n "$ADMIN_USER" ] || break
      if [ "${#ADMIN_USER}" -le 32 ] && [[ "$ADMIN_USER" != *[[:space:]]* ]]; then break; fi
      tsay "    ${Y}! 用户名要 1~32 个字符,不能有空格${R}"
    done
  fi
  if [ "$PASS_SET" = 0 ]; then
    while :; do
      ask_secret ADMIN_PASS "    管理员密码 [admin](输入时不显示,至少 6 位): "
      [ -n "$ADMIN_PASS" ] || break
      if [ "${#ADMIN_PASS}" -lt 6 ]; then tsay "    ${Y}! 密码至少 6 位(直接回车 = 用默认的 admin)${R}"; continue; fi
      ask_secret PASS2 "    再输入一次: "
      [ "$ADMIN_PASS" = "$PASS2" ] && break
      tsay "    ${Y}! 两次输入的不一样,重新来${R}"
    done
  fi
  if [ "$TLS_SET" = 0 ]; then
    tsay ""
    tsay "    面板 HTTPS"
    tsay "    ${D}没有域名:直接回车,用自签证书。浏览器第一次打开面板会提示「不安全」—— 那是自签证书的正常现象,${R}"
    tsay "    ${D}连接照样加密,点「高级」→「继续前往」即可${R}"
    tsay "    ${D}有域名:输入它,签一张正式证书(域名要已经解析到这台,80 端口要能从外面连进来)${R}"
    while :; do
      ask DOMAIN "    域名 [回车 = 自签证书]: "
      DOMAIN="$(printf '%s' "$DOMAIN" | tr 'A-Z' 'a-z')"
      if [ -z "$DOMAIN" ]; then TLS="selfsign"; break; fi
      if [[ ! "$DOMAIN" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$ ]]; then
        tsay "    ${Y}! 域名格式不对:写成 hk.example.com 这样(不带 http://、端口和路径;泛域名装好后在面板「证书」页签)${R}"; continue
      fi
      tsay "    ${D}正在核对域名解析和 80 端口 …${R}"
      PROBLEMS="$("$TMP" check-domain "$DOMAIN" 2>/dev/null || true)"
      if [ -z "$PROBLEMS" ]; then TLS="acme"; tsay "    ${G}+${R} 域名解析到这台,80 端口空着"; break; fi
      while IFS= read -r p; do if [ -n "$p" ]; then tsay "    ${Y}! $p${R}"; fi; done <<EOF
$PROBLEMS
EOF
      tsay "      1 = 重新输入域名      2 = 改用自签证书      3 = 仍然用它签(签不下来会先用自签)"
      CH=""
      while :; do
        ask CH "    请选择 [1]: "
        case "${CH:-1}" in 1|2|3) break;; esac
        tsay "    ${Y}! 输入 1、2 或 3${R}"
      done
      case "${CH:-1}" in
        2) DOMAIN=""; TLS="selfsign"; break;;
        3) TLS="acme"; break;;
      esac
    done
  fi
fi
# 没问的(没有终端、--yes、用参数给过了):补上默认
if [ "$SETUP" = 1 ]; then
  [ -n "$TLS" ] || TLS="selfsign"
  if [ -n "$ADMIN_USER" ] && { [ "${#ADMIN_USER}" -gt 32 ] || [[ "$ADMIN_USER" == *[[:space:]]* ]]; }; then rm -f "$TMP"; die "管理员用户名要 1~32 个字符,不能有空格"; fi
  if [ -n "$ADMIN_PASS" ] && [ "${#ADMIN_PASS}" -lt 6 ]; then rm -f "$TMP"; die "管理员密码至少 6 位(不给 = 用默认的 admin)"; fi
fi
# 系统防火墙:这台上真有在拦入站的才问(和上面几个问题接着问完)
if [ "$FRESH" = 1 ] && [ -n "$FW_KIND" ] && [ "$FW" = "ask" ]; then
  if [ "$ASK" = 1 ]; then
    tsay ""
    tsay "    系统防火墙($FW_KIND)开着"
    tsay "    ${D}没在它那里放行的端口,从外面连不上 —— 云厂商控制台放行了也一样。${R}"
    tsay "    ${D}放开是可逆的(先备份,m-ui firewall undo 或面板「防火墙」页随时恢复);真要挡端口,请在云厂商的安全组里设。${R}"
    tsay "      y = 放开(回车)      n = 保留(m-ui 用到的端口会自动在它那里放行)"
    tty_flush
    while :; do
      ask FWANS "    放开它吗 [Y/n]: "
      case "$FWANS" in
        ""|y|Y|yes|YES|Yes) FW="open"; break;;
        n|N|no|NO|No) FW="keep"; break;;
      esac
      tsay "    ${Y}! 输入 y 或 n(直接回车 = y)${R}"
    done
  else
    FW="open" # 没有终端可问(cloud-init、CI)或 --yes:按默认
  fi
fi

mkdir -p "$DATA_DIR" "$DATA_DIR/cert" "$DATA_DIR/backups"

# ---- 升级前:留旧程序、做备份、记下面板本机地址 ----
PREV=""; OLDVER=""; BK=""; HEALTH_URL=""
if [ "$FRESH" = 0 ] && [ -x "$BIN" ]; then
  step "升级前备份"
  OLDVER="$("$BIN" version 2>/dev/null | awk '{print $2}' || true)"
  HEALTH_URL="$(panel_url "$BIN")"
  cp -p "$BIN" "$BIN.prev" && PREV="$BIN.prev"
  BK="$DATA_DIR/backups/pre-upgrade-${OLDVER:-unknown}-$(date +%Y%m%d-%H%M%S).zip"
  if "$BIN" backup -db "$DB" -out "$BK" >/dev/null 2>&1; then
    ok "$BK"
    ls -1t "$DATA_DIR"/backups/pre-upgrade-*.zip 2>/dev/null | tail -n +3 | xargs -r rm -f
  else
    BK=""; warn "升级前备份失败(继续;回滚时只换回旧程序)"
  fi
fi

if [ "$FRESH" = 1 ]; then step "安装并启动"; else step "换上新程序并重启"; fi
if systemctl is-active --quiet m-ui; then
  # 主机开着主机容灾时先暂停接任 15 分钟:升级重启那一两分钟备用别误判主机失联(老版本没有这个命令,忽略)
  "$BIN" pause-takeover -db "$DB" 15 2>/dev/null || true
  systemctl stop m-ui
fi
install -m 0755 "$TMP" "$BIN"
rm -f "$TMP"

INIT_TLS=""; INIT_FP=""; INIT_DEFAULT_PASS=1
if [ -n "$RESTORE" ]; then
  line "还原备份 $RESTORE → $DB"
  "$BIN" restore -db "$DB" -from "$RESTORE"
elif [ -n "$IMPORT" ]; then
  line "从旧面板数据库导入 $IMPORT → $DB"
  "$BIN" import -from "$IMPORT" -to "$DB"
elif [ "$SETUP" = 1 ]; then
  # 建库,设好管理员和 HTTPS(密码走环境变量,不进进程列表)
  INIT_OUT="$(MUI_ADMIN_USER="$ADMIN_USER" MUI_ADMIN_PASS="$ADMIN_PASS" "$BIN" init -db "$DB" -tls "$TLS" ${DOMAIN:+-domain "$DOMAIN"} ${EMAIL:+-email "$EMAIL"})" \
    || die "初始化失败(见上面的原因);修正后重新运行安装脚本即可"
  INIT_TLS="$(printf '%s\n' "$INIT_OUT" | sed -n 's/^tls=//p' | head -1)"
  INIT_FP="$(printf '%s\n' "$INIT_OUT" | sed -n 's/^fingerprint=//p' | head -1)"
  INIT_DEFAULT_PASS="$(printf '%s\n' "$INIT_OUT" | sed -n 's/^defaultPass=//p' | head -1)"
  ok "管理员:$(printf '%s\n' "$INIT_OUT" | sed -n 's/^admin=//p' | head -1)"
  case "$INIT_TLS" in
    selfsign) ok "面板 HTTPS:自签证书";;
    acme) ok "面板 HTTPS:先用自签证书,服务起来后给 $DOMAIN 签正式证书";;
    *) warn "面板没有用 HTTPS(http);之后可以在面板「证书」页加证书";;
  esac
fi
# 新程序按库里的设置(含监听地址)给健康检查地址:老程序只会写 127.0.0.1,面板只监听某个地址时好好的新版本会被误判回滚
U="$("$BIN" health-url -db "$DB" 2>/dev/null | grep -E '^https?://' | head -1 || true)"
[ -z "$U" ] || HEALTH_URL="$U"

cat >/etc/systemd/system/m-ui.service <<EOF
[Unit]
Description=m-ui panel and data plane (sing-box)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=root
WorkingDirectory=$DATA_DIR
ExecStart=$BIN run -db $DB
Restart=always
RestartSec=2
LimitNOFILE=1048576
LimitNPROC=1048576
TasksMax=infinity

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now m-ui >/dev/null 2>&1 || systemctl enable --now m-ui
[ -n "$HEALTH_URL" ] || HEALTH_URL="$(panel_url "$BIN")"

# ---- 系统防火墙(只在首次安装时;升级不动)----
# 判断和动手都交给程序自己(m-ui firewall …):和面板「防火墙」页的「放开系统防火墙」是同一个动作,记在同一个地方,哪边都能撤销。
# 要不要放开前面已经问过(FW=open / keep),这里只是照办。
FW_NOTE=""
firewall_step() {
  [ -n "$FW_KIND" ] || return 0 # 没有在拦入站的系统防火墙
  if [ "$FW" = "keep" ]; then
    FW_NOTE="系统防火墙($FW_KIND)保留着:m-ui 用到的端口会自动在它那里放行;以后想放开:m-ui firewall open,或面板「防火墙」页"
    return 0
  fi
  if "$BIN" firewall open -db "$DB" >/dev/null 2>&1; then
    if [ -z "$("$BIN" firewall detect 2>/dev/null | head -1 || true)" ]; then
      FW_NOTE="系统防火墙($FW_KIND)已放开;恢复:m-ui firewall undo,或面板「防火墙」页"
    else
      FW_NOTE="系统防火墙($FW_KIND)还在拦入站:请自己在它那里放行 m-ui 用到的端口(m-ui firewall status 看详情)"
    fi
  else
    FW_NOTE="系统防火墙($FW_KIND)没能放开;装好后可以再试:m-ui firewall open"
  fi
}

# acme_wait:首次安装要了域名证书的,等它签完(最多 5 分钟),结果放进 ACME_STATE(ok / failed / pending)和 ACME_DETAIL
ACME_STATE=""; ACME_DETAIL=""
acme_wait() {
  local i st=""
  for i in $(seq 1 100); do
    st="$("$BIN" init-status -db "$DB" 2>/dev/null || true)"
    ACME_STATE="$(printf '%s\n' "$st" | sed -n '1p')"
    ACME_DETAIL="$(printf '%s\n' "$st" | sed -n '2p')"
    [ "$ACME_STATE" = "pending" ] || return 0
    sleep 3
  done
}

if healthy 90; then
  rm -f "$PREV"
  ok "服务已启动,面板正常"
  if [ "$FRESH" = 1 ]; then firewall_step || true; fi
  if [ "$INIT_TLS" = "acme" ]; then
    step "签发正式证书($DOMAIN)"
    dim "向证书机构验证域名,一般半分钟到一分钟 …"
    acme_wait
    case "$ACME_STATE" in
      ok) ok "证书已签发:线路、面板、代理面板、订阅都已用上";;
      pending) warn "还没签完(超过 5 分钟):先用自签证书;进度看面板「证书」页";;
      *) bad "没签下来:${ACME_DETAIL:-原因见面板「证书」页的签发日志}"
         dim "面板先用自签证书;把问题解决后,在面板「证书」页重新签发即可";;
    esac
    sleep 6 # 面板换监听要几秒:等它换好再打印地址
  fi
  if [ "$FRESH" = 1 ]; then head1 "m-ui 安装完成"; else head1 "m-ui 升级完成${OLDVER:+ v$OLDVER →}${NEWVER:+ v$NEWVER}"; fi
  "$BIN" info -db "$DB"
  [ -z "$FW_NOTE" ] || { dim "$FW_NOTE"; echo; }
  if [ "$SETUP" = 1 ]; then
    step "下一步"
    if [ "$INIT_DEFAULT_PASS" = 1 ]; then
      line "1. 登录面板,先改密码(概览页的「开始使用」第一步)"
    else
      line "1. 登录面板"
    fi
    line "2. 一键建线路(默认 VLESS + Reality,不用证书和域名)"
    line "3. 建用户、发订阅"
    echo
    dim "要当副机:面板「设置」里打开「作为副服务器运行」,再到主服务器的「服务器」页添加这台"
    dim "用过 m-ui:面板「备份」页还原以前的备份,或者重装时加 --restore 备份.zip(旧面板的库用 --import)"
  elif [ -n "$IMPORT" ]; then
    dim "账号沿用旧面板库;忘记密码可执行: m-ui passwd -db $DB"
  elif [ -n "$RESTORE" ]; then
    dim "账号沿用备份;忘记密码可执行: m-ui passwd -db $DB"
  fi
  echo
  exit 0
fi

# ---- 起不来:回滚 ----
bad "新版本没有正常启动:"; journalctl -u m-ui -n 20 --no-pager || true
if [ -z "$PREV" ]; then
  die "启动失败(首次安装,没有旧版本可回滚);上面是服务的日志,也可以运行 m-ui doctor 查原因"
fi
step "回滚到 v$OLDVER"
systemctl stop m-ui || true
mv -f "$BIN" "$BIN.failed"
mv -f "$PREV" "$BIN"
systemctl start m-ui || true
if healthy 60; then
  write_status true false true "已回滚到 v$OLDVER,面板正常;失败的新程序保留在 $BIN.failed"
  warn "已回滚到 v$OLDVER,面板正常。失败的新程序保留在 $BIN.failed;升级前备份:${BK:-无}"
  exit 1
fi
if [ -n "$BK" ]; then
  line "旧程序仍未起来,还原升级前备份 $BK …"
  systemctl stop m-ui || true
  "$BIN" restore -db "$DB" -from "$BK" || true
  systemctl start m-ui || true
  if healthy 60; then
    write_status true true true "已回滚到 v$OLDVER 并还原升级前数据库备份,面板正常;失败的新程序保留在 $BIN.failed"
    warn "已回滚到 v$OLDVER 并还原升级前数据库,面板正常。失败的新程序保留在 $BIN.failed"
    exit 1
  fi
fi
write_status true "$([ -n "$BK" ] && echo true || echo false)" false "已换回 v$OLDVER 但面板仍未起来,请查看 journalctl -u m-ui"
bad "回滚后仍未起来,请查看:journalctl -u m-ui -n 50 --no-pager"; journalctl -u m-ui -n 30 --no-pager || true
exit 1
