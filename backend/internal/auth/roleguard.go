package auth

// roleguard.go 实现「普通用户(role=user)对本面板只读」的授权模型。
//
// 策略(用户裁定,见 PRIVILEGE-MODEL.md §1):
//   - 任何**改变状态**的请求都需要管理员;读请求对登录用户开放;
//   - 少数几处必须例外(登录/登出/改自己的口令/引导窗口),见下面的 bucket 注释。
//
// 为什么是显式的 (method, path) 表,而不是「POST 就要 admin」这类启发式 ——
// 表里三行反例直接证明启发式两个方向都会错:
//   - #30 POST /api/cloudsave/restore/preview 是 POST,但零写零下载的预检 → 必须放行;
//   - #23 GET /api/cloudsave/list 是 GET,但会写本地自动备份历史 → 仍然放行(具名例外,见该行注释);
//   - #120 GET /api/steam/games 是 GET,但 ?refresh=1 会落盘缓存 → 仍然放行(缓存无特权含义)。
// 因此判定必须逐行按**效果**分类。
//
// 生效位置:auth.Store.Gate 里、CSRF 开关关闭之后、next.ServeHTTP 之前。
// 顺序有三个不可动的理由(见 PRIVILEGE-MODEL.md §3.1/§3.4):
//   1) 在认证之后 —— 匿名请求仍是 401,绝不会被改写成 403;
//   2) 在 CSRF 之后 —— 非管理员漏带 X-CCGSL-Client 仍是 403「缺少客户端标识头」;
//   3) 在 isAuthPath/bootstrapAllowed 豁免之后 —— 所以 /api/auth/* 与引导窗口内的
//      路由走不到这里,必须各自在别处兜住(见下面 bucketInHandlerAdmin / 引导窗口说明)。
//
// 403 正文用 auth.go 既有的 writeErr 编码器写法(json.NewEncoder 会补一个换行),
// 与 requireAdmin(auth.go)/ restartSystem(internal/api/restart.go)逐字节一致,
// 这样 ROUTES.md §5.1 量到的行仍可复现。
//
// 统计(161 条注册路由):
//   - bucketAdmin            80  ← 闸门直接拦
//   - bucketBootstrapThenAdmin 1 ← #159:引导窗口内放行,窗口关闭后由闸门拦(共 81 行受闸门保护)
//   - bucketInHandlerAdmin    4  ← /api/auth/users*:路径被 isAuthPath 前缀豁免,
//                                  只能由 handler 里的 requireAdmin 拦(不许删)
//   - bucketMCPDispatch       1  ← POST /mcp:一条路由 47 个工具,闸门看不见工具名,
//                                  必须放在 mcp.dispatch 里按工具判(JSON-RPC -32003)。
//                                  ⚠ 千万不要把 /mcp 加进闸门表,否则 26 个只读工具一起被 403。
//   - bucketUserAllowed      66  ← 普通读 + #6 改自己口令 + #23/#30 两个具名例外 + #12/#19
//   - bucketUserRedacted      1  ← #80 GET /api/settings:可达但 handler 脱敏密钥值
//   - bucketBootstrapThenUser 2  ← #152/#158:引导窗口内放行,之后是普通读
//   - bucketBootstrap         6  ← 永远匿名可用
//   → ADMIN-ONLY 桶合计 = 80 + 4 + 1 = 85;受保护行(再算上引导窗口关闭后的 #159)= 86。
//     对非管理员开放 = 66(普通读 + #6 + #23/#12/#19 三条具名只读)+ 1(#80 脱敏)= 67,
//     再加引导后转读的 #152/#158 = 69 条可达读。
//
// 与 PRIVILEGE-MODEL §1.1 的 88/64/9 的三处差额(都是**有意**的、逐条记录在此):
//   - #50 GET /api/system/logs:该行的桶单元格写的是 ADMIN-ONLY,但它自己的判据
//     (DEF-30 已把创建 <data>/logs 的副作用删掉)与 §1.3/§5.3/§6.4 都写"USER-ALLOWED" —— 按后者;
//   - #80 GET /api/settings:裁定为「可达但脱敏」(否则外壳的主题/语言对非管理员静默失效);
//   - #23/#12/#19:裁定为只读(#23 是具名例外;#12 经重判确认纯读,#19 是 AI 页门禁卡片
//     的唯一数据来源)。

import (
	"net/http"
	"strings"
)

