package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/java"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/source"
)

func (h *Handler) startQuiltCreate(w http.ResponseWriter, rec server.Record, build string) {
	rec.Name = strings.TrimSpace(rec.Name)
	if err := server.ValidateName(rec.Name); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if _, exists := h.svc.Get(rec.Name); exists {
		writeErr(w, 409, "服务器已存在，请使用其他服务器名称")
		return
	}
	if _, err := os.Lstat(h.svc.Dir(rec.Name)); err == nil {
		writeErr(w, 409, "目标目录已存在，请使用其他服务器名称")
		return
	} else if !os.IsNotExist(err) {
		writeErr(w, 500, "无法检查目标目录")
		return
	}
	id := taskKey("quilt-create", rec.Name)
	_, err := h.startAsyncTaskReserved(id, "install", "创建 Quilt 服务器 "+rec.Name, rec.Name,
		"正在准备 Quilt 服务端…", func(ctx context.Context, task *asyncTask) (string, error) {
			root := h.cfg.ServerRoot()
			if err := os.MkdirAll(root, 0o755); err != nil {
				return "", err
			}
			stage, err := os.MkdirTemp(root, ".ccgsl-import-")
			if err != nil {
				return "", err
			}
			info, err := os.Lstat(stage)
			if err != nil {
				return "", err
			}
			defer func() {
				if current, err := os.Lstat(stage); err == nil && os.SameFile(info, current) {
					_ = os.RemoveAll(stage)
				}
			}()
			if err := h.prepareQuiltServer(ctx, &rec, rec.Version, build, "", stage); err != nil {
				return "", err
			}
			if !task.beginNonCancellablePhase(ctx) {
				return "", errTaskCancelled
			}
			task.setDetail("正在登记服务器…")
			if err := h.svc.CreateFromStaged(rec, stage); err != nil {
				return "", err
			}
			return "Quilt 服务器已就绪", nil
		})
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "task_id": id, "kind": "java", "async": true})
}

func (h *Handler) prepareQuiltServer(ctx context.Context, rec *server.Record, mc, build, archive, stage string) error {
	dist, err := source.ResolveQuiltDistribution(ctx, mc, build)
	if err != nil {
		return err
	}
	need, err := source.PrepareQuiltDistribution(ctx, dist, archive, stage)
	if err != nil {
		return err
	}
	if rec.JavaPath != "" && rec.JavaPath != "java" {
		if major := java.MajorAt(rec.JavaPath); major > 0 && major < need {
			return fmt.Errorf("Quilt 需要 Java %d，当前指定的是 Java %d", need, major)
		}
	}
	if err := writeQuiltTemplates(stage, rec.AcceptEULA); err != nil {
		return err
	}
	launcher, err := os.ReadFile(filepath.Join(stage, "server.jar"))
	if err != nil {
		return err
	}
	rec.Type = "quilt"
	rec.Version = mc
	rec.CoreFile = "server.jar"
	rec.ExtraData = map[string]any{
		"mc_version": mc, "core_version": build, "build": build,
		"cloud_environment_source": map[string]any{
			"artifactKind": "preinstalled", "sourceArtifactFileName": dist.Distribution.File,
			"sourceArtifactSha256": dist.Distribution.SHA256, "sourceArtifactBytes": dist.Distribution.Size,
			"runtimeCoreFileName": rec.CoreFile, "runtimeCoreSha256": fmt.Sprintf("%x", sha256.Sum256(launcher)),
			"minecraftVersion": mc, "coreVersion": build, "coreBuild": build,
		},
	}
	return nil
}

func writeQuiltTemplates(stage string, accept *bool) error {
	eula := "eula=false\n"
	if accept != nil && *accept {
		eula = "eula=true\n"
	}
	if err := os.WriteFile(filepath.Join(stage, "eula.txt"), []byte(eula), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stage, "server.properties"),
		[]byte("server-port=25565\nmotd=CCGSL Linux Server\nonline-mode=true\n"), 0o644)
}
