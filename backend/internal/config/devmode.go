package config

// 开发模式(Software.devMode)运行期开关的接线:
//
//   - 开关打开 → main.go 注册的回调把日志改成调试级别(Lmicroseconds+Lshortfile),
//     并把 stderr 的内容同时落一份到 <数据目录>/Logs/dev.log;HTTP 请求逐条打日志;
//     各包里的 config.Debugf 开始输出(下载分段、镜像源选择、模组过滤决策等)。
//   - 开关关闭 → 恢复默认(log.LstdFlags,只写 stderr),Debugf 变成零成本空操作。
//
// 切换**立即生效**(不必重启):api 的 PUT /api/settings 走 Config.Set。

import (
	"log"
	"sync"
	"sync/atomic"
)

var (
	devModeFlag   atomic.Bool
	devModeHookMu sync.Mutex
	devModeHook   func(bool)
)

// DevModeEnabled 报告开发模式当前是否开启(供 api/mcp 等只读使用)。
func DevModeEnabled() bool { return devModeFlag.Load() }

// OnDevModeChange 注册开关变化回调;由 main.go 在启动时调用一次。
func OnDevModeChange(fn func(bool)) {
	devModeHookMu.Lock()
	devModeHook = fn
	devModeHookMu.Unlock()
}

// InitDevMode 由 main.go 在注册回调之后立刻调用一次:按当前开关状态配置日志
// (配置里已经开着开发模式时,启动阶段就要是调试级别)。
func InitDevMode() {
	on := devModeFlag.Load()
	devModeHookMu.Lock()
	fn := devModeHook
	devModeHookMu.Unlock()
	if fn != nil {
		fn(on)
	}
	if on {
		log.Println("开发模式已开启(日志输出启用):后端按调试级别输出日志,详见设置 → 程序设置")
	}
}

// applyDevMode 更新开关并在状态变化时通知回调(Load / Set 调用)。
func applyDevMode(on bool) {
	if devModeFlag.Swap(on) == on {
		return
	}
	devModeHookMu.Lock()
	fn := devModeHook
	devModeHookMu.Unlock()
	if fn != nil {
		fn(on)
	}
	if on {
		log.Println("开发模式已开启(日志输出启用)")
	} else {
		log.Println("开发模式已关闭(日志输出恢复默认)")
	}
}

// Debugf 在开发模式下输出调试日志(统一 [DEBUG] 前缀);关闭时是零成本空操作。
func Debugf(format string, args ...any) {
	if !devModeFlag.Load() {
		return
	}
	log.Printf("[DEBUG] "+format, args...)
}
