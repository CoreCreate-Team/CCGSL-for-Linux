package api

// 本文件是「API 层长任务」的通用后台任务注册表(基岩版 BDS 下载、服务器备份/恢复、
// 模组安装、SteamCMD 安装等):登记一条状态机,由 tasks.go 投影进任务中心(/api/tasks),
// 并统一提供取消(POST /api/tasks/{id}/cancel)与清除记录(POST /api/tasks/{id}/clear)。
//
// 与 java_install.go 的状态机是同一套语义(running/done/failed/cancelled),区别是
// 这里是「多个任务并存」的注册表:任务 ID 语义固定(如 bedrock-download),同一 ID
// 同时只允许一个任务在跑;备份/恢复/模组安装按服务器区分 ID(backup-<server>),可以并行。
//
// 终态记录保留在内存(上限 maxTaskHistory 条),用户可在任务中心「清除记录」,
// 与 Java 安装一致:进程重启即清空。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// errTaskCancelled 表示后台任务被用户取消(worker 用它区分取消与真实错误)。
var errTaskCancelled = errors.New("task cancelled")

// errTaskBusy 表示同 ID 的任务正在运行(并发请求直接拒绝)。
var errTaskBusy = errors.New("已有同名任务正在运行")

// maxTaskHistory 是注册表保留的终态任务条数上限(超出时淘汰最早的终态任务)。
const maxTaskHistory = 40

type asyncTask struct {
	id     string
	kind   string
	title  string
	server string

	mu       sync.Mutex
	status   string // running / done / failed / cancelled
	progress float64
	detail   string
	errMsg   string
	started  time.Time
	finished time.Time
	cancel   context.CancelFunc
	// nonCancellable is set at an operation's commit boundary under the same
	// mutex used to accept cancellation, so an accepted cancel wins before commit.
	nonCancellable bool
	// cancelNote is an operation-specific explanation appended to cancellation.
	cancelNote string
	// done 在任务进入终态后关闭:调用方要「保持同步语义」时可以 wait() 等它。
	done chan struct{}
}

type taskBus struct {
	mu    sync.Mutex
	order []string
	items map[string]*asyncTask
}

func newTaskBus() *taskBus {
	return &taskBus{items: map[string]*asyncTask{}}
}

// ---- worker 侧 API(与 javaInstallState 的 phase/finish 对齐)----

// setDetail 更新阶段文案(不改进度)。
func (t *asyncTask) setDetail(msg string) {
	t.mu.Lock()
	if t.status == "running" {
		t.detail = msg
	}
	t.mu.Unlock()
}

// setProgress 更新进度(v<0 表示不确定态)。
func (t *asyncTask) setProgress(v float64) {
	t.mu.Lock()
	if t.status == "running" {
		if v < 0 {
			v = -1
		}
		t.progress = v
	}
	t.mu.Unlock()
}

// setCancelNote 记录取消后的后果提示(finish 时拼在「已取消」后面)。
func (t *asyncTask) setCancelNote(note string) {
	t.mu.Lock()
	t.cancelNote = note
	t.mu.Unlock()
}

// beginNonCancellablePhase atomically closes user cancellation after checking
// whether it was already accepted. A worker must still check ctx immediately
// after the progress callback before it starts changing the destination.
func (t *asyncTask) beginNonCancellablePhase(ctx context.Context) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	t.nonCancellable = true
	return true
}

// setBytes 按字节数更新进度与文案;total<=0 时只显示已下载字节并保持不确定态。
func (t *asyncTask) setBytes(msg string, received, total int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.status != "running" {
		return
	}
	if total > 0 {
		pct := float64(received) * 100 / float64(total)
		if pct > 100 {
			pct = 100
		}
		t.progress = pct
		t.detail = fmt.Sprintf("%s %s / %s", msg, humanMB(received), humanMB(total))
		return
	}
	t.progress = -1
	t.detail = fmt.Sprintf("%s %s", msg, humanMB(received))
}

// ---- 注册表 ----

