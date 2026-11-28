#!/bin/sh
# ============================================================================
#  CCGSL for Linux —— 卸载脚本(配套 ccgsl-install.sh)
# ----------------------------------------------------------------------------
#  用法:
#     sh ccgsl-uninstall.sh                     # 停服务 + 删程序,保留数据目录(默认最安全)
#     sh ccgsl-uninstall.sh --purge-data        # 连数据目录一起删(交互确认;非交互需 --yes)
#     sh ccgsl-uninstall.sh --purge-data --yes  # 非交互连数据一起删(危险,慎用)
#     sh ccgsl-uninstall.sh --purge-user        # 同时删掉 ccgsl 系统用户
#
#  参数(默认值 = 安装脚本的默认值):
#     --unit-name <name>    systemd 单元名(默认 ccgsl.service)
#     --user <name>         运行用户(默认 ccgsl)
#     --install-dir <dir>   安装目录(默认 /opt/ccgsl)
#     --data-dir <dir>      数据目录(默认 <install-dir>/data)
#     --purge-data          删除数据目录(含所有服务端文件/账户/下载,不可恢复)
#     --purge-user          删除系统用户(默认保留)
#     --yes                 非交互确认(配合 --purge-data 使用)
#     --help
#
#  环境变量:
#     NO_COLOR=<非空>       关掉彩色输出(https://no-color.org/ 的约定;输出被
#                           重定向/管道时本来就不输出颜色码)
#
#  退出码: 0 成功 1 参数错 2 需要 root
# ============================================================================

set -eu
if (set -o pipefail) 2>/dev/null; then
  set -o pipefail
fi

DEFAULT_USER="ccgsl"
DEFAULT_INSTALL_DIR="/opt/ccgsl"
DEFAULT_UNIT="ccgsl.service"

UNIT_NAME="$DEFAULT_UNIT"
RUN_USER="$DEFAULT_USER"
INSTALL_DIR="$DEFAULT_INSTALL_DIR"
DATA_DIR=""
PURGE_DATA=0
PURGE_USER=0
ASSUME_YES=0
BIN_NAME="ccgsl-linux"

# ---------------------------------------------------------------------------
# 颜色 ***必须让变量里装的是真的 ESC 字节(0x1b)***,不能是字面文本 '\033[31m':
# 下面所有输出都走 `printf '...%s...'`,而 printf 的 %s **不解释反斜杠转义**,
# 所以把 '\033[31m' 塞进变量再 %s 出来,终端上看到的就是字面 `\033[31m` 十个字符。
#   * 真 tty:`[ -t 1 ]` 为真 → 变量里塞了那串**字面文本** → 用户看到 `\033[1m==> 1/3`;
#   * 非交互(管道/重定向):变量是空串 → 输出干净,所以历次非交互验证全是绿的。
# 与 ccgsl-install.sh 保持同一套写法:用 `$(printf '\033[31m')` 生成真字节再放进
# 变量,变量在任何 printf '%s' 调用点都能直接生效;非终端时仍是空串,输出保持干净。
# 上色按"对应流"判断:stdout 的 step/info/ok 看 fd 1,warn/die 走的是 stderr 看 fd 2
# ——这样 `bash ccgsl-uninstall.sh > uninstall.log` 时日志文件里不会混进转义码,
# 而终端上(哪怕 stdout 被重定向)的告警仍然有颜色。
# 另:尊重 NO_COLOR(https://no-color.org/,非空即一律不上色),给用户一个关颜色的开关。
# ---------------------------------------------------------------------------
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
die()  { _c="$1"; shift; printf '%s[错误]%s %s\n' "$E_RED" "$E_OFF" "$*" >&2; exit "$_c"; }
have() { command -v "$1" >/dev/null 2>&1; }

usage() { sed -n '2,29p' "$0" | sed 's/^# \{0,1\}//'; exit 0; }

while [ $# -gt 0 ]; do
  case "$1" in
    --unit-name)   [ $# -ge 2 ] || die 1 "--unit-name 需要一个参数"; UNIT_NAME="$2"; shift 2 ;;
    --unit-name=*) UNIT_NAME="${1#*=}"; shift ;;
    --user)        [ $# -ge 2 ] || die 1 "--user 需要一个参数"; RUN_USER="$2"; shift 2 ;;
    --user=*)      RUN_USER="${1#*=}"; shift ;;
    --install-dir) [ $# -ge 2 ] || die 1 "--install-dir 需要一个参数"; INSTALL_DIR="$2"; shift 2 ;;
    --install-dir=*) INSTALL_DIR="${1#*=}"; shift ;;
    --data-dir)    [ $# -ge 2 ] || die 1 "--data-dir 需要一个参数"; DATA_DIR="$2"; shift 2 ;;
    --data-dir=*)  DATA_DIR="${1#*=}"; shift ;;
    --purge-data)  PURGE_DATA=1; shift ;;
    --purge-user)  PURGE_USER=1; shift ;;
    --yes|-y)      ASSUME_YES=1; shift ;;
    -h|--help)     usage ;;
    *) die 1 "未知参数:$1(用 --help 看用法)" ;;
  esac
done

case "$UNIT_NAME" in
  *.service) : ;;
  *) UNIT_NAME="$UNIT_NAME.service" ;;
esac
SERVICE_NAME="${UNIT_NAME%.service}"
[ -n "$DATA_DIR" ] || DATA_DIR="$INSTALL_DIR/data"

