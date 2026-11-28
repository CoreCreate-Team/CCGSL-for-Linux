package cloudsave

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 云存档**下载**客户端(桌面端 core/CCGSLCloudUploadPhases.cpp:119-820 的 Go 移植)。
//
// # 状态机(与桌面端同一套语义)
//
//	正式文件      <dest>
//	续传半成品    <dest>.partial  ← 它的**已有字节数就是续传起点**(发 Range: bytes=N-)
//
//	一次尝试(downloadOnce):
//	  206 + Content-Range ⇒ 从 first 处续写(first 必须 == 我们报的 N,否则当"Range 被忽略")
//	  200                ⇒ 服务端忽略了 Range:半成品前缀**不可信**,丢掉重下(不是续)
//	  416                ⇒ `Content-Range: bytes */<总长>` 是唯一权威:重算 offset
//	                       (总长变了 ⇒ 目标对象换了 ⇒ 从 0 重下;总长 == 已有字节 ⇒ 已经齐了)
//	  429                ⇒ 可重试但**必须退避**(Retry-After 为准;`download_daily_limit`
//	                       是**不可重试**的每日额度,文案里带 limit/used/remaining/resetAt)
//	  401/403            ⇒ 不可重试(unauthorized)
//	  409 ambiguous_part ⇒ 不可重试:多分卷备份**整份下载会被服务端拒**,只能逐卷
//	  5113 / download_traffic_exceeded ⇒ 不可重试(123pan 遗留,本轮不自动重试)
//
//	落盘校验:先比 sizeBytes,再流式算 sha256。**校验不过 ⇒ 删掉半成品**(别让它污染下次续传)。
//	只有校验通过才 <dest>.partial → <dest>(正式文件只在"校验通过"之后才存在)。
//
// # 域归属(写在调用点,不许用 URL 前缀猜)
//
//	元数据(详情 / 清单 / 大小 / sha)  ⇒ **account 域**(coreyun.FetchBackupDetail)
//	字节(GET …/content)              ⇒ **transfer 域**(本文件的 TransferBase)
//
// # 反缓存
//
// 自家 API 的下载 GET 一律带 no-store/Pragma + `_ts=<epoch_ms>`(B2 §9 #19):
// 桌面端第 9 次构建的事故是"同一 URL 的第二次下载被本机 HTTP 缓存直接作答",
// 客户端把上次的旧字节当成本次结果落盘 ⇒ 恢复"成功"却写出一堆旧文件。

// 下载相关的文案(与桌面端逐字对齐;中文,用户可见)。
const (
	// ErrDownloadUserCancelled 与上传侧同字面量(单一来源:桌面端固定串 "用户取消")。
	ErrDownloadUserCancelled = ErrUserCancelled
	// ErrDownloadQuotaCode 是服务端的每日下载额度错误码。
	ErrDownloadQuotaCode = "download_daily_limit"
	// ErrDownloadAmbiguousPartCode 是多分卷整份下载的拒绝码。
	ErrDownloadAmbiguousPartCode = "ambiguous_part"
	// ErrDownloadTrafficPrefix 是 123pan 下载流量超限的文案前缀。
	ErrDownloadTrafficPrefix = "download_traffic_exceeded:"
	// ErrDownloadTrafficText 与桌面端逐字一致(B2 §6.5)。
	ErrDownloadTrafficText = ErrDownloadTrafficPrefix +
		" 今日云端下载流量已用完(123pan 5113),需要更高权益;本轮不做自动重试。"
	// DownloadAttempts 是一次下载的尝试上限(桌面端 downloadBackupFile/downloadBackupPart
	// 的循环上界就是 4;上传侧 kChunkRetries=3,下载侧比它多一次 —— 两者都保留原值)。
	DownloadAttempts = 4
	// ErrDownloadNotLoggedIn / ErrDownloadNoBaseURL 是两条短路原因(与桌面端同字面量)。
	ErrDownloadNotLoggedIn = "not logged in"
	ErrDownloadNoBaseURL   = "cloud base url not configured"
)

// DailyQuotaView 是 429 download_daily_limit 响应里的额度四元组(B2 §6.5)。
//
// 计数单位 = (userID, backupID, 业务日);**HEAD 请求同样吃一次**计数。
type DailyQuotaView struct {
	Limit     int    `json:"limit"`
	Used      int    `json:"used"`
	Remaining int    `json:"remaining"`
	ResetAt   string `json:"resetAt"`
}

