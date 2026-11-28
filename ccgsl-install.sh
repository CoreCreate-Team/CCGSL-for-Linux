#!/bin/sh
# ============================================================================
#  CCGSL for Linux —— 纯净服务器一键安装脚本(仅支持 Debian/Ubuntu 系)
# ----------------------------------------------------------------------------
#  用法(一条命令即可):
#     bash ccgsl-install.sh                                                # A. 发版安装(最推荐):版本/资产名/sha256 全部读 releases/latest.json
#     curl -fsSL <仓库 raw 地址>/ccgsl-install.sh | sudo bash                # A1. 同上,但直接跑远程脚本(本机不用先克隆;先看一眼更稳,见 INSTALL.md)
#     CCGSL_VERSION=1.4.5 bash ccgsl-install.sh                           # A2. 装指定版本(仍强制校验 sha256)
#     sh ccgsl-install.sh --binary https://example.com/ccgsl-linux        # B. 预编译二进制(自备,无摘要可校验)
#     sh ccgsl-install.sh --binary ./ccgsl-linux                          # B. 本地已有的二进制
#     sh ccgsl-install.sh --source https://github.com/<org>/<repo>.git    # C. 从源码构建(make embed)
#     sh ccgsl-install.sh --source /root/CCGSL-for-Linux                  # C. 从本地源码目录构建
#
#  发版安装(A)的版本从哪来(重要):
#     * 唯一真相是仓库里的 releases/latest.json(匿名可读的 raw 通道),脚本**不写死任何版本号**;
#       发新版只要更新 latest.json,本脚本不用改。
#     * 校验:优先用清单里 assets[].sha256;清单里没有该版本的条目时,退化为下载同名
#       .sha256 侧车文件校验;两者都拿不到 → **拒绝安装**(退出码 4),不落盘、不改系统。
#     * 摘要对不上 → 同样拒绝安装,临时文件删掉,系统零改动。
#
#  全部参数(都可以不写,默认值见下):
#     --version <x.y.z>     指定要装的版本(等价于 CCGSL_VERSION=x.y.z;默认取清单里的最新版)
#     --binary <path|url>   用预编译二进制安装(path 或 http(s):// URL 或 .tar.gz 包)
#     --sha256 <hex>        自备二进制时给定的期望摘要(配合 --binary 的 URL 使用;
#                           给了就强校验,不给只能做 ELF/架构检查 —— 官方发版件请直接用发版安装)
#     --source <url|dir>    从源码构建(git URL 或本地目录);与 --binary 二选一
#     --source-ref <ref>    源码为 git URL 时检出的分支/标签(默认默认分支)
#     --port <n>            监听端口(默认 8080;刻意不用 8720,避免与老部署撞车)
#     --host <addr>         监听地址(默认 0.0.0.0,即对外可访问)
#     --install-dir <dir>   安装目录(默认 /opt/ccgsl)
#     --data-dir <dir>      数据目录(默认 <install-dir>/data)
#     --user <name>         运行用的系统用户(默认 ccgsl,永不用 root 跑)
#     --unit-name <name>    systemd 单元名(默认 ccgsl.service)
#     --with-steam-libs     额外安装 SteamCMD 需要的 32 位运行库(lib32gcc-s1 libc6-i386)
#     --deps / --no-deps    是否自动 apt 安装缺失依赖(默认 deps:缺什么装什么)
#     --mirror / --no-mirror  是否走国内镜像(默认 auto:探测公网源速度后决定)
#     --apt-mirror <auto|none|URL>  apt 源镜像(auto=走国内镜像时把 deb.debian.org 换成 aliyun)
#     --go-version <v>      源码构建时,若本机没有合适 Go,则下载这个版本(默认 1.24.6)
#     --node-version <v>    源码构建时,若本机没有合适 Node,则下载这个版本(默认 22.20.0)
#     --force               已经装过时强制重装(会停服务、覆盖二进制;绝不删数据目录)
#     --keep-build          保留源码构建目录(排错用)
#     --no-public-ip        不探测公网 IP(只列内网/回环地址)
#     --manifest <url|file> 覆盖发行清单来源(默认 raw 通道的 releases/latest.json;本地测试用)
#     --help                显示这段帮助
#
#  环境变量:
#     CCGSL_VERSION=<x.y.z>      指定版本(同 --version)
#     CCGSL_SHA256=<64位hex>     自备 --binary URL 时的期望摘要(同 --sha256)
#     CCGSL_MANIFEST_URL=<url>   覆盖清单来源(同 --manifest)
#     CCGSL_RELEASE_BASE=<url>   覆盖发行件下载前缀(默认走清单里的 url;清单没给 url 时按
#                                https://github.com/CoreCreate-Team/CCGSL-for-Linux/releases/download 拼)
#     CCGSL_TMPDIR=<dir>         临时目录的父目录(默认 /tmp;隔离测试用)
#     CCGSL_APT_LOCK_TIMEOUT=<秒>  apt/dpkg 锁被别人占用时最多等多少秒(默认 300;0 = 不等,
#                                立刻失败)。占用者(pid/命令)会打印出来,等到了就自动继续。
#     NO_COLOR=<非空>             关掉彩色输出(等价于 https://no-color.org/ 的约定;
#                                输出被重定向/管道时本来就不输出颜色码)
#
#  退出码: 0 成功(含"已安装,跳过") 1 参数错 2 前置检查失败 3 依赖安装失败
#          4 二进制获取/校验失败(含摘要不匹配、拿不到摘要被拒) 5 源码构建失败
#          6 systemd 配置/启动失败 7 健康检查失败
#
#  管道执行(curl … | sudo bash)说明 —— 这条路是**一等公民**,实测可用:
#    * 本脚本**不读 stdin、不要求 tty**:核心流程里没有 read,唯一的 tty 判断是
#      `[ -t 1 ]`(只决定 stdout 要不要上色);所以 stdin 是"管道/立刻 EOF"都能跑完。
#    * ⚠ 反过来,**不要**在脚本开头写 `exec </dev/null`(或 `exec </dev/tty`):
#      管道执行时 bash 的**脚本源本身就是 stdin(fd 0)**,改掉 fd 0 等于把剩下的
#      脚本内容换成 /dev/null —— 脚本会**静默截断、还返回 0**(本机实测:`echo A;
#      exec </dev/null; echo B` 经管道只输出 A 且 rc=0,用户以为装完了其实啥也没干)。
#    * 要防某个子命令误读 stdin,正确做法是**逐条命令**写 `</dev/null`
#      (见 apt-get 那几行),而不是全局改 fd 0。
#    * 本机没有 ccgsl-uninstall.sh 时(一行命令装的),用安装结束打印的那条
#      `curl -fsSL <raw 前缀>/ccgsl-uninstall.sh | sudo bash -s -- …` 卸载。
#
#  apt/dpkg 被锁住时怎么办(重要 —— 用户真机上踩过):
#    * 服务器上常常有别的东西在跑 apt:unattended-upgrades、apt-daily 定时任务、另一个
#      正在装包的 ssh 会话……这时旧版本会直接报 "Could not get lock /var/lib/dpkg/lock-frontend
#      It is held by process 938 (apt-get)" 然后失败退出,用户得自己猜、自己重跑。
#    * 现在的行为:**先等**(默认最多 300 秒,可用 CCGSL_APT_LOCK_TIMEOUT 调):
#        - 轮询等锁,并把占用者的 pid + 命令行打出来(读 /proc;fuser/lsof 是可选增强);
#        - 同时给 apt-get 传 -o DPkg::Lock::Timeout=<秒>(apt 自带的等锁参数:实测只覆盖
#          dpkg frontend lock,不管 lists.lock —— 后者由上面的轮询负责);
#        - 锁在等待期间释放 → **自动继续装依赖**,不需要用户重跑;
#        - 等超时 → 明确报错(退出码 3)+ 可照做的提示(含占用者 pid/命令),且
#          **不留半装状态**(第 2/7 步失败时,建用户/目录/服务都还没开始)。
#
#  为什么国内服务器需要镜像(脚本注释版说明):
#    * 官方 Go 下载走 dl.google.com / go.dev,国内经常连不上(实测该服务器
#      golang.google.cn 都超时),所以用 mirrors.aliyun.com/golang;
#    * Node 官方走 nodejs.org,国内下载常见几十 KB/s 甚至超时,
#      所以用 mirrors.aliyun.com/nodejs-release;
#    * `go build` 默认走 proxy.golang.org(国内不通),所以设 GOPROXY=https://goproxy.cn,direct;
#    * `npm install` 默认走 registry.npmjs.org(国内很慢),所以设 registry.npmmirror.com;
#    * apt 源 deb.debian.org / archive.ubuntu.com 在国内也很慢,故 --apt-mirror auto 时
#      换成 mirrors.aliyun.com(只改已知的官方主机名,并先备份原文件)。
#      ⚠ Debian 13(trixie)换了写法:官方地址在 /etc/apt/mirrors/*.list,由
#      sources.list.d/debian.sources 用 `URIs: mirror+file:///…` 引过去 —— 只改
#      sources.list/*.sources 在 Debian 13 上等于没改(实测)。所以这里也把
#      /etc/apt/mirrors/*.list 纳入(Ubuntu / 老 Debian 没这个目录,自动跳过)。
#    以上都可以用 --no-mirror 关掉,或用 --mirror 强制打开。
#
#  说明:本脚本是**发给用户的交付物**(不是构建工具),所以随仓库一起发布,位于仓库根
#  目录(scripts/ 与 Makefile 属于本机构建工具,被 .gitignore 排除,不放那里)。
#  不写入任何密钥/令牌。
#  适配 sh:Debian/Ubuntu 的 /bin/sh 是 dash,所以脚本只用 POSIX 语法;
#  `set -o pipefail` 在 dash 下不存在,这里做了"有则启用"的兼容处理。
# ============================================================================

set -eu
# dash 不支持 pipefail:能开就开,开不了也不影响(见文件头说明)。
if (set -o pipefail) 2>/dev/null; then
  set -o pipefail
fi

APP_NAME="CCGSL for Linux"
BIN_NAME="ccgsl-linux"
DEFAULT_PORT=8080
DEFAULT_HOST="0.0.0.0"
DEFAULT_USER="ccgsl"
DEFAULT_INSTALL_DIR="/opt/ccgsl"
DEFAULT_UNIT="ccgsl.service"
DEFAULT_GO_VERSION="1.24.6"
DEFAULT_NODE_VERSION="22.20.0"
GO_MIN_VERSION="1.24"
NODE_MIN_MAJOR=20
LOG_FILE_DEFAULT="/var/log/ccgsl.log"

# ---- 发行清单(单一真相):版本号/资产名/sha256 都从这里读,脚本里不写死版本 ----
DEFAULT_MANIFEST_URL="https://raw.githubusercontent.com/CoreCreate-Team/CCGSL-for-Linux/master/releases/latest.json"
MIRROR_MANIFEST_URL="https://gitee.com/shanghai-xinchuang-and-network/CCGSL-for-Linux/raw/master/releases/latest.json"
GITHUB_RELEASES_URL="https://github.com/CoreCreate-Team/CCGSL-for-Linux/releases"
DEFAULT_RELEASE_BASE="$GITHUB_RELEASES_URL/download"
# 同一个 raw 通道的前缀(把 /releases/latest.json 去掉)。仓库里的其它文件(如
# ccgsl-uninstall.sh)也从这里取 —— 用"一行命令"装的人本机没有这些脚本文件。
DEFAULT_RAW_BASE="${DEFAULT_MANIFEST_URL%/releases/latest.json}"
MANIFEST_URL="${CCGSL_MANIFEST_URL:-$DEFAULT_MANIFEST_URL}"
RELEASE_BASE="${CCGSL_RELEASE_BASE:-$DEFAULT_RELEASE_BASE}"

# 国内镜像(见文件头"为什么需要镜像")
MIRROR_GO="https://mirrors.aliyun.com/golang"
MIRROR_NODE="https://mirrors.aliyun.com/nodejs-release"
MIRROR_NPM="https://registry.npmmirror.com"
MIRROR_GOPROXY="https://goproxy.cn,direct"
UPSTREAM_GO="https://go.dev/dl"
UPSTREAM_NODE="https://nodejs.org/dist"
UPSTREAM_GOPROXY="https://proxy.golang.org,direct"
UPSTREAM_NPM="https://registry.npmjs.org"

# ---- apt/dpkg 等锁 ----
# 另一个 apt/dpkg(如 unattended-upgrades、apt-daily 定时任务、别人的 ssh 会话)占着
# /var/lib/dpkg/lock-frontend 时:**先等**再失败。0 = 不等(旧行为)。取值合法性在第 2/7
# 步校验(那时 warn 才定义好)。详见文件头"apt/dpkg 被锁住时怎么办"。
APT_LOCK_TIMEOUT="${CCGSL_APT_LOCK_TIMEOUT:-300}"

# ---- 参数默认值 ----
MODE=""                 # binary | source
BIN_ARG=""
SRC_ARG=""
SRC_REF=""
REQ_VERSION="${CCGSL_VERSION:-}"   # 用户指定版本(空 = 用清单里的最新版)
USER_SHA256="${CCGSL_SHA256:-}"    # --binary 自带件的期望摘要(可选)
PORT="$DEFAULT_PORT"
HOST="$DEFAULT_HOST"
INSTALL_DIR="$DEFAULT_INSTALL_DIR"
DATA_DIR=""
RUN_USER="$DEFAULT_USER"
UNIT_NAME="$DEFAULT_UNIT"
INSTALL_DEPS=1
FORCE=0
KEEP_BUILD=0
MIRROR_MODE="auto"      # auto | on | off
APT_MIRROR="auto"       # auto | none | URL
GO_VERSION="$DEFAULT_GO_VERSION"
NODE_VERSION="$DEFAULT_NODE_VERSION"
WANT_STEAM_LIBS=0
WANT_PUBLIC_IP=1