// start 登记并启动一个后台任务;同 ID 已在运行时返回 errTaskBusy。
// fn 收到可取消的 ctx 与任务句柄,返回 (结束文案, 错误):err==nil 记为 done,
// errTaskCancelled(ctx 被取消)记为 cancelled,其余记为 failed。
func (h *Handler) startAsyncTask(id, kind, title, server, detail string,
	fn func(ctx context.Context, t *asyncTask) (string, error)) (*asyncTask, error) {
	if server == "" || h.svc == nil {
		return h.startAsyncTaskReserved(id, kind, title, server, detail, fn)
	}
	_, release, err := h.svc.AcquireDirectoryPathOperation(h.svc.Dir(server), title)
	if err != nil {
		return nil, err
	}
	t, err := h.startAsyncTaskReserved(id, kind, title, server, detail,
		func(ctx context.Context, task *asyncTask) (string, error) {
			defer release()
			return fn(ctx, task)
		})
	if err != nil {
		release()
	}
	return t, err
}

// startAsyncTaskReserved registers a task whose caller already owns its
// directory reservation, such as the exclusive local restore transaction.
func (h *Handler) startAsyncTaskReserved(id, kind, title, server, detail string,
	fn func(ctx context.Context, t *asyncTask) (string, error)) (*asyncTask, error) {

	b := h.tasks
	b.mu.Lock()
	if old, ok := b.items[id]; ok {
		old.mu.Lock()
		running := old.status == "running"
		old.mu.Unlock()
		if running {
			b.mu.Unlock()
			return nil, errTaskBusy
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &asyncTask{
		id: id, kind: kind, title: title, server: server,
		status: "running", progress: -1, detail: detail,
		started: time.Now(), cancel: cancel, done: make(chan struct{}),
	}
	if _, ok := b.items[id]; !ok {
		b.order = append(b.order, id)
	}
	b.items[id] = t
	b.evictLocked()
	b.mu.Unlock()

	go func() {
		msg, err := fn(ctx, t)
		cancel()
		t.finish(msg, err)
		close(t.done)
	}()
	return t, nil
}

// wait 阻塞到任务进入终态(供「必须保持同步返回语义」的老接口使用)。
func (t *asyncTask) wait() { <-t.done }

// runID distinguishes consecutive executions that reuse the same task key.
func (t *asyncTask) runID() string {
	return t.started.Format(time.RFC3339Nano)
}

// finish 结束任务并释放占位(由 startAsyncTask 的 goroutine 调用一次)。
func (t *asyncTask) finish(msg string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.finished = time.Now()
	t.cancel = nil
	switch {
	case err == nil:
		t.status, t.progress, t.errMsg = "done", 100, ""
		if msg != "" {
			t.detail = msg
		}
	case errors.Is(err, errTaskCancelled), errors.Is(err, context.Canceled):
		t.status, t.progress, t.errMsg = "cancelled", -1, ""
		t.detail = "已取消"
		if t.cancelNote != "" {
			t.detail += "(" + t.cancelNote + ")"
		}
	default:
		t.status, t.progress, t.errMsg = "failed", -1, err.Error()
		t.detail = "失败: " + err.Error()
	}
}

// evictLocked 在终态任务过多时淘汰最早的一批(b.mu 已加锁)。
func (b *taskBus) evictLocked() {
	if len(b.order) <= maxTaskHistory {
		return
	}
	kept := make([]string, 0, len(b.order))
	var removed []string
	for _, id := range b.order {
		t, ok := b.items[id]
		if !ok {
			continue
		}
		t.mu.Lock()
		terminal := t.status != "running"
		t.mu.Unlock()
		if terminal && len(b.order)-len(removed) > maxTaskHistory {
			removed = append(removed, id)
			continue
		}
		kept = append(kept, id)
	}
	if len(removed) == 0 {
		return
	}
	for _, id := range removed {
		delete(b.items, id)
	}
	b.order = kept
}

// get 取任务句柄(不存在返回 nil)。
func (b *taskBus) get(id string) *asyncTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.items[id]
}

// snapshot 读取任务状态(返回值全部是副本,可在锁外使用)。
func (t *asyncTask) snapshot() (status string, progress float64, detail, errMsg string,
	started, finished time.Time, cancellable bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status, t.progress, t.detail, t.errMsg, t.started, t.finished, t.cancel != nil && !t.nonCancellable
}

// cancel 取消一个运行中的任务,返回是否确实发出取消。
func (b *taskBus) cancel(id string) bool {
	t := b.get(id)
	if t == nil {
		return false
	}
	t.mu.Lock()
	c := t.cancel
	if c == nil || t.nonCancellable {
		t.mu.Unlock()
		return false
	}
	t.detail = "正在取消…"
	// Invoke the context cancellation while holding the commit-boundary mutex.
	// Taking only a copy under the lock would let commit start before ctx is set.
	c()
	t.mu.Unlock()
	return true
}

// clear 清除一条终态任务的记录,返回是否清掉(运行中的任务不清)。
func (b *taskBus) clear(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.items[id]
	if !ok {
		return false
	}
	t.mu.Lock()
	running := t.status == "running"
	t.mu.Unlock()
	if running {
		return false
	}
	delete(b.items, id)
	kept := b.order[:0]
	for _, v := range b.order {
		if v != id {
			kept = append(kept, v)
		}
	}
	b.order = kept
	return true
}

// taskView 把一条任务投影成任务中心视图(带取消/清除入口,前端据此显示按钮)。
func (b *taskBus) taskView(t *asyncTask) TaskView {
	status, progress, detail, errMsg, started, finished, cancellable := t.snapshot()
	if detail == "" && errMsg != "" {
		detail = errMsg
	}
	v := TaskView{
		ID: t.id, RunID: t.runID(), Kind: t.kind, Title: t.title, Server: t.server,
		Progress: progress, Status: mapGenericStatus(status), Detail: detail,
		Created: started.Unix(), Cancel: cancellable,
	}
	if !finished.IsZero() {
		v.Finished = finished.Unix()
		v.ClearURL = "/api/tasks/" + url.PathEscape(t.id) + "/clear"
	}
	if cancellable {
		v.CancelURL = "/api/tasks/" + url.PathEscape(t.id) + "/cancel"
	}
	return v
}

// views 返回全部任务的视图(按开始时间倒序,新的在前)。
func (b *taskBus) views() []TaskView {
	b.mu.Lock()
	list := make([]*asyncTask, 0, len(b.order))
	for _, id := range b.order {
		if t, ok := b.items[id]; ok {
			list = append(list, t)
		}
	}
	b.mu.Unlock()
	out := make([]TaskView, 0, len(list))
	for _, t := range list {
		out = append(out, b.taskView(t))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created > out[j].Created })
	return out
}