// DailyQuotaText 是每日下载额度耗尽的用户可见文案(单一来源;不含凭据)。
func DailyQuotaText(q *DailyQuotaView) string {
	if q == nil {
		return ErrDownloadQuotaCode + ": 今日云端下载额度已用完;请等额度重置后再恢复。"
	}
	s := fmt.Sprintf("%s: 今日云端下载额度已用完(已用 %d/%d,剩余 %d)。",
		ErrDownloadQuotaCode, q.Used, q.Limit, q.Remaining)
	if q.ResetAt != "" {
		s += "额度重置时间:" + q.ResetAt + "。"
	}
	return s
}

// AmbiguousPartText 是多分卷整份下载被拒的用户可见文案(不可重试)。
func AmbiguousPartText() string {
	return ErrDownloadAmbiguousPartCode +
		": 这是多分卷备份,服务端拒绝整份下载;只能按分卷逐卷下载(恢复流程本来就会逐卷下)。"
}

// DownloadRateLimitText 是下载侧 429 的用户可见文案(与上传侧的 RateLimitText 同形,
// 但动作提示指向「重试恢复」而不是「继续上传」)。
func DownloadRateLimitText(retryAfterSec, waitedMs int, gaveUp bool) string {
	s := "rate_limited: 服务端请求过于频繁(429)"
	if retryAfterSec > 0 {
		s += fmt.Sprintf(",服务端建议等待 %d 秒", retryAfterSec)
	}
	if waitedMs > 0 {
		s += fmt.Sprintf(";本客户端已等待 %d 秒后重试", waitedMs/1000)
	}
	if gaveUp {
		if retryAfterSec > RetryAfterSleepCapSec {
			s += fmt.Sprintf(";这个等待时间过长(超过本客户端单次可等待的 %d 秒上限),已停止自动重试"+
				" —— 请稍后重新点「恢复」。", RetryAfterSleepCapSec)
		} else {
			s += ";重试后仍被限流,已停止自动重试 —— 请稍后重新点「恢复」。"
		}
		return s
	}
	return s + ";正在等待后重试。"
}

// DownloadTarget 是一卷的下载目标。
type DownloadTarget struct {
	// Index = 0 ⇒ `GET /api/v1/backups/{id}/content`(单卷退化);
	// Index > 0 ⇒ `GET /api/v1/backups/{id}/parts/{index}/content`(卷号**从 1 开始**)。
	Index int
	// PartTotal > 0 时进度串带 `part=<i>/<N>`(UI 解析器只认这一种形状)。
	PartTotal int
	// SizeBytes / SHA256 是服务端(account 域)给的**权威**期望值。
	// 校验以它们为准;期望 sha 为空 ⇒ 只比大小(桌面端同口径)。
	SizeBytes int64
	SHA256    string
}

// DownloadOptions 是一次下载的全部输入(全部显式,便于自测注入)。
type DownloadOptions struct {
	// TransferBase 是**传输域**基址(调用点写明归属:字节读走 transfer)。
	TransferBase string
	// Token 只在同一进程内传递;绝不写日志/响应。
	Token string
	// ID 是备份 id(必须过 cloudSafeId 白名单)。
	ID string
	// Dest 是**最终** zip 路径(半成品是它 + ".partial")。
	Dest   string
	Target DownloadTarget

	// Progress 是进度回调(phase ∈ download|retry|hash|done)。
	Progress ProgressFunc
	// Sleep 注入退避等待(零值 = sleepInterruptible)。
	Sleep func(ctx context.Context, d time.Duration) error
	// HTTPClient 注入(零值 = 本包自带的流式客户端)。
	HTTPClient *http.Client
	// MaxAttempts 尝试上限(零值 = DownloadAttempts)。
	MaxAttempts int
	// RetryAfterCap 是 Retry-After 的等待上限(超过就不睡,直接把秒数写进文案)。
	RetryAfterCap time.Duration
	// Now 注入时钟(反缓存 `_ts`)。
	Now func() time.Time
}