TMP_ROOT=""
BUILD_DIR=""
KEEP_TMP_DIRS=""
TMP_PARENT="${CCGSL_TMPDIR:-/tmp}"

# ---- 发行件解析结果(resolve_release 填充)----
REL_VERSION=""       # 实际安装的版本号
REL_TAG=""           # 清单里的 tag(默认 v<版本>)
REL_NAME=""          # 资产名 ccgsl-linux-<版本>.tar.gz
REL_URL=""           # 资产 URL
REL_SIZE=""          # 清单里的字节数(仅用于核对下载完整性)
REL_SHA256=""        # 期望的 sha256(来自清单或侧车)
REL_SHA_SOURCE=""    # manifest | sidecar | none —— 用于如实报告"摘要从哪来"
MANIFEST_RAW=""

# ---------------------------------------------------------------------------
# 输出与工具函数
# ---------------------------------------------------------------------------
# 颜色 ***必须让变量里装的是真的 ESC 字节(0x1b)***,不能是字面文本 '\033[31m':
# 下面所有输出都走 `printf '...%s...'`,而 printf 的 %s **不解释反斜杠转义**,
# 所以把 '\033[31m' 塞进变量再 %s 出来,终端上看到的就是字面 `\033[31m` 十个字符。
# 之前就是这么写的(`[ -t 1 ]` 只决定了"要不要往变量里塞那串字面文本"),于是:
#   * 交互式终端(真 tty):塞了 → 用户看到 `\033[1m==> 1/7 前置检查\033[0m` 这种乱码;
#   * 非交互(管道/重定向):不塞 → 输出干净,所以历次"非交互"验证全是绿的,
#     彩色分支从未被真跑过(这正是这个 bug 能活到用户 ssh 里才暴露的原因)。
# 现在用 `$(printf '\033[31m')` 生成真字节后再放进变量,变量在任何 printf '%s'
# 调用点都能直接生效;非终端时仍是空串,输出保持干净。
# 上色按"对应流"判断:stdout 的 step/info/ok 看 fd 1,warn/die 走的是 stderr 看 fd 2
# ——这样 `bash ccgsl-install.sh > install.log` 时日志文件里不会混进转义码,
# 而终端上(哪怕 stdout 被重定向)的告警仍然有颜色。
# 另:尊重 NO_COLOR(https://no-color.org/,非空即一律不上色),给用户一个关颜色的开关。
if [ -z "${NO_COLOR:-}" ] && [ -t 1 ]; then
  C_RED="$(printf '\033[31m')"; C_GRN="$(printf '\033[32m')"; C_YEL="$(printf '\033[33m')"
  C_CYN="$(printf '\033[36m')"; C_BLD="$(printf '\033[1m')";  C_OFF="$(printf '\033[0m')"
else
  C_RED=''; C_GRN=''; C_YEL=''; C_CYN=''; C_BLD=''; C_OFF=''
fi
if [ -z "${NO_COLOR:-}" ] && [ -t 2 ]; then
  E_RED="$(printf '\033[31m')"; E_YEL="$(printf '\033[33m')"; E_OFF="$(printf '\033[0m')"
else
  E_RED=''; E_YEL=''; E_OFF=''
fi

step() { printf '\n%s==> %s%s\n' "$C_BLD" "$*" "$C_OFF"; }
info() { printf '%s[信息]%s %s\n' "$C_CYN" "$C_OFF" "$*"; }
ok()   { printf '%s[完成]%s %s\n' "$C_GRN" "$C_OFF" "$*"; }
warn() { printf '%s[提示]%s %s\n' "$E_YEL" "$E_OFF" "$*" >&2; }
die()  { _code="$1"; shift; printf '%s[错误]%s %s\n' "$E_RED" "$E_OFF" "$*" >&2; exit "$_code"; }

have() { command -v "$1" >/dev/null 2>&1; }

# sha256 工具:优先 sha256sum(coreutils),退到 busybox,再退到 openssl;都没有则输出空。
sha256_of() {
  if have sha256sum; then
    sha256sum "$1" 2>/dev/null | awk '{print $1}'
  elif have busybox; then
    busybox sha256sum "$1" 2>/dev/null | awk '{print $1}'
  elif have openssl; then
    openssl dgst -sha256 "$1" 2>/dev/null | sed 's/.*= *//' | tr -d '[:space:]'
  else
    printf ''
  fi
}

# ---------------------------------------------------------------------------
# 发行清单解析:只依赖 POSIX 工具(不要求 jq)。清单是脚本自己发布的单层 JSON,
# 这里按 key 精确取串:先取到 "key" 之后的内容,再取紧随其后的第一个字符串。
# ---------------------------------------------------------------------------
json_str() { # json_str <json> <key>
  printf '%s' "$1" | tr -d '\n' \
    | sed -n "s/.*\"$2\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" | head -n1
}

# 清单里 assets[] 的 sha256 条目(可能与顶层其他 sha256 混在一起,这里按
# "紧接着 name 之后出现" 的约定取;本项目的清单结构固定,够用且不引依赖)
json_asset_sha256() { # json_asset_sha256 <json> <asset-name>
  printf '%s' "$1" | tr -d '\n' | sed 's/}[[:space:]]*,[[:space:]]*{/}\n{/g' \
    | sed 's/"name"[[:space:]]*:[[:space:]]*/"name": /g' | grep -F "\"name\": \"$2\"" 2>/dev/null | sed -n 's/.*"sha256"[[:space:]]*:[[:space:]]*"\([0-9a-fA-F]\{64\}\)".*/\1/p' | head -n1
}
json_asset_url() { # json_asset_url <json> <asset-name>
  printf '%s' "$1" | tr -d '\n' | sed 's/}[[:space:]]*,[[:space:]]*{/}\n{/g' \
    | sed 's/"name"[[:space:]]*:[[:space:]]*/"name": /g' | grep -F "\"name\": \"$2\"" 2>/dev/null | sed -n 's/.*"url"[[:space:]]*:[[:space:]]*"\([^\"]*\)".*/\1/p' | head -n1
}
json_asset_size() { # json_asset_size <json> <asset-name>
  printf '%s' "$1" | tr -d '\n' | sed 's/}[[:space:]]*,[[:space:]]*{/}\n{/g' \
    | sed 's/"name"[[:space:]]*:[[:space:]]*/"name": /g' | grep -F "\"name\": \"$2\"" 2>/dev/null | sed -n 's/.*"size"[[:space:]]*:[[:space:]]*\([0-9]\{1,\}\).*/\1/p' | head -n1
}

# 从清单 URL 反推"raw 前缀"(清单 URL 可被 --manifest/CCGSL_MANIFEST_URL 覆盖,
# 所以按调用时的 MANIFEST_URL 现算)。仓库里的其它文件(ccgsl-uninstall.sh)也从
# 这里取:用"一行命令"装的人本机没有 ccgsl-uninstall.sh,得给一条能直接用的命令。
raw_base() {
  case "$MANIFEST_URL" in
    http*://*/releases/latest.json) printf '%s' "${MANIFEST_URL%/releases/latest.json}" ;;
    http*://*) printf '%s' "${MANIFEST_URL%/*}" ;;
    *) printf '%s' "$DEFAULT_RAW_BASE" ;;
  esac
}

# 版本号规整:x.y.z / vX.Y.Z / 1.0.0.321 都能收;去掉前缀 v 与空白。
norm_version() {
  printf '%s' "$1" | tr -d '[:space:]' | sed 's/^[vV]//'
}
# 严格版本号形状:只允许数字和点,且首尾都是数字(防注入路径/URL)
valid_version() {
  case "$1" in
    ''|.*|*.) return 1 ;;
  esac
  case "$1" in
    *[!0-9.]*) return 1 ;;
  esac
  return 0
}

# 拿摘要(sha256 侧车文件):<asset-url>.sha256,内容形如 "<hash>  <文件名>"
fetch_sidecar_sha256() { # fetch_sidecar_sha256 <asset-url> → 打印 64 位 hex 或空
  have curl || return 1
  _txt="$(curl -fsSL --retry 2 --retry-delay 2 --connect-timeout 15 -m 60 "$1.sha256" 2>/dev/null || true)"
  printf '%s' "$_txt" | grep -oiE '[0-9a-f]{64}' | head -n1
}

