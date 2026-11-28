package api

// 本文件是 mcp 包「消费者侧接口」在 api 侧的实现:把 MCP 工具里的长耗时操作
// (AI 发起的备份、建基岩版服)接到任务注册表上。
//
// 依赖方向:mcp 只声明接口(mcp/task.go),实现在这里,由 main.go 回填注入 ——
// 这样 mcp 不 import api,不会出现 api → ai → mcp → api 的环。

import (
	"context"
	"errors"
	"fmt"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mcp"
)

// 编译期断言:Handler 必须始终满足 mcp 侧的任务注册表接口(main.go 注入它)。
var _ mcp.TaskRunner = (*Handler)(nil)

// RunTask 实现 mcp.TaskRunner:登记一条后台任务(任务中心可见、可取消),
// 并且**等它进入终态**才返回 —— 调用方(MCP 工具)因此保持「同步给出结果」的老语义,
// 而用户在任务中心能实时看到进度、能取消。
//
// 返回任务结束文案与错误;同 ID 任务已在运行时返回包装过的 mcp.ErrTaskBusy,
// 调用方用 errors.Is 判定即可(不要把内部文案写死进判断)。
func (h *Handler) RunTask(id, kind, title, server, detail string,
	fn func(ctx context.Context, p mcp.TaskProgress) (string, error)) (string, error) {

	var (
		msg string
		err error
	)
	t, serr := h.startAsyncTask(id, kind, title, server, detail,
		func(ctx context.Context, t *asyncTask) (string, error) {
			msg, err = fn(ctx, taskProgress{t})
			// 任务中心点了取消(ctx 已取消)时统一记账为「已取消」,不要把
			// context canceled 写成「失败: context canceled」。
			if err != nil && ctx.Err() != nil {
				return "", errTaskCancelled
			}
			return msg, err
		})
	if serr != nil {
		if errors.Is(serr, errTaskBusy) {
			return "", fmt.Errorf("%w: %s", mcp.ErrTaskBusy, id)
		}
		return "", serr
	}
	t.wait()
	return msg, err
}

// taskProgress 把任务句柄适配成 mcp 侧的进度上报口。
type taskProgress struct{ t *asyncTask }

func (p taskProgress) Detail(msg string)                       { p.t.setDetail(msg) }
func (p taskProgress) Progress(pct float64)                    { p.t.setProgress(pct) }
func (p taskProgress) Bytes(msg string, received, total int64) { p.t.setBytes(msg, received, total) }