// DownloadResult 是一次下载的结果(与 UploadResult 同风格:失败不返回裸 error)。
type DownloadResult struct {
	OK   bool
	Path string
	// Bytes 是最终落盘字节数(校验通过时 == Target.SizeBytes)。
	Bytes int64
	// Resumed 表示这次**用上了**已有的 .partial 前缀。
	Resumed     bool
	ResumedFrom int64
	Attempts    int
	// RangeIgnored 表示服务端忽略过 Range(回 200)或回过 416 ⇒ 半成品被丢弃重下。
	RangeIgnored bool
	// QuotaLimited 表示撞上每日下载额度(不可重试)。
	QuotaLimited bool
	Quota        *DailyQuotaView
	// AmbiguousPart 表示多分卷整份下载被拒(不可重试)。
	AmbiguousPart bool
	// TrafficExceeded 表示 123pan 5113 类流量超限(不可重试)。
	TrafficExceeded bool
	// Unauthorized 表示 401/403(不可重试)。
	Unauthorized bool
	// Status 是最后一次响应的 HTTP 状态(0 = 没拿到响应)。
	Status int
	Error  string
}

// Err 把结果折成 error(方便调用方 return)。
func (r DownloadResult) Err() error {
	if r.OK {
		return nil
	}
	if r.Error == "" {
		return errors.New("download failed")
	}
	return errors.New(r.Error)
}

// DownloadVolume 下载**一卷**(或单卷退化时的整份),带 Range 续传 + 落盘 sha256 校验。
//
// 返回值的 Error 是**面向用户的中文原因**;调用方用它做失败文案。
func DownloadVolume(ctx context.Context, opts DownloadOptions) DownloadResult {
	var res DownloadResult
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(opts.Token) == "" {
		res.Error = ErrDownloadNotLoggedIn
		return res
	}
	if strings.TrimSpace(opts.TransferBase) == "" {
		res.Error = ErrDownloadNoBaseURL
		return res
	}
	if !validCloudSafeID(opts.ID) {
		res.Error = "invalid backup id"
		return res
	}
	if opts.Target.Index < 0 {
		res.Error = "invalid part download args"
		return res
	}
	wantSize := opts.Target.SizeBytes
	if wantSize <= 0 {
		res.Error = "server reported empty backup"
		return res
	}
	wantSHA := strings.ToLower(strings.TrimSpace(opts.Target.SHA256))

	partPath := opts.Dest + ".partial"
	if err := os.MkdirAll(filepath.Dir(opts.Dest), 0o755); err != nil {
		res.Error = "cannot create download dir: " + err.Error()
		return res
	}
	reportProgress(opts.Progress, "download", percentOf(0, wantSize),
		partDetail(0, wantSize, opts.Target.Index, opts.Target.PartTotal, ""))

	// ① 已经是一份完整的落盘文件(大小 + sha 都对)⇒ 直接用,不重复下载。
	if size := fileSize(opts.Dest); size == wantSize && wantSHA != "" && fileSHA256(opts.Dest) == wantSHA {
		reportProgress(opts.Progress, "done", 100,
			partDetail(wantSize, wantSize, opts.Target.Index, opts.Target.PartTotal, ""))
		return DownloadResult{OK: true, Path: opts.Dest, Bytes: wantSize}
	}
	// ② 不完整/校验不过的旧正式文件:删掉重来(正式文件只在"校验通过"之后才存在)。
	_ = os.Remove(opts.Dest)

	have := fileSize(partPath)
	if have >= wantSize {
		_ = os.Remove(partPath)
		have = 0
	}
	if have < 0 {
		have = 0
	}

	attempts := opts.MaxAttempts
	if attempts <= 0 {
		attempts = DownloadAttempts
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = sleepInterruptible
	}
	cap := opts.RetryAfterCap
	if cap <= 0 {
		cap = RetryAfterSleepCapSec * time.Second
	}

	var lastErr string
	done := false
	waitedMS := 0
	for attempt := 0; attempt < attempts && !done; attempt++ {
		res.Attempts = attempt + 1
		if ctx.Err() != nil {
			res.Error = ErrDownloadUserCancelled
			return res
		}
		once := downloadOnce(ctx, opts, partPath, have, wantSize)
		res.Status = once.status
		if once.quota != nil {
			res.Quota = once.quota
		}
		// `Content-Range` / 416 报的总长是**服务端权威**(B2 §12 #3:服务端的对象是唯一权威)
		// ⇒ 一旦它说了,就以它为准(对象被重打包过时,本地元数据的大小可能已经过期;
		// sha 校验仍是最终契约 —— 大小对不上就不许落正式文件)。
		if once.wantSize > 0 && once.wantSize != wantSize {
			wantSize = once.wantSize
		}
		switch {
		case once.quotaLimited:
			res.QuotaLimited = true
			res.Error = once.err
			return res
		case once.ambiguousPart:
			res.AmbiguousPart = true
			res.Error = once.err
			return res
		case once.trafficExceeded:
			res.TrafficExceeded = true
			res.Error = once.err
			return res
		case once.unauthorized:
			res.Unauthorized = true
			res.Error = once.err
			return res
		}
		if once.ok {
			done = true
			if attempt == 0 && have > 0 {
				res.Resumed = true
				res.ResumedFrom = have
			}
			continue
		}
		if once.resumeRejected {
			// 半成品前缀不可信:丢掉重下(下一轮从 0 开始)。
			_ = os.Remove(partPath)
			have = 0
			res.RangeIgnored = true
			lastErr = once.err
			continue
		}
		if once.terminal {
			// 服务端的答复是确定性的(对象不存在 / 这一卷还没就绪 / 参数不合法)⇒
			// 重试同一个请求只会得到同一个答复(与上传侧的收窄口径一致)。
			res.Error = once.err
			return res
		}
		lastErr = once.err
		wait, giveUp := downloadRetryWait(attempt, once.retryAfterSec, cap)
		if giveUp || attempt+1 >= attempts {
			if once.retryAfterSec > 0 {
				res.Error = DownloadRateLimitText(once.retryAfterSec, waitedMS, true)
			} else {
				res.Error = once.err
			}
			return res
		}
		reportProgress(opts.Progress, "retry", percentOf(have, wantSize),
			partDetail(have, wantSize, opts.Target.Index, opts.Target.PartTotal,
				"retry "+strconv.Itoa(attempt+1)))
		if err := sleep(ctx, wait); err != nil {
			res.Error = ErrDownloadUserCancelled
			return res
		}
		waitedMS += int(wait.Milliseconds())
		have = fileSize(partPath)
	}
	if !done {
		if lastErr == "" {
			lastErr = "download failed"
		}
		res.Error = lastErr
		return res
	}

	// 落盘校验:先比大小,再流式算 sha256(**校验不过 ⇒ 删掉半成品**)。
	finalSize := fileSize(partPath)
	if finalSize != wantSize {
		res.Error = fmt.Sprintf("size mismatch: got %d want %d", finalSize, wantSize)
		return res
	}
	if wantSHA != "" {
		reportProgress(opts.Progress, "hash", 100, "verifying sha256")
		if actual := fileSHA256(partPath); actual == "" || actual != wantSHA {
			res.Error = "sha256 mismatch"
			_ = os.Remove(partPath) // 坏包不许污染下次续传
			return res
		}
	}
	_ = os.Remove(opts.Dest)
	if err := os.Rename(partPath, opts.Dest); err != nil {
		res.Error = "rename failed: " + err.Error()
		return res
	}
	res.OK = true
	res.Path = opts.Dest
	res.Bytes = wantSize
	reportProgress(opts.Progress, "done", 100,
		partDetail(wantSize, wantSize, opts.Target.Index, opts.Target.PartTotal, ""))
	return res
}