# 拉发行清单:按顺序试几个 raw 通道;只接受"结构上能认出是清单"的响应
# (避免拿到 HTML 错误页/重定向页也当成功 —— 那会让后面报出莫名其妙的错)。
fetch_release_manifest() { # fetch_release_manifest <url>
  _url="$1"
  case "$_url" in
    /*|./*) [ -f "$_url" ] || return 1; cat "$_url"; return 0 ;;
  esac
  case "$_url" in
    file://*) _p="${_url#file://}"; [ -f "$_p" ] || return 1; cat "$_p"; return 0 ;;
  esac
  have curl || return 1
  case "$_url" in
    "$DEFAULT_MANIFEST_URL") _fallback="$MIRROR_MANIFEST_URL" ;;
    "$MIRROR_MANIFEST_URL") _fallback="$DEFAULT_MANIFEST_URL" ;;
    http://gitee.com/*/raw/master/*|https://gitee.com/*/raw/master/*)
      _fallback="$(printf '%s' "$_url" | sed 's|//gitee.com/|//raw.githubusercontent.com/|; s|/raw/master/|/master/|')"
      ;;
    *) _fallback="" ;;
  esac
  for _u in "$_url" "$_fallback"; do
    [ -n "$_u" ] || continue
    _body="$(curl -fsSL --retry 2 --retry-delay 2 --connect-timeout 15 -m 60 "$_u" 2>/dev/null || true)"
    case "$_body" in
      *'"assets"'*) printf '%s' "$_body"; return 0 ;;
    esac
  done
  return 1
}

version_ge() { # version_ge A B  => A >= B ?
  _a="$1"; _b="$2"
  [ "$(printf '%s\n%s\n' "$_b" "$_a" | sort -V 2>/dev/null | head -n1)" = "$_b" ]
}

cleanup() {
  cleanup_rc=$?
  trap - EXIT INT TERM
  if [ "$cleanup_rc" -ne 0 ] && [ "${INSTALL_SWITCH_STARTED:-0}" -eq 1 ]; then
    warn "安装未完成,恢复升级前的程序与单元状态"
    systemctl stop "$UNIT_NAME" >/dev/null 2>&1 || true
    if [ -f "$TMP_ROOT/prev-$BIN_NAME" ]; then
      install -m 0755 "$TMP_ROOT/prev-$BIN_NAME" "$INSTALL_DIR/$BIN_NAME" || true
    else
      rm -f "$INSTALL_DIR/$BIN_NAME"
    fi
    if [ -f "$TMP_ROOT/prev-unit" ]; then
      cp -f "$TMP_ROOT/prev-unit" "$UNIT_PATH" || true
    else
      systemctl disable "$UNIT_NAME" >/dev/null 2>&1 || true
      rm -f "$UNIT_PATH"
    fi
    systemctl daemon-reload >/dev/null 2>&1 || true
    case "${PREV_ENABLED:-}" in
      enabled) systemctl enable "$UNIT_NAME" >/dev/null 2>&1 || true ;;
      enabled-runtime) systemctl enable --runtime "$UNIT_NAME" >/dev/null 2>&1 || true ;;
      *) systemctl disable "$UNIT_NAME" >/dev/null 2>&1 || true ;;
    esac
    if [ "${PREV_ACTIVE:-}" = "active" ]; then
      systemctl restart "$UNIT_NAME" >/dev/null 2>&1 || warn "旧服务恢复启动失败,请检查日志"
    fi
  fi
  if [ -n "$TMP_ROOT" ] && [ -d "$TMP_ROOT" ]; then
    case "$KEEP_TMP_DIRS" in
      *"$TMP_ROOT"*) info "保留临时目录(排错):$TMP_ROOT" ;;
      *) rm -rf "$TMP_ROOT" 2>/dev/null || true ;;
    esac
  fi
  exit "$cleanup_rc"
}

usage() {
  # 只打印文件头部那一段**连续的注释**(到第一行非注释为止)并去掉行首 '#'。
  # 不能用固定行号区间(如 sed -n '2,60p'):头部注释一旦变长/变短,就会把
  # `set -eu`、变量定义这些代码行当成"帮助"打出来(实测过,很难看)。
  #
  # 管道执行时(curl … | bash -s -- --help)$0 是 "bash"/"sh" 而不是脚本文件,
  # 读不到头部注释:这时打印下面这段等效的简短帮助,而不是让 awk 报
  # "cannot open file `bash'" 再以退出码 2 结束(实测过的坏行为)。
  if [ -f "$0" ] && [ -r "$0" ]; then
    awk 'NR>1 && /^#/ { sub(/^# ?/, ""); print; next } NR>1 { exit }' "$0"
  else
    cat <<'USAGE_PIPE_EOF'
CCGSL for Linux 一键安装脚本(仅支持 Debian/Ubuntu 系;需要 root + 正在运行的 systemd)

用法(一个参数都不写 = 装发行清单里的最新版:版本/资产名/sha256 全部读 releases/latest.json):
  sudo bash ccgsl-install.sh                                          # 本地已有脚本
  curl -fsSL <脚本 raw 地址> | sudo bash                                # 一条命令,不落盘
  CCGSL_VERSION=<x.y.z> sudo bash ccgsl-install.sh                     # 装指定版本(仍强制校验 sha256)
  sudo bash ccgsl-install.sh --binary <本地文件|URL> [--sha256 <hex>]     # 自备二进制
  sudo bash ccgsl-install.sh --source <git URL|本地目录>                 # 从源码构建

常用参数:--port <n>(默认 8080) --host <addr>(默认 0.0.0.0)
          --install-dir <dir>(默认 /opt/ccgsl) --data-dir <dir>
          --user <name>(默认 ccgsl) --unit-name <name>(默认 ccgsl.service)
          --force --no-deps --no-mirror --apt-mirror <auto|none|URL> --with-steam-libs --help

退出码:0 成功(含"已安装,跳过") 1 参数错 2 前置检查失败 3 依赖安装失败
        4 下载/摘要校验失败(含拿不到摘要被拒) 5 源码构建失败 6 systemd 失败 7 健康检查失败

完整帮助(脚本头部那段注释,可以慢慢看):
  curl -fsSL <脚本 raw 地址> | less      # 先把脚本看一遍再用(推荐)
USAGE_PIPE_EOF
  fi
  exit 0
}

# ---------------------------------------------------------------------------
# 参数解析
# ---------------------------------------------------------------------------
while [ $# -gt 0 ]; do
  case "$1" in
    --binary)        [ $# -ge 2 ] || die 1 "--binary 需要一个参数(path 或 url)"; [ -z "$MODE" ] || die 1 "--binary 与 --source 只能二选一"; BIN_ARG="$2"; MODE="binary"; shift 2 ;;
    --binary=*)      [ -z "$MODE" ] || die 1 "--binary 与 --source 只能二选一"; BIN_ARG="${1#*=}"; MODE="binary"; shift ;;
    --sha256)        [ $# -ge 2 ] || die 1 "--sha256 需要一个 64 位十六进制摘要"; USER_SHA256="$2"; shift 2 ;;
    --sha256=*)      USER_SHA256="${1#*=}"; shift ;;
    --source)        [ $# -ge 2 ] || die 1 "--source 需要一个参数(git url 或本地目录)"; [ -z "$MODE" ] || die 1 "--binary 与 --source 只能二选一"; SRC_ARG="$2"; MODE="source"; shift 2 ;;
    --source=*)      [ -z "$MODE" ] || die 1 "--binary 与 --source 只能二选一"; SRC_ARG="${1#*=}"; MODE="source"; shift ;;
    --source-ref)    [ $# -ge 2 ] || die 1 "--source-ref 需要一个参数"; SRC_REF="$2"; shift 2 ;;
    --version)       [ $# -ge 2 ] || die 1 "--version 需要一个参数(如 1.4.5)"; REQ_VERSION="$2"; shift 2 ;;
    --version=*)     REQ_VERSION="${1#*=}"; shift ;;
    --manifest)      [ $# -ge 2 ] || die 1 "--manifest 需要一个参数(URL 或本地文件)"; MANIFEST_URL="$2"; shift 2 ;;
    --manifest=*)    MANIFEST_URL="${1#*=}"; shift ;;
    --port)          [ $# -ge 2 ] || die 1 "--port 需要一个参数"; PORT="$2"; shift 2 ;;
    --port=*)        PORT="${1#*=}"; shift ;;
    --host)          [ $# -ge 2 ] || die 1 "--host 需要一个参数"; HOST="$2"; shift 2 ;;
    --host=*)        HOST="${1#*=}"; shift ;;
    --install-dir)   [ $# -ge 2 ] || die 1 "--install-dir 需要一个参数"; INSTALL_DIR="$2"; shift 2 ;;
    --install-dir=*) INSTALL_DIR="${1#*=}"; shift ;;
    --data-dir)      [ $# -ge 2 ] || die 1 "--data-dir 需要一个参数"; DATA_DIR="$2"; shift 2 ;;
    --data-dir=*)    DATA_DIR="${1#*=}"; shift ;;
    --user)          [ $# -ge 2 ] || die 1 "--user 需要一个参数"; RUN_USER="$2"; shift 2 ;;
    --user=*)        RUN_USER="${1#*=}"; shift ;;
    --unit-name)     [ $# -ge 2 ] || die 1 "--unit-name 需要一个参数"; UNIT_NAME="$2"; shift 2 ;;
    --unit-name=*)   UNIT_NAME="${1#*=}"; shift ;;
    --with-steam-libs) WANT_STEAM_LIBS=1; shift ;;
    --deps)          INSTALL_DEPS=1; shift ;;
    --no-deps)       INSTALL_DEPS=0; shift ;;
    --mirror)        MIRROR_MODE="on"; shift
                     case "${1:-}" in on|off|auto) MIRROR_MODE="$1"; shift ;; esac ;;
    --mirror=*)      MIRROR_MODE="${1#*=}"; shift ;;
    --no-mirror)     MIRROR_MODE="off"; shift ;;
    --apt-mirror)    [ $# -ge 2 ] || die 1 "--apt-mirror 需要一个参数(auto|none|URL)"; APT_MIRROR="$2"; shift 2 ;;
    --apt-mirror=*)  APT_MIRROR="${1#*=}"; shift ;;
    --go-version)    [ $# -ge 2 ] || die 1 "--go-version 需要一个参数"; GO_VERSION="$2"; shift 2 ;;
    --go-version=*)  GO_VERSION="${1#*=}"; shift ;;
    --node-version)  [ $# -ge 2 ] || die 1 "--node-version 需要一个参数"; NODE_VERSION="$2"; shift 2 ;;
    --node-version=*) NODE_VERSION="${1#*=}"; shift ;;
    --force)         FORCE=1; shift ;;
    --keep-build)    KEEP_BUILD=1; shift ;;
    --no-public-ip)  WANT_PUBLIC_IP=0; shift ;;
    -h|--help)       usage ;;
    *) die 1 "未知参数:$1(用 --help 看用法)" ;;
  esac
done

case "$UNIT_NAME" in
  *.service) : ;;
  *) UNIT_NAME="$UNIT_NAME.service" ;;
esac
case "$MIRROR_MODE" in
  auto|on|off) : ;;
  *) die 1 "--mirror 只能是 auto|on|off(收到:$MIRROR_MODE)" ;;
esac

# 参数合法性:早报错(退出码 1 = 参数错)。否则这些错误会一路带到 systemd 启动
# 失败(退出码 6/7),用户看到的是"服务起不来",而不是"你参数写错了"。
PORT="$(printf '%s' "$PORT" | sed 's/^0*//')"
case "$PORT" in
  ''|*[!0-9]*) die 1 "--port 需要在 1-65535 之间的数字(收到:$PORT)" ;;
esac
if [ "$PORT" -lt 1 ] || [ "$PORT" -gt 65535 ]; then
  die 1 "--port 需要在 1-65535 之间(收到:$PORT;1024 以下要 root 才能绑,建议 1024 以上)"
fi
[ -n "$HOST" ] || die 1 "--host 不能为空(默认 0.0.0.0)"
case "$UNIT_NAME" in ''|*[!a-zA-Z0-9_.@:-]*) die 1 "--unit-name 含非法字符" ;; esac
case "$RUN_USER" in ''|*[!a-zA-Z0-9_-]*) die 1 "--user 含非法字符" ;; esac
CR="$(printf '\r')"
case "$HOST$INSTALL_DIR$DATA_DIR" in
  *"
"*|*"$CR"*) die 1 "参数不能含换行" ;;
esac

case "$INSTALL_DIR" in
  /*) : ;;
  *) die 1 "--install-dir 必须是绝对路径(收到:$INSTALL_DIR;useradd 的 --home-dir 与 systemd 都要求绝对路径)" ;;
esac
if [ -z "$DATA_DIR" ]; then
  DATA_DIR="$INSTALL_DIR/data"
fi
case "$DATA_DIR" in
  /*) : ;;
  *) die 1 "--data-dir 必须是绝对路径(收到:$DATA_DIR)" ;;
esac
# 默认安装方式 = 发版安装(从 releases/latest.json 解析版本/资产/sha256)。
# 以前必须显式给 --binary/--source,而脚本本身不知道"当前该装哪一版";
# 现在不给参数就是"装清单上的最新版",指定版本用 --version / CCGSL_VERSION。
if [ -z "$MODE" ]; then
  MODE="release"
fi
if [ -n "$REQ_VERSION" ]; then
  REQ_VERSION="$(norm_version "$REQ_VERSION")"
  valid_version "$REQ_VERSION" \
    || die 1 "版本号格式不对:$REQ_VERSION(应形如 1.4.5;只允许数字和点)"
fi

# ---------------------------------------------------------------------------
# 从发行清单解析"装哪一版 / 哪个资产 / 期望摘要"
#   * 清单是唯一真相(version/tag/assets[].name|sha256|size|url)
#   * 摘要优先取清单;清单没有该版本的条目(指定旧版本时常见)→ 下载 .sha256 侧车
#   * 两者都拿不到 → 明确拒绝(调用方 die 4)
# ---------------------------------------------------------------------------
resolve_release() {
  REL_VERSION=""
  REL_TAG=""
  REL_SHA256=""
  REL_SHA_SOURCE="none"

  if [ "$REQ_VERSION" = "" ]; then
    info "发行清单:$MANIFEST_URL"
  else
    info "指定版本 $REQ_VERSION;发行清单:$MANIFEST_URL"
  fi

  if ! MANIFEST_RAW="$(fetch_release_manifest "$MANIFEST_URL")"; then
    if [ -n "$REQ_VERSION" ]; then
      # 指定版本的场景:清单拉不到不算致命 —— 还有 .sha256 侧车这条校验路径兜底
      warn "发行清单拉取失败:$MANIFEST_URL"
      REL_VERSION="$REQ_VERSION"
      REL_TAG="v$REL_VERSION"
      REL_NAME="ccgsl-linux-$REL_VERSION.tar.gz"
    else
      if [ "$MANIFEST_URL" = "$DEFAULT_MANIFEST_URL" ]; then
        die 4 "无法读取 GitHub 发行清单。请用有仓库访问权限的 GitHub 账号登录：
        $GITHUB_RELEASES_URL
      下载 Linux 安装包及校验文件后，使用 --binary <本地安装包> --sha256 <摘要> 安装。"
      fi
      die 4 "拿不到发行清单,无法确定要装哪个版本:$MANIFEST_URL
      请检查网络/代理;或显式指定版本(清单拿不到时会退化为用 .sha256 侧车校验):
        CCGSL_VERSION=<x.y.z> bash $0
      或改用自备二进制:bash $0 --binary <本地文件|URL>"
    fi
  else
    _mver="$(norm_version "$(json_str "$MANIFEST_RAW" version)")"
    _mtag="$(json_str "$MANIFEST_RAW" tag)"
    if [ -n "$REQ_VERSION" ]; then
      REL_VERSION="$REQ_VERSION"
    else
      [ -n "$_mver" ] || die 4 "发行清单里没有 version 字段(清单格式变了?):$MANIFEST_URL"
      REL_VERSION="$_mver"
    fi
    valid_version "$REL_VERSION" || die 4 "清单里的版本号不可信:$REL_VERSION"
    if [ "$_mver" = "$REL_VERSION" ] && [ -n "$_mtag" ]; then
      REL_TAG="$_mtag"
    else
      REL_TAG="v$REL_VERSION"
    fi
    REL_NAME="ccgsl-linux-$REL_VERSION.tar.gz"
    REL_SHA256="$(json_asset_sha256 "$MANIFEST_RAW" "$REL_NAME")"
    [ -n "$REL_SHA256" ] && REL_SHA_SOURCE="manifest"
    REL_URL="$(json_asset_url "$MANIFEST_RAW" "$REL_NAME")"
    REL_SIZE="$(json_asset_size "$MANIFEST_RAW" "$REL_NAME")"
    if [ "$REL_VERSION" = "$_mver" ]; then
      ok "清单版本:$REL_VERSION(tag $REL_TAG;资产 $REL_NAME$([ -n "$REL_SIZE" ] && echo ",$REL_SIZE 字节"))"
    else
      info "清单最新版是 $_mver;本次按你指定的 $REL_VERSION 安装"
    fi
  fi

  [ -n "$REL_URL" ] || REL_URL="$RELEASE_BASE/$REL_TAG/$REL_NAME"

  if [ -z "$REL_SHA256" ]; then
    info "清单里没有 $REL_NAME 的 sha256,退化为下载同名 .sha256 侧车文件校验"
    REL_SHA256="$(fetch_sidecar_sha256 "$REL_URL" || true)"
    [ -n "$REL_SHA256" ] && REL_SHA_SOURCE="sidecar"
  fi
  if [ -n "$REL_SHA256" ]; then
    ok "期望摘要(来自 $REL_SHA_SOURCE):$REL_SHA256"
  else
    warn "清单与侧车都没给出 sha256:$REL_NAME"
  fi
}

# sha256 校验:摘要来源可信时不一致就拒绝(调用方据此 die)
check_sha256() { # check_sha256 <file> → 0 通过 / 1 不通过
  _f="$1"
  _want="$REL_SHA256"
  [ -n "$_want" ] || return 0
  if ! have sha256sum && ! have busybox && ! have openssl; then
    warn "本机没有 sha256sum/busybox/openssl,无法校验摘要;为安全起见拒绝安装"
    return 1
  fi
  _got="$(sha256_of "$_f")"
  if [ "$_got" = "$_want" ]; then
    ok "sha256 校验通过:$(basename "$_f") ← 期望 $_want"
    return 0
  fi
  warn "sha256 不匹配!"
  warn "  期望( ${REL_SHA_SOURCE:-?} ):$_want"
  warn "  实际:${_got:-<无法计算>}"
  return 1
}

# ---------------------------------------------------------------------------
# 1. 前置检查:权限 / 发行版 / 架构 / systemd / 磁盘 / 内存 / 端口 / Steam 运行库
# ---------------------------------------------------------------------------
step "1/7 前置检查"

# 非 root 时给出**能照抄**的命令:本地有脚本文件就给 `sudo bash <路径>`,管道执行
# 时 $0 是 "bash"/"sh"(脚本本体在 stdin 上),照抄 `sudo sh bash` 只会更让人困惑。
if [ "$(id -u)" -ne 0 ]; then
  if [ -f "$0" ] && [ -r "$0" ]; then
    die 2 "需要 root 权限(安装要建系统用户、写 systemd 单元)。请用 root 执行,或在前面加 sudo(原来的参数照原样带上):
      sudo bash $0
      (也可先 sudo -i 变 root 再跑)"
  fi
  die 2 "需要 root 权限(安装要建系统用户、写 systemd 单元)。你是通过管道跑的(脚本本体在 stdin 上),请写成:
      curl -fsSL <脚本 raw 地址> | sudo bash
    若已下载到本地,则用:sudo bash <脚本路径>"
fi

if [ ! -r /etc/os-release ]; then
  die 2 "读不到 /etc/os-release,无法确认发行版;本脚本只支持 Debian/Ubuntu 系"
fi
# shellcheck disable=SC1091
. /etc/os-release
OS_ID="${ID:-unknown}"
OS_LIKE="${ID_LIKE:-}"
OS_VER="${VERSION_ID:-?}"
case "$OS_ID $OS_LIKE" in
  *debian*|*ubuntu*) : ;;
  *) die 2 "不支持的发行版:ID=$OS_ID ID_LIKE=$OS_LIKE。本脚本只支持 Debian/Ubuntu 系(需要 apt);其他发行版请自行准备二进制 + systemd 单元,或加 --help 看说明" ;;
esac
ok "发行版:$PRETTY_NAME(只支持 Debian/Ubuntu 系)"

MACHINE="$(uname -m)"
case "$MACHINE" in
  x86_64|amd64)  TARGET_ARCH="amd64"; TAR_ARCH="amd64"; ELF_MACHINE_WANT=62  ;;
  aarch64|arm64) TARGET_ARCH="arm64"; TAR_ARCH="arm64"; ELF_MACHINE_WANT=183 ;;
  *) die 2 "不支持的 CPU 架构:$MACHINE(只支持 linux amd64 / arm64)" ;;
esac
[ "$(uname -s)" = "Linux" ] || die 2 "本脚本只支持 Linux(当前:$(uname -s))"
ok "架构:linux/$TARGET_ARCH"

if ! have systemctl || [ ! -d /run/systemd/system ]; then
  die 2 "没检测到正在运行的 systemd(需要 systemctl 且 /run/systemd/system 存在)。本脚本用 systemd 做开机自启与守护;容器/无 init 环境请用 --help 里的手动运行方式"
fi
ok "systemd:$(systemctl --version 2>/dev/null | head -n1)"

# 端口监听状态(ss/netstat 都没有就视为"查不到",不阻塞安装)
_get_listen_ports() {
  if have ss; then
    ss -lntH 2>/dev/null | awk '{print $4}'
  elif have netstat; then
    netstat -lnt 2>/dev/null | awk '{print $4}'
  fi
}
port_busy() {
  _get_listen_ports 2>/dev/null | grep -qE "[:.]$1\$"
}

# ---------------------------------------------------------------------------
# 已安装检测:默认不破坏已有安装,只有 --force 才重装
# (放在端口检查之前:已装且服务在跑时,端口必然是被自己占着,不能因此报错)
# ---------------------------------------------------------------------------
UNIT_PATH="/etc/systemd/system/$UNIT_NAME"
SERVICE_NAME="${UNIT_NAME%.service}"
INSTALLED=0
if [ -f "$UNIT_PATH" ] || [ -x "$INSTALL_DIR/$BIN_NAME" ]; then
  INSTALLED=1
fi

if [ "$INSTALLED" -eq 1 ] && [ "$FORCE" -eq 0 ]; then
  step "检测到已安装,跳过安装(幂等)"
  info "单元文件:$UNIT_PATH"
  info "可执行文件:$INSTALL_DIR/$BIN_NAME"
  # 幂等路径也报"当前装的是哪一版":用户跑 `CCGSL_VERSION=1.4.6 bash ccgsl-install.sh` 时
  # 最想知道的是"现在这台上是什么版本、要不要加 --force 升级"。
  _inst_ver=""
  if have systemctl; then
    ACTIVE="$(systemctl is-active "$UNIT_NAME" 2>/dev/null || true)"
    info "服务状态:$ACTIVE"
    if [ "$ACTIVE" != "active" ]; then
      info "服务未运行,尝试启动 …"
      systemctl start "$UNIT_NAME" 2>/dev/null || warn "启动失败,请查看:journalctl -u $UNIT_NAME -n 50"
      ACTIVE="$(systemctl is-active "$UNIT_NAME" 2>/dev/null || true)"
    fi
    info "访问地址见下(端口/监听地址仍按当前单元里的配置)"
    _cur_port="$(sed -n 's/.*--port \([0-9][0-9]*\).*/\1/p' "$UNIT_PATH" 2>/dev/null | head -n1)"
    [ -n "$_cur_port" ] || _cur_port="$PORT"
    # 监听地址也从单元里读:如果装的时候用了 --host 127.0.0.1,就只报本机地址,
    # 不能把网卡地址当成"可访问地址"打出来(和全新安装时的处理保持一致)。
    _cur_host="$(sed -n 's/.*--host \([^ ]*\).*/\1/p' "$UNIT_PATH" 2>/dev/null | head -n1)"
    _cur_host="$(printf '%s' "$_cur_host" | sed 's/^"//;s/"$//')"
    [ -n "$_cur_host" ] || _cur_host="$HOST"
    case "$_cur_host" in
      127.*|localhost|::1|"[::1]")
        info "服务只监听 $_cur_host(外部打不开);本机访问:"
        printf '    http://127.0.0.1:%s\n' "$_cur_port"
        ;;
      *)
        for _ip in $( (have hostname && hostname -I) 2>/dev/null || true); do
          printf '    http://%s:%s\n' "$_ip" "$_cur_port"
        done
        printf '    http://127.0.0.1:%s\n' "$_cur_port"
        ;;
    esac
    if have curl; then
      _body="$(curl -fsS -m 3 "http://127.0.0.1:$_cur_port/api/health" 2>/dev/null || true)"
      _inst_ver="$(printf '%s' "$_body" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p' | head -n1)"
    fi
  fi
  [ -n "$_inst_ver" ] && info "当前已安装版本:$_inst_ver(来自 /api/health)"
  printf '\n%s脚本没有改动任何文件。要重装/升级请加 --force:%s\n' "$C_YEL" "$C_OFF"
  printf '    (在原命令后面加 --force 即可;数据目录 %s 不会被删除)\n' "$DATA_DIR"
  if [ "$MODE" = "release" ]; then
    # 管道执行时 $0 是 "bash"/"sh",照抄会变成 "bash bash --force" 这种废话,
    # 所以这里按"能不能读到脚本文件"给两条各自可照抄的命令。
    if [ -f "$0" ] && [ -r "$0" ]; then
      printf '    (不加 --force 时不会去下载/覆盖任何东西;要换版本:CCGSL_VERSION=<x.y.z> bash %s --force)\n' "$(basename "$0")"
    else
      printf '    (不加 --force 时不会去下载/覆盖任何东西;要换版本:curl -fsSL <脚本 raw 地址> | sudo CCGSL_VERSION=<x.y.z> bash -s -- --force)\n'
    fi
  fi
  printf '%s已安装,跳过。%s\n' "$C_GRN" "$C_OFF"
  exit 0
