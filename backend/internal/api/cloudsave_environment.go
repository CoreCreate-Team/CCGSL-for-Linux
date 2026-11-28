package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/cloudsave"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/java"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/source"
)

func (h *Handler) captureCloudInit(ctx context.Context, rec server.Record, dir, mode string) (cloudsave.CloudInit, error) {
	init := cloudsave.CloudInit{
		UploadMode: mode, ServerType: cloudsave.CloudRuntimeType(rec.Type), CoreArtifactKind: "runtime-jar",
		CoreFileName: rec.CoreFile, CaptureComplete: true,
	}
	// External launch commands and native runtimes are not portable. Their
	// data can still be backed up in Full and Custom modes.
	if strings.HasSuffix(strings.ToLower(rec.CoreFile), ".jar") && filepath.IsLocal(rec.CoreFile) &&
		filepath.Base(rec.CoreFile) == rec.CoreFile && !strings.ContainsAny(rec.CoreFile, ":\\") {
		digests, err := cloudCoreDigests(ctx, dir, rec.CoreFile)
		if err == nil {
			init.CoreBytes, init.CoreSHA256 = digests.Size, digests.SHA256
			if rec.Type == "java" || rec.Type == "" {
				init.ServerType = cloudsave.CloudRuntimeType(server.DetectCoreType(rec.CoreFile))
			}
			mc, need := server.JavaRequirement(rec, dir)
			init.MinecraftVersion = mc
			if rec.Type != "external" && rec.Type != "steam" {
				var chosen java.Detection
				installed := java.Detect(h.cfg.Dir)
				if strings.ContainsAny(rec.JavaPath, "/\\") {
					for _, candidate := range installed {
						if sameCloudJava(candidate.Path, rec.JavaPath) {
							chosen = candidate
							break
						}
					}
				} else if need > 0 {
					chosen, _ = java.PickDetectionForMajor(installed, need)
				} else if len(installed) > 0 {
					chosen = installed[0]
				}
				if chosen.Major >= need && cloudsave.CloudJavaMajor(chosen.Version) == chosen.Major {
					init.JavaMajor, init.JavaVersion = chosen.Major, chosen.Version
				}
			}
		}
	} else {
		init.CoreFileName = ""
	}
	if saved, ok := rec.ExtraData["cloud_environment_source"].(map[string]any); ok &&
		init.CoreSHA256 != "" && csStringOf(saved["runtimeCoreFileName"]) == init.CoreFileName &&
		csStringOf(saved["runtimeCoreSha256"]) == init.CoreSHA256 {
		init.CoreArtifactKind = csStringOf(saved["artifactKind"])
		init.SourceArtifactFile = csStringOf(saved["sourceArtifactFileName"])
		init.SourceArtifactSHA = csStringOf(saved["sourceArtifactSha256"])
		init.SourceArtifactSize = int64(csIntOf(saved["sourceArtifactBytes"]))
		init.CoreVersion = csStringOf(saved["coreVersion"])
		init.CoreBuild = csStringOf(saved["coreBuild"])
	}
	if init.JavaMajor == 0 || init.CoreSHA256 == "" || rec.ExternalDir != "" ||
		(init.CoreArtifactKind == "runtime-jar" && java.ExecutableJarMinimum(filepath.Join(dir, rec.CoreFile)) == 0) {
		init.CaptureComplete = false
	}
	for _, arg := range rec.Args {
		if cloudsave.CloudSafeJVMOption(arg) && len(init.Launch.JVMOptions) < 64 {
			init.Launch.JVMOptions = append(init.Launch.JVMOptions, arg)
		} else {
			init.CaptureComplete = false
		}
	}
	minMemory, maxMemory, unit := rec.MinMemMB, rec.MaxMemMB, "M"
	if rec.MemoryUnit == "G" && minMemory%1024 == 0 && maxMemory%1024 == 0 {
		minMemory, maxMemory, unit = minMemory/1024, maxMemory/1024, "G"
	}
	init.Runtime = &cloudsave.CloudInitRuntime{MinMemory: &minMemory, MaxMemory: &maxMemory, MemoryUnit: unit,
		InputEncoding: rec.InputEncode, OutputEncoding: rec.OutputDecode}
	if _, err := cloudsave.BuildCloudInit(init); err != nil {
		if mode == cloudsave.UploadSmart {
			return init, err
		}
		return cloudsave.CloudInit{UploadMode: mode, CoreArtifactKind: "runtime-jar"}, nil
	}
	return init, ctx.Err()
}

