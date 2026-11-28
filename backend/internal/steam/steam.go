// Package steam 实现 SteamCMD 游戏服务器:内置游戏注册表(egg)、
// SteamCMD 安装、后台部署(app_update)、部署状态查询。
package steam

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const steamCmdURL = "https://steamcdn-a.akamaihd.net/client/installer/steamcmd_linux.tar.gz"

// Game 一份可部署的 Steam 游戏服务器定义。
type Game struct {
	Key           string        `json:"key"`
	NameCN        string        `json:"name_cn"`
	NameEN        string        `json:"name_en"`
	AppID         string        `json:"appid"`
	ClientAppID   string        `json:"client_appid"`
	Anonymous     bool          `json:"anonymous"`
	DirectInstall bool          `json:"direct_install,omitempty"`
	Ports         []int         `json:"ports"`
	Tip           string        `json:"tip"`
	Author        string        `json:"author,omitempty"`
	Program       string        `json:"program"`
	Args          []string      `json:"args"`
	StopCommand   string        `json:"stop_command"`
	StartupDone   string        `json:"startup_done,omitempty"`
	Variables     []EggVariable `json:"variables,omitempty"`
	EggFile       string        `json:"egg_file,omitempty"`
	// Platform 是这条 egg 定义所属的平台(仓库已按 eggs/<platform>/ 分区,见
	// eggs_repo.go);内置 14 款与内嵌兜底条目为空串。前端用它展示清单平台。
	Platform string `json:"platform,omitempty"`
	// WindowsInstall 表示该游戏装的是 Windows 服务端(proton/wine 启动),
	// 部署时需要 +@sSteamCmdForcePlatformType windows(对齐桌面端)。
	WindowsInstall bool `json:"windows_install,omitempty"`
	// Launcher 是启动所需的保留型包装器(wine/wine64/proton/mono),空串表示原生。
	// 由 egg 的 startup 解析得出(见 eggs_command.go);启动前据此做 wine/proton 依赖自检。
	Launcher string `json:"launcher,omitempty"`
	// NeedsXvfb 表示该 egg 的启动命令依赖 xvfb-run(无头 X server)。
	NeedsXvfb bool `json:"needs_xvfb,omitempty"`
	// WindowsServer 表示启动目标是 Windows 可执行文件(.exe/.bat/.cmd):
	// 这类游戏在 Linux 上必须有 wine/proton,且**没有** Linux 原生服务端可用。
	WindowsServer bool `json:"windows_server,omitempty"`
	// DefaultBranch 是该游戏在 Linux 上**必须**使用的 Steam 分支(空 = public):
	// 部分游戏的 Linux 服务端不在 public 分支发布,不指定分支时 steamcmd 会打印
	// "Success! … fully installed." 却一个文件都不下;用户显式指定分支时以用户为准(见 DeployWith)。
	DefaultBranch string `json:"default_branch,omitempty"`
}

func Games() []Game { return allGames() }

