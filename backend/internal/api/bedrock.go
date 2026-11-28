package api

import (
	"net/http"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/bedrock"
)

// ---- 基岩版 BDS ----

func (h *Handler) bedrockVersions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, bedrock.VersionList(h.cfg.Dir))
}

// bedrockDownload / createBedrockServer 见 bedrock_task.go(已改为后台任务 + 任务中心)。