// downloadRetryWait 算一次可重试失败的等待:服务端给了 Retry-After 就**完全以它为准**
// (不叠抖动),超过上限 ⇒ 不睡、直接 giveUp 并把秒数交给文案(B2 §6.4)。
func downloadRetryWait(attempt, retryAfterSec int, cap time.Duration) (time.Duration, bool) {
	if retryAfterSec > 0 {
		d := time.Duration(retryAfterSec) * time.Second
		if d > cap {
			return 0, true
		}
		return d, false
	}
	return chunkBackoff(attempt), false
}

// oneDownload 是单次 Range 尝试的结果(不重试、不校验)。
type oneDownload struct {
	ok              bool
	resumeRejected  bool // 服务端忽略了 Range(回 200)或回 416
	wantSize        int64
	quotaLimited    bool
	quota           *DailyQuotaView
	ambiguousPart   bool
	trafficExceeded bool
	unauthorized    bool
	// terminal ⇒ 这一次失败**重试同一个请求不会有不同结果**(服务端源码里的确定性拒绝)。
	// 修复前下载侧对**任何**错误都重试到 4 次(含 400/404/409)。
	terminal      bool
	retryAfterSec int
	status        int
	err           string
}

// downloadOnce 发一次 GET(带 Range)并把响应体**流式**追加到 partPath。
func downloadOnce(ctx context.Context, opts DownloadOptions, partPath string, have, wantSize int64) oneDownload {
	r := oneDownload{wantSize: wantSize}
	reqURL, err := downloadURL(opts.TransferBase, opts.ID, opts.Target.Index, opts.Now)
	if err != nil {
		r.err = "服务端地址不合法: " + err.Error()
		return r
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		r.err = "构造下载请求失败: " + err.Error()
		return r
	}
	// 反缓存(机制级 + 显式头互为兜底;`_ts` 在 URL 上)。
	req.Header.Set("Cache-Control", "no-store, no-cache")
	req.Header.Set("Pragma", "no-cache")
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+opts.Token)
	if have > 0 {
		// ⚠ Range 丢了更坏:服务端会退成整份 200,而我们的写指针仍在续传偏移上
		// ⇒ **静默写出损坏的 zip**(桌面端同一条纪律)。
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = downloadHTTPClient()
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			r.err = ErrDownloadUserCancelled
			return r
		}
		r.err = "连接失败: " + err.Error()
		return r
	}
	defer func() { _ = resp.Body.Close() }()
	r.status = resp.StatusCode
	r.retryAfterSec = parseRetryAfterHeader(resp.Header.Get("Retry-After"))

	switch {
	case resp.StatusCode == http.StatusPartialContent:
		first, _, total, ok := parseContentRangeHeader(resp.Header.Get("Content-Range"))
		if !ok || first != have {
			// 206 但 Content-Range 对不上我们的续传偏移 ⇒ 按"Range 被忽略"处理。
			r.resumeRejected = true
			r.err = "server ignored Range"
			return r
		}
		if total > 0 {
			r.wantSize = total
		}
	case resp.StatusCode == http.StatusOK:
		if have > 0 {
			// 服务端忽略了 Range:半成品前缀不可信。
			r.resumeRejected = true
			r.err = "server ignored Range"
			return r
		}
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		// 416 带 `Content-Range: bytes */<总长>` ⇒ 服务端是权威,重算 offset。
		r.resumeRejected = true
		body := readSmallBody(resp, 4<<10)
		if _, _, total, ok := parseUnsatisfiedRange(resp.Header.Get("Content-Range")); ok && total > 0 {
			r.wantSize = total
			if have == total {
				r.resumeRejected = false
				r.ok = true // 已经有一份完整前缀(代码质量:*不* 删半成品)⇒ 交给上层做 sha 校验
				return r
			}
		}
		if looksLikeTrafficExceeded(resp.StatusCode, body) {
			r.resumeRejected = false
			r.trafficExceeded = true
			r.err = ErrDownloadTrafficText
			return r
		}
		r.err = "range not satisfiable"
		return r
	default:
		body := readSmallBody(resp, 64<<10)
		code, message := downloadEnvelope(body)
		switch code {
		case ErrDownloadQuotaCode:
			r.quotaLimited = true
			r.quota = parseDailyQuota(body)
			r.err = DailyQuotaText(r.quota)
			return r
		case ErrDownloadAmbiguousPartCode:
			r.ambiguousPart = true
			r.err = AmbiguousPartText()
			return r
		}
		if looksLikeTrafficExceeded(resp.StatusCode, body) {
			r.trafficExceeded = true
			r.err = ErrDownloadTrafficText
			return r
		}
		// 服务端在下载这条路上会用的**确定性**码(server service.go:2820-2847 与
		// :1925-1932 的 `owned()`):说清是"对象没了/这一卷还没就绪/这份备份不存在",
		// 而不是退回一句 `HTTP 404` 并把它重试 4 次。
		if txt, terminal := DownloadErrorText(resp.StatusCode, code, message); txt != "" {
			r.terminal = terminal
			r.err = txt
			return r
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			r.unauthorized = true
			r.err = "unauthorized HTTP " + strconv.Itoa(resp.StatusCode)
			return r
		case http.StatusTooManyRequests:
			r.err = DownloadRateLimitText(r.retryAfterSec, 0, false)
			return r
		}
		// 其余 4xx 一律**终态**(400 参数/404 不存在/409 状态/416 已单独处理):
		// 同一个请求再发一次不会改变服务端的答复。
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			r.terminal = true
		}
		r.err = "HTTP " + strconv.Itoa(resp.StatusCode)
		if code != "" {
			r.err += " [" + code + "]"
		}
		if message != "" {
			r.err += ":" + message
		}
		return r
	}

	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		r.err = "cannot open partial file: " + err.Error()
		return r
	}
	n, copyErr := copyWithProgress(f, resp.Body, have, wantSize, func(done int64) {
		reportProgress(opts.Progress, "download", percentOf(done, wantSize),
			partDetail(done, wantSize, opts.Target.Index, opts.Target.PartTotal, ""))
	})
	closeErr := f.Close()
	if copyErr != nil {
		if ctx.Err() != nil {
			r.err = ErrDownloadUserCancelled
			return r
		}
		// 已经落盘的前缀**保留**(下轮续传);这一轮算可重试失败。
		r.err = "读取响应失败: " + copyErr.Error()
		return r
	}
	if closeErr != nil {
		r.err = "写入下载文件失败: " + closeErr.Error()
		return r
	}
	_ = n
	r.ok = true
	return r
}