// LinuxGames 返回内置 Linux 游戏注册表(程序/参数为 Linux 二进制)。
func LinuxGames() []Game {
	g := func(key, cn, en, appid, client, tip, program, stop string, ports []int, args ...string) Game {
		return Game{Key: key, NameCN: cn, NameEN: en, AppID: appid, ClientAppID: client,
			Anonymous: true, Ports: ports, Tip: tip, Program: program, Args: args, StopCommand: stop}
	}
	list := []Game{
		g("palworld", "幻兽帕鲁", "Palworld", "2394010", "1623730",
			"默认端口 UDP 8211,建议至少 4GB 内存。",
			"Pal/Binaries/Linux/PalServer-Linux-Shipping", "shutdown",
			[]int{8211}, "-port=8211", "-players=32"),
		g("valheim", "英灵神殿", "Valheim", "896660", "892970",
			"默认端口 2456-2458,密码请在启动参数中修改;需 steam_appid.txt(内容 896660)。",
			"valheim_server.x86_64", "shutdown",
			[]int{2456, 2457, 2458},
			"-nographics", "-batchmode", "-port", "2456", "-name", "CCSL Server",
			"-world", "Dedicated", "-password", "changeme"),
		{
			Key: "terraria", NameCN: "泰拉瑞亚", NameEN: "Terraria",
			AppID: "105600", ClientAppID: "105600", Anonymous: false,
			Ports:   []int{7777},
			Tip:     "需要正版账户登录(SteamCMD 会提示输入),配置文件 serverconfig.txt。",
			Program: "TerrariaServer.bin.x86_64", Args: []string{"-config", "serverconfig.txt"},
			StopCommand: "exit",
		},
		tmodLoaderGame(),
		g("7_days_to_die", "七日杀", "7 Days to Die", "294420", "251570",
			"默认端口 26900-26903,配置文件 serverconfig.xml。",
			"7DaysToDieServer.x86_64", "shutdown",
			[]int{26900, 26901, 26902, 26903}, "-configfile=serverconfig.xml"),
		g("ark_survival_evolved", "方舟:生存进化", "ARK: Survival Evolved", "376030", "346110",
			"第一次启动需要较长时间生成地图,建议预留大量磁盘空间。",
			"ShooterGame/Binaries/Linux/ShooterGameServer", "quit",
			[]int{7777, 7778, 27015, 27020},
			"TheIsland?listen?SessionName=CCSL?MaxPlayers=10?Port=7777?QueryPort=27015",
			"-server", "-log"),
		g("rust", "腐蚀", "Rust", "258550", "252490",
			"推荐至少 12GB 内存,第一次启动生成地图可能较慢。",
			"RustDedicated", "quit",
			[]int{28015, 28016},
			"-batchmode", "+server.port", "28015", "+server.level", "Procedural Map",
			"+server.seed", "1234", "+server.worldsize", "4000", "+server.maxplayers", "10",
			"+server.hostname", "CCSL Server", "+rcon.port", "28016", "+rcon.password",
			"changeme", "+rcon.web", "1"),
		g("counter_strike_2", "反恐精英 2", "Counter-Strike 2", "730", "730",
			"需要 Game Server Login Token (GSLT),通过参数 +sv_setsteamaccount 传入。",
			"game/bin/linuxsteamrt64/cs2", "quit",
			[]int{27015}, "-dedicated", "+map", "de_dust2"),
		g("left_4_dead_2", "求生之路 2", "Left 4 Dead 2", "222860", "550",
			"默认端口 27015,需要正版游戏账户(匿名下载后运行需账号校验)。",
			"srcds_run", "quit",
			[]int{27015}, "-console", "-game", "left4dead2", "-port", "27015", "+map", "c1m1_hotel"),
		g("dont_starve_together", "饥荒:联机版", "Don't Starve Together", "343050", "322330",
			"需要先准备 cluster 目录与 token,配置较复杂。",
			// 64 位 Linux 专服二进制名带 `_x64` 后缀(Steam 元数据里 Windows 版写作
			// `bin64/dontstarve_dedicated_server_nullrenderer_x64.exe`)。
			"bin64/dontstarve_dedicated_server_nullrenderer_x64", "c_shutdown()",
			[]int{10999, 11000}, "-console"),
		{
			Key: "project_zomboid", NameCN: "僵尸毁灭工程", NameEN: "Project Zomboid",
			AppID: "380870", ClientAppID: "108600", Anonymous: true,
			Ports: []int{16261, 16262},
			Tip: "通过 start-server.sh 启动,端口 16261-16262;" +
				"管理员账号默认 admin/changeme,可在「服务器设置 → 启动参数」里修改。",
			Program:     "start-server.sh",
			StopCommand: "quit",
			// 必须带 -adminpassword 等参数,否则服务器会卡在交互式提问上永不监听。
			// 参数名与仓库自带 egg(eggs/egg-project-zomboid.json)一致。
			Args: []string{
				"-servername", "CCSL Server",
				"-adminusername", "admin",
				"-adminpassword", "changeme",
				"-port", "16261",
				"-udpport", "16262",
			},
		},
		// 幸福工厂(Linux 原生):用官方随包发布的 FactoryServer.sh 启动 —— 脚本会把
		// `FactoryGame` 与参数拼给 Engine/Binaries/Linux/FactoryServer-Linux-Shipping,
		// 并负责给本体补执行位,所以参数里不能再重复 `FactoryGame`。
		// 停止命令用 `^C`(Ctrl-C → SIGINT):该专服不响应控制台的 `quit`;
		// `^C` 由 internal/server 的 Stop 转成 0x03 写入 PTY,走 UE 的 RequestExit 优雅退出路径。
		g("satisfactory", "幸福工厂", "Satisfactory", "1690800", "526870",
			"默认端口 7777 (UDP),需先创建服务器配置。",
			"FactoryServer.sh", "^C",
			[]int{7777, 15000, 15777}, "-unattended"),
		g("the_front", "前线", "The Front", "2334200", "2285150",
			"默认端口 27015-27017 (UDP)。",
			// Steam 元数据(appid 2334200)的 Linux launch 项唯一可执行文件是
			// `ProjectWar\Binaries\Linux\TheFrontServer`(oslist=linux)。
			//
			// 参数**必须**给:第一项 `ProjectWar_Start?DedicatedServer` 就是地图 URL,
			// 没有它 UE 服务器不会常驻。这组参数与社区 egg(egg-127)一致,其中容器路径
			// 容器路径在 Linux 版改用服务器目录内的相对路径。
			"ProjectWar/Binaries/Linux/TheFrontServer", "quit",
			[]int{27015, 27016, 27017},
			"ProjectWar_Start?DedicatedServer", "-server", "-game", "-log",
			"-Port=27015", "-BeaconPort=27016", "-QueryPort=27017", "-ShutDownServicePort=27017",
			"-ServerName=CCSL Server", "-ConfigServerName=new", "-UserDir=./TheFrontManager/new/",
			"-OutIPAddress=0.0.0.0", "-MaxQueueSize=50", "-QueueValidTime=120", "-QueueThreshold=10",
			"-ServerFightModeType=0", "-SaveWorldInterval=300", "-Game.MaxFrameRate=35",
			"-ServerPassword="),
		{
			Key: "the_isle", NameCN: "恐龙岛", NameEN: "The Isle",
			AppID: "412680", ClientAppID: "376210", Anonymous: true,
			Ports: []int{7777, 7778, 27015},
			Tip: "默认端口 7777/7778 (UDP)。**Linux 服务端只在 evrima 分支发布**" +
				"(public 分支没有 Linux 内容,steamcmd 会「成功」但一个文件都不下);CCGSL 已默认按 evrima 分支部署。",
			// Steam 元数据(412680)的 linux launch 项就是 `TheIsleServer.sh`;官方脚本
			// 会把 `TheIsle` 作为第一个参数拼给本体,所以这里只写游戏自己的参数。
			Program:     "TheIsleServer.sh",
			StopCommand: "^C",
			// 两个 -ini:Engine:[EpicOnlineServices]:… 参数是专服启动的硬性要求,缺失时
			// 服务器会因 `Unable to initialize EOS platform` 立即退出;取值与仓库自带
			// egg(eggs/egg-the-isle.json)一致,用户可替换成自己的 DedicatedServerClientId/Secret。
			Args: []string{
				"-Port=7777",
				"-ini:Engine:[EpicOnlineServices]:DedicatedServerClientId=xyza7891gk5PRo3J7G9puCJGFJjmEguW",
				"-ini:Engine:[EpicOnlineServices]:DedicatedServerClientSecret=pKWl6t5i9NJK8gTpVlAxzENZ65P8hYzodV8Dqe5Rlc8",
			},
			// public 分支的 linux depot(412682)没有清单,必须走 evrima。
			DefaultBranch: "evrima",
		},
	}
	return list
}