const (
	// RoleAdmin 是唯一的特权角色(role 只由管理员通过 /api/auth/users 变更)。
	RoleAdmin = "admin"
	// RoleUser 是普通用户:对面板只读。
	RoleUser = "user"
	// AdminRequiredMessage 是**逐字节**被量过的 403 正文(见 ROUTES.md §5.1 / IDENT ID-SEC-01)。
	AdminRequiredMessage = "需要管理员权限"
)

// bucket 是每条注册路由在「只读策略」下的归类。刻意把「由谁执行」写进桶名,
// 因为这个区分是结构性的:闸门表覆盖不到的 5 行必须由别的机制兜住。
type bucket string

const (
	// bucketAdmin:非管理员一律 403 AdminRequiredMessage(闸门执行)。
	bucketAdmin bucket = "admin"
	// bucketInHandlerAdmin:闸门覆盖不到(/api/auth/users* 前缀被 isAuthPath 豁免),
	// 由 handler 内的 requireAdmin 执行 —— 见 TestAuthUsersRoutesKeepInlineRequireAdmin。
	bucketInHandlerAdmin bucket = "in-handler-admin"
	// bucketMCPDispatch:由 mcp.dispatch 按被调用的工具执行(见 internal/mcp/roleguard.go)。
	bucketMCPDispatch bucket = "mcp-dispatch"
	// bucketUserAllowed:登录用户即可(含读 + 两个强制例外 #6 改自己口令、#30 云存档预检)。
	bucketUserAllowed bucket = "user"
	// bucketUserRedacted:可达,但 handler 对非管理员脱敏(目前只有 GET /api/settings)。
	bucketUserRedacted bucket = "user-redacted"
	// bucketBootstrap:匿名可用,与角色无关,而且**永远如此**(登录/登出/引导探针/
	// 健康检查/SPA 外壳)。
	bucketBootstrap bucket = "bootstrap"
	// bucketBootstrapThenAdmin:引导窗口内匿名放行(bootstrapAllowed);窗口一关
	// 就按 admin 拦。#159 POST /api/system/datadir 是唯一一条 —— 它也是全项目
	// 唯一能写数据目录以外文件($XDG_CONFIG_HOME/ccgsl/data-dir)的路由。
	bucketBootstrapThenAdmin bucket = "bootstrap-then-admin"
	// bucketBootstrapThenUser:引导窗口内匿名放行;窗口关闭后是普通登录读取
	// (#152 GET /api/fssel/list 的目录选择器、#158 GET /api/system/datadir)。
	bucketBootstrapThenUser bucket = "bootstrap-then-user"
)

// routeRow 是 161 条注册路由中的一行。
//
// ID 与 PRIVILEGE-MODEL.md §1.4 的表格编号一一对应 —— 报告与回归清单都引用这个编号。
type routeRow struct {
	ID     int
	Method string
	Path   string
	Bucket bucket
	Note   string
}