// copyWithProgress 是带节流进度回调的复制(256 KiB / 200ms 两级节流;桌面端同口径)。
func copyWithProgress(dst io.Writer, src io.Reader, already, total int64, progress func(done int64)) (int64, error) {
	buf := make([]byte, 256<<10)
	done := already
	lastReport := time.Now()
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return done - already, werr
			}
			done += int64(n)
			if time.Since(lastReport) >= 200*time.Millisecond {
				lastReport = time.Now()
				if progress != nil {
					progress(done)
				}
			}
		}
		if err == io.EOF {
			if progress != nil {
				progress(done)
			}
			return done - already, nil
		}
		if err != nil {
			return done - already, err
		}
	}
}

// downloadURL 拼下载 URL(**传输域** + /api/v1 + 可选 /parts/{i} + /content + `_ts`)。
func downloadURL(transferBase, id string, partIndex int, now func() time.Time) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(transferBase), "/")
	if base == "" {
		return "", errors.New(ErrDownloadNoBaseURL)
	}
	if _, err := url.Parse(base); err != nil {
		return "", err
	}
	path := "/api/v1/backups/" + url.PathEscape(id)
	if partIndex > 0 {
		path += "/parts/" + strconv.Itoa(partIndex)
	}
	path += "/content"
	ts := time.Now().UnixMilli()
	if now != nil {
		ts = now().UnixMilli()
	}
	return base + path + "?_ts=" + strconv.FormatInt(ts, 10), nil
}

