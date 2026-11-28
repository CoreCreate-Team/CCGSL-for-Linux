package server

// builtinvars.go —— 启动阶段填充 Pterodactyl **内置变量**占位符。
//
// 很多 egg 的 startup 直接用面板内置变量却不声明它们(例如
// `java -Xmx{{SERVER_MEMORY}}M -jar server.jar +serverport={{SERVER_PORT}}`),所以 steam
// 包加载期保留这些占位符(见 steam.substituteVars),由这里在**启动时**用运行时真实值填充:
//
//	SERVER_MEMORY ← 服务器记录的最大内存(MB),没有则用配置里的默认值
//	SERVER_PORT   ← 服务器记录里的连接端口(取自 egg 端口变量)
//	SERVER_IP     ← 0.0.0.0(监听全部网卡,与 Pterodactyl 分配语义一致)
//	SERVER_NAME   ← 服务器名
//	TZ            ← 配置/环境变量里的时区,默认 UTC
//
// 拿不到值的**保留占位符原样**(绝不产出 `-XmxM` 这种非法参数),并在服务器控制台
// 打一行可读的中文警告,告诉用户去哪里补。

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
)

// defaultServerMemoryMB 是「记录里没写内存」时的兜底值:
// 与「服务器设置」页内存框的默认显示值一致(1024MB),避免 -Xmx 后面没有数字。
const defaultServerMemoryMB = 1024

// builtinVarValues 汇总当前服务器能提供的内置变量真实值。
// 缺值的**不放进 map**(FillBuiltinVars 会保留占位符并如实报告)。
func (m *Manager) builtinVarValues(rec Record) map[string]string {
	v := map[string]string{}

	mem := rec.MaxMemMB
	if mem <= 0 {
		mem = m.cfg.Num("Server", "defaultMaxMemory", defaultServerMemoryMB)
	}
	if mem > 0 {
		v["SERVER_MEMORY"] = fmt.Sprint(mem)
	}
	if len(rec.Ports) > 0 && rec.Ports[0] > 0 {
		v["SERVER_PORT"] = fmt.Sprint(rec.Ports[0])
	}
	// 监听地址:0.0.0.0 = 监听全部网卡(服务器上通常就是它,与分配语义一致)。
	v["SERVER_IP"] = "0.0.0.0"
	if name := strings.TrimSpace(rec.Name); name != "" {
		v["SERVER_NAME"] = name
	}
	v["TZ"] = m.timezone()
	return v
}

// timezone 取时区:配置项 → 环境变量 TZ → 本机时区名 → UTC。
func (m *Manager) timezone() string {
	if tz := strings.TrimSpace(m.cfg.Str("Server", "timezone", "")); tz != "" {
		return tz
	}
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		return tz
	}
	if name := time.Local.String(); name != "" && name != "Local" {
		return name
	}
	return "UTC"
}

// expandBuiltinVars 把启动参数里的内置变量占位符换成运行时真实值。
// 返回填充后的参数与「仍然没填上」的内置变量名(用于打印可读警告)。
func (m *Manager) expandBuiltinVars(rec Record, args []string) ([]string, []string) {
	if len(args) == 0 {
		return args, nil
	}
	values := m.builtinVarValues(rec)
	out := steam.FillBuiltinVars(args, values)
	return out, steam.UnresolvedBuiltinVars(out)
}

// builtinVarsWarning 生成可读的中文警告(控制台可见):说清为什么没填与去哪里填。
func builtinVarsWarning(missing []string) string {
	if len(missing) == 0 {
		return ""
	}
	hint := map[string]string{
		"SERVER_MEMORY": "在「服务器设置 → 内存」里设置最大内存后重启",
		"SERVER_PORT":   "该 egg 依赖面板分配端口,请在「服务器设置 → 启动变量/启动参数」里把 {{SERVER_PORT}} 改成实际端口",
		"SERVER_IP":     "请在「服务器设置 → 启动参数」里把 {{SERVER_IP}} 改成监听地址",
		"SERVER_NAME":   "请在「服务器设置 → 启动参数」里把 {{SERVER_NAME}} 改成服务器名",
		"TZ":            "请在「服务器设置 → 启动参数」里把 {{TZ}} 改成时区(如 Asia/Shanghai)",
	}
	parts := make([]string, 0, len(missing))
	for _, name := range missing {
		if h := hint[name]; h != "" {
			parts = append(parts, fmt.Sprintf("{{%s}}(%s)", name, h))
			continue
		}
		parts = append(parts, "{{"+name+"}}")
	}
	return "启动参数里的 Pterodactyl 内置变量没有可用的运行时值:" +
		strings.Join(parts, "、") +
		"。为避免生成非法参数,已原样保留占位符(请按上面的提示填写后重启)。"
}