// view 取单条任务的视图(不存在或已清除时 ok=false)。
func (b *taskBus) view(id string) (TaskView, bool) {
	t := b.get(id)
	if t == nil {
		return TaskView{}, false
	}
	return b.taskView(t), true
}

// ---- HTTP ----

// taskCancel 取消注册表里的后台任务(任务中心「取消任务」按任务的 cancel_url 调用)。
func (h *Handler) taskCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !h.tasks.cancel(id) {
		if task := h.tasks.get(id); task != nil {
			task.mu.Lock()
			committing := task.status == "running" && task.nonCancellable
			task.mu.Unlock()
			if committing {
				writeErr(w, http.StatusConflict, "正在提交恢复，无法取消；请等待任务结束")
				return
			}
		}
		writeErr(w, 400, "没有正在运行的任务: "+id)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "cancelling": true, "task_id": id})
}

// taskClear 清除注册表里的一条终态任务记录(任务中心「清除记录」)。
func (h *Handler) taskClear(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !h.tasks.clear(id) {
		writeErr(w, 400, "任务不存在或仍在运行: "+id)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "task_id": id})
}

// taskKey 生成按服务器区分的任务 ID(服务器名已由后端校验,这里再兜一层空格)。
func taskKey(prefix, server string) string {
	s := strings.TrimSpace(server)
	if s == "" {
		return prefix
	}
	return prefix + "-" + s
}