// downloadHTTPClient 是本包的流式下载客户端。
//
// ⚠ 不使用 coreyun.Client.Do:那条路为了小 JSON 响应把整个响应体读进内存
// (上界 32 MiB),备份包会超过它。字节路径必须**流式**(B2 §13 #5:
// 桌面端用 ResponseHeadersRead,Go 端同语义)。
func downloadHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 0, // 单请求超时由 ctx 控制(大文件下载不能有整体墙钟)
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConns:          4,
			IdleConnTimeout:       30 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 120 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

// parseContentRangeHeader 解析 `bytes A-B/T`(**bytes 后是空格**)。
func parseContentRangeHeader(v string) (first, last, total int64, ok bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(v), "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	slash := strings.LastIndex(spec, "/")
	if slash < 0 {
		return 0, 0, 0, false
	}
	rangePart, totalPart := spec[:slash], spec[slash+1:]
	dash := strings.Index(rangePart, "-")
	if dash < 0 {
		return 0, 0, 0, false
	}
	f, err1 := strconv.ParseInt(strings.TrimSpace(rangePart[:dash]), 10, 64)
	l, err2 := strconv.ParseInt(strings.TrimSpace(rangePart[dash+1:]), 10, 64)
	if err1 != nil || err2 != nil || f < 0 || l < f {
		return 0, 0, 0, false
	}
	if totalPart == "*" {
		return f, l, 0, true
	}
	t, err3 := strconv.ParseInt(strings.TrimSpace(totalPart), 10, 64)
	if err3 != nil {
		return 0, 0, 0, false
	}
	return f, l, t, true
}

// parseUnsatisfiedRange 解析 416 的 `Content-Range: bytes */<总长>`。
func parseUnsatisfiedRange(v string) (first, last, total int64, ok bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(v), "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	spec = strings.TrimPrefix(spec, "*/")
	t, err := strconv.ParseInt(strings.TrimSpace(spec), 10, 64)
	if err != nil || t <= 0 {
		return 0, 0, 0, false
	}
	return 0, 0, t, true
}

