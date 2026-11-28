// CCGSL for Linux — 后端入口。
// 一个二进制:Web UI(嵌入前端构建产物)+ REST API + MCP(HTTP 与 --mcp-stdio)。
// 性能优先、零依赖(仅 PTY 一个),常驻内存目标 < 30MB。
package main

import (
	"context"
	crand "crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/ai"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/api"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/auth"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/datadir"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/download"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mcp"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/modpack"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/monitor"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/sched"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
)

// ui 目录由构建脚本把 frontend/dist 复制进来;未构建前端时退回占位页。
//
//go:embed all:ui
var uiFS embed.FS

func main() {
	port := flag.Int("port", 8720, "HTTP 端口(Web UI 与 MCP HTTP 共用)")
	dataDir := flag.String("data", "", "数据目录(默认 ./data;首次使用可在界面上选择,选择结果记在 ~/.config/ccgsl/data-dir)")
	host := flag.String("host", "127.0.0.1", "监听地址(局域网访问可用 0.0.0.0)")
	mcpStdio := flag.Bool("mcp-stdio", false, "以 MCP stdio 模式运行(无 Web UI)")
	flag.Parse()

	// 数据目录:命令行 --data > 引导文件(界面上的「首次使用 → 选择数据目录」写的)
	// > 默认 ./data。详见 internal/datadir 的包注释。
	dataDirSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "data" {
			dataDirSet = true
		}
	})
	resolvedData, dataDirSource, dataDirNote := datadir.Resolve(*dataDir, dataDirSet)
	if dataDirNote != "" {
		// note 本身是完整句子(见 internal/datadir.Resolve),别再拼前缀,免得出现
		// 「数据目录:数据目录由启动参数…」这种叠字。
		log.Println(dataDirNote)
	}
	cfg, err := config.LoadChecked(resolvedData)
	if err != nil {
		log.Fatal(err)
	}
	// 开发模式(Software.devMode):开启后后端按调试级别输出日志,并把 stderr 的内容
	// 同时落到 <数据目录>/Logs/dev.log;设置页切换后立即生效(见 config/devmode.go)。
	devLogDir = cfg.Path("Logs")
	config.OnDevModeChange(applyDevLogMode)
	config.InitDevMode()
	// 更新检查的更新源是**内置**的(version.DefaultUpdateBase / DefaultUpdateRepo),启动阶段
	// 不需要把配置注入 updater;历史配置键 Other.updateBase / updateRepo / updateToken
	// 保留在文件里但不被读取(见 version 包与 updater 包)。
	svc, err := server.NewManagerChecked(cfg)
	if err != nil {
		log.Fatal(err)
	}
	mon := monitor.New()
	svc.OnProc = func(name string, pid int, running bool) {
		if running {
			mon.Attach(name, pid)
		} else {
			mon.Detach(name)
		}
	}
	dl := download.New(cfg.Dir)
	// 下载设置接线:Download.downloadThreads(分片线程数)/ saveSameFileException(同名文件策略)。
	dl.SetConfig(cfg)
	sch := sched.New(cfg.Dir, svc)
	defer sch.Close()
	sm := steam.New(cfg.Dir)
	mp := modpack.NewManager()
	// 整合包转换接线:ModpackConverter.Filter*/CommunityDbUrl + Download.useBMCLAPI*(镜像源)。
	mp.SetConfig(cfg)
	// 收到 SIGINT/SIGTERM 时优雅停止全部服务器进程(不留孤儿)。
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	mcpSrv := mcp.New(cfg, svc, dl, sch, sm, mp)
	sess := ai.NewSession(cfg, mcpSrv)

	// 账户系统:未登录时除 /api/auth/* 与 /api/health 外一律 401。
	authStore, err := auth.New(cfg.Dir)
	if err != nil {
		log.Fatalf("账户系统初始化失败: %v", err)
	}
	// MCP 令牌:首次启动自动生成并落盘,设置页「MCP 服务」卡片可见,
	// 供无 Cookie 的 MCP 客户端(Claude Desktop 等)通过
	// Authorization: Bearer <token> 访问 /mcp。
	if tok := cfg.Str("MCP", "token", ""); tok == "" {
		tok = randomToken()
		if err := cfg.Set("MCP", "token", tok); err != nil {
			log.Fatal(err)
		}
	}
	authStore.SetMCPToken(cfg.Str("MCP", "token", ""))

	apiH := api.New(cfg, svc, dl, sess, sch, sm, mon, mp)
	apiH.OnMCPToken = func(tok string) { authStore.SetMCPToken(tok) }
	// AI 工具里的长耗时操作(备份服务器、建基岩版服)经这条边登记进任务注册表:
	// 任务中心因此能看到 AI 发起的任务并取消它,而 MCP 工具本身仍然同步返回结果
	// (见 internal/api/task_runner.go 与 internal/mcp/task.go)。
	// 注入必须放在这里:api.Handler 要 ai.Session、ai.Session 要 *mcp.Server、
	// 任务注册表却在 api.Handler 上 —— 先建两边再回填,避免构造顺序成环。
	mcpSrv.SetTaskRunner(apiH)
	// 「首次使用 → 选择数据目录」入口需要知道两件事:是否已有账户(有账户就永久
	// 关闭该入口,防未授权接管),以及当前生效目录是从哪来的(提示重启命令要用)。
	api.SetAuthInitialized(authStore.Initialized)
	api.SetDataDirSource(dataDirSource, dataDirNote)
	// 生成 systemd 单元(开机自启)时要照抄真实启动参数,而不是配置里的猜测值。
	api.SetSelfInvocation(*port, *host)

	cleanup := func() {
		sch.Close()
		sess.Stop()
		sm.Cancel()
		svc.Shutdown()
	}
	if *mcpStdio {
		go func() {
			<-sigCtx.Done()
			_ = os.Stdin.Close()
		}()
		mcpSrv.RunStdio()
		cleanup()
		return
	}

	mux := http.NewServeMux()
	authStore.Register(mux)
	apiH.Register(mux)
	mcpEnabled := cfg.Bool("MCP", "enabled", true)
	if mcpEnabled {
		mcpSrv.Register(mux)
	} else {
		log.Println("MCP 服务已关闭(设置 → MCP 服务)")
	}

	// 前端静态:优先 ui 目录(构建产物),缺失时返回占位页。
	uiRoot, err := fs.Sub(uiFS, "ui")
	if err == nil {
		index, idxErr := fs.ReadFile(uiRoot, "index.html")
		if idxErr == nil {
			fileServer := http.FileServer(http.FS(uiRoot))
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/" {
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					_, _ = w.Write(index)
					return
				}
				fileServer.ServeHTTP(w, r)
			})
			log.Println("前端已嵌入,访问 http://" + *host + ":" + itoa(*port))
		}
	}
	if !hasRoute(mux, "/") {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				_, _ = w.Write([]byte("CCGSL for Linux 后端运行中。前端尚未构建(见 frontend/)。API: /api/*,MCP: /mcp"))
				return
			}
			http.NotFound(w, r)
		})
	}

	addr := *host + ":" + itoa(*port)
	// 监听:优先沿用**上一代进程交接过来的监听 socket**(网页重启时端口因此不断开,
	// 见 api.RestartListener 与 api/restart.go)。回调路径上拿不到就自己监听。
	ln, lnErr := api.RestartListener(addr)
	if lnErr != nil {
		log.Fatalf("监听 %s 失败: %v", addr, lnErr)
	}
	log.Printf("CCGSL Linux 监听 http://%s (数据目录: %s,来源: %s)", addr, cfg.Dir, dataDirSource)
	// 无法在当前形态下支持的设置项:给出可读说明,不让它们"静默无效"。
	logUnsupportedSettings(cfg)
	if !authStore.Initialized() {
		log.Printf("尚未创建账户:首次访问请在浏览器完成管理员注册")
	}
	// 开机自启:延迟几秒等服务就绪后拉起配置中的服务器(与 Windows 版一致)。
	go func() {
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			if sigCtx.Err() == nil {
				startAutoServers(cfg, svc)
			}
		case <-sigCtx.Done():
		}
	}()

	// api.WrapFeatures 把「特性中间件」串在 mux 外层:用于给 api.go 里既有的路由
	// 补服务端强约束(如 /api/servers/{n}/file 的大文件读写防护,见
	// internal/api/file_guard.go)。它跑在 auth 门禁之内,未登录仍是 401。
	//
	// 用显式监听器 + srv.Serve 而不是 http.ListenAndServe:重启要走"监听 socket 交接",
	// 监听器必须由我们自己持有并交给 api 包(见上面 api.RestartListener)。
	srv := &http.Server{
		Handler:           authStore.Gate(devRequestLog(api.WrapFeatures(apiH, mux))),
		ReadHeaderTimeout: 15 * time.Second,
	}
	srv.BaseContext = func(net.Listener) context.Context { return sigCtx }
	var auxiliary *http.Server
	if mcpEnabled {
		auxiliary = startMCPPort(sigCtx, authStore, mcpSrv, cfgInt(cfg, "MCP", "port", 8700), *port)
	}
	api.NotifyRestartReady()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	var serveErr error
	select {
	case <-sigCtx.Done():
	case serveErr = <-served:
		stop()
	}
	deadline, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if auxiliary != nil {
		if err := auxiliary.Shutdown(deadline); err != nil {
			_ = auxiliary.Close()
		}
	}
	if err := srv.Shutdown(deadline); err != nil {
		_ = srv.Close()
	}
	cleanup()
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		log.Fatal(serveErr)
	}
}

