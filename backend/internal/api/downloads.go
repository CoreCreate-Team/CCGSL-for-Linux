package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/bedrock"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/download"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/source"
)

// ---- 下载任务 ----

func (h *Handler) listDownloads(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"tasks": orEmpty(h.dl.List())})
}

func (h *Handler) startDownload(w http.ResponseWriter, r *http.Request) {
	var p struct {
		URL    string `json:"url"`
		File   string `json:"file"`
		Server string `json:"server"`
		Size   int64  `json:"size"`
		Dest   string `json:"dest"`
		// 服务器记录字段(下载完成后登记,避免硬编码 paper/1024/2048)。
		ServerType   string   `json:"server_type"`
		MCVersion    string   `json:"mc_version"`
		JavaPath     string   `json:"java_path"`
		MinMemory    int      `json:"min_memory"`
		MaxMemory    int      `json:"max_memory"`
		OutputDecode string   `json:"output_decoding"`
		InputEncode  string   `json:"input_encoding"`
		MemoryUnit   string   `json:"memory_unit"`
		AcceptEULA   *bool    `json:"accept_eula"`
		Args         []string `json:"args"`
		StopCommands []string `json:"stop_commands"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil {
		writeErr(w, 400, "请求体解析失败")
		return
	}
	if p.URL == "" || p.File == "" {
		writeErr(w, 400, "缺少 url 或 file")
		return
	}

	// Java 核心 与 基岩版核心 的**唯一边界**(见 source/plan):判定一次,后面全部查表。
	// 客户端显式给了 server_type 就用它(下载页「一键开服」就是这么传的);
	// 没给时才用 detectCoreType 推断 —— 它认不出来会默认 paper,所以只当兜底。
	typ := strings.TrimSpace(p.ServerType)
	inferredType := false
	if typ == "" {
		typ = detectCoreType(p.URL, p.File)
		inferredType = true
	}
	plan := source.CorePlan("", typ, p.URL, p.File)

	// 两侧产物互串时给出可读原因,而不是等到启动才报「未找到核心文件」。
	if !plan.AcceptsArtifact(p.File) {
		writeErr(w, 400, plan.MismatchReason(p.File))
		return
	}
	if mc, build, quilt := source.QuiltMirrorVersion(p.URL, p.File); quilt && p.Server != "" {
		if p.MCVersion != "" && p.MCVersion != mc {
			writeErr(w, 400, "Quilt 下载版本与服务器版本不符")
			return
		}
		rec := server.Record{
			Name: p.Server, Type: "quilt", Version: mc, CoreFile: "server.jar", JavaPath: p.JavaPath,
			MinMemMB: p.MinMemory, MaxMemMB: p.MaxMemory, MemoryUnit: p.MemoryUnit,
			AcceptEULA: p.AcceptEULA, OutputDecode: p.OutputDecode, InputEncode: p.InputEncode,
			Args: p.Args, StopCommands: p.StopCommands,
		}
		if rec.MinMemMB == 0 {
			rec.MinMemMB = defaultMinMemMB
		}
		if rec.MaxMemMB == 0 {
			rec.MaxMemMB = defaultMaxMemMB
		}
		h.startQuiltCreate(w, rec, build)
		return
	}

	dest := p.Dest
	if p.Server != "" {
		dest = h.svc.Dir(p.Server)
		// 目标服务器不存在时自动创建记录(下载完成后即可启动)。
		if _, ok := h.svc.Get(p.Server); !ok {
			minMem, maxMem := p.MinMemory, p.MaxMemory
			if minMem == 0 {
				minMem = defaultMinMemMB
			}
			if maxMem == 0 {
				maxMem = defaultMaxMemMB
			}
			javaPath := p.JavaPath
			if javaPath == "" {
				javaPath = h.cfg.Str("Software", "javaPath", "java")
			}
			rec := server.Record{
				Name: p.Server, Type: typ, Version: p.MCVersion,
				CoreFile: serverCoreFile(plan, p.File),
				MinMemMB: minMem, MaxMemMB: maxMem, MemoryUnit: p.MemoryUnit,
				AcceptEULA:   p.AcceptEULA,
				OutputDecode: p.OutputDecode, InputEncode: p.InputEncode,
				Args: p.Args, StopCommands: p.StopCommands,
			}
			// 基岩版那一侧没有 Java 运行时、没有 -Xms/-Xmx、没有 eula.txt:
			// 给 BDS 填这些字段只会让「服务器设置」页显示一堆假配置。
			if plan.NeedsJava {
				rec.JavaPath = javaPath
			} else {
				rec.MinMemMB, rec.MaxMemMB, rec.MemoryUnit = 0, 0, ""
				rec.AcceptEULA = nil
			}
			if err := h.svc.Create(rec); err != nil {
				writeErr(w, 400, err.Error())
				return
			}
		}
	}
	install, ierr := h.installForPlan(plan, p.File, inferredType)
	if ierr != nil {
		writeErr(w, 400, ierr.Error())
		return
	}
	id, err := h.dl.StartWithInstall(p.URL, p.File, p.Server, p.Size, dest, install)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "task_id": id, "kind": string(plan.Kind)})
}

// serverCoreFile 返回服务器记录里 core_file 应该写的启动入口。
// 基岩版:解压后就地生成的原生入口 bedrock_server(不是那个 zip);
// Java 核心:就是下载到的 jar 本身。
func serverCoreFile(plan source.Plan, file string) string {
	if strings.TrimSpace(plan.LaunchFile) != "" {
		return plan.LaunchFile
	}
	return file
}

// installForPlan 按判定的方案给出「下载完怎么落地」:
//   - 基岩版(plan.Extract):解压到目标目录,校验 bedrock_server 真的在,并按需补写
//     server.properties;顺手把 zip 里的可执行位保住(bedrock.ExtractZip 已做)。
//   - Java 核心:返回 nil,done 之前不做任何额外动作(原样落地)。
//
// 所以「下载方式」与「安装方式」的差异全部来自 plan 这一张表,
// 这里没有任何形如 `if isBedrock` 的散装判断。
func (h *Handler) installForPlan(plan source.Plan, file string, inferredType bool) (download.InstallFunc, error) {
	if !plan.Extract {
		return nil, nil
	}
	expect := strings.TrimSpace(plan.LaunchFile)
	return func(ctx context.Context, srcPath, destDir string) error {
		if err := bedrock.ExtractZip(srcPath, destDir); err != nil {
			return fmt.Errorf("解压 %s 失败: %w", file, err)
		}
		if expect != "" {
			target := filepath.Join(destDir, expect)
			st, err := os.Stat(target)
			if err != nil || st.IsDir() {
				return fmt.Errorf("解压后没有找到启动入口 %s:这个压缩包可能不是基岩版服务端包"+
					"(请确认选的是「基岩版」分类下的核心)", expect)
			}
			// 上游 zip 不一定带可执行位(实测 BDS 带、但别家不一定):
			// 启动入口必须是可执行的,否则 bds 起来就是 EACCES。
			if st.Mode()&0o111 == 0 {
				if cerr := os.Chmod(target, st.Mode()|0o755); cerr != nil {
					return fmt.Errorf("设置 %s 可执行位失败: %w", expect, cerr)
				}
			}
		}
		// BDS 的 server.properties 由压缩包自带;只在缺失时补一份模板,
		// 免得把上游的新键覆盖掉。
		for _, name := range plan.ExtraFiles {
			target := filepath.Join(destDir, name)
			if _, err := os.Stat(target); err == nil {
				continue
			}
			if name == "server.properties" {
				if err := os.WriteFile(target, []byte(bedrock.DefaultProperties()), 0o644); err != nil {
					return err
				}
			}
		}
		return nil
	}, nil
}

func (h *Handler) cancelDownload(w http.ResponseWriter, r *http.Request) {
	// 先取消运行中的任务,再把任务从列表移除(记录保留在下载记录里),
	// 这样任务中心的「取消任务」与「清除记录」都能生效。
	_ = h.dl.Cancel(r.PathValue("id"))
	if err := h.dl.Remove(r.PathValue("id")); err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) pauseDownload(w http.ResponseWriter, r *http.Request) {
	if err := h.dl.Pause(r.PathValue("id")); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) resumeDownload(w http.ResponseWriter, r *http.Request) {
	if err := h.dl.Resume(r.PathValue("id")); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// listDownloadRecords 下载记录(「打开下载记录」弹窗)。
func (h *Handler) listDownloadRecords(w http.ResponseWriter, r *http.Request) {
	recs := h.dl.Records()
	if recs == nil {
		recs = []download.Record{}
	}
	writeJSON(w, map[string]any{"records": recs})
}

func (h *Handler) clearDownloadRecords(w http.ResponseWriter, r *http.Request) {
	h.dl.ClearRecords()
	writeJSON(w, map[string]any{"ok": true})
}

func (h *Handler) downloadEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ch, ok := h.dl.Subscribe(r.Context(), id)
	if !ok {
		writeErr(w, 404, "任务不存在: "+id)
		return
	}
	sseContentHeaders(w)
	flusher, _ := w.(http.Flusher)
	s := sseStream{w: w, flusher: flusher}
	if t, ok := h.dl.Get(id); ok {
		_ = s.data(t)
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case t, open := <-ch:
			if !open {
				return
			}
			if !s.data(t) {
				return
			}
			// 单任务流在终态后收尾(download.Status* 是状态取值的唯一来源)。
			if download.IsTerminalStatus(t.Status) {
				return
			}
		}
	}
}

// downloadsEvents 是「全部下载任务」的单条 SSE(GET /api/downloads/events)。
//
// 下载页过去每个进行中的任务各开一条 /api/downloads/{id}/events,2 个下载 +
// 4 个服务器详情窗口的 SSE 就能打满浏览器的 6 条 HTTP/1.1 连接;现在下载页
// 只连这一条,任务数不再影响连接占用。
//
// 每帧是一个 Task 的 JSON(与 /api/downloads 列表项同构),连上先补发全部现存
// 任务,再持续推送更新;任务被移除(取消/清除)由前端 1s 轮询兜底,这里不发删除帧。
func (h *Handler) downloadsEvents(w http.ResponseWriter, r *http.Request) {
	ch, snap := h.dl.SubscribeAll(r.Context())
	sseContentHeaders(w)
	flusher, _ := w.(http.Flusher)
	s := sseStream{w: w, flusher: flusher}
	s.open() // 头立刻发出:空注册表下这条流在心跳(25s)之前一次都不写
	for _, t := range snap {
		if !s.data(t) {
			return
		}
	}
	// 心跳:没有任何任务更新的长时间空闲里保持连接(并让前端能感知断线)。
	// 注释帧(: 开头)对 EventSource 是空操作,不会触发 onmessage。
	tick := s.heartbeat()
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if !s.ping() {
				return
			}
		case t, open := <-ch:
			if !open {
				return
			}
			if !s.data(t) {
				return
			}
		}
	}
}