// GameByKey 按 key 查找游戏定义。
func GameByKey(key string) (Game, bool) {
	for _, g := range allGames() {
		if g.Key == key {
			return g, true
		}
	}
	return Game{}, false
}

// DeployOptions 部署参数(变量、分支、账户方式、直链)。
type DeployOptions struct {
	Anonymous bool              // 匿名登录(默认 true)
	Branch    string            // 测试分支 -beta
	Variables map[string]string // egg 变量值(已替换 {{VAR}})
}

// DeployState 一次部署的当前状态。
type DeployState struct {
	Server string `json:"server_name"`
	Game   string `json:"game"`
	AppID  string `json:"appid"`
	// idle / installing / deploying / done / failed / cancelled
	Status string `json:"status"`
	// Progress 是 SteamCMD 输出里解析出的下载百分比(0-100);
	// -1 表示还没解析到(前端据此显示不确定进度条)。
	Progress  float64 `json:"progress"`
	LogTail   string  `json:"log_tail"`
	Error     string  `json:"error,omitempty"`
	StartedAt int64   `json:"started_at"`
}

type Manager struct {
	mu                 sync.Mutex
	directoryGuard     func(server, dir string) (release func(), err error)
	directInstallGuard func(server string, game Game) (dir string, release func(), err error)
	dataDir            string
	state              DeployState
	cancel             context.CancelFunc
	// stopCommand belongs to the current exec.Cmd, not a reusable numeric PGID.
	// Start and callback registration hold mu together; Wait clears the callback.
	stopCommand func() error
	logBuf      *logRing
	busy        bool
	// canceled 记录本次部署是否被用户取消:Cancel 会立即把状态置为 cancelled,
	// 部署 goroutine 结束时不能再把它改回 failed(见 DeployWith)。
	canceled                bool
	committingDirectInstall bool
	// onDone 保存本次部署的完成回调(finishDeploy 用)。
	onDone func(success bool, errMsg string)
	// failureLine 是本次 steamcmd 输出里命中的第一条失败行
	// (ERROR! / Failed installing AppID …),用于把退出码 0 的假成功判成失败。
	failureLine string

	// 配置缓存:Steam.steamCmdPath(见 configuredSteamCmdDir)。
	cfgMu      sync.Mutex
	cfgReadAt  time.Time
	cfgCmdPath string
}

type logRing struct {
	mu  sync.Mutex
	buf []byte
}

func (r *logRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.buf = append(r.buf, p...)
	if len(r.buf) > 32*1024 {
		r.buf = r.buf[len(r.buf)-32*1024:]
	}
	r.mu.Unlock()
	return len(p), nil
}

func (r *logRing) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.buf)
}

func New(dataDir string) *Manager {
	// egg 清单注册表:把「仓库按平台拉取 + 落盘缓存 + 内嵌兜底」接到数据目录上。
	// 幂等且只读缓存不做网络请求;抓取由 GET /api/steam/games?refresh=1 在后台触发
	// (见 internal/api/steam_eggs.go)。
	InitEggRegistry(dataDir)
	return &Manager{dataDir: dataDir, logBuf: &logRing{}}
}

// EggStatus 返回当前 egg 清单的来源与新鲜度(steam 页展示「清单:仓库/缓存」)。
func (m *Manager) EggStatus() EggStatus { return EggStatusNow() }

// RefreshEggsAsync 触发一次后台抓取(去抖 + 单飞合并),返回是否真的启动了抓取。
func (m *Manager) RefreshEggsAsync(reason string) bool {
	return EnsureEggRefresh(reason)
}

func (m *Manager) SteamCmdDir() string {
	if p := m.configuredSteamCmdDir(); p != "" {
		if !filepath.IsAbs(p) {
			// 相对路径按数据目录解析(而不是进程 CWD)。
			p = filepath.Join(m.dataDir, p)
		}
		return filepath.Clean(p)
	}
	return filepath.Join(m.dataDir, "SteamCMD")
}

// configuredSteamCmdDir 读取配置里的 Steam.steamCmdPath(空 = 用 <数据目录>/SteamCMD),
// 配置里指向别处时以配置为准。
// 每 2 秒最多读一次配置文件:状态接口每秒轮询,不能每次调用都读盘。
func (m *Manager) configuredSteamCmdDir() string {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	if time.Since(m.cfgReadAt) < 2*time.Second {
		return m.cfgCmdPath
	}
	m.cfgReadAt = time.Now()
	m.cfgCmdPath = ""
	raw, err := os.ReadFile(filepath.Join(m.dataDir, "CCGSL_Config.json"))
	if err != nil {
		return ""
	}
	var root struct {
		Steam struct {
			SteamCmdPath string `json:"steamCmdPath"`
		} `json:"Steam"`
	}
	if json.Unmarshal(raw, &root) != nil {
		return ""
	}
	m.cfgCmdPath = strings.TrimSpace(root.Steam.SteamCmdPath)
	return m.cfgCmdPath
}

// Installed SteamCMD 是否已就绪。
func (m *Manager) Installed() bool {
	_, err := os.Stat(filepath.Join(m.SteamCmdDir(), "steamcmd.sh"))
	return err == nil
}

// Ready distinguishes unpacked SteamCMD from a successfully bootstrapped install.
func (m *Manager) Ready() bool {
	return m.Installed() && m.steamCmdRuntimeReady() == nil && !m.needsWarmUp()
}

// Install 下载解压 SteamCMD(约 3MB,akamai 官方 CDN)。
func (m *Manager) Install(ctx context.Context) error {
	return m.InstallWithProgress(ctx, nil)
}