// The optional MCP listener is loopback-only. The primary listener continues to
// serve /mcp when the auxiliary port is unavailable.
func startMCPPort(ctx context.Context, authStore *auth.Store, mcpSrv *mcp.Server, mcpPort, mainPort int) *http.Server {
	if mcpPort <= 0 || mcpPort > 65535 {
		log.Printf("MCP.port=%d 不是合法端口,已跳过独立 MCP 监听(仍可用主端口 /mcp)", mcpPort)
		return nil
	}
	if mcpPort == mainPort {
		return nil
	}
	addr := "127.0.0.1:" + itoa(mcpPort)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("MCP 独立监听失败(端口 %d 可能被占用),仍可用主端口 /mcp: %v", mcpPort, err)
		return nil
	}
	mux := http.NewServeMux()
	mcpSrv.Register(mux)
	srv := &http.Server{
		Handler: authStore.Gate(mux), ReadHeaderTimeout: 15 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	log.Printf("MCP HTTP 服务已启动: http://%s/mcp(仅本机可访问)", addr)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("MCP 独立监听已停止(端口 %d): %v", mcpPort, err)
		}
	}()
	return srv
}

// cfgInt 读取整数型配置项。
//
// 配置是 JSON,数字反序列化成 float64(设置页写入的也是数字);config 包没有 Int
// 访问器,这里就地取一次。
func cfgInt(cfg *config.Config, group, key string, def int) int {
	g, ok := cfg.Root[group]
	if !ok {
		return def
	}
	switch v := g[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

// startAutoServers 按 Server.autoStartServers / autoRunLastServer 启动服务器。
func startAutoServers(cfg *config.Config, svc *server.Manager) {
	var names []string
	raw := cfg.Str("Server", "autoStartServers", "[]")
	raw = strings.TrimSpace(raw)
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &names)
	}
	if cfg.Bool("Server", "autoRunLastServer", false) {
		if last := strings.TrimSpace(cfg.Str("Other", "lastServer", "")); last != "" {
			found := false
			for _, n := range names {
				if n == last {
					found = true
					break
				}
			}
			if !found {
				names = append(names, last)
			}
		}
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		if _, ok := svc.Get(name); !ok {
			continue
		}
		if err := svc.Start(name); err != nil {
			log.Printf("开机自启失败(%s): %v", name, err)
		} else {
			log.Printf("已自动启动服务器: %s", name)
		}
	}
}