[ "$(id -u)" -eq 0 ] || die 2 "需要 root 权限(要停 systemd 服务、删系统文件)"

# 删数据的确认必须在**任何删除动作之前**执行:非交互(脚本/CI)里没有显式 --yes 就一律不删。
if [ "$PURGE_DATA" -eq 1 ] && [ "$ASSUME_YES" -eq 0 ]; then
  if [ -t 0 ]; then
    printf '\n%s数据目录里的所有服务端文件、下载、账户都会被删除且不可恢复。%s\n' "$C_RED" "$C_OFF"
    printf '确认删除 %s 请输入大写的 YES:' "$DATA_DIR"
    read -r _ans || _ans=""
    [ "$_ans" = "YES" ] || die 1 "已取消:输入不是 YES,没有删除任何东西"
    echo
  else
    die 1 "非交互环境删除数据目录必须显式加 --yes(这次没有删除任何东西)"
  fi
fi

# 目录安全闸:绝不允许空串/根目录/过短路径进入 rm -rf
safe_dir() {
  case "$1" in
    ""|"/"|"/opt"|"/usr"|"/etc"|"/var"|"/root"|"/home"|"/tmp") return 1 ;;
  esac
  [ "${#1}" -ge 5 ] || return 1
  return 0
}

case "$UNIT_NAME" in ''|*[!a-zA-Z0-9_.@:-]*) die 1 "--unit-name 含非法字符" ;; esac
safe_dir "$INSTALL_DIR" || die 1 "拒绝操作可疑安装路径:$INSTALL_DIR"
[ "$PURGE_DATA" -eq 0 ] || safe_dir "$DATA_DIR" || die 1 "拒绝删除可疑数据目录:$DATA_DIR"

printf '%s即将卸载%s:\n' "$C_BLD" "$C_OFF"
printf '  单元:%s(服务名 %s)\n' "$UNIT_NAME" "$SERVICE_NAME"
printf '  安装目录:%s\n' "$INSTALL_DIR"
printf '  数据目录:%s  → %s\n' "$DATA_DIR" "$([ "$PURGE_DATA" -eq 1 ] && echo '将删除(不可恢复!)' || echo '保留')"
printf '  系统用户:%s  → %s\n' "$RUN_USER" "$([ "$PURGE_USER" -eq 1 ] && echo '将删除' || echo '保留')"

step "1/3 停止并移除 systemd 服务"
if [ -f "/etc/systemd/system/$UNIT_NAME" ]; then
  systemctl stop "$UNIT_NAME" 2>/dev/null || true
  systemctl disable "$UNIT_NAME" >/dev/null 2>&1 || true
  rm -f "/etc/systemd/system/$UNIT_NAME"
  systemctl daemon-reload 2>/dev/null || true
  systemctl reset-failed "$UNIT_NAME" 2>/dev/null || true
  ok "已停止、禁用并删除单元文件:/etc/systemd/system/$UNIT_NAME"
else
  info "单元文件不存在,跳过:/etc/systemd/system/$UNIT_NAME"
fi

step "2/3 移除程序文件"
safe_dir "$INSTALL_DIR" || die 1 "拒绝操作可疑安装路径:$INSTALL_DIR"
# Only the installed executable is a known program payload. Source/build folders may
# contain the explicitly selected data directory or files created by the user.
rm -f "$INSTALL_DIR/$BIN_NAME"
if [ "$PURGE_DATA" -eq 1 ]; then
  safe_dir "$DATA_DIR" || die 1 "拒绝删除可疑数据目录:$DATA_DIR"
  rm -rf "$DATA_DIR"
  ok "已删除数据目录:$DATA_DIR"
else
  info "完整保留数据与其他文件:$DATA_DIR"
fi
rmdir "$INSTALL_DIR" 2>/dev/null || true
ok "已删除程序文件:$INSTALL_DIR/$BIN_NAME"

step "3/3 收尾"
if [ "$PURGE_USER" -eq 1 ]; then
  if id "$RUN_USER" >/dev/null 2>&1; then
    userdel "$RUN_USER" 2>/dev/null || warn "删除用户失败(可能仍有进程占用):$RUN_USER"
    id "$RUN_USER" >/dev/null 2>&1 && warn "用户仍存在:$RUN_USER" || ok "已删除系统用户:$RUN_USER"
  else
    info "系统用户不存在,跳过:$RUN_USER"
  fi
else
  info "保留系统用户:$RUN_USER(要删加 --purge-user)"
fi

LOG_GUESS="/var/log/ccgsl.log"
[ "$UNIT_NAME" = "$DEFAULT_UNIT" ] || LOG_GUESS="/var/log/${SERVICE_NAME}.log"
if [ -f "$LOG_GUESS" ]; then
  info "日志文件保留:$LOG_GUESS(可自行删除:rm -f $LOG_GUESS)"
fi

printf '\n%s卸载完成。%s\n' "$C_GRN" "$C_OFF"
[ -d "$DATA_DIR" ] && printf '  仍在磁盘上的数据目录:%s\n' "$DATA_DIR"
[ ! -d "$DATA_DIR" ] && printf '  数据目录已删除。\n'
printf '  端口已随服务停止而释放(如仍有进程占用:ss -lntp | grep <端口>)。\n'
exit 0