func sameCloudJava(a, b string) bool {
	x, e1 := os.Stat(a)
	y, e2 := os.Stat(b)
	return e1 == nil && e2 == nil && os.SameFile(x, y)
}

func cloudCoreDigests(ctx context.Context, dir, name string) (cloudsave.Digests, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return cloudsave.Digests{}, err
	}
	defer root.Close()
	st, err := root.Lstat(name)
	if err != nil {
		return cloudsave.Digests{}, err
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > 8<<30 {
		return cloudsave.Digests{}, errors.New("核心必须是受限大小的普通文件")
	}
	f, err := root.Open(name)
	if err != nil {
		return cloudsave.Digests{}, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return cloudsave.Digests{}, errors.New("核心文件已变化")
	}
	digests, err := cloudsave.DigestsOfReader(csContextReader{ctx, io.LimitReader(f, st.Size()+1)})
	after, statErr := f.Stat()
	if err != nil || statErr != nil || digests.Size != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return cloudsave.Digests{}, errors.New("核心文件在核验期间发生变化")
	}
	return digests, nil
}

type csContextReader struct {
	ctx context.Context
	io.Reader
}

func (r csContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func checkLinuxCloudRecipe(recipe cloudsave.CloudInit) error {
	if err := recipe.SmartRuntimeError(); err != nil {
		return err
	}
	if recipe.CoreArtifactKind == "runtime-jar" {
		return nil
	}
	if cloudsave.CloudRuntimeType(recipe.ServerType) != "quilt" || recipe.CoreArtifactKind != "preinstalled" {
		return errors.New("这个核心需要平台安装流程，请手动配置环境")
	}
	loader := recipe.CoreBuild
	if loader == "" {
		loader = recipe.CoreVersion
	}
	if loader == "" || recipe.SourceArtifactFile != "quilt-"+recipe.MinecraftVersion+"-"+loader+".zip" {
		return errors.New("这份 Quilt 清单缺少可匹配的预装包，请手动配置环境")
	}
	return nil
}

func (h *Handler) checkCloudEnvironment(name string, recipe cloudsave.CloudInit) error {
	if err := checkLinuxCloudRecipe(recipe); err != nil {
		return err
	}
	rec, ok := h.svc.Get(name)
	if !ok {
		return errors.New("目标服务器不存在")
	}
	if rec.ExternalDir != "" {
		return errors.New("外部服务器目录请手动恢复")
	}
	if rec.Type != "" && cloudsave.CloudRuntimeType(rec.Type) != cloudsave.CloudRuntimeType(recipe.ServerType) {
		return errors.New("已有服务器的核心类型与环境清单不同，请恢复为新服务器或手动配置")
	}
	if rec.Version != "" && rec.Version != recipe.MinecraftVersion {
		return errors.New("已有服务器的 Minecraft 版本与环境清单不同，请恢复为新服务器或手动配置")
	}
	return nil
}

func (h *Handler) reserveCloudRestoreTarget(name string) (string, func(map[string]any) error, func(), error) {
	dir, apply, release, err := h.svc.AcquireStoppedDirectoryForSettings(name, "恢复云存档")
	if err != nil {
		return "", nil, nil, err
	}
	return dir, func(patch map[string]any) error {
		return apply(csSettingsPatchFromMap(patch))
	}, release, nil
}

func (h *Handler) cloudRestoreTargetIdentity(name string) (string, error) {
	rec, ok := h.svc.Get(name)
	if !ok {
		return "", errors.New("目标服务器不存在")
	}
	dir, err := filepath.EvalSymlinks(h.svc.Dir(name))
	if err != nil {
		return "", err
	}
	identity, err := cloudDirectoryID(dir)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d:%d", rec.CreatedAt, identity.Device, identity.Inode), nil
}

type csPendingEnvironment struct {
	BackupID   string             `json:"backup_id"`
	Created    int64              `json:"created"`
	RecipeText string             `json:"recipe"`
	Directory  csCloudDirectoryID `json:"directory"`
}

func (h *Handler) cloudEnvironmentStateDir() string {
	return h.cfg.Path("CCGSL", "cloud-restore-environment")
}

func cloudEnvironmentStateName(name string) string {
	return cloudsave.SHA256HexOfBytes([]byte(name)) + ".json"
}

func (h *Handler) writeCloudEnvironment(ctx context.Context, name string, state csPendingEnvironment) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return cloudsave.WritePreparedCloudFile(ctx, h.cloudEnvironmentStateDir(), cloudEnvironmentStateName(name), bytes.NewReader(data))
}

