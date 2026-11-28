package coreyun

import (
	"fmt"
	"log"
)

// 日志出口:本包的**唯一**日志入口。
//
// 秘密纪律(见包注释):日志只允许写
//   - 相对路径(不带 query)、HTTP 状态码、耗时毫秒、服务端错误码;
//   - 端口、布尔量(ok=1/0)、计数、百分比、host 脱敏结果。
//
// **绝不**写:token、virtualKey、授权码 code、PKCE verifier/state、完整 URL、请求体/响应体、
// 手机号全量。
//
// 为什么做成包级变量而不是依赖注入到每个函数:桌面端在同一处踩过"改一处忘一处"的坑
// (两套 HTTP 栈共用一份反缓存策略)。这里只有**一个**出口,测试可以整体接管它,
// 从而断言"任何一条日志都不含秘密"。
var logf = defaultLogf

func defaultLogf(format string, args ...any) {
	log.Printf(format, args...)
}

// sprintfLine 是本包内部把 format/args 折成一行文本的唯一工具(测试的日志抓取也用它,
// 保证"抓到的"与"打出去的"是同一种格式)。
func sprintfLine(format string, args ...any) string {
	return fmt.Sprintf(format, args...)
}

// SetLoggerForTest 接管日志出口,返回恢复函数。**仅自测**。
//
// 生产进程不调用它 —— 于是所有日志都走标准库 log(与控制台/开发日志文件一致)。
func SetLoggerForTest(fn func(format string, args ...any)) (restore func()) {
	prev := logf
	if fn == nil {
		fn = defaultLogf
	}
	logf = fn
	return func() { logf = prev }
}
