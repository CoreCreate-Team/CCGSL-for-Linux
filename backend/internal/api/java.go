package api

import (
	"net/http"
	"runtime"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/java"
)

// ---- Java 检测/安装 ----

func (h *Handler) detectJava(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{
		"available": java.Detect(h.cfg.Dir),
		"arch":      runtime.GOARCH,
	})
}

// javaOpenlistVersions 芯创云 OpenList 的 JDK 版本卡片。
func (h *Handler) javaOpenlistVersions(w http.ResponseWriter, r *http.Request) {
	vs, err := java.OpenlistVersions(r.Context())
	if err != nil {
		writeErr(w, 502, "加载版本列表失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"versions": orEmpty(vs)})
}