func (h *Handler) invalidateCloudEnvironment(name string) error {
	if _, err := os.Lstat(filepath.Join(h.cloudEnvironmentStateDir(), cloudEnvironmentStateName(name))); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return h.writeCloudEnvironment(context.Background(), name, csPendingEnvironment{})
}

func (h *Handler) readCloudEnvironment(name, backupID string) (csPendingEnvironment, cloudsave.CloudInit, error) {
	var state csPendingEnvironment
	fail := errors.New("没有这台服务器与这份备份对应的待补齐环境")
	if !coreyun.ValidCloudID(backupID) {
		return state, cloudsave.CloudInit{}, fail
	}
	root, err := os.OpenRoot(h.cloudEnvironmentStateDir())
	if err != nil {
		return state, cloudsave.CloudInit{}, fail
	}
	defer root.Close()
	f, err := root.Open(cloudEnvironmentStateName(name))
	if err != nil {
		return state, cloudsave.CloudInit{}, fail
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 3*cloudsave.CloudInitMaxBytes))
	rec, ok := h.svc.Get(name)
	if err != nil || json.Unmarshal(data, &state) != nil || backupID == "" || state.BackupID != backupID ||
		!ok || state.Created <= 0 || rec.CreatedAt != state.Created {
		return state, cloudsave.CloudInit{}, fail
	}
	identity, err := cloudDirectoryID(h.svc.Dir(name))
	if err != nil || state.Directory != identity {
		return state, cloudsave.CloudInit{}, fail
	}
	recipe, err := cloudsave.ParseCloudInit([]byte(state.RecipeText))
	if err == nil {
		err = h.checkCloudEnvironment(name, recipe)
	}
	return state, recipe, err
}

func (h *Handler) cloudSaveRestoreEnvironmentStatus(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("server")
	id := r.URL.Query().Get("id")
	if server.ValidateName(name) != nil {
		writeErr(w, http.StatusBadRequest, "目标服务器名无效")
		return
	}
	_, _, err := h.readCloudEnvironment(name, id)
	writeJSON(w, map[string]any{"pending": err == nil})
}

func (h *Handler) cloudSaveRestoreEnvironmentRetry(w http.ResponseWriter, r *http.Request) {
	var body cloudSaveRestoreBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if server.ValidateName(body.Server) != nil {
		writeErr(w, http.StatusBadRequest, "目标服务器名无效")
		return
	}
	if _, _, err := h.readCloudEnvironment(body.Server, body.Id); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	taskID := taskKey("cloudsave-environment-", body.Server)
	t, err := h.startAsyncTaskReserved(taskID, cloudSaveTaskKind, "补齐恢复环境", body.Server,
		"正在核验核心和 Java", func(ctx context.Context, task *asyncTask) (string, error) {
			dir, apply, release, err := h.reserveCloudRestoreTarget(body.Server)
			if err != nil {
				return "", err
			}
			defer release()
			_, recipe, err := h.readCloudEnvironment(body.Server, body.Id)
			if err != nil {
				return "", err
			}
			if err := h.checkCloudEnvironment(body.Server, recipe); err != nil {
				return "", err
			}
			if err := h.installCloudEnvironment(ctx, dir, recipe, apply); err != nil {
				if ctx.Err() != nil {
					return "", errTaskCancelled
				}
				return "", err
			}
			if err := h.invalidateCloudEnvironment(body.Server); err != nil {
				return "", err
			}
			return "环境已补齐，等待手动启动", nil
		})
	if err != nil {
		writeErr(w, http.StatusConflict, "恢复任务正在运行，请等它结束")
		return
	}
	writeJSON(w, map[string]any{"ok": true, "task_id": t.id})
}

func (h *Handler) prepareCloudEnvironment(ctx context.Context, name, dir, backupID string, recipe cloudsave.CloudInit, apply func(map[string]any) error) error {
	if err := h.checkCloudEnvironment(name, recipe); err != nil {
		return err
	}
	rec, _ := h.svc.Get(name)
	text, err := cloudsave.BuildCloudInit(recipe)
	if err != nil {
		return err
	}
	identity, err := cloudDirectoryID(dir)
	if err != nil {
		return errors.New("目标服务器目录身份无法核验")
	}
	if err := h.writeCloudEnvironment(ctx, name, csPendingEnvironment{
		BackupID: backupID, Created: rec.CreatedAt, RecipeText: string(text), Directory: identity,
	}); err != nil {
		return errors.New("无法保存环境补齐记录，请重新恢复")
	}
	if err := h.installCloudEnvironment(ctx, dir, recipe, apply); err != nil {
		return err
	}
	return h.invalidateCloudEnvironment(name)
}