// randomToken 生成 32 字节随机十六进制令牌(MCP 客户端鉴权用)。
func randomToken() string {
	b := make([]byte, 32)
	if _, err := crand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func hasRoute(mux *http.ServeMux, path string) bool {
	// 简化探测:构造请求看是否命中我们的占位逻辑(仅用于日志分支,不影响正确性)。
	req, _ := http.NewRequest(http.MethodGet, path, nil)
	_, pattern := mux.Handler(req)
	return strings.HasPrefix(pattern, "/") && !strings.HasPrefix(pattern, "/ ")
}

// logUnsupportedSettings 对「界面上有、当前形态下无法支持」的开关给出明确的可读说明。
//
// 这些键不是被忘记读取,而是没有对应物;写明原因免得用户以为改了没用是 bug:
//   - Download.forceParallelDownload:桌面端也只写不读,Linux 版的分片并发由
//     Download.downloadThreads 控制。
func logUnsupportedSettings(cfg *config.Config) {
	if cfg.Bool("Download", "forceParallelDownload", false) {
		log.Println("提示:「下载设置 → 强制并行下载」在当前版本无对应实现" +
			"(桌面版同样只写不读);分片并发由同页的「下载线程数」控制")
	}
	// 「使用 BMCLAPI」的适用范围:核心下载走「下载源」里选的镜像(创云/FastMirror 等),
	// 不经 BMCLAPI(与桌面端一致)。
	if cfg.Bool("Download", "useBMCLAPI", true) {
		log.Println("提示:「使用 BMCLAPI」作用于 Forge/NeoForge 安装器与整合包转换;" +
			"核心下载使用「下载源」里选择的镜像(创云/FastMirror 等),不经 BMCLAPI")
	}
}

// devLogDir 是「开发模式日志文件」的目录:数据目录下的 Logs/(由 main 在启动时填入)。
var devLogDir string

// devLogFile 保持打开状态,便于关闭开发模式时复位;进程退出时由操作系统回收。
var devLogFile *os.File

// applyDevLogMode 是开发模式开关的落地处(由 config 在启动与设置变更时回调)。
//
//   - 打开:日志带微秒与调用位置(Lshortfile),stderr 的内容**同时**写一份到
//     <数据目录>/Logs/dev.log,并打开逐请求 HTTP 日志。
//   - 关闭:恢复 log.LstdFlags 且只写 stderr。
//
// 日志去处:进程 stderr(前台启动时就是终端;systemd 下进 journald)+ 开发模式下的
// <数据目录>/Logs/dev.log。
func applyDevLogMode(on bool) {
	if on {
		log.SetFlags(log.LstdFlags | log.Lmicroseconds | log.Lshortfile)
		if devLogDir != "" {
			_ = os.MkdirAll(devLogDir, 0o755)
			f, err := os.OpenFile(filepath.Join(devLogDir, "dev.log"),
				os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err == nil {
				devLogFile = f
				log.SetOutput(io.MultiWriter(os.Stderr, f))
			} else {
				log.Printf("开发模式:无法打开日志文件 %s: %v(仅输出到 stderr)", devLogDir, err)
			}
		}
		return
	}
	log.SetFlags(log.LstdFlags)
	log.SetOutput(os.Stderr)
	if devLogFile != nil {
		_ = devLogFile.Close()
		devLogFile = nil
	}
}

// devRequestLog 是开发模式下的逐请求日志中间件(方法/路径/状态码/耗时)。
// 关闭开发模式时直接透传,零开销。
func devRequestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !config.DevModeEnabled() {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		log.Printf("[HTTP] %s %s → %d (%s)", r.Method, r.URL.Path, rec.status,
			time.Since(start).Round(time.Millisecond))
	})
}

// statusRecorder 记录响应状态码(仅开发模式使用);Flush 透传给 SSE 用。
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