fi



# 磁盘:安装目录所在分区可用空间
DISK_CHECK_DIR="$INSTALL_DIR"
while [ ! -d "$DISK_CHECK_DIR" ] && [ "$DISK_CHECK_DIR" != "/" ]; do
  DISK_CHECK_DIR="$(dirname "$DISK_CHECK_DIR")"
done
FREE_MB="$(df -Pk "$DISK_CHECK_DIR" 2>/dev/null | awk 'NR==2{print int($4/1024)}')"
FREE_MB="${FREE_MB:-0}"
if [ "$FREE_MB" -lt 1024 ]; then
  die 2 "$DISK_CHECK_DIR 可用空间只有 ${FREE_MB}MB,至少需要 1GB(Minecraft 服务端/Steam 游戏很占空间)"
elif [ "$FREE_MB" -lt 5120 ]; then
  warn "$DISK_CHECK_DIR 可用空间仅 ${FREE_MB}MB,建议 5GB 以上(开服文件普遍较大)"
else
  ok "磁盘:$DISK_CHECK_DIR 可用 ${FREE_MB}MB"
fi

MEM_MB="$(awk '/^MemTotal:/{print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 0)"
MEM_MB="${MEM_MB:-0}"
if [ "$MEM_MB" -lt 512 ]; then
  die 2 "内存只有 ${MEM_MB}MB,不足以运行服务端(建议 2GB 起)"
elif [ "$MEM_MB" -lt 2048 ]; then
  warn "内存 ${MEM_MB}MB 偏小,建议 2GB 以上(还要留给 Minecraft/Steam 服务端)"
else
  ok "内存:${MEM_MB}MB"
fi

if port_busy "$PORT" && [ "$INSTALLED" -eq 0 ]; then
  die 2 "端口 $PORT 已被占用(换个端口:--port <n>)。当前监听:$( (have ss && ss -lntp) 2>/dev/null | grep -E "[:.]$PORT\b" || true)"
fi
info "端口 $PORT 已检查(覆盖安装在切换前复核)"

# SteamCMD 需要 32 位运行库(可选装,不装只是 Steam 相关功能不可用)
STEAM_LIB_NOTE=""
if [ "$TARGET_ARCH" = "amd64" ]; then
  if dpkg -s lib32gcc-s1 >/dev/null 2>&1 && dpkg -s libc6-i386 >/dev/null 2>&1; then
    ok "SteamCMD 32 位运行库:已安装"
  elif [ "$WANT_STEAM_LIBS" -eq 1 ]; then
    STEAM_LIB_NOTE="install"
  else
    warn "SteamCMD 32 位运行库(lib32gcc-s1 libc6-i386)未安装:不装只会影响 Steam 游戏服务器功能;需要就加 --with-steam-libs 重跑,或手工 apt install lib32gcc-s1 libc6-i386"
    STEAM_LIB_NOTE="missing"
  fi
else
  warn "当前为 $TARGET_ARCH:SteamCMD 官方只提供 x86 版本,本机上的 Steam 功能不可用(与脚本无关)"
fi

# ---------------------------------------------------------------------------
# 镜像策略:auto = 真下 128KB 比吞吐(只看延迟会被 CDN 缓存骗),国内不慢就用国内
# ---------------------------------------------------------------------------
probe_bps() { # probe_bps <url> → 字节/秒(0 = 不可用)
  _r="$(curl -sS -o /dev/null -m 6 -r 0-131071 -w '%{speed_download}' "$1" 2>/dev/null || true)"
  case "$_r" in ''|*[!0-9.]*) _r=0 ;; esac
  printf '%s' "${_r%%.*}"
}
probe_ok() { # probe_ok <url> → 1 可用 / 0 不可用
  if curl -fsS -o /dev/null -m 6 "$1" >/dev/null 2>&1; then echo 1; else echo 0; fi
}
mbps() { awk -v b="${1:-0}" 'BEGIN{printf "%.2fMB/s", b/1048576}'; }

# 关键端点(只看压缩包速度会被 CDN 缓存骗,必须分别探构建时真正要用的入口):
#   * Go 模块代理 proxy.golang.org / goproxy.cn —— 国内基本连不上 proxy.golang.org
#   * npm registry registry.npmjs.org / registry.npmmirror.com
#   * Go 压缩包(比吞吐,决定下工具链快不快)
PROXY_INTL_URL="https://proxy.golang.org/github.com/creack/pty/@v/list"
PROXY_CN_URL="https://goproxy.cn/github.com/creack/pty/@v/list"
NPM_INTL_URL="https://registry.npmjs.org/vue"
NPM_CN_URL="https://registry.npmmirror.com/vue"

USE_MIRROR=0
case "$MIRROR_MODE" in
  on)  USE_MIRROR=1; info "镜像:按 --mirror 强制使用国内镜像(aliyun Go/Node + npmmirror + goproxy.cn)" ;;
  off) USE_MIRROR=0; info "镜像:按 --no-mirror 使用官方源(go.dev / nodejs.org / registry.npmjs.org)" ;;
  auto)
    if ! have curl; then
      USE_MIRROR=0
    else
      S_CN="$(probe_bps "$MIRROR_GO/go$GO_VERSION.linux-$TAR_ARCH.tar.gz")"
      S_INTL="$(probe_bps "$UPSTREAM_GO/go$GO_VERSION.linux-$TAR_ARCH.tar.gz")"
      P_INTL="$(probe_ok "$PROXY_INTL_URL")"
      P_CN="$(probe_ok "$PROXY_CN_URL")"
      N_INTL="$(probe_ok "$NPM_INTL_URL")"
      N_CN="$(probe_ok "$NPM_CN_URL")"
      if [ "$S_CN" -ne 0 ] && { [ "$P_INTL" -eq 0 ] || [ "$N_INTL" -eq 0 ]; } && [ "$P_CN" -eq 1 ] && [ "$N_CN" -eq 1 ]; then
        # 公网关键端点不通、国内通 → 必须走国内
        USE_MIRROR=1
      elif [ "$S_INTL" -eq 0 ] || { [ "$P_CN" -eq 1 ] && [ "$N_CN" -eq 1 ] && [ "$S_CN" -ne 0 ] && [ "$S_CN" -ge "$((S_INTL / 2))" ]; }; then
        # 公网取不到包,或国内吞吐不比公网差 → 用国内
        USE_MIRROR=1
      else
        USE_MIRROR=0
      fi
      info "镜像探测:Go 包 阿里云 $(mbps "$S_CN") / 官方 $(mbps "$S_INTL");Go 模块代理 官方可用=$P_INTL 国内可用=$P_CN;npm 官方可用=$N_INTL 国内可用=$N_CN → $([ "$USE_MIRROR" -eq 1 ] && echo '使用国内镜像' || echo '使用官方源')"
    fi
    ;;
esac
if [ "$USE_MIRROR" -eq 1 ]; then
  GO_BASE="$MIRROR_GO"; NODE_BASE="$MIRROR_NODE"; NPM_REGISTRY="$MIRROR_NPM"; GOPROXY_VAL="$MIRROR_GOPROXY"