func (h *Handler) installCloudEnvironment(ctx context.Context, dir string, recipe cloudsave.CloudInit, apply func(map[string]any) error) error {
	if err := checkLinuxCloudRecipe(recipe); err != nil {
		return err
	}
	installed := java.Detect(h.cfg.Dir)
	var jdk java.Detection
	for _, candidate := range installed {
		if candidate.Major == recipe.JavaMajor && recipe.JavaVersion != "" && candidate.Version == recipe.JavaVersion {
			jdk = candidate
			break
		}
	}
	if jdk.Path == "" {
		jdk, _ = java.PickExactMajor(installed, recipe.JavaMajor)
	}
	if jdk.Path == "" {
		return fmt.Errorf("本机缺少 Java %d，请在「Java 下载」安装对应 Linux 版本后重试", recipe.JavaMajor)
	}
	if cloudsave.CloudRuntimeType(recipe.ServerType) == "quilt" && recipe.CoreArtifactKind != "runtime-jar" {
		return h.installCloudQuilt(ctx, dir, recipe, jdk, apply)
	}
	if recipe.CoreArtifactKind != "runtime-jar" {
		return errors.New("该核心需要平台安装流程，请手动准备")
	}
	listCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	builds, err := source.CoreYunBuilds(listCtx, strings.ToUpper(cloudsave.CloudRuntimeType(recipe.ServerType)), recipe.MinecraftVersion)
	if err != nil {
		return errors.New("读取创云镜像的精确核心版本失败，请重试")
	}
	build, err := cloudRuntimeBuild(builds, recipe)
	if err != nil {
		return err
	}
	corePath := filepath.Join(dir, recipe.CoreFileName)
	digests, derr := cloudCoreDigests(ctx, dir, recipe.CoreFileName)
	if derr == nil && digests.SHA256 == build.SHA256 && digests.Size == build.Size {
		if err := verifyCloudJavaLaunch(corePath, recipe, jdk); err != nil {
			return err
		}
		return apply(recipe.RuntimePatch(jdk.Path))
	}
	stage, err := os.MkdirTemp(h.cfg.Dir, ".ccgsl-cloud-environment-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	jar := filepath.Join(stage, recipe.CoreFileName)
	if err := fetchCloudArtifact(ctx, cloudArtifactClient, build, jar); err != nil {
		return err
	}
	if err := verifyCloudJavaLaunch(jar, recipe, jdk); err != nil {
		return err
	}
	f, err := os.Open(jar)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := cloudsave.WritePreparedCloudFile(ctx, dir, recipe.CoreFileName, f); err != nil {
		return err
	}
	return apply(recipe.RuntimePatch(jdk.Path))
}

func (h *Handler) installCloudQuilt(ctx context.Context, dir string, recipe cloudsave.CloudInit, jdk java.Detection,
	apply func(map[string]any) error) error {
	loader := recipe.CoreBuild
	if loader == "" {
		loader = recipe.CoreVersion
	}
	resolved, err := source.ResolveQuiltDistribution(ctx, recipe.MinecraftVersion, loader)
	if err != nil {
		return err
	}
	dist := resolved.Distribution
	if dist.File != recipe.SourceArtifactFile || dist.SHA256 != recipe.SourceArtifactSHA || dist.Size != recipe.SourceArtifactSize {
		return errors.New("Quilt 安装包与备份记录的镜像 SHA256 或大小不同")
	}
	stage, err := os.MkdirTemp(h.cfg.Dir, ".ccgsl-cloud-quilt-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	need, err := source.PrepareQuiltDistribution(ctx, resolved, "", stage)
	if err != nil {
		return err
	}
	if jdk.Major < need {
		return fmt.Errorf("Quilt 核心需要 Java %d，环境清单指定 Java %d", need, jdk.Major)
	}
	digests, err := cloudCoreDigests(ctx, stage, "server.jar")
	if err != nil || digests.Size != recipe.CoreBytes || digests.SHA256 != recipe.CoreSHA256 {
		return errors.New("Quilt 启动器与备份记录的 SHA256 或大小不同")
	}
	// The mirror preparer has checked every input before publication. A
	// failed write keeps prior files or complete new files, so retry is safe.
	if err := filepath.WalkDir(stage, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(stage, path)
		if err != nil {
			return err
		}
		if rel == "server.jar" {
			rel = recipe.CoreFileName
		} else if rel == recipe.CoreFileName {
			return errors.New("Quilt 核心文件名与环境文件冲突")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		return cloudsave.WritePreparedCloudFile(ctx, dir, filepath.ToSlash(rel), f)
	}); err != nil {
		return err
	}
	patch := recipe.RuntimePatch(jdk.Path)
	patch["cloud_environment_source"] = map[string]any{
		"artifactKind": recipe.CoreArtifactKind, "sourceArtifactFileName": dist.File,
		"sourceArtifactSha256": dist.SHA256, "sourceArtifactBytes": dist.Size,
		"runtimeCoreFileName": recipe.CoreFileName, "runtimeCoreSha256": recipe.CoreSHA256,
		"minecraftVersion": recipe.MinecraftVersion, "coreVersion": loader, "coreBuild": loader,
	}
	return apply(patch)
}

func cloudRuntimeBuild(builds []source.Build, recipe cloudsave.CloudInit) (source.Build, error) {
	wanted := recipe.CoreBuild
	if wanted == "" {
		wanted = recipe.CoreVersion
	}
	var selected source.Build
	for _, b := range builds {
		if wanted != "" && b.Build != wanted {
			continue
		}
		b.SHA256 = strings.ToLower(b.SHA256)
		if b.SHA256 != recipe.CoreSHA256 || b.Size != recipe.CoreBytes || !trustedCloudArtifactURL(b.URL) ||
			!strings.HasSuffix(strings.ToLower(b.File), ".jar") || strings.Contains(strings.ToLower(b.File), "-installer.") {
			continue
		}
		if recipe.SourceArtifactFile != "" && b.File != recipe.SourceArtifactFile ||
			recipe.SourceArtifactSHA != "" && b.SHA256 != recipe.SourceArtifactSHA ||
			recipe.SourceArtifactSize > 0 && b.Size != recipe.SourceArtifactSize {
			continue
		}
		if selected.URL != "" {
			return source.Build{}, errors.New("镜像返回多个符合条件的核心，无法确定同一构建")
		}
		selected = b
	}
	if selected.URL == "" {
		return source.Build{}, errors.New("创云镜像没有与备份 SHA256 和大小一致的核心，请手动配置或稍后重试")
	}
	return selected, nil
}

func trustedCloudArtifactURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 8192 || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return false
	}
	return strings.EqualFold(u.Hostname(), source.CoreYunHost)
}