// routeTable 是全部 161 条路由的分类表(唯一事实来源)。
//
// ⚠ 新增路由必须在这里加一行:TestRouteTableCoversEveryRegisteredRoute 会扫描
// internal/api、internal/auth、internal/mcp 与 main.go 的 HandleFunc 字面量,
// 发现「路由存在但表里没有」时**直接失败**,强迫作者当场决定这条路由的桶。
var routeTable = []routeRow{
	{ID: 1, Method: http.MethodGet, Path: "/api/auth/state", Bucket: bucketBootstrap, Note: "引导探针:登录页在还没有会话时就要用它。"},
	{ID: 2, Method: http.MethodPost, Path: "/api/auth/setup", Bucket: bucketBootstrap, Note: "建首个管理员;handler 自带 409 且角色硬编码 admin。"},
	{ID: 3, Method: http.MethodPost, Path: "/api/auth/login", Bucket: bucketBootstrap, Note: "必须无会话可用。"},
	{ID: 4, Method: http.MethodPost, Path: "/api/auth/logout", Bucket: bucketBootstrap, Note: "必须能用过期/失效 Cookie 调用。"},
	{ID: 5, Method: http.MethodGet, Path: "/api/auth/me", Bucket: bucketUserAllowed, Note: "handler 自查会话(路径被 isAuthPath 豁免)。"},
	{ID: 6, Method: http.MethodPost, Path: "/api/auth/password", Bucket: bucketUserAllowed, Note: "强制例外:非管理员必须能改自己的口令,否则永远无法轮换。"},
	{ID: 7, Method: http.MethodGet, Path: "/api/auth/users", Bucket: bucketInHandlerAdmin, Note: "在 handler 内用 requireAdmin(路径前缀被 isAuthPath 豁免,走不到闸门)。"},
	{ID: 8, Method: http.MethodPost, Path: "/api/auth/users", Bucket: bucketInHandlerAdmin, Note: "同上:必须保留 handler 内的 requireAdmin。"},
	{ID: 9, Method: http.MethodPost, Path: "/api/auth/users/{id}/disabled", Bucket: bucketInHandlerAdmin, Note: "同上:必须保留 handler 内的 requireAdmin。"},
	{ID: 10, Method: http.MethodDelete, Path: "/api/auth/users/{id}", Bucket: bucketInHandlerAdmin, Note: "同上:必须保留 handler 内的 requireAdmin。"},
	{ID: 11, Method: http.MethodPost, Path: "/api/coreyun/login/start", Bucket: bucketAdmin, Note: ""},
	{ID: 12, Method: http.MethodGet, Path: "/api/coreyun/login/status", Bucket: bucketUserAllowed, Note: "重判为只读:纯内存读「登录到哪一步」,不发网络、不写任何文件(coreyun 的写操作是 #11/#13-#18)。"},
	{ID: 13, Method: http.MethodPost, Path: "/api/coreyun/login/complete", Bucket: bucketAdmin, Note: ""},
	{ID: 14, Method: http.MethodPost, Path: "/api/coreyun/login/cancel", Bucket: bucketAdmin, Note: ""},
	{ID: 15, Method: http.MethodPost, Path: "/api/coreyun/logout", Bucket: bucketAdmin, Note: ""},
	{ID: 16, Method: http.MethodPost, Path: "/api/coreyun/refresh", Bucket: bucketAdmin, Note: ""},
	{ID: 17, Method: http.MethodPost, Path: "/api/coreyun/ai/credential/refresh", Bucket: bucketAdmin, Note: ""},
	{ID: 18, Method: http.MethodPost, Path: "/api/coreyun/ai/credential/ensure", Bucket: bucketAdmin, Note: ""},
	{ID: 19, Method: http.MethodGet, Path: "/api/coreyun/status", Bucket: bucketUserAllowed, Note: "只读:实例级护照状态(手机号已打码);AiPage 靠它渲染门禁卡片,收归管理员会让非管理员只看到空壳。"},
	{ID: 20, Method: http.MethodPost, Path: "/api/cloudsave/upload/start", Bucket: bucketAdmin, Note: ""},
	{ID: 21, Method: http.MethodPost, Path: "/api/cloudsave/upload/cancel", Bucket: bucketAdmin, Note: ""},
	{ID: 22, Method: http.MethodGet, Path: "/api/cloudsave/upload/status", Bucket: bucketUserAllowed, Note: ""},
	{ID: 23, Method: http.MethodGet, Path: "/api/cloudsave/list", Bucket: bucketUserAllowed, Note: "具名例外(保留只读):GET 但**有写副作用** —— 会写本地自动备份历史,并用**实例级**令牌调云端接口;云存档的写操作(上传/恢复/重命名/删除/abandon/resume)全部归管理员,所以用户在这页本来什么都改不了,收归管理员只会让非管理员的云存档页变空壳。这不是漏判,是明写的例外。"},
	{ID: 24, Method: http.MethodGet, Path: "/api/cloudsave/selection", Bucket: bucketUserAllowed, Note: ""},
	{ID: 25, Method: http.MethodPost, Path: "/api/cloudsave/selection", Bucket: bucketAdmin, Note: ""},
	{ID: 26, Method: http.MethodPost, Path: "/api/cloudsave/backups/{id}/rename", Bucket: bucketAdmin, Note: ""},
	{ID: 27, Method: http.MethodPost, Path: "/api/cloudsave/backups/{id}/delete", Bucket: bucketAdmin, Note: ""},
	{ID: 28, Method: http.MethodPost, Path: "/api/cloudsave/backups/{id}/abandon", Bucket: bucketAdmin, Note: ""},
	{ID: 29, Method: http.MethodPost, Path: "/api/cloudsave/backups/{id}/resume", Bucket: bucketAdmin, Note: ""},
	{ID: 30, Method: http.MethodPost, Path: "/api/cloudsave/restore/preview", Bucket: bucketUserAllowed, Note: "关键行:POST 但零写零下载的预检 —— 证明闸门不能写成「POST 即 admin」。"},
	{ID: 31, Method: http.MethodPost, Path: "/api/cloudsave/restore/start", Bucket: bucketAdmin, Note: ""},
	{ID: 32, Method: http.MethodPost, Path: "/api/cloudsave/restore/confirm", Bucket: bucketAdmin, Note: ""},
	{ID: 33, Method: http.MethodPost, Path: "/api/cloudsave/restore/cancel", Bucket: bucketAdmin, Note: ""},
	{ID: 34, Method: http.MethodGet, Path: "/api/cloudsave/restore/status", Bucket: bucketUserAllowed, Note: ""},
	{ID: 35, Method: http.MethodGet, Path: "/api/ai/state", Bucket: bucketUserAllowed, Note: ""},
	{ID: 36, Method: http.MethodPost, Path: "/api/ai/send", Bucket: bucketAdmin, Note: ""},
	{ID: 37, Method: http.MethodPost, Path: "/api/ai/analyze", Bucket: bucketAdmin, Note: ""},
	{ID: 38, Method: http.MethodPost, Path: "/api/ai/op", Bucket: bucketAdmin, Note: ""},
	{ID: 39, Method: http.MethodPost, Path: "/api/ai/plan", Bucket: bucketAdmin, Note: ""},
	{ID: 40, Method: http.MethodPost, Path: "/api/ai/clear", Bucket: bucketAdmin, Note: ""},
	{ID: 41, Method: http.MethodGet, Path: "/api/ai/events", Bucket: bucketUserAllowed, Note: ""},
	{ID: 42, Method: http.MethodGet, Path: "/api/ai/test", Bucket: bucketAdmin, Note: "GET 但会用实例 API Key 发起外部调用。"},
	{ID: 43, Method: http.MethodPost, Path: "/api/ai/stop", Bucket: bucketAdmin, Note: ""},
	{ID: 44, Method: http.MethodPost, Path: "/api/ai/resume", Bucket: bucketAdmin, Note: ""},
	{ID: 45, Method: http.MethodGet, Path: "/api/ai/run", Bucket: bucketUserAllowed, Note: ""},
	{ID: 46, Method: http.MethodPost, Path: "/api/ai/terms", Bucket: bucketAdmin, Note: ""},
	{ID: 47, Method: http.MethodGet, Path: "/api/health", Bucket: bucketBootstrap, Note: ""},
	{ID: 48, Method: http.MethodGet, Path: "/api/update/check", Bucket: bucketUserAllowed, Note: ""},
	{ID: 49, Method: http.MethodGet, Path: "/api/system/report", Bucket: bucketUserAllowed, Note: ""},
	{ID: 50, Method: http.MethodGet, Path: "/api/system/logs", Bucket: bucketUserAllowed, Note: "DEF-30 已落地(只回报路径),故为纯读。"},
	{ID: 51, Method: http.MethodPost, Path: "/api/system/startup", Bucket: bucketAdmin, Note: ""},
	{ID: 52, Method: http.MethodGet, Path: "/api/system/startup", Bucket: bucketUserAllowed, Note: ""},
	{ID: 53, Method: http.MethodPost, Path: "/api/system/restart", Bucket: bucketAdmin, Note: "与 restartSystem 内联检查重复,保留内联做纵深防御(有 agreement 测试)。"},
	{ID: 54, Method: http.MethodGet, Path: "/api/system/restart/status", Bucket: bucketUserAllowed, Note: ""},
	{ID: 55, Method: http.MethodPost, Path: "/api/update/apply", Bucket: bucketAdmin, Note: ""},
	{ID: 56, Method: http.MethodGet, Path: "/api/update/status", Bucket: bucketUserAllowed, Note: ""},
	{ID: 57, Method: http.MethodPost, Path: "/api/update/cancel", Bucket: bucketAdmin, Note: ""},
	{ID: 58, Method: http.MethodPost, Path: "/api/update/clear", Bucket: bucketAdmin, Note: ""},
	{ID: 59, Method: http.MethodPost, Path: "/api/mcp/token", Bucket: bucketAdmin, Note: ""},
	{ID: 60, Method: http.MethodGet, Path: "/api/cores", Bucket: bucketUserAllowed, Note: ""},
	{ID: 61, Method: http.MethodGet, Path: "/api/cores/{type}/versions", Bucket: bucketUserAllowed, Note: ""},
	{ID: 62, Method: http.MethodGet, Path: "/api/cores/{type}/versions/{ver}/builds", Bucket: bucketUserAllowed, Note: ""},
	{ID: 63, Method: http.MethodGet, Path: "/api/cores/downloaded", Bucket: bucketUserAllowed, Note: ""},
	{ID: 64, Method: http.MethodGet, Path: "/api/servers", Bucket: bucketUserAllowed, Note: ""},
	{ID: 65, Method: http.MethodPost, Path: "/api/servers", Bucket: bucketAdmin, Note: ""},
	{ID: 66, Method: http.MethodGet, Path: "/api/servers/detect-folder", Bucket: bucketUserAllowed, Note: "任意主机路径的读:按策略读放行(记录为主机路径嗅探风险)。"},
	{ID: 67, Method: http.MethodPost, Path: "/api/servers/import", Bucket: bucketAdmin, Note: ""},
	{ID: 68, Method: http.MethodPost, Path: "/api/servers/import-zip", Bucket: bucketAdmin, Note: ""},
	{ID: 69, Method: http.MethodDelete, Path: "/api/servers/{name}", Bucket: bucketAdmin, Note: ""},
	{ID: 70, Method: http.MethodPost, Path: "/api/servers/{name}/start", Bucket: bucketAdmin, Note: ""},
	{ID: 71, Method: http.MethodPost, Path: "/api/servers/{name}/stop", Bucket: bucketAdmin, Note: ""},
	{ID: 72, Method: http.MethodPost, Path: "/api/servers/{name}/kill", Bucket: bucketAdmin, Note: ""},
	{ID: 73, Method: http.MethodGet, Path: "/api/servers/{name}/runtime", Bucket: bucketUserAllowed, Note: ""},
	{ID: 74, Method: http.MethodGet, Path: "/api/servers/{name}/dir", Bucket: bucketUserAllowed, Note: "读服务器绝对目录:读放行。"},
	{ID: 75, Method: http.MethodPost, Path: "/api/servers/{name}/command", Bucket: bucketAdmin, Note: ""},
	{ID: 76, Method: http.MethodGet, Path: "/api/servers/events", Bucket: bucketUserAllowed, Note: ""},
	{ID: 77, Method: http.MethodGet, Path: "/api/servers/{name}/events", Bucket: bucketUserAllowed, Note: ""},
	{ID: 78, Method: http.MethodGet, Path: "/api/servers/{name}/log", Bucket: bucketUserAllowed, Note: ""},
	{ID: 79, Method: http.MethodGet, Path: "/api/servers/{name}/addons", Bucket: bucketUserAllowed, Note: ""},
	{ID: 80, Method: http.MethodGet, Path: "/api/settings", Bucket: bucketUserRedacted, Note: "裁定:非管理员仍可读,但 handler 脱敏四个密钥值(键保留,值 ***)。"},
	{ID: 81, Method: http.MethodPost, Path: "/api/settings", Bucket: bucketAdmin, Note: ""},
	{ID: 82, Method: http.MethodGet, Path: "/api/downloads", Bucket: bucketUserAllowed, Note: ""},
	{ID: 83, Method: http.MethodGet, Path: "/api/downloads/events", Bucket: bucketUserAllowed, Note: ""},
	{ID: 84, Method: http.MethodGet, Path: "/api/downloads/records", Bucket: bucketUserAllowed, Note: ""},
	{ID: 85, Method: http.MethodDelete, Path: "/api/downloads/records", Bucket: bucketAdmin, Note: ""},
	{ID: 86, Method: http.MethodPost, Path: "/api/downloads", Bucket: bucketAdmin, Note: ""},
	{ID: 87, Method: http.MethodDelete, Path: "/api/downloads/{id}", Bucket: bucketAdmin, Note: ""},
	{ID: 88, Method: http.MethodPost, Path: "/api/downloads/{id}/pause", Bucket: bucketAdmin, Note: ""},
	{ID: 89, Method: http.MethodPost, Path: "/api/downloads/{id}/resume", Bucket: bucketAdmin, Note: ""},
	{ID: 90, Method: http.MethodGet, Path: "/api/downloads/{id}/events", Bucket: bucketUserAllowed, Note: ""},
	{ID: 91, Method: http.MethodGet, Path: "/api/java", Bucket: bucketUserAllowed, Note: ""},
	{ID: 92, Method: http.MethodPost, Path: "/api/java/install", Bucket: bucketAdmin, Note: ""},
	{ID: 93, Method: http.MethodGet, Path: "/api/java/install/status", Bucket: bucketUserAllowed, Note: ""},
	{ID: 94, Method: http.MethodPost, Path: "/api/java/install/cancel", Bucket: bucketAdmin, Note: ""},
	{ID: 95, Method: http.MethodPost, Path: "/api/java/install/clear", Bucket: bucketAdmin, Note: ""},
	{ID: 96, Method: http.MethodGet, Path: "/api/java/openlist", Bucket: bucketUserAllowed, Note: ""},
	{ID: 97, Method: http.MethodPost, Path: "/api/java/openlist/install", Bucket: bucketAdmin, Note: ""},
	{ID: 98, Method: http.MethodGet, Path: "/api/addons/search", Bucket: bucketUserAllowed, Note: ""},
	{ID: 99, Method: http.MethodGet, Path: "/api/addons/versions", Bucket: bucketUserAllowed, Note: ""},
	{ID: 100, Method: http.MethodGet, Path: "/api/addons/{source}/{id}/versions", Bucket: bucketUserAllowed, Note: ""},
	{ID: 101, Method: http.MethodPost, Path: "/api/addons/install", Bucket: bucketAdmin, Note: ""},
	{ID: 102, Method: http.MethodGet, Path: "/api/modpack/status", Bucket: bucketUserAllowed, Note: ""},
	{ID: 103, Method: http.MethodPost, Path: "/api/modpack/import", Bucket: bucketAdmin, Note: ""},
	{ID: 104, Method: http.MethodPost, Path: "/api/modpack/cancel", Bucket: bucketAdmin, Note: ""},
	{ID: 105, Method: http.MethodGet, Path: "/api/scheduler", Bucket: bucketUserAllowed, Note: ""},
	{ID: 106, Method: http.MethodPost, Path: "/api/scheduler", Bucket: bucketAdmin, Note: ""},
	{ID: 107, Method: http.MethodPost, Path: "/api/scheduler/import", Bucket: bucketAdmin, Note: ""},
	{ID: 108, Method: http.MethodPost, Path: "/api/scheduler/{id}/enabled", Bucket: bucketAdmin, Note: ""},
	{ID: 109, Method: http.MethodPost, Path: "/api/scheduler/{id}", Bucket: bucketAdmin, Note: "替换计划任务:实测 bob=200,本次翻转为 403。"},
	{ID: 110, Method: http.MethodDelete, Path: "/api/scheduler/{id}", Bucket: bucketAdmin, Note: ""},
	{ID: 111, Method: http.MethodGet, Path: "/api/tasks", Bucket: bucketUserAllowed, Note: ""},
	{ID: 112, Method: http.MethodPost, Path: "/api/tasks/{id}/cancel", Bucket: bucketAdmin, Note: ""},
	{ID: 113, Method: http.MethodPost, Path: "/api/tasks/{id}/clear", Bucket: bucketAdmin, Note: ""},
	{ID: 114, Method: http.MethodPost, Path: "/api/servers/{name}/backup", Bucket: bucketAdmin, Note: ""},
	{ID: 115, Method: http.MethodGet, Path: "/api/backups", Bucket: bucketUserAllowed, Note: ""},
	{ID: 116, Method: http.MethodPost, Path: "/api/backups/{name}/restore", Bucket: bucketAdmin, Note: ""},
	{ID: 117, Method: http.MethodDelete, Path: "/api/backups/{name}", Bucket: bucketAdmin, Note: ""},
	{ID: 118, Method: http.MethodGet, Path: "/api/bedrock/versions", Bucket: bucketUserAllowed, Note: ""},
	{ID: 119, Method: http.MethodPost, Path: "/api/bedrock/download", Bucket: bucketAdmin, Note: ""},
	{ID: 120, Method: http.MethodGet, Path: "/api/steam/games", Bucket: bucketUserAllowed, Note: "GET 但 ?refresh=1 会写数据目录缓存;无特权含义,读放行。"},
	{ID: 121, Method: http.MethodGet, Path: "/api/steam/game", Bucket: bucketUserAllowed, Note: ""},
	{ID: 122, Method: http.MethodGet, Path: "/api/steam/status", Bucket: bucketUserAllowed, Note: ""},
	{ID: 123, Method: http.MethodGet, Path: "/api/steam/servers", Bucket: bucketUserAllowed, Note: ""},
	{ID: 124, Method: http.MethodGet, Path: "/api/steam/lookup-appid", Bucket: bucketUserAllowed, Note: ""},
	{ID: 125, Method: http.MethodPost, Path: "/api/steam/cancel", Bucket: bucketAdmin, Note: ""},
	{ID: 126, Method: http.MethodPost, Path: "/api/steam/install", Bucket: bucketAdmin, Note: ""},
	{ID: 127, Method: http.MethodPost, Path: "/api/steam/deploy", Bucket: bucketAdmin, Note: ""},
	{ID: 128, Method: http.MethodGet, Path: "/api/steam/eggs/status", Bucket: bucketUserAllowed, Note: ""},
	{ID: 129, Method: http.MethodGet, Path: "/api/steam/icon", Bucket: bucketUserAllowed, Note: "GET 代理 Steam CDN 并落盘缓存,同 120。"},
	{ID: 130, Method: http.MethodGet, Path: "/api/steam/servers/{name}/launch", Bucket: bucketUserAllowed, Note: ""},
	{ID: 131, Method: http.MethodPost, Path: "/api/steam/servers/{name}/repair", Bucket: bucketAdmin, Note: ""},
	{ID: 132, Method: http.MethodGet, Path: "/api/monitor", Bucket: bucketUserAllowed, Note: ""},
	{ID: 133, Method: http.MethodGet, Path: "/api/monitor/history", Bucket: bucketUserAllowed, Note: ""},
	{ID: 134, Method: http.MethodGet, Path: "/api/servers/{name}/properties", Bucket: bucketUserAllowed, Note: ""},
	{ID: 135, Method: http.MethodPost, Path: "/api/servers/{name}/properties", Bucket: bucketAdmin, Note: ""},
	{ID: 136, Method: http.MethodGet, Path: "/api/servers/{name}/files", Bucket: bucketUserAllowed, Note: ""},
	{ID: 137, Method: http.MethodGet, Path: "/api/servers/{name}/file", Bucket: bucketUserAllowed, Note: ""},
	{ID: 138, Method: http.MethodPost, Path: "/api/servers/{name}/file", Bucket: bucketAdmin, Note: ""},
	{ID: 139, Method: http.MethodPost, Path: "/api/servers/{name}/file/{op}", Bucket: bucketAdmin, Note: ""},
	{ID: 140, Method: http.MethodGet, Path: "/api/servers/{name}/properties/overview", Bucket: bucketUserAllowed, Note: ""},
	{ID: 141, Method: http.MethodGet, Path: "/api/servers/{name}/file/preview", Bucket: bucketUserAllowed, Note: ""},
	{ID: 142, Method: http.MethodPost, Path: "/api/servers/{name}/settings", Bucket: bucketAdmin, Note: ""},
	{ID: 143, Method: http.MethodPost, Path: "/api/servers/{name}/core", Bucket: bucketAdmin, Note: ""},
	{ID: 144, Method: http.MethodPost, Path: "/api/servers/{name}/runscript", Bucket: bucketAdmin, Note: ""},
	{ID: 145, Method: http.MethodGet, Path: "/api/servers/{name}/addons/installed", Bucket: bucketUserAllowed, Note: ""},
	{ID: 146, Method: http.MethodPost, Path: "/api/servers/{name}/addons/disabled", Bucket: bucketAdmin, Note: ""},
	{ID: 147, Method: http.MethodPost, Path: "/api/upload", Bucket: bucketAdmin, Note: ""},
	{ID: 148, Method: http.MethodPost, Path: "/api/upload/archive", Bucket: bucketAdmin, Note: ""},
	{ID: 149, Method: http.MethodPost, Path: "/api/upload/folder", Bucket: bucketAdmin, Note: ""},
	{ID: 150, Method: http.MethodGet, Path: "/api/uploads", Bucket: bucketUserAllowed, Note: ""},
	{ID: 151, Method: http.MethodDelete, Path: "/api/uploads/{id}", Bucket: bucketAdmin, Note: ""},
	{ID: 152, Method: http.MethodGet, Path: "/api/fssel/list", Bucket: bucketBootstrapThenUser, Note: "仅在「还没有任何账户」的引导窗口放行;之后是普通登录读取。"},
	{ID: 153, Method: http.MethodGet, Path: "/api/fssel/check", Bucket: bucketUserAllowed, Note: "存在性/类型探测:读放行。"},
	{ID: 154, Method: http.MethodGet, Path: "/api/fssel/serverdir", Bucket: bucketUserAllowed, Note: ""},
	{ID: 155, Method: http.MethodPost, Path: "/api/fssel/serverdir", Bucket: bucketAdmin, Note: "设置实例服务器根目录,可在任意绝对路径 mkdir + 写测试。"},
	{ID: 156, Method: http.MethodGet, Path: "/api/mcp/live", Bucket: bucketUserAllowed, Note: ""},
	{ID: 157, Method: http.MethodGet, Path: "/api/events/mux", Bucket: bucketUserAllowed, Note: ""},
	{ID: 158, Method: http.MethodGet, Path: "/api/system/datadir", Bucket: bucketBootstrapThenUser, Note: "引导窗口放行;之后是登录可读(见 159)。"},
	{ID: 159, Method: http.MethodPost, Path: "/api/system/datadir", Bucket: bucketBootstrapThenAdmin, Note: "引导窗口放行;有账户后必须 admin(唯一能写数据目录以外文件的路由)。"},
	{ID: 160, Method: http.MethodPost, Path: "/mcp", Bucket: bucketMCPDispatch, Note: "不在闸门表:令牌=admin 等价;会话调用者由 mcp.dispatch 按工具判(JSON-RPC -32003)。"},
	{ID: 161, Method: http.MethodGet, Path: "/", Bucket: bucketBootstrap, Note: "SPA 外壳:设计上放行,不含数据。"},
	{ID: 162, Method: http.MethodGet, Path: "/api/cloudsave/restore/environment", Bucket: bucketUserAllowed, Note: "只回报是否待补齐。"},
	{ID: 163, Method: http.MethodPost, Path: "/api/cloudsave/restore/environment", Bucket: bucketAdmin, Note: "重新下载并安装恢复环境。"},
}