// InstallProgress 报告 SteamCMD 安装进度(received 已下载字节,total 总字节,<=0 未知)。
type InstallProgress func(received, total int64)

// InstallWithProgress 与 Install 相同,但支持进度回调与 ctx 取消(供任务中心使用)。
func (m *Manager) InstallWithProgress(ctx context.Context, progress InstallProgress) error {
	if m.Ready() {
		return nil
	}
	dir := m.SteamCmdDir()
	if !m.Installed() {
		if err := m.unpackSteamCmd(ctx, dir, progress); err != nil {
			return err
		}
	}
	if err := m.steamCmdRuntimeReady(); err != nil {
		return err
	}
	if !m.warmUpSteamCmd(ctx, progress) {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("SteamCMD 自更新失败(无法连接 Steam 更新服务器)。" +
			"请检查服务器网络/代理后重试;若已手动装好 SteamCMD,可在「设置」里指向已有目录")
	}
	m.markWarmed()
	m.copySteamClientSDK(dir)
	return nil
}

func (m *Manager) unpackSteamCmd(ctx context.Context, dir string, progress InstallProgress) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tarPath := filepath.Join(dir, "steamcmd_linux.tar.gz")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, steamCmdURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0 (Steam)")
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	out, err := os.Create(tarPath)
	if err != nil {
		return err
	}
	buf := make([]byte, 128*1024)
	total := resp.ContentLength
	var got int64
	lastTick := time.Now()
	for {
		if cerr := ctx.Err(); cerr != nil {
			out.Close()
			_ = os.Remove(tarPath)
			return cerr
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				out.Close()
				_ = os.Remove(tarPath)
				return werr
			}
			got += int64(n)
			if progress != nil && time.Since(lastTick) >= 150*time.Millisecond {
				progress(got, total)
				lastTick = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			_ = os.Remove(tarPath)
			return rerr
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	if progress != nil {
		progress(got, total)
	}
	if err := extractTarGzCtx(ctx, tarPath, dir); err != nil {
		_ = os.Remove(tarPath)
		return err
	}
	_ = os.Remove(tarPath)

	return nil
}

func copyFile(src, dst string) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	return io.Copy(out, in)
}

func extractTarGz(tarPath, dest string) error {
	return extractTarGzCtx(context.Background(), tarPath, dest)
}

// extractTarGzCtx 是 extractTarGz 的可取消版本(任务中心取消 SteamCMD 安装时用)。
func extractTarGzCtx(ctx context.Context, tarPath, dest string) error {
	f, err := os.Open(tarPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.FromSlash(hdr.Name))
		if !strings.HasPrefix(filepath.Clean(target), filepath.Clean(dest)+string(os.PathSeparator)) {
			return fmt.Errorf("非法 tar 路径: %s", hdr.Name)
		}
		mode := hdr.FileInfo().Mode()
		if mode&0o111 != 0 {
			mode = 0o755
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			_ = os.MkdirAll(target, mode|0o700)
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
		}
	}
}

// Status 返回当前部署状态与 SteamCMD 安装状态。
func (m *Manager) Status() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.state
	st.LogTail = m.logBuf.String()
	return map[string]any{
		"steamcmd_installed": m.Ready(),
		"deploy":             st,
	}
}

// Deploy 后台启动 app_update 部署(生命周期独立于调用方请求;
// Cancel() 可中断)。onDone 在部署完成/失败后调用一次。
func (m *Manager) Deploy(ctx context.Context, serverName, gameKey, serverDir string, onDone func(success bool, errMsg string)) error {
	return m.DeployWith(ctx, serverName, gameKey, serverDir, DeployOptions{Anonymous: true}, onDone)
}