var cloudArtifactClient = &http.Client{
	Timeout: 12 * time.Minute,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 4 || !trustedCloudArtifactURL(req.URL.String()) {
			return errors.New("镜像重定向地址不受信任")
		}
		return nil
	},
}

func fetchCloudArtifact(ctx context.Context, client *http.Client, build source.Build, dest string) error {
	if !trustedCloudArtifactURL(build.URL) || build.Size <= 0 || build.Size > 8<<30 {
		return errors.New("镜像核心地址或大小无效")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, build.URL, nil)
	if err != nil {
		return errors.New("镜像核心地址无效")
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("镜像核心下载失败，请重试")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || (resp.ContentLength >= 0 && resp.ContentLength != build.Size) {
		return fmt.Errorf("镜像核心返回异常 HTTP %d 或大小不一致", resp.StatusCode)
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	d, err := cloudsave.DigestsOfReader(io.TeeReader(io.LimitReader(resp.Body, build.Size+1), f))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil || d.SHA256 != build.SHA256 || d.Size != build.Size {
		return errors.New("镜像核心 SHA256 或实际大小与清单不同")
	}
	return nil
}

func verifyCloudJavaLaunch(jar string, recipe cloudsave.CloudInit, jdk java.Detection) error {
	need := java.ExecutableJarMinimum(jar)
	if need <= 0 {
		return errors.New("镜像核心没有可核验的 Java 入口，请手动准备")
	}
	need = max(need, java.MinMajorForMcVersion(recipe.MinecraftVersion))
	if jdk.Major < need {
		return fmt.Errorf("核心需要 Java %d，环境清单指定 Java %d", need, jdk.Major)
	}
	return nil
}
