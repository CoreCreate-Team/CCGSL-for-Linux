package download

// install.go —— 「下载完成之后怎么落地」的唯一挂载点。
//
// 为什么放在这里:Java 核心与基岩版核心的**下载方式**不同(单 jar vs 压缩包),
// **安装方式**也不同(原样落地 vs 就地解压 + 补写配置)。但下载队列本身(进度、
// 暂停、取消、换源回退、SSE 广播)对两者是同一套代码。
//
// 旧做法的问题:下载完只做 os.Rename,于是从下载页「一键开服」下基岩版时,
// 服务器目录里只有一个 bedrock-server-<ver>.zip —— 记录里的 core_file 也写成
// 那个 zip,启动时 preflight 找不到 ./bedrock_server,服务器起不来。
//
// 收敛方式:由调用方(api 层,按 source.Plan 决定)把一个 InstallFunc 交给任务,
// download 包只负责「下载成功 → 调用它 → 决定 done/failed」。
// download 包因此**不认识**任何具体的游戏或目录结构,也不需要在各处写
// `if isBedrock`。

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// InstallFunc 是下载成功后的落地回调。
//
//	srcPath  刚下载好的文件(已从 .part 改名成最终名)
//	destDir  这次任务的目标目录(服务器目录,或 Downloads/)
//
// 返回 error 时任务进 failed,错误文案会带回界面。
type InstallFunc func(ctx context.Context, srcPath, destDir string) error

// runInstall 执行任务的安装回调(没有挂回调 = Java 核心的原样落地,直接成功)。
// 返回可读的失败原因(空串表示成功)。
func (m *Manager) runInstall(ctx context.Context, id, srcPath, destDir string) error {
	m.mu.Lock()
	fn := m.installs[id]
	m.mu.Unlock()
	if fn == nil {
		return nil
	}
	if err := fn(ctx, srcPath, destDir); err != nil {
		if ctx.Err() != nil {
			return errCancelled
		}
		return fmt.Errorf("%w", err)
	}
	return nil
}

// installFailureMessage 把安装错误包装成用户能看懂的一句话。
func installFailureMessage(err error) string {
	if errors.Is(err, errCancelled) {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "未知原因"
	}
	return "安装失败: " + msg
}