// DeployWith 带参数部署(变量替换、分支、登录方式)。
func (m *Manager) DeployWith(ctx context.Context, serverName, gameKey, serverDir string, opt DeployOptions, onDone func(success bool, errMsg string)) error {
	game, ok := GameByKey(gameKey)
	if !ok {
		if g, ok2 := GameByAppID(gameKey); ok2 {
			game, ok = g, true
		}
	}
	if !ok {
		return fmt.Errorf("未知游戏: %s", gameKey)
	}
	if game.DirectInstall {
		if err := ValidateDirectInstall(game, opt.Branch, opt.Variables); err != nil {
			return err
		}
	}
	managedCryofall := cryofallStockDefinition(game) && cryofallStockLaunch(game.Program, ResolveArgs(game, opt.Variables))
	if managedCryofall {
		if err := cryofallPlatformError(); err != nil {
			return err
		}
	}
	serverDir, release, err := m.acquireDeploymentDirectory(serverName, serverDir, game)
	if err != nil {
		return err
	}
	transferred := false
	defer func() {
		if !transferred {
			release()
		}
	}()
	m.mu.Lock()
	if m.busy {
		m.mu.Unlock()
		return fmt.Errorf("已有部署任务进行中")
	}
	if !game.DirectInstall {
		if !m.Installed() {
			m.mu.Unlock()
			return fmt.Errorf("SteamCMD 未安装,请先安装")
		}
		if err := m.steamCmdRuntimeReady(); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	m.busy = true
	m.stopCommand = nil
	m.canceled = false
	m.committingDirectInstall = false
	m.onDone = onDone
	m.failureLine = ""
	m.logBuf.mu.Lock()
	m.logBuf.buf = nil
	m.logBuf.mu.Unlock()
	m.state = DeployState{
		Server: serverName, Game: gameKey, AppID: game.AppID,
		Status: "deploying", Progress: -1, StartedAt: time.Now().Unix(),
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.mu.Unlock()

	requestedVersion := opt.Variables["VERSION"]
	transferred = true
	go func() {
		defer cancel()
		defer func() {
			release()
			m.mu.Lock()
			m.busy = false
			m.committingDirectInstall = false
			m.stopCommand = nil
			m.mu.Unlock()
		}()

		if game.DirectInstall {
			m.logf("正在安装 GitHub 官方 tModLoader 服务端及私有 .NET 8")
			err := installTmodLoader(ctx, serverDir, requestedVersion, m.setProgress, m.commitDirectInstall)
			if err != nil {
				m.finishDeploy(false, err.Error())
			} else {
				m.logf("部署完成:" + serverName)
				m.finishDeploy(true, "")
			}
			return
		}

		// (0) Windows 服务端运行依赖自检:缺 wine/proton/xvfb 时**只提示不打断**
		// (硬拦截在「启动」那一步,见 internal/server 的启动前置校验;CCGSL 不装系统包)。
		if derr := CheckWindowsLaunchDeps(game.Program, game.NeedsXvfb, ResolveArgs(game, nil)); derr != nil && !managedCryofall {
			m.logf("依赖提示:" + derr.Error())
		}
		// (0b) 补 steamclient.so:UE 专服(Palworld/幸福工厂)缺它会刷上百行
		// SteamAPI_Init 失败(见 EnsureSteamClientSDK)。
		if note, serr := EnsureSteamClientSDK(m.dataDir, serverDir); serr != nil {
			m.logf("警告:steamclient.so 补拷失败: " + serr.Error())
		} else if note != "" {
			m.logf("已修复 Steam API 运行库:" + note)
		}

		// (1) 首次运行预热:SteamCMD 第一次执行会自更新并重启自身(`steamcmd.sh` 用
		// MAGIC_RESTART_EXITCODE=42 + exec 自我重启),真实会话会因此脱离本次调用;
		// 先跑一次空运行 `steamcmd +quit` 让自更新落地。仅在真 steamcmd 本体存在
		// 且还没预热过时做,避免影响替身/测试脚本。
		if m.needsWarmUp() {
			m.logf("正在检查 SteamCMD 更新…")
			res := m.runSteamCmd(ctx, []string{"+quit"})
			if m.isCanceled() || ctx.Err() != nil {
				m.finishDeploy(false, "已取消")
				return
			}
			if res.err != nil || res.sawFailure {
				m.finishDeploy(false, "SteamCMD 自更新检查失败: "+deployErrText(res))
				return
			}
			m.markWarmed()
		}

		// 登录方式:**始终匿名登录**(即便 egg 标了「需要正版账号」也只打印提示),
		// 不能生成裸 `+login` ——
		// steamcmd 会把下一个参数当用户名并以 exit status 4 退出。
		login := "+login anonymous"
		if !opt.Anonymous && !game.Anonymous {
			m.logf("提示:该游戏可能不支持匿名下载,CCSL 将先尝试匿名登录;" +
				"若失败,请在服务器上用 SteamCMD 终端手动登录后再重试。")
		}
		// force_install_dir 必须在 login 之前,否则 steamcmd 会警告
		// "Please use force_install_dir before logon!" 并让 app_update 以 "Missing configuration" 失败。
		args := []string{"+force_install_dir", serverDir}
		args = append(args, strings.Fields(login)...)
		args = append(args, "+@ShutdownOnFailedCommand", "1", "+@NoPromptForPassword", "1")
		if game.WindowsInstall {
			// proton/wine 启动的 Windows 服务端:必须下 Windows depot,
			// 否则装出来的目录和启动程序对不上。
			args = append(args, "+@sSteamCmdForcePlatformType", "windows")
		}
		args = append(args, "+app_update", game.AppID)
		// 分支:用户显式指定优先;否则用游戏定义里的 DefaultBranch。
		branch := strings.TrimSpace(opt.Branch)
		if branch == "" && strings.TrimSpace(game.DefaultBranch) != "" {
			branch = strings.TrimSpace(game.DefaultBranch)
			m.logf("提示:「" + game.NameCN + "」的 Linux 服务端不在 public 分支发布," +
				"已自动改用官方分支 -beta " + branch + " 部署(如需其它分支请在部署时指定)")
		}
		if branch != "" {
			args = append(args, "-beta", branch)
		}
		args = append(args, "validate", "+quit")
		m.logf("> steamcmd " + strings.Join(args, " "))

		// (2) app_update:失败可重试(deployMaxAttempts 次 × deployRetryDelay)。
		// 只重试瞬时错误(如 Steam 侧对匿名 appinfo 的临时拒绝 → "Missing configuration");
		// 参数错误/缺 32 位运行库之类的确定性错误不重试。
		var lastErr string
		success := false
		for attempt := 1; attempt <= deployMaxAttempts; attempt++ {
			if attempt > 1 {
				m.logf("部署失败(" + lastErr + "),30 秒后自动重试(第 " +
					strconv.Itoa(attempt) + "/" + strconv.Itoa(deployMaxAttempts) + " 次)…")
				if !m.sleepInterruptible(ctx, deployRetryDelay) {
					break // 被取消
				}
				m.logf("> 自动重试第 " + strconv.Itoa(attempt) + " 次")
			}
			res := m.runSteamCmd(ctx, args)
			if m.isCanceled() {
				break
			}
			if res.err != nil {
				lastErr = deployErrText(res)
				if !res.retryable() {
					break
				}
				continue
			}
			if res.sawFailure {
				// steamcmd 可能以 0 退出但 app_update 其实失败,
				// 按输出里的 ERROR! / Failed installing AppID 判定(见 deployFailureRe)。
				lastErr = res.failureText()
				if !res.retryable() {
					break
				}
				continue
			}
			// (3) 产物校验:steamcmd 可能「成功退出但一个字节都没下」(AppID 不支持匿名
			// 下载 → 0 mounted depots,只生成空的 appmanifest);校验 appmanifest_<appid>.acf
			// 与安装目录里是否有真实文件,否则假成功会写进服务器记录。
			if verr := verifyInstallArtifacts(serverDir, game.AppID); verr != nil {
				lastErr = verr.Error()
				m.logf("警告:" + lastErr)
				if !isRetryableInstallGap(res) {
					break
				}
				continue
			}
			if err := verifyGameVariant(serverDir, game, branch); err != nil {
				lastErr = err.Error()
				m.logf("警告:" + lastErr)
				break
			}
			success = true
			break
		}

		if m.isCanceled() {
			m.finishDeploy(false, "已取消")
			return
		}
		if success && managedCryofall {
			m.logf("正在准备 CryoFall 私有 .NET 6.0.36 运行时…")
			m.setProgress(-1)
			if err := prepareCryofallRuntime(ctx, serverDir, m.setProgress); err != nil {
				m.finishDeploy(false, "无法准备 CryoFall 私有 .NET 运行时: "+err.Error())
				return
			}
		}
		if success {
			m.logf("部署完成:" + serverName)
			m.finishDeploy(true, "")
			return
		}
		if lastErr == "" {
			lastErr = "未知错误"
		}
		m.finishDeploy(false, lastErr)
	}()
	return nil
}

const (
	// deployMaxAttempts 是 app_update 的最大尝试次数(3)。
	deployMaxAttempts = 3
	// warmedMarker 记录 SteamCMD 已经完成过一次自更新自检。
	warmedMarker = ".ccgsl-warmed"
)

// deployRetryDelay 是重试间隔(30 秒);是变量而非常量,便于测试改小(见 deploy_retry_test.go)。
var deployRetryDelay = 30 * time.Second

// finishDeploy 写终态并回调 onDone。取消优先于一切(不能把 cancelled 覆盖成 failed)。
func (m *Manager) finishDeploy(success bool, errMsg string) {
	m.mu.Lock()
	if m.canceled {
		m.state.Status = "cancelled"
		m.state.Error = "已取消"
		m.state.Progress = -1
	} else if success {
		m.state.Status = "done"
		m.state.Error = ""
		m.state.Progress = 100
	} else {
		m.state.Status = "failed"
		m.state.Error = errMsg
		m.state.Progress = -1
	}
	okFlag := m.state.Status == "done"
	finalMsg := m.state.Error
	done := m.onDone
	m.mu.Unlock()
	if done != nil {
		done(okFlag, finalMsg)
	}
}

func (m *Manager) isCanceled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.canceled
}

// sleepInterruptible 可被取消打断的等待;返回 false 表示等待期间被取消。
func (m *Manager) sleepInterruptible(ctx context.Context, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if m.isCanceled() || ctx.Err() != nil {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
	return !m.isCanceled() && ctx.Err() == nil
}

// logf 往部署日志环形缓冲追加一行(带换行)。
func (m *Manager) logf(line string) {
	_, _ = m.logBuf.Write([]byte(line + "\n"))
}

// needsWarmUp 判断是否需要先跑一次 `+quit` 让 SteamCMD 自更新落地:
// 仅对真实 SteamCMD(存在 linux32/steamcmd 本体)且尚未预热过时返回 true,替身脚本不受影响。
func (m *Manager) needsWarmUp() bool {
	if _, err := os.Stat(filepath.Join(m.SteamCmdDir(), warmedMarker)); err == nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(m.SteamCmdDir(), "linux32", "steamcmd")); err != nil {
		return false
	}
	return true
}

// markWarmed 记录自更新自检已完成。
func (m *Manager) markWarmed() {
	_ = os.WriteFile(filepath.Join(m.SteamCmdDir(), warmedMarker), []byte(time.Now().Format(time.RFC3339)+"\n"), 0o644)
}

// runSteamCmd 执行一次 steamcmd 调用。要点:
//  1. 把进程放进独立进程组(Setpgid),由这个 exec.Cmd 自己的 Cancel 一次性结束整组。
//     steamcmd.sh 会 spawn 真正的 steamcmd 本体,只给脚本发信号会留下孤儿进程。
//  2. 输出写进真实文件而不是管道:os/exec 在 Stdout/Stderr 不是 *os.File 时会起拷贝
//     协程,cmd.Wait() 必须等它读到 EOF;孤儿子进程只要还持有管道写端,Wait() 就会一直
//     卡住。写文件则 Wait 只等目标进程本身退出;文件内容由 pumpDeployLog 增量读出来
//     喂给日志环形缓冲。
func (m *Manager) runSteamCmd(ctx context.Context, args []string) steamCmdResult {
	// 本次运行的失败行必须在**开始前**清空:failureLine 是 Manager 级字段,而
	// noteFailureLines 只在它为空时记录第一行,残留的旧失败行会把后面已成功的
	// 尝试一并判成失败。每次调用只报告**本次**进程输出里的失败行。
	m.mu.Lock()
	m.failureLine = ""
	m.mu.Unlock()

	cmd := exec.CommandContext(ctx, "./steamcmd.sh", args...)
	cmd.Dir = m.SteamCmdDir()
	setProcessGroup(cmd)

	logPath := filepath.Join(m.SteamCmdDir(), "logs", deployLogName)
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	logFile, logErr := os.Create(logPath)
	if logErr != nil {
		// 兜底:拿不到日志文件就退回管道(此时仅剩进程组兜底,Cancel 仍能杀掉整组)。
		logPath = ""
		cmd.Stdout = m.logBuf
		cmd.Stderr = m.logBuf
	} else {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	m.mu.Lock()
	startErr := ctx.Err()
	if startErr == nil && m.canceled {
		startErr = context.Canceled
	}
	if startErr == nil {
		startErr = cmd.Start()
	}
	if startErr == nil {
		m.stopCommand = cmd.Cancel
	}
	m.mu.Unlock()
	if startErr != nil {
		if logFile != nil {
			_ = logFile.Close()
			_ = os.Remove(logPath)
		}
		return steamCmdResult{err: startErr, startErr: true}
	}
	var stop, drained chan struct{}
	if logFile != nil {
		stop, drained = make(chan struct{}), make(chan struct{})
		go func() { defer close(drained); m.pumpDeployLog(logPath, stop) }()
	}
	err := cmd.Wait()
	m.mu.Lock()
	m.stopCommand = nil
	m.mu.Unlock()
	if logFile != nil {
		close(stop)
		<-drained // 等日志泵把最后一段输出排空,再删文件
		_ = logFile.Close()
		_ = os.Remove(logPath)
	}
	m.mu.Lock()
	line := m.failureLine
	m.mu.Unlock()
	return steamCmdResult{err: err, sawFailure: line != "", failureLine: line}
}

// pumpDeployLog 增量读取部署输出文件,写进日志环形缓冲并解析进度。
// 读的是普通文件(不是管道),所以子进程没退出也不会阻塞调用方;
// stop 关闭后再 read 一次把剩余输出排空。
func (m *Manager) pumpDeployLog(path string, stop <-chan struct{}) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := &progressScanner{}
	buf := make([]byte, 32*1024)
	var off int64
	read := func() {
		for {
			n, err := f.ReadAt(buf, off)
			if n > 0 {
				off += int64(n)
				chunk := buf[:n]
				_, _ = m.logBuf.Write(chunk)
				if pct, ok := sc.feed(chunk); ok {
					m.setProgress(pct)
				}
				// steamcmd 即便 app_update 失败也可能以 0 退出,
				// 必须按输出里的 ERROR! / Failed installing AppID 判定失败。
				m.noteFailureLines(chunk)
			}
			if err != nil {
				return // io.EOF:暂时读完了,下一轮再读
			}
		}
	}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			read()
			if pct, ok := sc.flush(); ok {
				m.setProgress(pct)
			}
			return
		case <-tick.C:
			read()
		}
	}
}