else
  GO_BASE="$UPSTREAM_GO"; NODE_BASE="$UPSTREAM_NODE"; NPM_REGISTRY="$UPSTREAM_NPM"; GOPROXY_VAL="$UPSTREAM_GOPROXY"
fi

# ---------------------------------------------------------------------------
# 2. 依赖:apt 基础包(缺什么装什么);Go/Node 只在"源码构建"时才需要
# ---------------------------------------------------------------------------
step "2/7 依赖检查与环境准备"

TMP_ROOT="$(mktemp -d "${TMP_PARENT%/}/ccgsl-install.XXXXXX")" \
  || die 3 "无法在 $TMP_PARENT 创建安装临时目录"
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# ---- apt/dpkg 等锁与"依赖装失败"的公共处理 -------------------------------
# 用户真机反馈:服务器上有 unattended-upgrades/apt 定时任务时,旧版本直接报
#   E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 938 (apt-get)
# 然后 die 3 退出 —— 用户得自己猜谁占着、再手工重跑。下面把这件事做对:
#   1) 先等(默认 300 秒,CCGSL_APT_LOCK_TIMEOUT 可调),等到了自动继续;
#   2) 等的时候把**占用者的 pid + 命令行**打出来(读 /proc,不依赖外部工具;
#      fuser/lsof 若装了会一起用 —— Debian 最小安装里 lsof 常常没有);
#   3) 同时给 apt-get 传 -o DPkg::Lock::Timeout=<秒>(apt 自带的等锁参数)。
#      **实测(Debian 13 / apt 3.0.3)**:它只覆盖 **dpkg frontend lock**(install 那一步;
#      持锁 15 秒时 apt 真的等了 16 秒才继续),**不管** /var/lib/apt/lists/lock ——
#      libapt 7.0.0 里只有 DPkg::Lock::Timeout 这一个锁超时配置项,`apt-get update`
#      撞上 lists.lock 仍会立刻失败。所以 update 那一半必须靠上面第 1/2 条的轮询兜住
#      (已实测:只锁 lists.lock 时脚本会等到释放再继续)。
#      万一是"检查之后锁才被抢走",而锁这时已经空了,则**自动重试一次**;
#   4) 超时/失败都给可照做的提示,并核对"没有留下半装状态"。
APT_LOCK_FILES="/var/lib/dpkg/lock-frontend /var/lib/dpkg/lock /var/lib/apt/lists/lock"
APT_LOCK_HOLDERS=""
APT_LOCK_WAITED="?"
APT_RUN_LOG=""

case "$APT_LOCK_TIMEOUT" in
  ''|*[!0-9]*)
    warn "CCGSL_APT_LOCK_TIMEOUT 只能是非负整数(秒),收到 '$APT_LOCK_TIMEOUT';改用默认值 300"
    APT_LOCK_TIMEOUT=300
    ;;
esac