// adminOnlyRoutes 是闸门真正使用的子集(routeTable 里 bucketAdmin 的行)。
// 单独抽出来只为避免每请求都遍历整个表 —— 内容与表严格同源。
var adminOnlyRoutes = func() []routeRow {
	out := make([]routeRow, 0, 96)
	for _, r := range routeTable {
		// bucketBootstrapThenAdmin 只在引导窗口之外可达,而闸门本身就在豁免之后运行,
		// 所以它在这里等同于 bucketAdmin(窗口内根本走不到闸门)。
		if r.Bucket == bucketAdmin || r.Bucket == bucketBootstrapThenAdmin {
			out = append(out, r)
		}
	}
	return out
}()

// RequiresAdmin 判定一个具体的 (method, path) 是否属于「需要管理员」的写/管理操作。
//
// 只匹配 bucketAdmin:4 条 /api/auth/users* 由 handler 自查,/mcp 由 mcp.dispatch 自查。
// 匹配规则与 http.ServeMux 的 {name} 通配一致:按 "/" 切段、段数相同、字面段相等、
// {name} 段匹配任意非空的一段。
func RequiresAdmin(method, path string) bool {
	for i := range adminOnlyRoutes {
		r := &adminOnlyRoutes[i]
		if r.Method != method {
			continue
		}
		if matchRoutePattern(r.Path, path) {
			return true
		}
	}
	return false
}

// matchRoutePattern 是 RequiresAdmin 用的段匹配。pattern 里的 {name} 等价于
// ServeMux 的单段通配(不含 "/"),其余段必须逐字相等。
func matchRoutePattern(pattern, path string) bool {
	if pattern == path {
		return true
	}
	ps := strings.Split(pattern, "/")
	xs := strings.Split(path, "/")
	if len(ps) != len(xs) {
		return false
	}
	for i := range ps {
		seg := ps[i]
		if len(seg) >= 2 && seg[0] == '{' && seg[len(seg)-1] == '}' {
			if xs[i] == "" { // 通配段不匹配空段(与 ServeMux 一致)
				return false
			}
			continue
		}
		if seg != xs[i] {
			return false
		}
	}
	return true
}
