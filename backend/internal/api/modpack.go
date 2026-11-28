package api

import (
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/modpack"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
)

// ---- 整合包转换 ----

func (h *Handler) modpackStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, h.modpack.Status())
}

// modpackCancel 取消进行中的整合包转换。
func (h *Handler) modpackCancel(w http.ResponseWriter, r *http.Request) {
	h.modpack.Cancel()
	writeJSON(w, map[string]any{"ok": true})
}

// modpackConvertFn 是 modpack.Manager.Convert 的调用点(单测注入点:替换它就能在
// 「转换尚未收尾」与「转换已收尾」两个时刻观察上传的临时 zip 是否还在,见
// modpack_upload_test.go)。默认实现直接调用 Convert。
var modpackConvertFn = func(m *modpack.Manager, zipPath, serverDir, serverName, javaPath, apiKey string,
	register func(coreFile, loader string) error, onDone func(success bool, errMsg string)) error {
	return m.Convert(zipPath, serverDir, serverName, javaPath, apiKey, register, onDone)
}

func (h *Handler) modpackImport(w http.ResponseWriter, r *http.Request) {
	// multipart 上传 zip,或本地 zip_path。
	_ = r.ParseMultipartForm(maxUploadFormMemory)
	name := r.FormValue("server_name")
	if name == "" {
		name = "modpack1"
	}
	if strings.ContainsAny(name, `/\`) {
		writeErr(w, 400, "服务器名无效")
		return
	}
	var zipPath string
	// pending 是「本次 multipart 上传写到系统临时目录的 zip 的路径」,只有上传分支非空
	// (zip_path 方式给的是用户自己的文件,**任何时候都不能删**)。
	//
	// 生命周期:转换是**异步**的(modpack.Manager.Convert 立刻返回,后台 goroutine 才去读 zip),
	// 所以临时 zip 必须活到转换收尾才删 —— 在本 handler 返回时就删会让上传方式导入必然失败
	// (后台转换刚开始读就报 `打开 zip 失败: open /tmp/ccgsl-pack-*.zip: no such file or directory`)。
	//
	// 现在的规矩:所有权在下面交接给转换,失败/取消/成功都由 Convert 的 onDone 回调删;
	// 只有「转换压根没启动」时才由这里的 defer 立刻删 —— 没有哪条路径会留垃圾。
	var pending string
	defer func() {
		if pending != "" {
			_ = os.Remove(pending)
		}
	}()
	if f, _, err := r.FormFile("zip"); err == nil {
		defer f.Close()
		tmp, err := os.CreateTemp("", "ccgsl-pack-*.zip")
		if err != nil {
			writeErr(w, 500, "临时文件创建失败")
			return
		}
		if _, err := io.Copy(tmp, f); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
			writeErr(w, 500, "上传写入失败")
			return
		}
		// 写完立刻关闭(转换只按路径读,不需要这个 fd),免得留下半个文件的句柄。
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmp.Name())
			writeErr(w, 500, "上传写入失败: "+err.Error())
			return
		}
		zipPath = tmp.Name()
		pending = zipPath
	} else {
		zipPath = r.FormValue("zip_path")
	}
	if zipPath == "" {
		writeErr(w, 400, "缺少 zip 上传或 zip_path")
		return
	}
	dir := h.svc.Dir(name)
	javaPath := h.cfg.Str("Software", "javaPath", "java")
	apiKey := h.cfg.Str("ModpackConverter", "CurseForgeApiKey", "")
	// 清单声明的加载器与 MC 版本:转换开始前同步读一次(只读 zip 里的清单,不下载任何
	// 文件)。这两项决定记录的 server_type 与 mc_version(见 server.ModpackServerType)。
	packLoader, mcVersion := modpackPackInfo(zipPath)
	register := h.modpackRegister(name, javaPath, packLoader, mcVersion)
	// onDone 在转换收尾(成功/失败/取消)时被调用:这时才轮到删临时 zip。
	// 路径按值捕获 —— 回调在转换 goroutine 里跑,不与该请求的局部变量共享可写状态。
	var onDone func(success bool, errMsg string)
	if pending != "" {
		uploaded := pending
		onDone = func(bool, string) { _ = os.Remove(uploaded) }
	}
	if err := modpackConvertFn(h.modpack, zipPath, dir, name, javaPath, apiKey, register, onDone); err != nil {
		writeErr(w, 502, "转换启动失败: "+err.Error())
		return // 转换没接这个任务:上面的 defer 立刻清掉临时 zip。
	}
	pending = "" // 交接成功:临时 zip 改由 onDone 清理。
	writeJSON(w, map[string]any{"ok": true, "server_name": name, "status": "converting"})
}

// modpackPackInfo 只读地取整合包清单里的「加载器 / Minecraft 版本」。
//
// 便宜(解析 zip 里的 modrinth.index.json / manifest.json,不下载模组)、无副作用,
// 所以转换前同步调一次即可。读不出来时返回空串:类型退到 "java"、版本留空,
// 与修复前 Fabric 包的行为一致;真正的可读错误仍由 modpack.Convert 里的 Parse 给出。
func modpackPackInfo(zipPath string) (loader, mcVersion string) {
	info, _, err := modpack.Parse(zipPath)
	if err != nil || info == nil {
		return "", ""
	}
	return info.Loader, info.MCVersion
}

// modpackRegister 构造「转换完成后登记服务器」的回调(抽成独立函数便于单测钉住决策)。
//
// 记录字段走 server.ModpackRecord —— 与 MCP 的 ccgsl.import_modpack 同一个决策点:
//   - Type 由**清单加载器**决定(forge/neoforge/fabric),不看核心文件名是不是 run.sh;
//   - Version 落清单声明的 MC 版本;
//   - 新服按全局「自动同意 Mojang EULA」设置写入 eula.txt。
//
// coreLoader 是 modpack.Convert 传进来的「按核心文件名推断的加载器」(只有 Fabric 的
// 预构建 jar 能认出来);packLoader 为空时用它兜底,保证 Fabric 包仍记成 java。
func (h *Handler) modpackRegister(name, javaPath, packLoader, mcVersion string) func(coreFile, coreLoader string) error {
	return func(coreFile, coreLoader string) error {
		loader := packLoader
		if loader == "" {
			loader = coreLoader
		}
		if _, exists := h.svc.Get(name); exists {
			return nil
		}
		return h.svc.Create(server.ModpackRecord(name, coreFile, loader, mcVersion, javaPath,
			importDefaultMinMemMB, importDefaultMaxMemMB))
	}
}