// parseRetryAfterHeader 解析 Retry-After(秒;非数字或缺失 = 0)。
func parseRetryAfterHeader(v string) int {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// DownloadErrorText 把下载路径上的**服务端确定性错误码**翻成用户可见文案。
//
// 返回 (文案, 是否终态)。文案为空 ⇒ 调用方走通用分支。
//
// 逐个都有服务端依据(server internal/cloudsave/service.go:2820-2847):
//
//	storage_not_found (404) 该卷的平台对象找不到(service.go:2846-2847)⇒ 服务端数据面缺件,
//	                        重试无用,需要管理员(或重新上传这一份);
//	part_state        (409) 多卷备份里这一卷还没 ready,尚不能下载(service.go:2841-2842);
//	not_ready         (409) 退化单卷路径的同一件事,老码(service.go:2837-2839);
//	invalid_state     (409) 老端点同一族的码;
//	not_found         (404) 这份备份不存在/不是你的/正在删除(service.go:1925-1932);
//	storage_verify_failed / sha_mismatch (409) 内容校验失败(service.go:2220);
//	ambiguous_part    (409) 已在别处处理(多卷整份下载被拒)。
func DownloadErrorText(status int, code, message string) (string, bool) {
	switch code {
	case "storage_not_found":
		return "storage_not_found: 服务端在它的存储后端里**找不到这一卷的对象**" +
			"(HTTP 404)—— 这份备份的数据面缺件,重试同一个下载不会改变结果。" +
			"请刷新备份列表:若这份备份仍在,请重新上传一次(或联系服务端管理员核对存储)。", true
	case "part_state", "not_ready", "invalid_state":
		s := code + ": 这一卷**还没有就绪**(服务端状态机拒绝下载,HTTP " +
			strconv.Itoa(status) + ")"
		if message != "" {
			s += "(服务端:" + message + ")"
		}
		s += ";多分卷备份只能逐卷下载,而这一卷还没传完/还没 ready ⇒ " +
			"请先在「继续上传」里把这份备份传完,再点「恢复」。重试下载不会改变结果。"
		return s, true
	case "not_found":
		s := "HTTP " + strconv.Itoa(status) + " 未找到 [not_found]:这份备份在云端**不再存在**" +
			"—— 可能已被删除、正在删除,或不属于当前登录的账号。"
		if message != "" {
			s += "(服务端:" + message + ")"
		}
		s += "请刷新备份列表后重新选择要恢复的那一份。重试下载不会改变结果。"
		return s, true
	case "storage_verify_failed", "sha256_mismatch":
		return code + ": 服务端的内容校验失败(HTTP " + strconv.Itoa(status) + "):" +
			"云端这份数据与它自己的声明不一致 ⇒ 需要重新上传这一份备份才能恢复。", true
	}
	return "", false
}

// downloadEnvelope 从错误包络里取 (code, message)(兼容顶层与 `{"error":{…}}`)。
func downloadEnvelope(body []byte) (string, string) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return "", ""
	}
	if inner, ok := m["error"].(map[string]any); ok {
		code, _ := inner["code"].(string)
		message, _ := inner["message"].(string)
		if message == "" {
			message, _ = m["message"].(string)
		}
		return code, message
	}
	code, _ := m["code"].(string)
	message, _ := m["message"].(string)
	return code, message
}

// errorCodeOfBody 从错误包络里取 code(兼容顶层 code 与 `{"error":{...}}`)。
func errorCodeOfBody(body []byte) string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return ""
	}
	if s, ok := m["code"].(string); ok {
		return s
	}
	switch e := m["error"].(type) {
	case string:
		var inner map[string]any
		if json.Unmarshal([]byte(e), &inner) == nil {
			if s, ok := inner["code"].(string); ok {
				return s
			}
		}
	case map[string]any:
		if s, ok := e["code"].(string); ok {
			return s
		}
	}
	return ""
}

