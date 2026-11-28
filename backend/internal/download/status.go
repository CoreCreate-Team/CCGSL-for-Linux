package download

// TaskStatus 是任务 JSON 和记录文件使用的字符串状态。保留既有字面量兼容性。
type TaskStatus = string

const (
	// StatusQueued 已入队,worker 还没开始写盘。
	StatusQueued TaskStatus = "queued"
	// StatusDownloading 正在下载(单连接或分段,见 Download.downloadThreads)。
	StatusDownloading TaskStatus = "downloading"
	// StatusPaused 已暂停:闸门(gates)未放行,连接已释放。
	StatusPaused TaskStatus = "paused"
	// StatusDone 成功完成(终态)。
	StatusDone TaskStatus = "done"
	// StatusFailed 失败(终态):Error 字段给出可读原因。
	StatusFailed TaskStatus = "failed"
	// StatusCancelled 被取消(终态):取消运行中的任务,或直接移除未完成任务。
	StatusCancelled TaskStatus = "cancelled"
)

// AllStatuses 列出全部合法状态(供测试枚举与文档使用;顺序与状态机的推进顺序一致)。
var AllStatuses = []TaskStatus{
	StatusQueued, StatusDownloading, StatusPaused, StatusDone, StatusFailed, StatusCancelled,
}

// IsTerminalStatus 判断是否终态:终态不再变化,也不可暂停/取消。
func IsTerminalStatus(s TaskStatus) bool {
	return s == StatusDone || s == StatusFailed || s == StatusCancelled
}