// setProgress 只在部署进行中更新进度,避免取消/完成后被迟到的解析结果覆盖。
func (m *Manager) setProgress(pct float64) {
	if pct > 100 {
		pct = 100
	}
	m.mu.Lock()
	if m.state.Status == "deploying" || m.state.Status == "installing" {
		m.state.Progress = pct
	}
	m.mu.Unlock()
}

// progressRE 匹配 SteamCMD 的进度行,例如:
//
//	Update state (0x61) downloading, progress: 4.00 (400000 / 10000000)
var progressRE = regexp.MustCompile(`progress:\s*([0-9]+(?:\.[0-9]+)?)(?:\s*\(\s*([0-9]+)\s*/\s*([0-9]+)\s*\))?`)

// progressScanner 从输出流里解析最新进度;半行(还没换行)会被缓存到下一次 feed。
type progressScanner struct{ carry string }

const maxProgressCarry = 8 * 1024

func (p *progressScanner) feed(chunk []byte) (float64, bool) {
	s := p.carry + string(chunk)
	idx := strings.LastIndexAny(s, "\r\n")
	if idx < 0 {
		if len(s) > maxProgressCarry {
			s = s[len(s)-maxProgressCarry:]
		}
		p.carry = s
		return 0, false
	}
	p.carry = s[idx+1:]
	return parseProgress(s[:idx])
}