// parseDailyQuota 从 429 的响应体里读额度四元组。
//
// 服务端把 details **平铺**在 `error` 对象里(B2 §3.2 的包络),也可能嵌套在
// `error.details` 或顶层 `details` 下 ⇒ 四种位置都看(与上传侧 ParseErrorInfo 同口径)。
func parseDailyQuota(body []byte) *DailyQuotaView {
	type quotaJSON struct {
		Limit     *int   `json:"limit"`
		Used      *int   `json:"used"`
		Remaining *int   `json:"remaining"`
		ResetAt   string `json:"resetAt"`
	}
	var top struct {
		quotaJSON
		Details *quotaJSON `json:"details"`
		Error   *struct {
			quotaJSON
			Details *quotaJSON `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &top); err != nil {
		return nil
	}
	candidates := []quotaJSON{top.quotaJSON}
	if top.Details != nil {
		candidates = append(candidates, *top.Details)
	}
	if top.Error != nil {
		candidates = append(candidates, top.Error.quotaJSON)
		if top.Error.Details != nil {
			candidates = append(candidates, *top.Error.Details)
		}
	}
	out := DailyQuotaView{}
	for _, c := range candidates {
		if out.Limit == 0 && c.Limit != nil {
			out.Limit = *c.Limit
		}
		if out.Used == 0 && c.Used != nil {
			out.Used = *c.Used
		}
		if out.Remaining == 0 && c.Remaining != nil {
			out.Remaining = *c.Remaining
		}
		if out.ResetAt == "" && c.ResetAt != "" {
			out.ResetAt = c.ResetAt
		}
	}
	if out.Limit == 0 && out.Used == 0 && out.Remaining == 0 && out.ResetAt == "" {
		return nil
	}
	return &out
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// looksLikeTrafficExceeded 认 123pan 的 5113 与它的映射码(B2 §6.5)。
func looksLikeTrafficExceeded(status int, body []byte) bool {
	s := string(body)
	if strings.Contains(s, "5113") || strings.Contains(s, ErrDownloadTrafficPrefix) {
		return true
	}
	return status == http.StatusForbidden && strings.Contains(strings.ToLower(s), "traffic")
}

// readSmallBody 读一口小响应体(错误体;最多 limit 字节)。
func readSmallBody(resp *http.Response, limit int64) []byte {
	if resp == nil || resp.Body == nil {
		return nil
	}
	buf, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil
	}
	return buf
}

// fileSize 是文件的字节数(不存在/读不动 ⇒ 0;与桌面端 fileSizeUtf8 同口径)。
func fileSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return 0
	}
	return st.Size()
}

// fileSHA256 流式算一个文件的 sha256(小写 hex;读不开 ⇒ 空串)。
func fileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// BackupPartRef 是 coreyun.BackupPart 的轻量视图(api 层转换后交给数据面,
// 数据面的签名里不引入更多 coreyun 类型)。
type BackupPartRef struct {
	PartIndex int
	PartSize  int64
	PartSHA   string
}

// Index / SizeBytes / SHA256 实现 PartRef。
func (p BackupPartRef) Index() int       { return p.PartIndex }
func (p BackupPartRef) SizeBytes() int64 { return p.PartSize }
func (p BackupPartRef) SHA256() string   { return p.PartSHA }

// PartRef 是一卷的期望值视图。
type PartRef interface {
	Index() int
	SizeBytes() int64
	SHA256() string
}

// VolumesToDownload 决定这次该下几卷、各自的期望值是什么。
//
// 规则(桌面端 downloadBackupPart 的调用点同口径):
//   - parts 非空 ⇒ 逐卷下(卷号从 1 起);
//   - parts 为空且 partCount <= 1 ⇒ 单卷退化路径(/content,期望值取详情顶层的 sizeBytes/sha256);
//   - parts 为空但 partCount > 1 ⇒ **拒绝**:服务端没有给出逐卷期望值,我们不能瞎猜
//     (B2 §12 #3:`Content-Range` 的总长 T 全程不变,逐卷的大小是服务端的权威声明)。
func VolumesToDownload(partCount int, sizeBytes int64, sha256Hex string, parts []PartRef) ([]DownloadTarget, string) {
	if len(parts) > 0 {
		out := make([]DownloadTarget, 0, len(parts))
		for _, p := range parts {
			if p.Index() <= 0 || p.SizeBytes() <= 0 {
				return nil, "服务端的 parts[] 里有不合法的卷(卷号必须从 1 起、大小必须 > 0)"
			}
			out = append(out, DownloadTarget{Index: p.Index(), PartTotal: len(parts),
				SizeBytes: p.SizeBytes(), SHA256: p.SHA256()})
		}
		// 逐卷**按卷号升序**下载:串行、确定性(桌面端"一卷一卷下"同口径)。
		// ⚠ parts[] 的顺序不是契约(JSON map / 服务端实现都可能换序)⇒ 不许拿循环位置当卷号。
		sort.SliceStable(out, func(i, j int) bool { return out[i].Index < out[j].Index })
		return out, ""
	}
	if partCount > 1 {
		return nil, "服务端声明了 " + strconv.Itoa(partCount) +
			" 卷但没有给出 parts[](逐卷期望值缺失),不能按整份下载(会撞 409 ambiguous_part)"
	}
	if sizeBytes <= 0 {
		return nil, "server reported empty backup"
	}
	return []DownloadTarget{{Index: 0, PartTotal: 1, SizeBytes: sizeBytes, SHA256: sha256Hex}}, ""
}
