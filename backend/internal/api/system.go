package api

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/version"
)

// systemReport 生成"关于 → 系统报告"文本(对齐 Windows 版信息项)。
func (h *Handler) systemReport(w http.ResponseWriter, r *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	servers := h.svc.List()
	running := 0
	for _, s := range servers {
		if s.Running {
			running++
		}
	}
	// 内存/内核信息按平台实现(见 systemmem_linux.go / systemmem_darwin.go)。
	totalKB, freeKB := systemMemoryKB()
	up := time.Since(procStart).Round(time.Second)
	lines := []string{
		version.Name + " " + version.Version,
		"操作系统: " + runtime.GOOS + " " + runtime.GOARCH,
		"内核: " + kernelRelease(),
		"Go 版本: " + runtime.Version(),
		"数据目录: " + h.cfg.Dir,
		"服务器目录: " + h.svc.Dir(""),
		fmt.Sprintf("服务器: 共 %d 台,运行中 %d 台", len(servers), running),
		fmt.Sprintf("系统内存: 共 %.1f GB,可用 %.1f GB", float64(totalKB)/1024/1024, float64(freeKB)/1024/1024),
		fmt.Sprintf("进程内存: %.1f MB", float64(ms.Sys)/1024/1024),
		fmt.Sprintf("服务运行时长: %s", up),
		"时间: " + time.Now().Format("2006-01-02 15:04:05"),
	}
	writeJSON(w, map[string]any{"text": strings.Join(lines, "\n")})
}

var procStart = time.Now()

// logsInfo 日志目录(Web 版无法打开文件管理器,前端复制该路径)。
// 只回报路径,不碰文件系统:目录由真正写日志的人建(main.go 的 applyDevLogMode)。
func (h *Handler) logsInfo(w http.ResponseWriter, r *http.Request) {
	dir := h.cfg.Path("logs")
	writeJSON(w, map[string]any{"dir": dir})
}

// kernelRelease 读取内核版本(按平台实现:见 systemmem_linux.go / systemmem_darwin.go)。

// regenerateMCPToken 重新生成 MCP 访问令牌并即时生效。
func (h *Handler) regenerateMCPToken(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		writeErr(w, 500, "生成令牌失败: "+err.Error())
		return
	}
	tok := hex.EncodeToString(b)
	if err := h.cfg.Set("MCP", "token", tok); err != nil {
		writeErr(w, 500, "保存令牌失败")
		return
	}
	if h.OnMCPToken != nil {
		h.OnMCPToken(tok)
	}
	writeJSON(w, map[string]any{"ok": true, "token": tok})
}