func (p *progressScanner) flush() (float64, bool) {
	if p.carry == "" {
		return 0, false
	}
	pct, ok := parseProgress(p.carry)
	p.carry = ""
	return pct, ok
}

// parseProgress 从一段文本里取最后一条 progress 记录的百分比:
// 优先用收到的字节/总字节算(progress: 4.00 (400000 / 10000000) → 4%),
// 没有括号数字时退回用 progress: 后面的数字。
func parseProgress(s string) (float64, bool) {
	ms := progressRE.FindAllStringSubmatch(s, -1)
	if len(ms) == 0 {
		return 0, false
	}
	last := ms[len(ms)-1]
	pct := -1.0
	if last[2] != "" && last[3] != "" {
		got, err1 := strconv.ParseFloat(last[2], 64)
		total, err2 := strconv.ParseFloat(last[3], 64)
		if err1 == nil && err2 == nil && total > 0 {
			pct = got * 100 / total
		}
	}
	if pct < 0 {
		if v, err := strconv.ParseFloat(last[1], 64); err == nil {
			pct = v
		}
	}
	if pct < 0 {
		return 0, false
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

// Cancel 取消进行中的部署:状态立刻置为 cancelled(不等 steamcmd 进程退出),
// 然后杀掉整个进程组,确保没有 steamcmd 孤儿进程继续下载。
//
// 没有运行中的部署时它兼作「清除部署记录」:把状态机复位为 idle 并清空日志
// (任务中心的清除按钮复用 POST /api/steam/cancel,见 api/tasks.go 的 ClearURL)。
func (m *Manager) Cancel() bool {
	m.mu.Lock()
	if m.committingDirectInstall {
		m.mu.Unlock()
		return false
	}
	c := m.cancel
	stopCommand := m.stopCommand
	running := m.busy && !m.canceled
	if running {
		m.canceled = true
		m.state.Status = "cancelled"
		m.state.Error = "已取消"
		m.state.Progress = -1
	} else if !m.busy {
		// busy==false 说明部署 goroutine 已收尾(终态已写好),复位安全;
		// busy 且 canceled 表示第一次取消还在收尾,不能动状态。
		m.state = DeployState{Status: "idle", Progress: -1}
		m.canceled = false
		m.cancel = nil
		m.logBuf.mu.Lock()
		m.logBuf.buf = nil
		m.logBuf.mu.Unlock()
	}
	m.mu.Unlock()
	if !running {
		return true // 没有进行中的部署,不再取消上一条命令。
	}
	// Signal the owned group before returning, including application shutdown
	// immediately followed by os.Exit. Reaping remains in cmd.Wait, not this call.
	if stopCommand != nil {
		_ = stopCommand()
	}
	if c != nil {
		c()
	}
	return true
}

// 部署结果判定。

type steamCmdResult struct {
	err         error
	startErr    bool // 进程都没起来(缺 32 位运行库、路径错误…)
	sawFailure  bool // 输出里出现 ERROR! / Failed installing AppID
	failureLine string
}

// deployFailureRe 匹配 steamcmd 输出里的失败标志。
// 真实 SteamCMD 的失败行长这样:
//
//	ERROR! Failed to install app '2430930' (Missing configuration)
//	ERROR! Failed to install app '999999999' (Missing configuration)
var deployFailureRe = regexp.MustCompile(`(?i)(ERROR!|Failed installing AppID|Failed to install app| steamcmd needs to be online)`)

func (m *Manager) noteFailureLines(chunk []byte) {
	m.mu.Lock()
	already := m.failureLine != ""
	m.mu.Unlock()
	if already {
		return
	}
	for _, line := range strings.Split(string(chunk), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if deployFailureRe.MatchString(line) {
			m.mu.Lock()
			if m.failureLine == "" {
				m.failureLine = line
			}
			m.mu.Unlock()
			return
		}
	}
}

func (r steamCmdResult) failureText() string {
	if r.failureLine == "" {
		return "steamcmd 报告失败(退出码 0)"
	}
	low := strings.ToLower(r.failureLine)
	if strings.Contains(low, "missing configuration") {
		return "Steam 侧拒绝了匿名 appinfo(Missing configuration):" + r.failureLine +
			"。这通常是 Steam 的临时限流,请稍后重试;若一直失败,该 AppID 可能需要正版账号登录。"
	}
	// `ERROR! Failed to install app '412220' (No subscription)`:匿名账号对该 AppID
	// 没有许可。这类 AppID 多是**客户端包**(游戏本体),如 DDNet 412220、泰拉瑞亚 105600。
	if strings.Contains(low, "no subscription") {
		return "该 AppID 需要**拥有它的 Steam 账号**才能下载(匿名登录没有这个 AppID 的许可):" + r.failureLine +
			"。" + noSubscriptionHint
	}
	if strings.Contains(low, "app not available") || strings.Contains(low, "does not exist") ||
		strings.Contains(low, "unknown app") {
		return "该 AppID 在 Steam 上不存在或当前不可下载:" + r.failureLine + "。请核对 AppID 是否写错。"
	}
	return r.failureLine
}

// noSubscriptionHint 是「匿名下载拿不到许可」时可执行的下一步:steam 部署始终
// 匿名登录,而账号登录需要用户在终端交互输入密码 + Steam Guard 验证码,面板不能代填。
const noSubscriptionHint = "这类 AppID 通常是「游戏本体(客户端包)」而不是专用服务端包。" +
	"可选做法:① 在服务器上执行 `<SteamCMD目录>/steamcmd.sh +login <你的Steam账号>` 手动登录一次" +
	"(需输入密码与 Steam Guard 验证码,CCGSL 不会代填),成功后再回来部署;" +
	"② 若这款游戏另有「专用服务端」AppID(名称常带 Dedicated Server),请改用那个 AppID 部署。"

// retryable 判断这次失败是否值得重试(只对瞬时错误重试):
// 参数/环境类确定性错误(缺库、参数错、AppID 不存在)不重试。
func (r steamCmdResult) retryable() bool {
	if r.startErr {
		return false
	}
	low := strings.ToLower(r.failureLine)
	if strings.Contains(low, "missing configuration") {
		return true
	}
	if r.err == nil {
		return false
	}
	msg := strings.ToLower(r.err.Error())
	for _, kw := range []string{"missing configuration", "timeout", "timed out", "connection reset",
		"connection refused", "eof", "no such host", "temporary failure", "broken pipe"} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

// isRetryableInstallGap 判断「产物校验没过」是否值得重试。
// 只在输出里出现网络类错误时重试(下载中途断流);「0 mounted depots / 需要账号」
// 这类是确定性的,重试没意义。
func isRetryableInstallGap(res steamCmdResult) bool {
	low := strings.ToLower(res.failureLine + " " + errorText(res.err))
	return strings.Contains(low, "timeout") || strings.Contains(low, "timed out") ||
		strings.Contains(low, "connection reset") || strings.Contains(low, "eof")
}

// deployErrText 把退出错误转成给用户看的文案(取消统一显示「已取消」)。
func deployErrText(res steamCmdResult) string {
	if res.sawFailure {
		return res.failureText()
	}
	err := res.err
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		return "steamcmd 异常退出"
	}
	// `exit status 127` 这类裸退出码对用户毫无信息量,补上可排查方向。
	if strings.Contains(msg, "exit status 127") {
		return "SteamCMD 无法运行(exit status 127):系统缺少 32 位运行库(SteamCMD 本体是 i386 程序)。" +
			steamCmdRuntimeHint()
	}
	if strings.Contains(msg, "exit status 4") {
		return "SteamCMD 登录失败(exit status 4):该 AppID 可能不支持匿名下载," +
			"需要先用拥有该游戏的 Steam 账号在 SteamCMD 终端手动登录。" +
			"请查看上方部署日志确认具体原因。"
	}
	if strings.Contains(msg, "exit status 1") {
		return "SteamCMD 退出码 1:" + msg + "(请查看上方部署日志定位具体原因)"
	}
	return msg
}

// deployLogName 是最近一次部署的完整输出文件(便于失败后排查,不含 GB 级数据)。
const deployLogName = "ccgsl-deploy-last.log"