# 打印**持有 apt/dpkg 锁**的进程:每行 "PID <pid>: <命令行>"。取不到就输出空串
# (调用方会如实说"取不到",不编造)。
# 注意:调用方一般写成 _h="$(apt_lock_holders)",而命令替换会把结尾的换行吃掉,
# 所以下面打印时统一用 printf '%s\n'(不然下一行提示会粘在同一行后面)。
apt_lock_holders() {
  _pids=""
  for _lk in $APT_LOCK_FILES; do
    [ -e "$_lk" ] || continue            # 锁文件不存在 = 这个锁在本机不适用
    if have fuser; then
      _pids="$_pids $(fuser "$_lk" 2>/dev/null || true)"
    fi
    if have lsof; then
      _pids="$_pids $(lsof -t -- "$_lk" 2>/dev/null || true)"
    fi
  done
  # 兜底(也是最可靠的一条):apt/dpkg 的锁就是"打开锁文件 + fcntl 锁",
  # 所以扫 /proc/*/fd 看到的持有者与 apt 报的 "It is held by process N" 是同一批。
  if [ -z "$(printf '%s' "$_pids" | tr -d '[:space:]')" ]; then
    for _lk in $APT_LOCK_FILES; do
      [ -e "$_lk" ] || continue
      for _fd in /proc/[0-9]*/fd/*; do
        [ -e "$_fd" ] || continue
        _tgt="$(readlink "$_fd" 2>/dev/null || true)"
        case "$_tgt" in
          "$_lk"|"$_lk (deleted)") _p="${_fd#/proc/}"; _pids="$_pids ${_p%%/*}" ;;
        esac
      done
    done
  fi
  _seen=""
  _out=""
  for _p in $_pids; do
    case "$_p" in ''|*[!0-9]*) continue ;; esac
    case " $_seen " in *" $_p "*) continue ;; esac
    _seen="$_seen $_p"
    _cmd="$(tr '\0' ' ' < "/proc/$_p/cmdline" 2>/dev/null || true)"
    _cmd="$(printf '%s' "$_cmd" | cut -c1-140)"
    if [ -z "$_cmd" ]; then
      _cmd="$(cat "/proc/$_p/comm" 2>/dev/null || true)"
    fi
    [ -n "$_cmd" ] || _cmd="(命令名取不到)"
    _out="${_out}PID ${_p}: ${_cmd}
"
  done
  printf '%s' "$_out"
}

# 等锁:返回 0 = 已空闲(或本来就没被占用),1 = 等满 <秒> 还被占着。
apt_wait_for_lock() { # apt_wait_for_lock <秒>
  _limit="$1"
  _waited=0
  _h="$(apt_lock_holders)"
  [ -n "$_h" ] || return 0
  warn "apt/dpkg 锁正被别的进程占用,先等它释放(最多 ${_limit} 秒;想调:CCGSL_APT_LOCK_TIMEOUT=<秒> 重跑,0 = 不等):"
  printf '%s\n' "$_h" >&2
  if [ "$_limit" -le 0 ]; then
    APT_LOCK_HOLDERS="$_h"; APT_LOCK_WAITED=0
    return 1
  fi
  while [ "$_waited" -lt "$_limit" ]; do
    sleep 1
    _waited=$((_waited + 1))
    _h="$(apt_lock_holders)"
    [ -z "$_h" ] && break
    case $((_waited % 10)) in
      0) warn "仍在等 apt/dpkg 锁释放:已等 ${_waited}/${_limit} 秒" ;;
    esac
  done
  if [ -n "$_h" ]; then
    APT_LOCK_HOLDERS="$_h"
    APT_LOCK_WAITED="$_waited"
    return 1
  fi
  ok "apt/dpkg 锁已释放(等了 ${_waited} 秒),自动继续"
  return 0
}

# 如实核对"有没有半装状态":dpkg --audit 有输出 = 有包处于半配置/半解包状态
apt_dpkg_audit_note() {
  _aud="$(dpkg --audit 2>/dev/null || true)"
  if [ -n "$_aud" ]; then
    printf '  ⚠ dpkg --audit 有输出(dpkg 里有半配置/半解包的包),建议先跑:sudo dpkg --configure -a\n' >&2
    printf '%s\n' "$_aud" >&2
  else
    printf '  已核对:dpkg --audit 无输出,没有半配置/半解包的包。\n' >&2
  fi
}

# --force 重装时,第 1/7 步会先停旧服务;若随后在第 2/7 步失败,旧服务是"已停"状态 ——
# 这不是半装状态(文件/数据都在),但要如实说清怎么恢复,别让用户以为服务坏了。
apt_force_stopped_note() {
  if [ "${INSTALLED:-0}" = "1" ]; then
    printf '  注意:这次是 --force 重装,旧服务已被停掉(文件与数据都还在);修好后重跑本脚本即可恢复,或先 systemctl start %s\n' "$UNIT_NAME" >&2
  fi
}

# 等锁超时的退出路径:明确失败 + 可照做的提示 + 如实说明系统没被改动
apt_lock_die() { # apt_lock_die <timeout|apt-failed>
  if [ "$1" = "timeout" ]; then
    printf '%s[错误]%s 等 apt/dpkg 锁超时(等了 %s 秒,上限 %s 秒),依赖没装上:%s\n' \
      "$E_RED" "$E_OFF" "$APT_LOCK_WAITED" "$APT_LOCK_TIMEOUT" "$APT_PKGS" >&2
  else
    printf '%s[错误]%s apt-get 报"锁被占用",重试后仍失败,依赖没装上:%s\n' \
      "$E_RED" "$E_OFF" "$APT_PKGS" >&2
  fi
  if [ -n "$APT_LOCK_HOLDERS" ]; then
    printf '  占用锁的进程:\n%s\n' "$APT_LOCK_HOLDERS" >&2
  else
    printf '  占用锁的进程:取不到(可能刚好释放了,也可能它不在本机 PID namespace 里,如容器/其它命名空间)\n' >&2
  fi
  printf '  照做即可(任选一条):\n' >&2
  printf '    1) 等上面那个进程跑完后重跑本脚本(重跑安全:脚本可重入,装好的会跳过)\n' >&2
  printf '    2) 想等更久 / 不想等:CCGSL_APT_LOCK_TIMEOUT=<秒> 重跑(0 = 不等,立刻失败)\n' >&2
  printf '    3) 或先手工装依赖,再重跑本脚本:\n' >&2
  printf '         sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 install -y%s\n' "$APT_PKGS" >&2
  printf '  系统状态:本步**没有完成任何包安装**,dpkg 也没被中断;第 4/7 步(建用户/目录)与\n' >&2
  printf '  systemd 配置都还没开始 —— 现在重跑脚本不会留下半装状态。\n' >&2
  apt_dpkg_audit_note
  apt_force_stopped_note
  exit 3
}

# apt-get 非锁原因失败:同样是"明确 + 可恢复 + 不留半装状态"
apt_install_die() {
  printf '%s[错误]%s apt-get install 失败:%s\n' "$E_RED" "$E_OFF" "$APT_PKGS" >&2
  printf '  上面就是 apt 的原始报错(常见原因:网络不通 / apt 源不可用 / 磁盘满 / 依赖冲突)。\n' >&2
  printf '  照做即可(任选一条):\n' >&2
  printf '    1) 修好网络或 apt 源后重跑本脚本(重跑安全:可重入,已在第 2/7 步,不会重复装)\n' >&2
  printf '    2) 先手工装:sudo apt-get install -y%s\n' "$APT_PKGS" >&2
  printf '    3) 换源重跑:--apt-mirror auto 或 --apt-mirror <URL>\n' >&2
  apt_dpkg_audit_note
  apt_force_stopped_note
  exit 3
}

apt_update_die() {
  printf '%s[错误]%s apt-get update 失败。请检查网络/apt 源(可用 --apt-mirror 指定镜像 URL,或先手工修好 apt 源)\n' "$E_RED" "$E_OFF" >&2
  printf '  修好后重跑本脚本即可(可重入;第 4/7 步还没开始,系统没被改动)。\n' >&2
  apt_dpkg_audit_note
  apt_force_stopped_note
  exit 3
}

# 这条输出是不是"没拿到锁"造成的?
apt_log_has_lock_error() { # apt_log_has_lock_error <logfile>
  [ -f "$1" ] || return 1
  grep -qE 'Could not get lock|Unable to acquire the dpkg frontend lock|is held by process|Waiting for cache lock|lock-frontend' "$1" 2>/dev/null
}

# 跑一条 apt-get:先自己等锁,再让 apt 自己也带等锁参数;
# 输出收进日志文件(成功时也照实打出来,失败时原样打到 stderr,一个字都不丢),
# 万一仍因锁失败而锁已经空了,自动重试一次 —— 不让用户手工再跑一遍。
apt_run_with_lock() { # apt_run_with_lock <动作描述> <apt-get 参数...>
  _desc="$1"; shift
  APT_RUN_LOG="$TMP_ROOT/apt-run.log"
  _try=1
  while :; do
    info "$_desc"
    if DEBIAN_FRONTEND=noninteractive apt-get -o "DPkg::Lock::Timeout=$APT_LOCK_TIMEOUT" "$@" </dev/null >"$APT_RUN_LOG" 2>&1; then
      if [ -s "$APT_RUN_LOG" ]; then cat "$APT_RUN_LOG"; fi
      # apt-get update 在"有源拉不到索引"时**返回 0、只打 W:**(实测 apt 3.0.3:连全部源都
      # 连不上也返回 0,只报 "Some index files failed to download. They have been ignored")。
      # 这里如实提醒一句,免得后面 "Unable to locate package" 让人摸不着头脑。
      if grep -q 'Some index files failed to download' "$APT_RUN_LOG" 2>/dev/null; then
        warn "上面有 apt 源拉不到索引(apt 这时仍然返回 0);若下一步报 'Unable to locate package',原因就在这里"
      fi
      return 0
    fi
    cat "$APT_RUN_LOG" >&2
    if apt_log_has_lock_error "$APT_RUN_LOG"; then
      if [ "$_try" -lt 2 ]; then
        _try=$((_try + 1))
        warn "这次 apt-get 是因为没拿到锁而失败的(锁可能在检查之后才被抢走);等锁空出来自动重试第 ${_try} 次…"
        if apt_wait_for_lock "$APT_LOCK_TIMEOUT"; then
          continue
        fi
      else
        APT_LOCK_HOLDERS="$(apt_lock_holders)"
      fi
      apt_lock_die apt-failed
    fi
    return 1
  done
}

APT_PKGS=""
for pkg in ca-certificates curl unzip xz-utils; do
  dpkg -s "$pkg" >/dev/null 2>&1 || APT_PKGS="$APT_PKGS $pkg"
done
if [ "$MODE" = "source" ]; then
  for pkg in git make gcc; do
    dpkg -s "$pkg" >/dev/null 2>&1 || APT_PKGS="$APT_PKGS $pkg"
  done
fi
if [ "$STEAM_LIB_NOTE" = "install" ]; then
  APT_PKGS="$APT_PKGS lib32gcc-s1 libc6-i386"
fi

# 等锁要**先做**(排在"改 apt 源"之前):这样"等超时"这条路上系统一动没动;
# 之后所有 apt-get 也都跑在"锁已空"的前提下(apt 自己还带 DPkg::Lock::Timeout 兜底)。
if [ -n "$APT_PKGS" ] && [ "$INSTALL_DEPS" -ne 0 ]; then
  if ! apt_wait_for_lock "$APT_LOCK_TIMEOUT"; then
    apt_lock_die timeout
  fi
fi

# apt 换国内镜像(只改已知官方主机名,先备份)
# Debian 13(trixie)换了写法:官方源地址不再写在 sources.list / *.sources 里,而是放在
# /etc/apt/mirrors/*.list,再被 sources.list.d/debian.sources 用 `URIs: mirror+file:///…`
# 引过去 —— 所以老的三条 glob 在 Debian 13 上**一个都命中不了**,`--apt-mirror auto` 会静默
# 变成空操作(实测:Debian 13 上只有 /etc/apt/mirrors/debian{,-security}.list 含 deb.debian.org)。
# 这里把 /etc/apt/mirrors/*.list 也纳进来(Ubuntu / 老 Debian 没这个目录,glob 不展开,自动跳过)。
if [ -n "$APT_PKGS" ] && [ "$USE_MIRROR" -eq 1 ] && [ "$APT_MIRROR" != "none" ]; then
  for f in /etc/apt/sources.list /etc/apt/sources.list.d/*.sources /etc/apt/sources.list.d/*.list \
           /etc/apt/mirrors/*.list; do
    [ -f "$f" ] || continue
    grep -qE 'deb\.debian\.org|security\.debian\.org|archive\.ubuntu\.com|security\.ubuntu\.com|ports\.ubuntu\.com' "$f" 2>/dev/null || continue
    _bak="/var/backups/ccgsl/$(basename "$f").bak"
    if [ ! -f "$_bak" ]; then
      mkdir -p /var/backups/ccgsl && cp -a "$f" "$_bak"
    fi
    sed -i -e 's|https\?://deb\.debian\.org/debian|https://mirrors.aliyun.com/debian|g' \
           -e 's|https\?://security\.debian\.org/debian-security|https://mirrors.aliyun.com/debian-security|g' \
           -e 's|https\?://archive\.ubuntu\.com/ubuntu|https://mirrors.aliyun.com/ubuntu|g' \
           -e 's|https\?://security\.ubuntu\.com/ubuntu|https://mirrors.aliyun.com/ubuntu|g' \
           -e 's|https\?://ports\.ubuntu\.com/ubuntu-ports|https://mirrors.aliyun.com/ubuntu-ports|g' "$f"
    info "apt 源已换国内镜像:$f(原文件备份为 $_bak)"
  done
fi

if [ -n "$APT_PKGS" ]; then
  info "缺少系统包:$APT_PKGS"
  if [ "$INSTALL_DEPS" -eq 0 ]; then
    warn "--no-deps 指定为不安装依赖,后续步骤可能失败:$APT_PKGS"
  else
    info "apt-get update && apt-get install -y …(首次可能较慢)"
    # 逐条命令把 stdin 钉到 /dev/null(见文件头"管道执行"说明):管道安装时脚本
    # 本体就在 stdin 上,apt/dpkg 一旦去读 stdin(needrestart、debconf 之类的极端
    # 情况)就会把脚本剩下的内容吃掉,表现为**静默截断**。注意只能在子命令上钉,
    # **不能**在脚本开头全局 `exec </dev/null` —— 那会把 bash 的脚本源一起换掉。
    apt_run_with_lock "apt-get update(刷新索引)" update -qq || apt_update_die
    # shellcheck disable=SC2086
    apt_run_with_lock "apt-get install(装缺失依赖)" install -y -qq --no-install-recommends $APT_PKGS || apt_install_die
    ok "系统依赖已安装:$APT_PKGS"
  fi
else
  ok "系统依赖齐全(ca-certificates curl unzip xz-utils$([ "$MODE" = "source" ] && echo ' git make gcc'))"
fi

# ---- Go / Node:只在源码构建时需要 ----
GO_BIN=""
NODE_BIN=""
NPM_BIN=""

install_go_tarball() {
  _ver="$1"
  _url="$GO_BASE/go$_ver.linux-$TAR_ARCH.tar.gz"
  info "下载 Go $_ver:$_url"
  if ! curl -fL --progress-bar --retry 3 --retry-delay 2 --connect-timeout 20 -o "$TMP_ROOT/go.tgz" "$_url"; then
    _url="$UPSTREAM_GO/go$_ver.linux-$TAR_ARCH.tar.gz"
    info "换官方源重试:$_url"
    curl -fL --progress-bar --retry 3 --retry-delay 2 --connect-timeout 20 -o "$TMP_ROOT/go.tgz" "$_url" \
      || die 3 "Go 下载失败($_url)。可手工安装 Go>=${GO_MIN_VERSION} 后重跑,或用 --binary 方式安装"
  fi
  _target="/usr/local/go"
  [ -e "$_target" ] && _target="/usr/local/go-$_ver"
  mkdir -p "$TMP_ROOT/go-extract"
  tar -C "$TMP_ROOT/go-extract" -xzf "$TMP_ROOT/go.tgz" || die 3 "Go 压缩包解压失败"
  rm -rf "$_target" 2>/dev/null || true
  mkdir -p "$(dirname "$_target")"
  mv "$TMP_ROOT/go-extract/go" "$_target" || die 3 "安装 Go 到 $_target 失败"
  GO_BIN="$_target/bin/go"
  export PATH="$_target/bin:$PATH"
  ok "Go 已安装到 $_target"
}

install_node_tarball() {
  _ver="$1"
  _name="node-v$_ver-linux-$TAR_ARCH"
  _url="$NODE_BASE/v$_ver/$_name.tar.xz"
  info "下载 Node $_ver:$_url"
  if ! curl -fL --progress-bar --retry 3 --retry-delay 2 --connect-timeout 20 -o "$TMP_ROOT/node.tar.xz" "$_url"; then
    _url="$UPSTREAM_NODE/v$_ver/$_name.tar.xz"
    info "换官方源重试:$_url"
    curl -fL --progress-bar --retry 3 --retry-delay 2 --connect-timeout 20 -o "$TMP_ROOT/node.tar.xz" "$_url" \
      || die 3 "Node 下载失败($_url)。可手工安装 Node>=${NODE_MIN_MAJOR} 后重跑,或用 --binary 方式安装"
  fi
  _target="/usr/local/lib/nodejs/$_name"
  mkdir -p "$TMP_ROOT/node-extract" /usr/local/lib/nodejs
  tar -C "$TMP_ROOT/node-extract" -xJf "$TMP_ROOT/node.tar.xz" || die 3 "Node 压缩包解压失败(需要 xz)"
  rm -rf "$_target" 2>/dev/null || true
  mv "$TMP_ROOT/node-extract/$_name" "$_target" || die 3 "安装 Node 到 $_target 失败"
  NODE_BIN="$_target/bin/node"
  NPM_BIN="$_target/bin/npm"
  export PATH="$_target/bin:$PATH"
  ok "Node 已安装到 $_target"
}

if [ "$MODE" = "source" ]; then
  # Go:够新就用系统的,否则下载(纯净服务器通常没有 Go)
  if have go; then
    GO_SYS_VER="$(go version 2>/dev/null | awk '{print $3}' | sed 's/^go//')"
    if version_ge "${GO_SYS_VER:-0}" "$GO_MIN_VERSION"; then
      GO_BIN="$(command -v go)"; ok "复用系统 Go $GO_SYS_VER"
    else
      warn "系统 Go ${GO_SYS_VER:-未知} 低于 go.mod 要求的 $GO_MIN_VERSION,将下载 Go $GO_VERSION"
    fi
  fi
  [ -n "$GO_BIN" ] || install_go_tarball "$GO_VERSION"

  # Node:同上(vite 构建需要 Node >= 20)
  if have node; then
    NODE_SYS_VER="$(node -v 2>/dev/null | sed 's/^v//')"
    NODE_SYS_MAJOR="${NODE_SYS_VER%%.*}"
    case "$NODE_SYS_MAJOR" in ''|*[!0-9]*) NODE_SYS_MAJOR=0 ;; esac
    if [ "$NODE_SYS_MAJOR" -ge "$NODE_MIN_MAJOR" ]; then
      NODE_BIN="$(command -v node)"
      if have npm; then NPM_BIN="$(command -v npm)"; fi
      ok "复用系统 Node $NODE_SYS_VER"
    else
      warn "系统 Node ${NODE_SYS_VER:-未知} 低于 $NODE_MIN_MAJOR,将下载 Node $NODE_VERSION"
    fi
  fi
  [ -n "$NODE_BIN" ] || install_node_tarball "$NODE_VERSION"
  [ -n "$NPM_BIN" ] || NPM_BIN="$(dirname "$NODE_BIN")/npm"
  [ -x "$NPM_BIN" ] || die 3 "找不到 npm(与 node 同目录)"
  ok "构建工具链:$("$GO_BIN" version) / $("$NODE_BIN" -v) / $("$NPM_BIN" -v)"
  info "GOPROXY=$GOPROXY_VAL   npm registry=$NPM_REGISTRY"
else
  info "预编译二进制方式:不需要 Go/Node,跳过构建工具链检查"
fi

# ---------------------------------------------------------------------------
# 3. 取得二进制:A 预编译 / B 源码构建
# ---------------------------------------------------------------------------
step "3/7 获取 ccgsl-linux 可执行文件"

is_elf() {
  _hdr="$(od -An -tx1 -N4 "$1" 2>/dev/null | tr -d ' \n' || echo '')"
  [ "$_hdr" = "7f454c46" ]
}
elf_machine() {
  _b="$(od -An -tu1 -j18 -N2 "$1" 2>/dev/null | tr -s ' ' || echo '')"
  # shellcheck disable=SC2086
  set -- $_b
  [ $# -ge 2 ] || { echo ""; return 0; }
  echo "$(( $1 + $2 * 256 ))"
}
verify_binary() {
  _f="$1"
  [ -f "$_f" ] || die 4 "找不到可执行文件:$_f"
  [ -s "$_f" ] || die 4 "可执行文件是空的:$_f"
  if is_elf "$_f"; then
    _elf_ident="$(od -An -tx1 -j4 -N3 "$_f" | tr -d ' \n')"
    [ "$(wc -c <"$_f")" -ge 64 ] && [ "$_elf_ident" = "020101" ] \
      || die 4 "$_f 的 ELF 头无效(需要完整的 64 位小端 Linux 可执行文件)"
    _m="$(elf_machine "$_f")"
    if [ -n "$_m" ] && [ "$_m" != "$ELF_MACHINE_WANT" ]; then
      die 4 "$_f 的 CPU 架构与本机不符(ELF machine=$_m,本机需要 $ELF_MACHINE_WANT=$TARGET_ARCH)。请给对应架构的二进制"
    fi
  else
    die 4 "$_f 不是 ELF 可执行文件(可能下错了/下成了 HTML 错误页),拒绝安装"
  fi
  chmod 0755 "$_f" 2>/dev/null || true
}

# 发版安装:先确认"有可信摘要" → 再下载 → 先校验 sha256 → 最后才解包取 ccgsl-linux。
# 顺序刻意如此:拿不到摘要、或摘要对不上,都在**动任何东西之前**拒绝,
# 磁盘上不留发行件、系统零改动(退出码 4)。
fetch_release_binary() {
  have curl || die 4 "发版安装需要 curl(清单/发行件都走 HTTPS)。请先 apt install curl,或用 --binary 指定本地文件"
  _tgz="$TMP_ROOT/$REL_NAME"

  # 没有摘要就**连下载都不做**:这条拒绝必须独立于"能不能下载到资产",
  # 否则资产也拿不到时用户看到的是"下载失败",真正的原因(无摘要)被掩盖。
  if [ -z "$REL_SHA256" ]; then
    die 4 "拒绝安装:拿不到 $REL_NAME 的 sha256(清单里没有该版本条目,且 .sha256 侧车也下载不到)
      侧车地址曾尝试:$REL_URL.sha256
      这说明该版本不是通过正式发布流程发出去的,或发行页资产已被删。请:
        * 确认版本号写对了(可用清单最新版就是不设 CCGSL_VERSION);
        * 或先用 --binary 指定你信任的二进制/发行包。"
  fi

  info "下载发行件:$REL_URL"
  curl -fL --progress-bar --retry 3 --retry-delay 2 --connect-timeout 20 -o "$_tgz" "$REL_URL" \
    || die 4 "下载失败:$REL_URL(网络/代理?或该版本资产还没上传到发行页)"

  if [ -n "$REL_SIZE" ]; then
    _got_size="$(wc -c <"$_tgz" | tr -d ' ')"
    if [ "$_got_size" != "$REL_SIZE" ]; then
      warn "下载字节数与清单不符(清单 $REL_SIZE,实际 $_got_size);继续按 sha256 判定"
    fi
  fi

  if ! check_sha256 "$_tgz"; then
    die 4 "拒绝安装:sha256 校验失败($REL_NAME)。下载的临时文件会随脚本退出被删除,系统未被改动。
      可能原因:下载被中间设备改写/截断、镜像同步未完成、或(tag 被重打)发行件已被替换。
      核对:$REL_URL"
  fi

  info "识别为 tar.gz 发行包,解包取 $BIN_NAME"
  mkdir -p "$TMP_ROOT/dist"
  tar -C "$TMP_ROOT/dist" -xzf "$_tgz" || die 4 "解包失败:$REL_NAME"
  _found="$(find "$TMP_ROOT/dist" -type f -name "$BIN_NAME" 2>/dev/null | head -n1)"
  [ -n "$_found" ] || die 4 "发行包里没有找到 $BIN_NAME:$REL_NAME"
  cp -f "$_found" "$TMP_ROOT/$BIN_NAME"
  verify_binary "$TMP_ROOT/$BIN_NAME"
  SRC_BIN="$TMP_ROOT/$BIN_NAME"
}

fetch_binary() {
  _spec="$1"
  case "$_spec" in
    http://*|https://*)
      _out="$TMP_ROOT/ccgsl-download"
      info "下载二进制:$_spec"
      curl -fL --progress-bar --retry 3 --retry-delay 2 --connect-timeout 20 -o "$_out" "$_spec" \
        || die 4 "下载失败:$_spec(URL 是否正确?服务器能否出网?)"
      # 自备 URL 时可以用 --sha256/CCGSL_SHA256 给摘要:给了就强校验(不落盘、不改系统)
      if [ -n "$USER_SHA256" ]; then
        _us="$(printf '%s' "$USER_SHA256" | tr 'A-F' 'a-f' | tr -d '[:space:]')"
        case "$_us" in
          *[!0-9a-f]*|'') die 1 "--sha256 需要 64 位十六进制(收到:$USER_SHA256)" ;;
        esac
        [ "${#_us}" -eq 64 ] || die 1 "--sha256 长度不对(需要 64 位十六进制,收到 ${#_us} 位)"
        if ! have sha256sum && ! have busybox && ! have openssl; then
          die 4 "本机没有 sha256sum/busybox/openssl,无法校验你给的 --sha256;为安全起见拒绝安装"
        fi
        _got="$(sha256_of "$_out")"
        [ "$_got" = "$_us" ] \
          || die 4 "拒绝安装:sha256 校验失败($_spec)
      期望( --sha256 ):$_us
      实际:${_got:-<无法计算>}
      下载的临时文件会随脚本退出被删除,系统未被改动。"
        ok "sha256 校验通过(你给的 --sha256):$_us"
      elif ! have sha256sum && ! have busybox && ! have openssl; then
        warn "本机没有 sha256sum/busybox/openssl,自备件无法做摘要校验(只做 ELF/架构检查)"
      else
        warn "自备 --binary 未给 --sha256 摘要,只做 ELF/架构检查;要强校验请加 --sha256 <64位hex>"
      fi
      ;;
    *)
      [ -f "$_spec" ] || die 4 "本地文件不存在:$_spec"
      if [ -n "$USER_SHA256" ]; then
        _us="$(printf '%s' "$USER_SHA256" | tr 'A-F' 'a-f' | tr -d '[:space:]')"
        case "$_us" in *[!0-9a-f]*|'') die 1 "--sha256 需要 64 位十六进制" ;; esac
        [ "${#_us}" -eq 64 ] || die 1 "--sha256 长度不对(需要 64 位十六进制)"
        _got="$(sha256_of "$_spec")"
        [ "$_got" = "$_us" ] || die 4 "拒绝安装:本地文件 sha256 校验失败"
      fi
      _out="$_spec"
      ;;
  esac
  if [ "$(od -An -tx1 -N2 "$_out" 2>/dev/null | tr -d ' \n')" = "1f8b" ]; then
    info "识别为 tar.gz 发行包,解包取 $BIN_NAME"
    mkdir -p "$TMP_ROOT/dist"
    tar -C "$TMP_ROOT/dist" -xzf "$_out" || die 4 "解包失败:$_spec"
    _found="$(find "$TMP_ROOT/dist" -type f -name "$BIN_NAME" 2>/dev/null | head -n1)"
    [ -n "$_found" ] || die 4 "发行包里没有找到 $BIN_NAME:$_spec"
    cp -f "$_found" "$TMP_ROOT/$BIN_NAME"
  elif [ "$_out" = "$TMP_ROOT/ccgsl-download" ]; then
    mv "$_out" "$TMP_ROOT/$BIN_NAME"
  else
    cp -f "$_out" "$TMP_ROOT/$BIN_NAME"
  fi
  verify_binary "$TMP_ROOT/$BIN_NAME"
  SRC_BIN="$TMP_ROOT/$BIN_NAME"
}

build_binary() {
  _src="$1"
  BUILD_DIR="$INSTALL_DIR/.build"
  mkdir -p "$BUILD_DIR"
  SRC_DIR="$BUILD_DIR/src"
  rm -rf "$SRC_DIR"

  case "$_src" in
    http://*|https://*|git@*|ssh://*)
      have git || die 5 "源码方式是 git URL,但没装 git"
      info "git clone --depth 1 ${SRC_REF:+--branch $SRC_REF }$_src"
      if [ -n "$SRC_REF" ]; then
        git clone --depth 1 --branch "$SRC_REF" "$_src" "$SRC_DIR" || die 5 "git clone 失败:$_src"
      else
        git clone --depth 1 "$_src" "$SRC_DIR" || die 5 "git clone 失败:$_src"
      fi
      ;;
    *)
      [ -d "$_src" ] || die 5 "源码目录不存在:$_src"
      _abs="$(cd "$_src" && pwd)"
      if [ "$_abs" = "$SRC_DIR" ]; then
        info "源码目录就是构建目录,原地构建"
      else
        info "复制源码到构建目录(不污染原目录):$_abs → $SRC_DIR"
        mkdir -p "$SRC_DIR"
        ( cd "$_abs" && tar --exclude=./.git --exclude=./node_modules --exclude=./dist \
              --exclude=./bin --exclude=./backend/ui -cf - . ) | tar -C "$SRC_DIR" -xf - \
          || die 5 "复制源码失败:$_abs"
      fi
      ;;
  esac
  [ -f "$SRC_DIR/backend/main.go" ] || die 5 "源码目录结构不对(找不到 backend/main.go):$SRC_DIR"
  [ -d "$SRC_DIR/frontend" ] || die 5 "源码目录结构不对(找不到 frontend/):$SRC_DIR"

  # 构建环境:确保 shell 里能直接找到 go/node/npm
  export PATH="$(dirname "$GO_BIN"):$(dirname "$NODE_BIN"):$PATH"
  export GOTOOLCHAIN=local          # 禁止 Go 自己去公网抓新工具链(国内会卡死)
  export npm_config_audit=false
  export npm_config_fund=false
  export CGO_ENABLED=0

  # 真正跑构建:任何一步失败都返回非 0(交给外面的国内镜像重试兜底)
  export GOPROXY="$GOPROXY_VAL"
  export npm_config_registry="$NPM_REGISTRY"
  run_build() {
    cd "$SRC_DIR" || return 1
    if [ -f Makefile ] && grep -q '^embed:' Makefile; then
      info "make embed(前端 npm install + npm run build → backend/ui → go build)"
      make embed || return 1
    else
      # 仓库是"只留源码"策略:Makefile 可能不在仓库里(被 .gitignore 排除),
      # 所以这里把 make embed 的步骤原样跑一遍,保证纯净服务器 clone 下来也能构建。
      info "仓库没有 Makefile,按 make embed 的等价步骤构建"
      ( cd frontend && "$NPM_BIN" install --no-audit --no-fund --registry="$NPM_REGISTRY" ) || return 1
      ( cd frontend && "$NPM_BIN" run build ) || return 1
      rm -rf backend/ui && mkdir -p backend/ui
      cp -R frontend/dist/. backend/ui/ || return 1
      ( cd backend && "$GO_BIN" build -trimpath -ldflags "-s -w" -o ../bin/$BIN_NAME . ) || return 1
    fi
    [ -x "$SRC_DIR/bin/$BIN_NAME" ] || return 1
    return 0
  }

  if run_build; then
    ok "构建成功(镜像:$([ "$USE_MIRROR" -eq 1 ] && echo 国内 || echo 官方))"
  else
    # 兜底:公网 Go 模块代理(proxy.golang.org)/npm 官方源在国内常被墙,
    # 自动探测偶尔会判断错,所以失败后用国内镜像**原样重试一次**。
    warn "第一次构建失败,改用国内镜像重试(GOPROXY=goproxy.cn,npm registry=npmmirror.com)"
    GOPROXY_VAL="$MIRROR_GOPROXY"
    NPM_REGISTRY="$MIRROR_NPM"
    rm -rf "$SRC_DIR/frontend/node_modules"
    run_build || die 5 "源码构建失败(已用国内镜像重试)。常见原因:内存不足(建议 2GB+)、磁盘满、网络不通;详细输出见上面"
    ok "构建成功(国内镜像兜底)"
  fi

  [ -x "$SRC_DIR/bin/$BIN_NAME" ] || die 5 "构建结束但没有产物:$SRC_DIR/bin/$BIN_NAME"
  SRC_BIN="$SRC_DIR/bin/$BIN_NAME"
  verify_binary "$SRC_BIN"
}

SRC_BIN=""
case "$MODE" in
  release)
    resolve_release
    fetch_release_binary
    if [ -n "$REL_SHA256" ]; then
      ok "发行件就绪:$(ls -l "$SRC_BIN" | awk '{print $5" 字节"}'),sha256 已校验(来自 $REL_SHA_SOURCE)"
    fi
    ;;
  binary)
    fetch_binary "$BIN_ARG"
    ok "二进制就绪(跳过 Go/Node 与构建):$(ls -l "$SRC_BIN" | awk '{print $5" 字节"}')"
    ;;
  source)
    build_binary "$SRC_ARG"
    ok "源码构建完成:$SRC_BIN"
    ;;
esac

# ---------------------------------------------------------------------------
# 4. 落盘:系统用户 + 安装目录 + 数据目录 + 权限
# ---------------------------------------------------------------------------
step "4/7 创建用户与目录"

PREV_ACTIVE="$(systemctl is-active "$UNIT_NAME" 2>/dev/null || true)"
PREV_ENABLED="$(systemctl is-enabled "$UNIT_NAME" 2>/dev/null || true)"
PREV_BIN_BAK=""
if [ -f "$INSTALL_DIR/$BIN_NAME" ]; then
  PREV_BIN_BAK="$TMP_ROOT/prev-$BIN_NAME"
  cp -f "$INSTALL_DIR/$BIN_NAME" "$PREV_BIN_BAK" || die 2 "备份旧可执行文件失败"
fi
if [ -f "$UNIT_PATH" ]; then
  cp -f "$UNIT_PATH" "$TMP_ROOT/prev-unit" || die 2 "备份旧单元失败"
fi
INSTALL_SWITCH_STARTED=1
case "$PREV_ACTIVE" in
  active|activating|reloading|deactivating)
    systemctl stop "$UNIT_NAME" || die 6 "停止旧服务失败" ;;
esac
_w=0
while port_busy "$PORT" && [ "$_w" -lt 10 ]; do
  _w=$((_w + 1)); sleep 1
done
port_busy "$PORT" && die 2 "端口 $PORT 仍被其他进程占用,已取消安装"


if id "$RUN_USER" >/dev/null 2>&1; then
  EXIST_HOME="$(getent passwd "$RUN_USER" | cut -d: -f6)"
  ok "系统用户已存在:$RUN_USER(home=$EXIST_HOME)"
  if [ "$EXIST_HOME" != "$INSTALL_DIR" ]; then
    warn "$RUN_USER 的 home 是 $EXIST_HOME(不是 $INSTALL_DIR)。不影响运行(--data 已显式指定数据目录)"
  fi
else
  if have useradd; then
    useradd --system --create-home --home-dir "$INSTALL_DIR" --shell /usr/sbin/nologin "$RUN_USER" \
      || die 2 "创建系统用户失败:$RUN_USER"
  else
    die 2 "没有 useradd 命令,无法创建系统用户"
  fi
  ok "已创建系统用户:$RUN_USER(非 root 运行,system 账户)"
fi
RUN_GROUP="$(id -gn "$RUN_USER")"

mkdir -p "$INSTALL_DIR" || die 2 "创建 $INSTALL_DIR 失败"
if [ -d "$DATA_DIR" ] && [ -n "$(ls -A "$DATA_DIR" 2>/dev/null || true)" ]; then
  ok "数据目录已存在,原样保留(绝不覆盖):$DATA_DIR"
else
  mkdir -p "$DATA_DIR" || die 2 "创建数据目录失败:$DATA_DIR"
  ok "已创建数据目录:$DATA_DIR"
fi

# 覆盖安装前先留一份旧可执行文件:新版本起不来时能立刻回滚(见 5/7 的错误处理)
install -m 0755 "$SRC_BIN" "$INSTALL_DIR/$BIN_NAME" || die 2 "安装二进制到 $INSTALL_DIR 失败"
ok "已安装可执行文件:$INSTALL_DIR/$BIN_NAME"
[ -n "$PREV_BIN_BAK" ] && info "已留存上一版可执行文件用于失败回滚:$PREV_BIN_BAK"

# 日志文件(systemd 以 root 打开 append: 目标;这里先建好并归 ccgsl,便于手工重定向)
if [ "$UNIT_NAME" = "$DEFAULT_UNIT" ]; then
  LOG_FILE="$LOG_FILE_DEFAULT"
else
  # 测试/多实例场景:按单元名分文件,避免和正式部署的 /var/log/ccgsl.log 混在一起
  LOG_FILE="/var/log/${SERVICE_NAME}.log"
fi
if : >>"$LOG_FILE" 2>/dev/null; then
  chown "$RUN_USER:$RUN_GROUP" "$LOG_FILE" 2>/dev/null || true
  chmod 0640 "$LOG_FILE" 2>/dev/null || true
else
  warn "无法写日志文件 $LOG_FILE,改用 journald(仍可用 journalctl -u $UNIT_NAME 查看)"
fi

# 数据目录可写校验(以 ccgsl 身份真写一个文件,确保服务启动后不会因权限失败)
chown -R "$RUN_USER:$RUN_GROUP" "$INSTALL_DIR" 2>/dev/null || true
chmod 0755 "$INSTALL_DIR" 2>/dev/null || true
chown "$RUN_USER:$RUN_GROUP" "$DATA_DIR" || die 2 "无法设置数据目录归属:$DATA_DIR"
chmod 0750 "$DATA_DIR" || die 2 "无法设置数据目录权限:$DATA_DIR"
if have runuser; then
  if runuser -u "$RUN_USER" -- sh -c 'touch "$1/.ccgsl-write-test" && rm -f "$1/.ccgsl-write-test"' sh "$DATA_DIR" 2>/dev/null; then
    ok "权限已设置且校验通过:$DATA_DIR 可被 $RUN_USER 写入"
  else
    die 2 "校验 $RUN_USER 对 $DATA_DIR 的写权限失败,已取消安装"
  fi
else
  ok "权限已设置:$INSTALL_DIR 与 $DATA_DIR 归属 $RUN_USER:$RUN_GROUP"
fi

# ---------------------------------------------------------------------------
# 5. systemd:生成单元 + enable --now
# ---------------------------------------------------------------------------
step "5/7 配置 systemd 服务($UNIT_NAME)"

# systemd performs its own quoting/specifier and environment expansion.
systemd_quote() {
  printf '"'
  printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/%/%%/g' -e 's/\$/$$/g'
  printf '"'
}
UNIT_EXE="$(systemd_quote "$INSTALL_DIR/$BIN_NAME" | sed 's/\$\$/\$/g')"
UNIT_WORKDIR="$(printf '%s' "$INSTALL_DIR" | sed 's/%/%%/g')"
UNIT_DATA="$(systemd_quote "$DATA_DIR")"
UNIT_HOST="$(systemd_quote "$HOST")"

cat >"$UNIT_PATH" <<EOF
[Unit]
Description=$APP_NAME (Web UI + API)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=$RUN_USER
Group=$RUN_GROUP
WorkingDirectory=$UNIT_WORKDIR
ExecStart=$UNIT_EXE --port $PORT --host $UNIT_HOST --data $UNIT_DATA
Restart=always
RestartSec=3
# 服务器进程管理需要较宽松的限制(它要拉起 Java/BDS/SteamCMD 子进程)
LimitNOFILE=65535
NoNewPrivileges=false
StandardOutput=append:$LOG_FILE
StandardError=append:$LOG_FILE

[Install]
WantedBy=multi-user.target
EOF
chmod 0644 "$UNIT_PATH"
ok "已生成单元文件:$UNIT_PATH"

systemctl daemon-reload || die 6 "systemctl daemon-reload 失败"
systemctl enable "$UNIT_NAME" >/dev/null 2>&1 || die 6 "systemctl enable $UNIT_NAME 失败"
if ! systemctl restart "$UNIT_NAME"; then
  systemctl status "$UNIT_NAME" --no-pager -l 2>&1 | tail -n 20 || true
  die 6 "systemctl start $UNIT_NAME 失败(看上面输出;日志:journalctl -u $UNIT_NAME -n 50)"
fi
ok "服务已 enable + 启动"

# ---------------------------------------------------------------------------
# 6. 健康检查
# ---------------------------------------------------------------------------
step "6/7 健康检查"
HEALTH_BODY=""
HEALTH_OK=0
_i=0
while [ "$_i" -lt 30 ]; do
  if have curl; then
    if HEALTH_BODY="$(curl -fsS -m 3 "http://127.0.0.1:$PORT/api/health" 2>/dev/null)"; then HEALTH_OK=1; break; fi
  elif have wget; then
    if HEALTH_BODY="$(wget -qO- -T 3 "http://127.0.0.1:$PORT/api/health" 2>/dev/null)"; then HEALTH_OK=1; break; fi
  else
    warn "系统里没有 curl/wget,跳过 HTTP 健康检查"
    HEALTH_BODY="(跳过)"
    HEALTH_OK=1
    break
  fi
  _i=$((_i + 1))
  sleep 1
done

SERVICE_STATE="$(systemctl is-active "$UNIT_NAME" 2>/dev/null || true)"
# 顺便把服务汇报的版本号取出来打印:用户能一眼看到"到底装上了哪个版本"。
# 发版安装时还拿它和清单里的版本对一下 —— 对不上说明二进制与发行件不一致,
# 这类"版本错配"必须说出来,否则用户以为装的是新版。
HEALTH_VERSION="$(printf '%s' "$HEALTH_BODY" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p' | head -n1)"
if [ "$HEALTH_OK" -eq 1 ]; then
  ok "GET http://127.0.0.1:$PORT/api/health → $HEALTH_BODY"
  if [ "$MODE" = "release" ] && [ -n "$REL_VERSION" ] && [ -n "$HEALTH_VERSION" ] && [ "$HEALTH_VERSION" != "$REL_VERSION" ]; then
    die 7 "版本错配:清单说安装 $REL_VERSION,但服务汇报 $HEALTH_VERSION(发行件与清单不符,拒绝完成安装)"
  fi
else
  die 7 "30 秒内 /api/health 未就绪(服务状态:$SERVICE_STATE),安装失败"
  warn "排查:journalctl -u $UNIT_NAME -n 50 ; tail -n 50 $LOG_FILE"
fi

# ---------------------------------------------------------------------------
# 7. 输出访问地址/端口/状态/日志/首次使用/卸载
# ---------------------------------------------------------------------------
INSTALL_SWITCH_STARTED=0
step "7/7 安装完成"

IPS=""
add_ip() {
  _ip="$1"
  [ -n "$_ip" ] || return 0
  case "$_ip" in 127.*|0.0.0.0|::*|fe80:*) return 0 ;; esac
  if printf '%s\n' "$IPS" | grep -qx -- "$_ip" 2>/dev/null; then return 0; fi
  IPS="${IPS}${IPS:+
}$_ip"
}
if have hostname; then
  for _ip in $(hostname -I 2>/dev/null || true); do add_ip "$_ip"; done
fi
if have ip; then
  for _ip in $(ip -4 -o addr show scope global 2>/dev/null | awk '{print $4}' | cut -d/ -f1); do add_ip "$_ip"; done
fi
PUBLIC_IP=""
if [ "$WANT_PUBLIC_IP" -eq 1 ] && have curl; then
  for _svc in "https://api.ipify.org" "https://ipinfo.io/ip" "https://ifconfig.me/ip"; do
    if PUBLIC_IP="$(curl -fsS -m 6 "$_svc" 2>/dev/null)"; then
      case "$PUBLIC_IP" in ''|*[!0-9.]*) PUBLIC_IP="" ;; esac
      [ -n "$PUBLIC_IP" ] && break
    fi
  done
fi

# --host 是回环地址时,网卡地址/公网地址其实**连不上**(服务只绑了回环)。
# 把不可用的地址当"可用访问地址"打出来是误导,所以这里分开输出。
LOOPBACK_ONLY=0
case "$HOST" in
  127.*|localhost|::1|"[::1]") LOOPBACK_ONLY=1 ;;
esac

printf '\n%s================================================================%s\n' "$C_BLD" "$C_OFF"
printf '%s  %s 安装完成%s\n' "$C_BLD" "$APP_NAME" "$C_OFF"
printf '%s================================================================%s\n' "$C_BLD" "$C_OFF"

if [ "$LOOPBACK_ONLY" -eq 1 ]; then
  printf '\n%s★ 访问地址(仅本机可用:服务只监听 %s)%s\n' "$C_GRN" "$HOST" "$C_OFF"
  printf '    http://127.0.0.1:%s\n' "$PORT"
  if [ -n "$IPS" ] || [ -n "$PUBLIC_IP" ]; then
    printf '\n  %s注意:下面这些地址当前**打不开**(服务没有监听它们),列出来只是说明要改什么:%s\n' "$C_YEL" "$C_OFF"
    for _ip in $IPS; do
      printf '    打不开 → http://%s:%s\n' "$_ip" "$PORT"
    done
    if [ -n "$PUBLIC_IP" ]; then
      printf '    打不开 → http://%s:%s        (公网 IP)\n' "$PUBLIC_IP" "$PORT"
    fi
    printf '    要让外部访问:改用 --host 0.0.0.0 重新执行本脚本(已装过需加 --force)\n'
  fi
else
  printf '\n%s★ 访问地址(浏览器打开下面任意一个)%s\n' "$C_GRN" "$C_OFF"
  for _ip in $IPS; do
    printf '    http://%s:%s\n' "$_ip" "$PORT"
  done
  if [ -n "$PUBLIC_IP" ]; then
    case " $(printf '%s ' $IPS) " in
      *" $PUBLIC_IP "*) : ;;
      *) printf '    http://%s:%s        (公网 IP)\n' "$PUBLIC_IP" "$PORT" ;;
    esac
  fi
  printf '    http://127.0.0.1:%s        (仅本机)\n' "$PORT"
fi
printf '\n  ★ 端口:%s(监听 %s,可用 --port 改;刻意避开老部署常用的 8720)\n' "$PORT" "$HOST"
if [ "$LOOPBACK_ONLY" -eq 0 ]; then
  if [ -n "$PUBLIC_IP" ]; then
    printf '  ★ 云服务器请在安全组/防火墙放行 %s/tcp,否则外网打不开\n' "$PORT"
  elif [ -z "$IPS" ]; then
    printf '  ★ 未探测到非回环 IP;请用公网 IP + 端口访问,并确认安全组已放行 %s/tcp\n' "$PORT"
  fi
fi

printf '\n  ★ 服务状态:%s\n' "$SERVICE_STATE"
if [ -n "$HEALTH_VERSION" ]; then
  printf '  ★ 已安装版本:%s(来自 /api/health 汇报)\n' "$HEALTH_VERSION"
fi
if [ "$MODE" = "release" ]; then
  printf '  ★ 版本来源:发行清单 %s(清单版本 %s)\n' "$MANIFEST_URL" "$REL_VERSION"
  if [ -n "$REL_SHA256" ]; then
    printf '  ★ 发行件:%s  sha256=%s(来自 %s)\n' "$REL_NAME" "$REL_SHA256" "$REL_SHA_SOURCE"
  fi
fi
printf '    systemctl status %s --no-pager      # 查看状态\n' "$SERVICE_NAME"
printf '    systemctl restart %s                # 重启\n' "$SERVICE_NAME"
printf '    systemctl stop %s                   # 停止\n' "$SERVICE_NAME"
printf '  ★ 健康检查:curl http://127.0.0.1:%s/api/health\n' "$PORT"
printf '    当前返回:%s\n' "$HEALTH_BODY"

printf '\n  ★ 数据目录:%s(配置、服务端文件、账户都在这里;重装不会覆盖)\n' "$DATA_DIR"
printf '  ★ 安装目录:%s\n' "$INSTALL_DIR"
printf '  ★ 日志:%s\n' "$LOG_FILE"
printf '    tail -n 100 -f %s                  # 实时看日志\n' "$LOG_FILE"
printf '    journalctl -u %s -n 100 -f            # 也可以看 journald\n' "$SERVICE_NAME"

printf '\n%s  ★ 首次使用(重要,两步)%s\n' "$C_BLD" "$C_OFF"
printf '    1) 打开上面任一地址 → 页面显示「第 1 步 / 共 2 步:选择数据目录」\n'
printf '       本脚本已用 --data %s 固定了数据目录,这里点「继续使用当前目录」即可;\n' "$DATA_DIR"
printf '       若要改用别的目录:先在页面保存新目录,再把单元里的 --data 去掉并重启\n'
printf '       (systemctl edit %s 可改 ExecStart,或编辑 %s)。\n' "$SERVICE_NAME" "$UNIT_PATH"
printf '       (页面若没有这一步、直接就是"创建管理员账户",说明你装的二进制早于\n'
printf '        「首次引导选数据目录」功能,直接从第 2 步开始即可,不影响使用。)\n'
printf '    2) 第 2 步「创建管理员账户」:填用户名 + 口令(至少 8 位),点「创建账户并登录」。\n'
printf '       账户落在 %s/users.json,之后所有页面都要登录。\n' "$DATA_DIR"
printf '%s     ⚠ 还没有管理员账户之前,任何能访问该端口的人都能抢先创建账户:%s\n' "$C_YEL" "$C_OFF"
printf '       请装完立刻打开页面完成初始化,或先用安全组/防火墙限制来源 IP。\n'

printf '\n  ★ 卸载/清理:\n'
printf '    保留数据目录:sh ccgsl-uninstall.sh --unit-name %s --user %s --install-dir %s\n' "$UNIT_NAME" "$RUN_USER" "$INSTALL_DIR"
printf '    连数据一起删:上面这条再加 --purge-data --yes(不可恢复;非交互必须显式 --yes)\n'
printf '    (本机没有 ccgsl-uninstall.sh?用"一行命令"装的就是这种情况,直接从仓库取:)\n'
printf '      curl -fsSL %s/ccgsl-uninstall.sh | sudo bash -s -- --unit-name %s --user %s --install-dir %s\n' \
  "$(raw_base)" "$UNIT_NAME" "$RUN_USER" "$INSTALL_DIR"

printf '\n  ★ 给脚本用的机器可读信息:\n'
printf '    CCGSL_URL=http://127.0.0.1:%s\n' "$PORT"
if [ "$LOOPBACK_ONLY" -eq 0 ]; then
  for _ip in $IPS; do printf '    CCGSL_URL=http://%s:%s\n' "$_ip" "$PORT"; done
else
  printf '    # 服务只监听 %s,所以不给网卡地址(它们连不上;要外部访问请用 --host 0.0.0.0)\n' "$HOST"
fi
printf '    CCGSL_PORT=%s\n    CCGSL_HOST=%s\n    CCGSL_UNIT=%s\n    CCGSL_USER=%s\n    CCGSL_INSTALL_DIR=%s\n    CCGSL_DATA_DIR=%s\n' \
  "$PORT" "$HOST" "$UNIT_NAME" "$RUN_USER" "$INSTALL_DIR" "$DATA_DIR"
if [ -n "$HEALTH_VERSION" ]; then
  printf '    CCGSL_VERSION=%s\n' "$HEALTH_VERSION"
fi
if [ "$MODE" = "release" ]; then
  printf '    CCGSL_MANIFEST_URL=%s\n' "$MANIFEST_URL"
fi
printf '\n'

if [ "$HEALTH_OK" -ne 1 ]; then
  exit 7
fi
exit 0
