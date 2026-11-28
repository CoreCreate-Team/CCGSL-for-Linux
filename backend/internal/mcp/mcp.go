// Package mcp 实现 MCP(模型上下文协议)服务:HTTP(与 Web UI 同端口 /mcp)
// 与 stdio(--mcp-stdio)两种传输,工具注册表与 Windows 版 CCGSL 对齐。
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/auth"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/bedrock"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/download"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/java"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mcsearch"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/modpack"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mods"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/sched"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/source"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/steam"
)

type Tool struct {
	Name        string
	Description string
	Schema      map[string]any
	Write       bool // 写操作:需经操作卡同意门禁(与 Windows 版一致)
	Handler     func(ctx context.Context, args map[string]any) (any, error)
}

type Server struct {
	cfg     *config.Config
	svc     *server.Manager
	dl      *download.Manager
	sched   *sched.Scheduler
	steam   *steam.Manager
	modpack *modpack.Manager
	// tasks 是任务中心的后台任务注册表(api 侧实现,由 main 注入;见 task.go):
	// 长耗时的 AI 工具(备份/建基岩版服)经它登记,任务中心因此可见、可取消。
	// 为 nil 时退化为同步直跑(单测 / 未接线的嵌入方)。
	tasks TaskRunner
	tools []Tool
}

func New(cfg *config.Config, svc *server.Manager, dl *download.Manager, sch *sched.Scheduler, sm *steam.Manager, mp *modpack.Manager) *Server {
	s := &Server{cfg: cfg, svc: svc, dl: dl, sched: sch, steam: sm, modpack: mp}
	s.registerTools()
	// 广告面(schema)保持桌面契约;Linux 侧仍然认、但桌面没广告的参数在描述里补一句
	// 显式说明,免得模型看不见(见 linux_extras.go)。
	applyLinuxParamAddenda(s.tools)
	return s
}

func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("/mcp", s.handleHTTP)
}

// ---- JSON-RPC 分派 ----

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Result  any    `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (s *Server) dispatch(ctx context.Context, req rpcRequest) rpcResponse {
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": "2024-11-05",
			"serverInfo":      map[string]any{"name": "CCGSL-Linux", "version": "1.0.0"},
			"capabilities":    map[string]any{"tools": map[string]any{}},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		list := make([]map[string]any, 0, len(s.tools))
		for _, t := range s.tools {
			list = append(list, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": t.Schema,
			})
		}
		resp.Result = map[string]any{"tools": list}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = rpcErr(-32602, "参数解析失败: "+err.Error())
			return resp
		}
		for _, t := range s.tools {
			if t.Name == p.Name {
				// 角色门禁:带**会话**的普通用户(role=user)对面板只读,管理员档工具
				// 一律拒绝。判定是 presence-based 的,这一点是契约而不是实现细节:
				//   - 上下文里有用户且 role != admin ⇒ 拒绝(-32003);
				//   - 上下文里没有用户(Authorization: Bearer <MCP.token> 的令牌调用者、
				//     --mcp-stdio 的 stdio 调用者)⇒ 放行 —— 令牌本身就是 admin 等价,
				//     这是设置页「MCP 服务」卡片写明的契约(PRIVILEGE-MODEL §4.3)。
				//
				// 返回 JSON-RPC 错误而不是 HTTP 403:传输层是 JSON-RPC over 200
				// (handleHTTP 永远写 200 + 信封),HTTP 状态码在这里表达不了工具级结果。
				//
				// ⚠ 这条检查只覆盖 tools/call。s.CallTool(AI 会话在用)与 RunStdio 不走
				// 这里:AI 侧有自己的逐次同意门禁(见 ToolTier/naming.go),不能在这里
				// 二次拦,否则操作卡流程会被打断。
				if u, ok := auth.UserFromContext(ctx); ok && u.Role != auth.RoleAdmin && s.adminTierTool(t.Name) {
					resp.Error = rpcErr(-32003, auth.AdminRequiredMessage)
					return resp
				}
				if p.Arguments == nil {
					p.Arguments = map[string]any{}
				}
				res, err := t.Handler(ctx, p.Arguments)
				if err != nil {
					resp.Error = rpcErr(-32603, err.Error())
					return resp
				}
				b, _ := json.Marshal(res)
				resp.Result = map[string]any{
					"content": []map[string]any{{"type": "text", "text": string(b)}},
					"isError": false,
				}
				return resp
			}
		}
		resp.Error = rpcErr(-32602, "未知工具: "+p.Name)
	default:
		resp.Error = rpcErr(-32601, "未知方法: "+req.Method)
	}
	return resp
}

func (s *Server) CallTool(ctx context.Context, name string, args map[string]any) (any, error) {
	for _, t := range s.tools {
		if t.Name == name {
			if args == nil {
				args = map[string]any{}
			}
			return t.Handler(ctx, args)
		}
	}
	return nil, fmt.Errorf("未知工具: %s", name)
}

func (s *Server) ToolList() []Tool {
	return s.tools
}

// wireToToolName 把模型侧安全名(`ccgsl_foo`,OpenAI function name 不允许点号)还原成
// 注册表里的真实名(`ccgsl.foo`)。
//
// ⚠ 规则与 internal/ai/naming.go 的 internalToolName **逐字相同**(只换前 5 个字符,
// 不是全换:delete_server_file 里的下划线是名字的一部分),但这里故意各写一份 ——
// mcp 是最底层包,不能反向依赖 ai。用途只是**查表兜底**:门禁若在某一处漏了还原,
// 拿到消毒名时也绝不能把它当成"只读工具"而放行(见 ToolTier 的默认从严)。
func wireToToolName(name string) string {
	if strings.HasPrefix(name, "ccgsl_") {
		return "ccgsl." + name[len("ccgsl_"):]
	}
	return name
}

// IsWriteTool 判定工具是否标记为写操作。消毒名(ccgsl_foo)与真实名(ccgsl.foo)等价。
func (s *Server) IsWriteTool(name string) bool {
	name = wireToToolName(name)
	for _, t := range s.tools {
		if t.Name == name {
			return t.Write
		}
	}
	return false
}

// TrustTier 是写工具的**授权分级**,决定 AI 会话在用户授权后能否自动连续执行它。
//
// 这是 Linux 面板**独有**的模型:桌面版 ccgsl 只有一张 14 条写名单、没有任何等级概念
// (见 A3 §9.6)。分级把"授权一次就能连续做"和"每次都要单独点头"分开:
//
//	TrustRead         只读 → 直接执行;
//	TrustConstructive 建设类 → 用户在**最后一条消息里**给出同意词后,本轮内自动连续执行
//	                  (点操作卡只授权卡里列出的那几步,且一次性 —— 见 ai 侧
//	                  op.go 的 ApproveOp/consumeGrant);
//	TrustConfirm      高风险 → 永远逐次确认,任何"本轮已授权"都不放行。
//
// ⚠ 授权判定**不能**只看这份表:AI 侧的门禁还叠加了一张显式的 always-confirm 名单
// (internal/ai/naming.go 的 alwaysConfirmToolNames),因为那张表要覆盖"未注册但会写"
// 的名字,而且必须对消毒名(ccgsl_xxx)与真实名(ccgsl.xxx)给出同一裁决。
type TrustTier int

const (
	// TrustRead 只读工具:任何时候都直接执行(与桌面端一致)。
	TrustRead TrustTier = iota
	// TrustConstructive 建设类写操作:用户**授权一个任务**后,同一任务内自动连续执行
	// (方案卡里直接执行的安装步骤也走这一档);全部可恢复、可重做。
	TrustConstructive
	// TrustConfirm 高风险写操作:每一次都必须单独明确同意,即使任务已授权
	// (移植前的破坏性/下发指令类工具 + 产品决定收回的启停/装 Java/核心类,只多不少)。
	TrustConfirm
)

// constructiveTools 是「建设类」写工具名单(只增不减的显式白名单)。
//
// 入选标准(两条全中):
//  1. 目的是**把服务器建起来/装东西**,属于开服编排的正常步骤;
//  2. 可恢复:失败或误执行后能重来,不删除用户存档/文件。
//
// ⚠ 这里**只放**「用户点过卡/给过同意之后可以连续执行」的写工具。任何"一旦授权就
// 不好收场"的动作(启停服务器、装 Java、下载/安装核心)都移到 alwaysConfirmTools ——
// 见那里的产品决定。
//
// 不在名单里的写工具一律按 TrustConfirm 处理(默认从严)。
var constructiveTools = map[string]bool{
	"ccgsl.create_server":       true,
	"ccgsl.install_addon":       true,
	"ccgsl.update_server":       true,
	"ccgsl.import_modpack":      true,
	"ccgsl.create_steam_server": true,
}

// destructiveTools 是「高风险」写工具名单:永远需要用户单独确认。
//
// 显式列出是为了**可读性与可测性**(默认就是 TrustConfirm)。
var destructiveTools = map[string]bool{
	"ccgsl.delete_server":            true, // 连目录文件一起删,不可恢复
	"ccgsl.delete_server_file":       true,
	"ccgsl.move_server_file":         true, // 可能覆盖/移动存档
	"ccgsl.write_server_file":        true, // 任意路径写文件
	"ccgsl.send_server_command":      true, // 下发任意控制台命令(op/ban/kick/…)
	"ccgsl.update_server_settings":   true, // 可改端口/视图距离等运行参数
	"ccgsl.update_launcher_settings": true,
	"ccgsl.update_scheduled_tasks":   true,
	"ccgsl.backup_server":            true, // 在用户磁盘上写大文件
	"ccgsl.backup_server_saves":      true,
}

// alwaysConfirmTools 是**额外**必须「永远逐次确认」的高风险工具名单。
//
// 产品决定(2026-09-24,推翻了桌面端移植时的放宽):这 5 条在移植前属于建设类
// (70153b6 backend/internal/mcp/mcp.go:190-201 的 constructiveTools),桌面端也没有
// 把它们放进写门禁名单,所以"对齐桌面端同意契约"的移植版本让它们变成**零授权**即可
// 执行。现在收回:它们与 destructiveTools 同级 —— 同意词不算授权、任务授权不算授权、
// 点了别的卡也不算授权,必须**这张卡里明确列出它**并点同意才执行。
//
// 这是**有意偏离桌面端**:桌面端只有 14 条写名单、没有等级概念(见 A3 §9.6);
// 这里是 Linux 面板恢复移植前的保守行为(见 internal/ai/naming.go 的 alwaysConfirmToolNames)。
var alwaysConfirmTools = map[string]bool{
	"ccgsl.start_server":  true, // 拉起真实进程:占端口/吃内存,可能被玩家立刻看到
	"ccgsl.stop_server":   true, // 打断在线玩家:可能丢未保存的世界数据
	"ccgsl.install_java":  true, // 往用户机器上装/下载 JDK
	"ccgsl.download_core": true, // 在用户磁盘上写大文件(服务端核心)
	"ccgsl.install_core":  true, // 改写服务器目录:装/换核心会换掉运行中的服务端
}

// ToolTier 返回工具的授权分级。未知工具按"危险"处理(默认从严)。
// 消毒名(ccgsl_foo)与真实名(ccgsl.foo)给出**同一裁决**。
func (s *Server) ToolTier(name string) TrustTier {
	name = wireToToolName(name)
	if !s.IsWriteTool(name) {
		return TrustRead
	}
	if destructiveTools[name] || alwaysConfirmTools[name] {
		return TrustConfirm
	}
	if constructiveTools[name] {
		return TrustConstructive
	}
	return TrustConfirm
}

// ConstructiveToolNames 返回建设类工具名(已排序),供展示/测试使用。
//
// ⚠ AI 门禁**不再**用它决定授权范围:点卡只授权卡里列出的那几步,而且是一次性的
// (见 internal/ai/op.go 的 ApproveOp → consumeGrant)。谁"可放行"由
// internal/ai/naming.go 的 toolGateOf 裁决。
func ConstructiveToolNames() []string {
	out := make([]string, 0, len(constructiveTools))
	for n := range constructiveTools {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------- 角色门禁(会话调用者)

// mcpReadOnlyTools 是「带**会话**的普通用户(role=user)可以调用」的只读工具白名单(26 个)。
//
// 它与 internal/auth/roleguard.go 的路由表同源 —— 每个名字后面标的是它驱动的 HTTP 路由
// 在 PRIVILEGE-MODEL §1.4 里的桶。逐条对照过的:
//
//	ccgsl.list_cores            #60  | ccgsl.list_core_versions  #61
//	ccgsl.list_core_builds      #62  | ccgsl.list_servers        #64
//	ccgsl.list_bedrock_versions #118 | ccgsl.read_server_log     #78
//	ccgsl.analyze_server_log    本地规则分析(不发网络请求、不调用模型)
//	ccgsl.check_java            #91  | ccgsl.read_server_properties #134
//	ccgsl.search_addons         #98  | ccgsl.list_installed_addons  #79/#145
//	ccgsl.recommend_addons      本地推荐(读已装清单)
//	ccgsl.list_scheduled_tasks  #105 | ccgsl.list_steam_games    #120
//	ccgsl.get_steam_deploy_status #122 | ccgsl.get_modpack_status #102
//	ccgsl.list_skills / read_skill  本地技能库(不碰配置与主机路径)
//	ccgsl.list_server_files     #136 | ccgsl.read_server_file    #137
//	ccgsl.get_server_status     #73  | ccgsl.get_server_port     读服务器记录
//	ccgsl.recommend_core        本地推荐 | ccgsl.mc_search      内容搜索(读)
//	ccgsl.curseforge_lookup     内容搜索(读;密钥在服务端使用,不回传)
//	ccgsl.check_update          #48
//
// ccgsl.get_launcher_settings 返回脱敏配置。保留既有管理员档，避免放宽
// 普通面板用户的工具权限。
var mcpReadOnlyTools = map[string]bool{
	"ccgsl.list_cores":              true,
	"ccgsl.list_core_versions":      true,
	"ccgsl.list_core_builds":        true,
	"ccgsl.list_servers":            true,
	"ccgsl.list_bedrock_versions":   true,
	"ccgsl.read_server_log":         true,
	"ccgsl.analyze_server_log":      true,
	"ccgsl.check_java":              true,
	"ccgsl.read_server_properties":  true,
	"ccgsl.search_addons":           true,
	"ccgsl.list_installed_addons":   true,
	"ccgsl.recommend_addons":        true,
	"ccgsl.list_scheduled_tasks":    true,
	"ccgsl.list_steam_games":        true,
	"ccgsl.get_steam_deploy_status": true,
	"ccgsl.get_modpack_status":      true,
	"ccgsl.list_skills":             true,
	"ccgsl.read_skill":              true,
	"ccgsl.list_server_files":       true,
	"ccgsl.read_server_file":        true,
	"ccgsl.get_server_status":       true,
	"ccgsl.get_server_port":         true,
	"ccgsl.recommend_core":          true,
	"ccgsl.mc_search":               true,
	"ccgsl.curseforge_lookup":       true,
	"ccgsl.check_update":            true,
}

// adminTierTool 判定工具是否属于「管理员档」。**默认从严**:只有显式列进
// mcpReadOnlyTools 的名字才放行,其余(20 个写工具 + get_launcher_settings +
// 将来新增却忘了登记的名字)一律需要管理员。
//
// 消毒名(ccgsl_foo,OpenAI function name 不允许点号)与真实名(ccgsl.foo)给出同一裁决。
func (s *Server) adminTierTool(name string) bool {
	return !mcpReadOnlyTools[wireToToolName(name)]
}

// adminTierToolNames 返回当前**已注册**的管理员档工具名(已排序),供测试与报告使用。
func (s *Server) adminTierToolNames() []string {
	out := []string{}
	for _, t := range s.tools {
		if s.adminTierTool(t.Name) {
			out = append(out, t.Name)
		}
	}
	sort.Strings(out)
	return out
}

// resolveAddonSlug 把「插件/模组名」解析成上游项目 slug(桌面版 install_addon 的 query 语义)。
// 优先级:slug 完全相等 > 标题完全相等(忽略大小写与空格)> 名称包含查询词 > 下载量最高。
// 解析不到任何候选时必须明确报错并给可执行的下一步(改用 ccgsl.search_addons 拿准确 slug)。
func resolveAddonSlug(ctx context.Context, query, mcVersion, loader, source string) (string, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return "", fmt.Errorf("缺少 id:请给 Modrinth/Hangar 项目 slug/id,或改用 query(插件/模组名)")
	}
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.NewReplacer(" ", "", "-", "", "_", "").Replace(s)
		return s
	}
	type cand struct {
		slug      string
		title     string
		downloads int64
	}
	var cands []cand
	if strings.EqualFold(strings.TrimSpace(source), "hangar") {
		// Hangar 只有插件:先按插件类型搜,搜不到再退回不带类型过滤(slug 本身就够用)。
		list, _, err := mods.SearchHangar(ctx, q, mcVersion, 10, 0)
		if err != nil {
			return "", fmt.Errorf("按名字 %q 搜索插件失败: %v;请改用 ccgsl.search_addons 查到准确 slug 后重试", q, err)
		}
		for _, a := range list {
			cands = append(cands, cand{slug: firstNonEmpty(a.Slug, a.ID), title: a.Title, downloads: a.Downloads})
		}
	} else {
		prefer := mods.PreferAuto
		kind := "plugin"
		if mods.DirForLoader(loader, "") == "mods" {
			kind = "mod"
		}
		list, _, _, err := mods.SearchModrinthVia(ctx, q, mcVersion, 10, 0, false, kind, prefer)
		if err != nil || len(list) == 0 {
			// 按 loader 推出来的类型过滤可能是错的(如 Paper 服装"插件"命中的项目
			// 被标成 mod):退一步用不带类型过滤的搜索再试一次,最后才报错。
			list2, _, _, err2 := mods.SearchModrinthVia(ctx, q, mcVersion, 10, 0, false, "", prefer)
			if err2 != nil {
				if err != nil {
					return "", fmt.Errorf("按名字 %q 搜索插件/模组失败: %v;请改用 ccgsl.search_addons 查到准确 slug 后重试", q, err)
				}
				return "", fmt.Errorf("按名字 %q 没有找到 %s 可用的插件/模组:请用 ccgsl.search_addons(query=%q, mc_version=%q) 查准确名字,或换一个同类插件", q, mcVersion, q, mcVersion)
			}
			list = list2
		}
		for _, a := range list {
			cands = append(cands, cand{slug: firstNonEmpty(a.Slug, a.ID), title: a.Title, downloads: a.Downloads})
		}
	}
	score := func(c cand) int {
		switch {
		case norm(c.slug) == norm(q):
			return 3
		case norm(c.title) == norm(q):
			return 2
		case strings.Contains(norm(c.title), norm(q)):
			return 1
		}
		return 0
	}
	kept := cands[:0:0]
	for _, c := range cands {
		if strings.TrimSpace(c.slug) != "" {
			kept = append(kept, c)
		}
	}
	if len(kept) == 0 {
		return "", fmt.Errorf("按名字 %q 没有解析到可用的上游项目:请用 ccgsl.search_addons 查准确名字后重试", q)
	}
	sort.SliceStable(kept, func(i, j int) bool {
		si, sj := score(kept[i]), score(kept[j])
		if si != sj {
			return si > sj
		}
		return kept[i].downloads > kept[j].downloads
	})
	return kept[0].slug, nil
}

func rpcErr(code int, msg string) *struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
} {
	return &struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}{code, msg}
}

// ---- 传输 ----

func (s *Server) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		http.Error(w, "read failed", http.StatusBadRequest)
		return
	}
	var req rpcRequest
	if json.Unmarshal(body, &req) != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(s.dispatch(r.Context(), req))
}

// RunStdio 以 MCP stdio 模式运行(供 Claude Desktop / Cline 等接入)。
func (s *Server) RunStdio() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if json.Unmarshal([]byte(line), &req) != nil {
			continue
		}
		_ = enc.Encode(s.dispatch(context.Background(), req))
	}
}

// ---- 工具注册(与 Windows 版 ccgsl.* 对齐,陆续补齐) ----

// registerTools 装配工具表:按功能域顺序追加下面这些 builder —— 顺序即对外契约。
//
// tools/list 的输出顺序(以及提示词里的工具清单)是稳定的对外行为,所以每个
// xxxTools() 返回的都是**一段连续**的工具块,追加顺序与拆分前逐字一致;
// TestToolListSchemaUnchanged 用 golden 快照(顺序 + 名字 + 描述 + schema + 读写分类)钉住它。
func (s *Server) registerTools() {
	s.tools = nil
	s.tools = append(s.tools, s.coreCatalogTools()...)
	s.tools = append(s.tools, s.serverCreateTools()...)
	s.tools = append(s.tools, s.serverProcessTools()...)
	s.tools = append(s.tools, s.serverLogTools()...)
	s.tools = append(s.tools, s.javaTools()...)
	s.tools = append(s.tools, s.coreInstallTools()...)
	s.tools = append(s.tools, s.launcherSettingsTools()...)
	s.tools = append(s.tools, s.serverFileTools()...)
	s.tools = append(s.tools, s.addonSearchTools()...)
	s.tools = append(s.tools, s.addonInstallTool()...)
	s.tools = append(s.tools, s.addonListTools()...)
	s.tools = append(s.tools, s.taskTools()...)
	s.tools = append(s.tools, s.backupTools()...)
	s.tools = append(s.tools, s.steamTools()...)
	s.tools = append(s.tools, s.modpackTools()...)
	s.registerExtraTools()
}

func (s *Server) coreCatalogTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.list_cores",
			Description: "列出创云镜像可用的服务端核心(Paper/Purpur/Forge/Fabric 等)。",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				cores, err := source.CoreYunTypes(ctx)
				if err != nil {
					return nil, err
				}
				return map[string]any{"cores": cores}, nil
			},
		},
		{
			Name:        "ccgsl.list_core_versions",
			Description: "列出指定核心的全部 MC 版本(新→旧)。type 是核心类型键(PAPER/FORGE/FABRIC…),也接受 paper、\"Paper 服务端\" 这类写法。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"type": map[string]any{"type": "string"},
			}, "required": []string{"type"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				typ := loaderArg(a)
				key := coreyunKeyFor(typ)
				if key == "" {
					return nil, fmt.Errorf("无法识别的核心类型「%s」:可用 paper/purpur/folia/spigot/forge/"+
						"neoforge/fabric/quilt/velocity/mohist/arclight;可先用 ccgsl.list_cores 看镜像里的全部类型", typ)
				}
				vs, err := source.CoreYunVersions(ctx, key)
				if err != nil {
					return nil, err
				}
				return map[string]any{"type": key, "versions": vs}, nil
			},
		},
		{
			Name:        "ccgsl.list_core_builds",
			Description: "列出核心某版本的全部构建(分页拉全量,含下载地址与大小)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"type":       map[string]any{"type": "string"},
				"mc_version": map[string]any{"type": "string"},
			}, "required": []string{"type", "mc_version"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				typ := loaderArg(a)
				ver := versionArg(a)
				key := coreyunKeyFor(typ)
				if key == "" || ver == "" {
					return nil, fmt.Errorf("缺少或无法识别的参数:需要 type(核心类型,如 paper;" +
						"可先用 ccgsl.list_cores 查看)与 mc_version(游戏版本,如 1.21.1)")
				}
				bs, err := source.CoreYunBuilds(ctx, key, ver)
				if err != nil {
					return nil, err
				}
				return map[string]any{"type": key, "mc_version": ver, "builds": bs}, nil
			},
		},
		{
			Name:        "ccgsl.list_servers",
			Description: "列出已创建的服务器及其运行状态。",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return map[string]any{"servers": s.svc.List()}, nil
			},
		},
	}
}

func (s *Server) serverCreateTools() []Tool {
	return []Tool{
		{
			Name: "ccgsl.create_server",
			Description: "创建服务器(目录+eula+默认属性)。Java 版:同时给出核心类型(type,如 paper)与 mc_version 时" +
				"会自动从创云镜像下载对应的最新核心到服务器目录并写入核心文件(与桌面版行为一致)," +
				"这样建好的服务器可直接启动;只给 name(或核心下载失败)时仍会建好服务器记录," +
				"之后用 ccgsl.install_core 补装核心即可。基岩版:type=\"bedrock\"," +
				"自动下载 Mojang BDS zip 解压(无需 Java/核心),可选 bedrock_version 指定版本、" +
				"bedrock_download_source 指定源(coreyun/official)。写操作,须先征得用户同意。",
			Write: true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"name":                    map[string]any{"type": "string"},
				"core_file":               map[string]any{"type": "string"},
				"type":                    map[string]any{"type": "string"},
				"mc_version":              map[string]any{"type": "string"},
				"build":                   map[string]any{"type": "string"},
				"bedrock_version":         map[string]any{"type": "string"},
				"bedrock_download_source": map[string]any{"type": "string"},
				"min_memory_mb":           map[string]any{"type": "integer"},
				"max_memory_mb":           map[string]any{"type": "integer"},
				"accept_eula":             map[string]any{"type": "boolean"},
			}, "required": []string{"name"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				// 服务器名三种写法都要认(桌面版 name、Linux 版 server_name、部分客户端用 server)。
				name := firstNonEmpty(str(a, "name"), str(a, "server_name"), str(a, "server"))
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 name(或 server_name)给一个英文/数字名字," +
						"例如 {\"name\":\"myserver\",\"type\":\"paper\",\"mc_version\":\"1.21.1\"}")
				}
				// 加载器参数三个写法都要认:Linux 版历史名 server_type、桌面版 type、以及 AI 方案里的
				// loader —— 只读其中一个,按别处习惯传参的模型就会静默丢掉服务器类型。
				typ := firstNonEmpty(str(a, "server_type"), str(a, "type"), str(a, "loader"))
				if strings.EqualFold(typ, "bedrock") {
					if name == "" {
						return nil, fmt.Errorf("缺少 name")
					}
					if _, exists := s.svc.Get(name); exists {
						return nil, fmt.Errorf("已存在同名服务器")
					}
					// 走任务注册表:任务中心能看到「创建基岩版服务器」的下载进度/能取消,
					// 而本工具仍然等目录就绪后才返回(同步语义不变,见 task.go)。
					res, err := s.prepareBedrockServer(ctx, name,
						str(a, "bedrock_version"), str(a, "bedrock_download_source"))
					if err != nil {
						return nil, err
					}
					ver, _ := res["bedrock_version"].(string)
					rec := server.Record{
						Name: name, Type: "bedrock", Version: ver,
						CoreFile: "bedrock_server", OutputDecode: "utf-8", InputEncode: "follow",
					}
					if err := s.svc.Create(rec); err != nil {
						return nil, err
					}
					return map[string]any{"ok": true, "name": name, "server_type": "bedrock",
						"bedrock_version": ver, "download_source": res["download_source"]}, nil
				}
				core := firstNonEmpty(str(a, "core_file"), str(a, "core_file_name"))
				ver := versionArg(a)
				rec := server.Record{
					Name: name, Type: strings.ToLower(strings.TrimSpace(typ)), CoreFile: core, Version: ver,
					MinMemMB: intOfAny(a, []string{"min_memory_mb", "min_memory"}, 1024),
					MaxMemMB: intOfAny(a, []string{"max_memory_mb", "max_memory"}, 2048),
				}
				if err := s.svc.Create(rec); err != nil {
					return nil, err
				}
				out := map[string]any{
					"ok": true, "name": name, "server_type": rec.Type, "mc_version": ver,
					"min_memory_mb": rec.MinMemMB, "max_memory_mb": rec.MaxMemMB,
				}
				// 与桌面版 create_server 同语义:没指定核心文件、但给了加载器与 MC 版本 → 现场下载该
				// 版本最新核心并写入 core_file_name,让「建服即可启动」成立。下载失败**不**回滚建服
				// (建服本身是合法中间态,见 manager.Create),但必须把原因与下一步明确回给模型/用户。
				// 只在**镜像认得的加载器**上自动下核心:external/steam/自定义类型本来就不该有 Java 核心。
				if core == "" && ver != "" && coreyunTypeKey(strings.ToLower(strings.TrimSpace(typ))) != "" {
					b, derr := s.downloadCoreFor(ctx, typ, ver, str(a, "build"), name)
					if derr != nil {
						out["core_installed"] = false
						out["warning"] = "服务器已创建,但核心没有装好:" + derr.Error() +
							"。请调用 ccgsl.install_core(server_name=\"" + name + "\", loader=\"" + typ +
							"\", mc_version=\"" + ver + "\")重试,或到「核心下载」页手动安装后再启动。"
						return out, nil
					}
					patch := server.SettingsPatch{CoreFile: b.File}
					if rec.Type == "" {
						patch.Type = strings.ToLower(strings.TrimSpace(typ))
					}
					if err := s.svc.UpdateSettings(name, patch); err != nil {
						return nil, err
					}
					out["core_installed"] = true
					out["core_file_name"] = b.File
					out["core_size"] = b.Size
				}
				return out, nil
			},
		},
		{
			Name:        "ccgsl.list_bedrock_versions",
			Description: "列出可用的 Minecraft 基岩版(BDS)服务端版本(latest 为最新版;抓 minecraft.wiki,24h 缓存;只读)。",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return bedrock.VersionList(s.cfg.Dir), nil
			},
		},
	}
}

func (s *Server) serverProcessTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.start_server",
			Description: "启动服务器。若返回「该服务器还没有核心文件」,说明这台服务器还没装核心:先调用 ccgsl.install_core(server_name, loader, mc_version) 装好核心再启动。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"name": map[string]any{"type": "string"},
			}, "required": []string{"name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定要启动的服务器")
				}
				if err := s.svc.Start(name); err != nil {
					if server.IsCoreFileMissing(err) {
						return nil, fmt.Errorf("%w;也可以直接调用 ccgsl.install_core"+
							"(server_name=\"%s\") 自动下载安装核心", err, name)
					}
					return nil, err
				}
				return map[string]any{"ok": true}, nil
			},
		},
		{
			Name:        "ccgsl.stop_server",
			Description: "停止服务器(默认发 stop 命令优雅退出)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"name": map[string]any{"type": "string"},
			}, "required": []string{"name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定要停止的服务器")
				}
				if err := s.svc.Stop(name); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true}, nil
			},
		},
		{
			Name:        "ccgsl.send_server_command",
			Description: "向运行中的服务器发送控制台命令(写操作)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"command":     map[string]any{"type": "string"},
			}, "required": []string{"server_name", "command"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定目标服务器")
				}
				cmd, _ := a["command"].(string)
				if err := s.svc.Send(name, cmd); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true}, nil
			},
		},
	}
}

func (s *Server) serverLogTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.read_server_log",
			Description: "读取服务器日志尾部(logs/latest.log;运行中回退控制台缓冲)。lines 为取多少行(默认 100,上限 500)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"lines":       map[string]any{"type": "integer"},
			}, "required": []string{"server_name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name 指定目标服务器")
				}
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				// lines 与桌面版同语义:默认 100 行、夹在 1~500(见桌面 read_server_log)。
				n := clampLogLines(intArg(a, []string{"lines", "tail", "limit", "last_lines"},
					defaultLogLines))
				return map[string]any{"server_name": name,
					"log_tail": tailLines(s.svc.LogTail(name, maxLogTailBytes), n)}, nil
			},
		},
		{
			Name:        "ccgsl.analyze_server_log",
			Description: "用本地规则分析服务器日志中的报错(Windows 版同款规则库)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
			}, "required": []string{"server_name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定目标服务器")
				}
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				tail := s.svc.LogTail(name, 256*1024)
				if tail == "" {
					return nil, fmt.Errorf("未找到服务器日志")
				}
				return map[string]any{"server_name": name, "findings": analyzeRules(tail), "log_tail": tail}, nil
			},
		},
	}
}

func (s *Server) javaTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.check_java",
			Description: "检测已安装的 Java 并判断是否满足指定 MC 版本的最低要求(mc_version 也可写成 game_version;只给服务器名时按它的记录推断版本)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"mc_version": map[string]any{"type": "string"},
			}, "required": []string{"mc_version"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				mc := versionArg(a)
				need := java.MinMajorForMcVersion(mc)
				if name := srvName(a); name != "" {
					if rec, ok := s.svc.Get(name); ok {
						if mc != "" {
							rec.Version = mc
						}
						inferredMC, artifactNeed := server.JavaRequirement(rec, s.svc.Dir(name))
						if mc == "" {
							mc = firstNonEmpty(inferredMC, rec.Version)
						}
						need = max(need, artifactNeed)
					}
				}
				dets := java.Detect(s.cfg.Dir)
				picked := java.PickForMajor(dets, need)
				return map[string]any{
					"mc_version": mc, "required_major": need, "satisfied": picked != "",
					"best_java": picked, "available": dets,
				}, nil
			},
		},
		{
			Name:        "ccgsl.install_java",
			Description: "一键下载安装 Temurin JDK(免管理员,装到数据目录 JDK/)。major 取 8/11/17/21 等,按 MC 版本需要填(1.20.5+ 用 21,1.18~1.20.4 用 17,≤1.16.5 用 8)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"major": map[string]any{"type": "integer"},
			}, "required": []string{"major"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				// 模型可能写成 "major": "21"、"java_version": "Java 21"、"version": "1.8.0_402",
				// 这些都要能读出主版本号。
				major := javaMajorArg(a)
				if major < 8 || major > 30 {
					// 回显**值**而不是整份参数表:fmt.Sprint(a) 会把 map[major:99] 这种
					// Go 语法写进给用户看的报错里。
					raw := firstNonEmpty(argEcho(a, "major", "java_version", "version",
						"java", "major_version", "jdk"), echoValue(a))
					return nil, fmt.Errorf("Java 主版本号无效(收到 %s)。请填 8~30 之间的整数:"+
						"1.20.5 及以上的核心填 21,1.18~1.20.4 填 17,1.16.5 及以下填 8;"+
						"不知道填哪个时,先调用 ccgsl.check_java(mc_version=…) 拿 required_major", raw)
				}
				dets := java.Detect(s.cfg.Dir)
				if picked := java.PickForMajor(dets, major); picked != "" {
					return map[string]any{"ok": true, "reused": true, "java": picked}, nil
				}
				url, name, err := java.AdoptiumAsset(ctx, major)
				if err != nil {
					return nil, err
				}
				id, err := s.dl.Start(url, name, "", 0, s.cfg.Path("JDK"))
				if err != nil {
					return nil, err
				}
				s.dl.SetLabel(id, fmt.Sprintf("Java %d 安装", major))
				t, err := s.dl.Wait(ctx, id, 20*time.Minute)
				if err != nil || t.Status != download.StatusDone {
					return nil, fmt.Errorf("JDK 下载失败: %v %s", err, t.Error)
				}
				if err := java.ExtractTarGz(filepath.Join(s.cfg.Path("JDK"), name), s.cfg.Path("JDK")); err != nil {
					return nil, err
				}
				_ = os.Remove(filepath.Join(s.cfg.Path("JDK"), name))
				dets = java.Detect(s.cfg.Dir)
				picked := java.PickForMajor(dets, major)
				if picked == "" {
					return nil, fmt.Errorf("JDK 解压后未检测到可用 Java")
				}
				return map[string]any{"ok": true, "reused": false, "java": picked, "major": major}, nil
			},
		},
	}
}

func (s *Server) coreInstallTools() []Tool {
	return []Tool{
		{
			Name: "ccgsl.download_core",
			Description: "下载指定核心构建:不带 server_name 时下到数据目录 Downloads/(「已下载的核心」区域)并登记," +
				"与桌面版一致;带了 server_name 时直接下到该服务器目录并写回核心文件名(等同 ccgsl.install_core)。" +
				"type 是镜像里的核心类型(paper→PAPER 等),build 留空取该版本最新构建。",
			Write: true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"type":       map[string]any{"type": "string"},
				"mc_version": map[string]any{"type": "string"},
				"build":      map[string]any{"type": "string"},
			}, "required": []string{"type", "mc_version", "build"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				// 参数别名(桌面版 type / 方案里的 loader / 页面上的 core_type)+ 版本别名
				// (game_version / version)都要认。
				typ := firstNonEmpty(loaderArg(a), func() string {
					if rec, ok := s.svc.Get(srvName(a)); ok {
						return rec.Type
					}
					return ""
				}())
				ver := firstNonEmpty(versionArg(a), func() string {
					if rec, ok := s.svc.Get(srvName(a)); ok {
						return rec.Version
					}
					return ""
				}())
				if coreyunKeyFor(typ) == "" || ver == "" {
					return nil, fmt.Errorf("不知道要下载哪个核心:请给 type(核心类型,如 paper;" +
						"可先用 ccgsl.list_cores 查看)与 mc_version(如 1.21.1);" +
						"如果服务器已经建好,也可以只给 server_name,由记录里的类型与版本推断")
				}
				buildName := firstNonEmpty(str(a, "build"), str(a, "build_number"))
				srv := srvName(a)
				if srv == "" {
					// 桌面版语义(CCGSLMcpServerCoreYun.cpp:498):没有服务器时下到数据目录
					// Downloads/ 并登记,而不是报「缺少服务器名」。
					return s.downloadCoreToDownloads(ctx, typ, ver, buildName)
				}
				if _, ok := s.svc.Get(srv); !ok {
					rec := server.Record{Name: srv, Type: strings.ToLower(strings.TrimSpace(typ)), Version: ver,
						MinMemMB: 1024, MaxMemMB: 2048}
					if err := s.svc.Create(rec); err != nil {
						return nil, err
					}
				}
				pick, err := s.downloadCoreFor(ctx, typ, ver, buildName, srv)
				if err != nil {
					return nil, err
				}
				// 关键:把核心文件名写回记录 —— 否则"先建服、后装核心"的服务器一直缺 core_file_name,
				// 启动时又被判成"还没有核心文件"。
				patch := server.SettingsPatch{CoreFile: pick.File}
				if rec, ok := s.svc.Get(srv); ok {
					if strings.TrimSpace(rec.Type) == "" {
						patch.Type = strings.ToLower(strings.TrimSpace(typ))
					}
					if strings.TrimSpace(rec.Version) == "" {
						patch.Version = ver
					}
				}
				if err := s.svc.UpdateSettings(srv, patch); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "server_name": srv, "file": pick.File, "size": pick.Size}, nil
			},
		},
		{
			Name: "ccgsl.install_core",
			Description: "给已存在的服务器安装 Java 版服务端核心:按 loader(paper/purpur/fabric/forge/neoforge 等)与 mc_version " +
				"解析镜像构建、下载到服务器目录并写回核心文件名。启动报「该服务器还没有核心文件」、或建服时没带核心时用它补装;" +
				"build 留空自动取该版本最新构建,已在目录里的同名核心会复用不再重复下载。",
			Write: true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"name":        map[string]any{"type": "string", "description": "server_name 的别名(与桌面版一致)"},
				"loader":      map[string]any{"type": "string", "description": "加载器,如 paper/purpur/fabric/forge/neoforge;留空用服务器记录里的类型"},
				"type":        map[string]any{"type": "string", "description": "loader 的别名"},
				"mc_version":  map[string]any{"type": "string", "description": "Minecraft 版本,如 1.21.1;留空用服务器记录里的版本"},
				"build":       map[string]any{"type": "string"},
			}, "required": []string{}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定要装核心的服务器")
				}
				rec, ok := s.svc.Get(name)
				if !ok {
					return nil, fmt.Errorf("服务器不存在: %s(请先用 ccgsl.list_servers 确认名字,或用 ccgsl.create_server 建服)", name)
				}
				if rec.Running {
					return nil, fmt.Errorf("服务器正在运行,请先停止(ccgsl.stop_server)再安装核心")
				}
				loader := firstNonEmpty(loaderArg(a), rec.Type)
				if loader == "" {
					return nil, fmt.Errorf("不知道要装哪个核心:请在参数里给出 loader" +
						"(例如 \"paper\"/\"fabric\"/\"forge\"),或先用 ccgsl.update_server 指定服务器类型")
				}
				ver := firstNonEmpty(versionArg(a), rec.Version)
				if ver == "" {
					return nil, fmt.Errorf("不知道要装哪个游戏版本的核心:请给出 mc_version(例如 \"1.21.1\")")
				}
				pick, err := s.downloadCoreFor(ctx, loader, ver, firstNonEmpty(str(a, "build"), str(a, "build_number")), name)
				if err != nil {
					return nil, err
				}
				patch := server.SettingsPatch{CoreFile: pick.File}
				if strings.TrimSpace(rec.Type) == "" {
					patch.Type = strings.ToLower(strings.TrimSpace(loader))
				}
				if strings.TrimSpace(rec.Version) == "" {
					patch.Version = ver
				}
				if err := s.svc.UpdateSettings(name, patch); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "server_name": name, "loader": loader,
					"mc_version": ver, "core_file_name": pick.File, "size": pick.Size}, nil
			},
		},
	}
}

func (s *Server) launcherSettingsTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.get_launcher_settings",
			Description: "读取启动器全部设置(下载/控制台/MCP/AI 服务商/Steam/主题/模组包转换等所有配置组)。",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return s.cfg.RedactedSnapshot(), nil
			},
		},
		{
			Name:        "ccgsl.update_launcher_settings",
			Description: "修改启动器设置(settings 为 {配置组: {键: 值}} 嵌套对象;写操作,须先征得用户同意)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"settings": map[string]any{"type": "object"},
			}, "required": []string{"settings"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				settings, _ := a["settings"].(map[string]any)
				patch := make(map[string]map[string]any, len(settings))
				var applied []string
				for group, raw := range settings {
					values, ok := raw.(map[string]any)
					if !ok {
						return nil, fmt.Errorf("settings 必须是 {配置组: {键: 值}} 对象")
					}
					patch[group] = values
					for key := range values {
						applied = append(applied, group+"."+key)
					}
				}
				if len(applied) == 0 {
					return nil, fmt.Errorf("settings 必须是非空对象 {配置组: {键: 值}}:请给出要改的配置项," +
						"可用 ccgsl.get_launcher_settings 查看现有组与键")
				}
				if err := s.cfg.Apply(patch); err != nil {
					return nil, fmt.Errorf("无法保存配置，请检查数据目录和配置文件")
				}
				sort.Strings(applied)
				return map[string]any{"ok": true, "applied": applied}, nil
			},
		},
	}
}

func (s *Server) serverFileTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.read_server_properties",
			Description: "读取服务器 server.properties。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
			}, "required": []string{"server_name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定目标服务器")
				}
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				b, err := os.ReadFile(filepath.Join(s.svc.Dir(name), "server.properties"))
				if err != nil {
					return nil, fmt.Errorf("server.properties 不存在")
				}
				props := map[string]string{}
				for _, line := range strings.Split(string(b), "\n") {
					line = strings.TrimSpace(line)
					if line == "" || strings.HasPrefix(line, "#") {
						continue
					}
					if k, v, ok := strings.Cut(line, "="); ok {
						props[strings.TrimSpace(k)] = strings.TrimSpace(v)
					}
				}
				return map[string]any{"properties": props}, nil
			},
		},
		{
			Name:        "ccgsl.write_server_file",
			Description: "写入服务器目录内的文本配置文件(相对路径,无 .. 穿越;≤256KB;写操作,须先征得用户同意)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"path":        map[string]any{"type": "string"},
				"content":     map[string]any{"type": "string"},
			}, "required": []string{"server_name", "path", "content"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定目标服务器%s", s.serverNameHint())
				}
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s%s", name, s.serverNameHint())
				}
				rel, rerr := serverRelPath(s.svc.Dir(name), a)
				if rerr != nil {
					return nil, rerr
				}
				content, hasContent := a["content"].(string)
				if !hasContent {
					for _, k := range []string{"text", "data", "body", "value"} {
						if v, ok := a[k].(string); ok {
							content, hasContent = v, true
							break
						}
					}
				}
				if !hasContent {
					return nil, fmt.Errorf("缺少 content:请给出要写入 %s 的完整文件内容(也接受 text/data/body)。"+
						"只改 server.properties 的某几项时用 ccgsl.update_server_settings 更安全", rel)
				}
				if len(content) > 256*1024 {
					return nil, fmt.Errorf("文件内容过大(>256KB)")
				}
				dir, release, err := s.svc.AcquireDirectoryOperation(name, "AI 写入服务器文件")
				if err != nil {
					return nil, err
				}
				defer release()
				// 防目录穿越:相对路径必须留在服务器目录内(serverRelPath 已校验一遍,
				// 这里再按服务器目录做一次前缀断言,双保险)。
				dest := filepath.Join(dir, filepath.FromSlash(rel))
				if !strings.HasPrefix(dest, dir) {
					return nil, fmt.Errorf("路径非法: %s", rel)
				}
				if err := writeAnchoredServerText(dir, rel, []byte(content)); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "server_name": name, "path": rel, "bytes": len(content)}, nil
			},
		},
	}
}

func (s *Server) addonSearchTools() []Tool {
	return []Tool{
		{
			Name: "ccgsl.search_addons",
			Description: "在 Modrinth 搜索插件/模组;建议带 game_version 与 loader(服务器 MC 版本与加载器,如 1.21.1/paper、1.20.1/forge)," +
				"结果只含适配项目。返回可安装项目的 slug(先用它确定项目再装最稳)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"query":        map[string]any{"type": "string"},
				"game_version": map[string]any{"type": "string"},
				"loader":       map[string]any{"type": "string"},
			}, "required": []string{"query"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				q := strAny(a, "query", "q", "name", "keyword", "search")
				if q == "" {
					return nil, fmt.Errorf("缺少 query:请给出要搜索的关键词(例如 \"LuckPerms\");" +
						"要用 id 直接装可以调 ccgsl.install_addon(id=…)")
				}
				rec, hasSrv := server.Record{}, false
				if n := srvName(a); n != "" {
					rec, hasSrv = s.svc.Get(n)
				}
				mc := versionArg(a)
				if mc == "" && hasSrv {
					mc = rec.Version
				}
				loader := mods.NormalizeLoader(loaderArg(a))
				if loader == "" && hasSrv {
					loader = mods.LoaderForServerType(rec.Type)
				}
				cat := mods.NormalizeCategory(str(a, "category"))
				if cat == "" && loader != "" {
					if mods.DirForLoader(loader, rec.Type) == "plugins" {
						cat = "plugin"
					} else {
						cat = "mod"
					}
				}
				kind := ""
				switch cat {
				case "plugin":
					kind = "plugin"
				case "mod":
					kind = "mod"
				}
				src := strings.ToLower(strAny(a, "source", "site"))
				notes := []string{}
				addons := []mods.Addon{}
				total := 0
				searchModrinth := func(mcFilter string) error {
					// 搜插件时不加 server_side 过滤(插件都属于服务端);
					// 搜模组时加上,免得把"仅客户端"的模组装到服务器上。
					list, t, _, err := mods.SearchModrinthVia(ctx, q, mcFilter, 20, 0,
						cat == "mod", kind, mods.PreferAuto)
					if err != nil {
						return err
					}
					addons, total = list, t
					return nil
				}
				switch src {
				case "hangar":
					list, t, err := mods.SearchHangar(ctx, q, mc, 20, 0)
					if err != nil {
						return nil, fmt.Errorf("Hangar 搜索失败:%w;可改用 source=\"modrinth\" 或稍后重试", err)
					}
					addons, total = list, t
				case "all":
					if err := searchModrinth(mc); err != nil {
						notes = append(notes, "Modrinth 搜索失败:"+err.Error())
					}
					if list, t, err := mods.SearchHangar(ctx, q, mc, 20, 0); err == nil {
						addons = append(addons, list...)
						total += t
					} else {
						notes = append(notes, "Hangar 搜索失败:"+err.Error())
					}
				default:
					if err := searchModrinth(mc); err != nil {
						return nil, fmt.Errorf("搜索失败:%w;可换一个来源(source=\"hangar\")或稍后重试", err)
					}
					// 带版本过滤搜不到时放宽一次:上游常常不逐版本声明 game_versions
					// (如 EssentialsX),不下这个台阶模型就会误判成"项目不存在"。
					if len(addons) == 0 && mc != "" {
						if err := searchModrinth(""); err == nil && len(addons) > 0 {
							notes = append(notes, fmt.Sprintf(
								"Modrinth 上没有声明适配 %s 的项目,已忽略版本过滤再搜一次(结果可能不兼容,请核对)", mc))
						}
					}
				}
				// 把「与关键词精确同名/前缀同名」的项目排到最前:上游的相关度排序会把
				// "EssentialsX-GUI" 排在 "EssentialsX" 前面,模型照第一条取就会装错。
				mods.SortAddonsByRelevance(q, addons)
				out := map[string]any{"query": q, "addons": addons, "total": total,
					"source": firstNonEmpty(src, "modrinth"), "mc_version": mc, "loader": loader}
				if hasSrv {
					out["server_name"] = rec.Name
				}
				if len(notes) > 0 {
					out["notes"] = notes
				}
				if len(addons) > 0 {
					first := addons[0]
					out["hint"] = fmt.Sprintf("安装示例:ccgsl.install_addon(server_name=%q, source=%q, id=%q, loader=%q);"+
						"也可以省掉 id,直接让 install_addon 按名字解析。",
						rec.Name, firstNonEmpty(first.Source, "modrinth"), firstNonEmpty(first.Slug, first.ID), loader)
				} else {
					out["hint"] = "没有搜到项目:换更短的关键词(例如只留一个单词)或去掉版本/类型过滤再试;" +
						"上游确实没有的项目可以用 url + file_name 直链安装。"
				}
				return out, nil
			},
		},
	}
}

func (s *Server) addonInstallTool() []Tool {
	return []Tool{
		{
			Name: "ccgsl.install_addon",
			Description: "下载插件/模组文件到指定服务器的 plugins 或 mods 目录(url/file_name 直下,或按 slug/query 在 Modrinth 自动解析;" +
				"Modrinth 没有的项目用 cf_slug/cf_project_id 走 CurseForge 代理解析);" +
				"自动解析时严格匹配服务器 MC 版本与加载器(release 优先),并自动安装 required 依赖(如 AE2→guideme),不装不兼容版本;" +
				"缺省 mc_version/loader 时从服务器配置自动推断。基岩版:category=\"bedrock_addon\" + url/file_name(.mcpack/.mcaddon/.zip)," +
				"自动按 manifest 分流到 behavior_packs/resource_packs 并写入世界启用清单;写操作,须先征得用户同意。",
			Write: true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name":   map[string]any{"type": "string"},
				"url":           map[string]any{"type": "string"},
				"file_name":     map[string]any{"type": "string"},
				"slug":          map[string]any{"type": "string"},
				"query":         map[string]any{"type": "string"},
				"cf_slug":       map[string]any{"type": "string"},
				"cf_project_id": map[string]any{"type": "string"},
				"mc_version":    map[string]any{"type": "string"},
				"loader":        map[string]any{"type": "string"},
				"category":      map[string]any{"type": "string"},
			}, "required": []string{"server_name"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				// 服务器名与「要装什么」都要能只给名字就干活:
				//   - 项目引用可以是 id/slug,也可以是**人话名**(LuckPerms / Spark),
				//     由 mods.ResolveAddon 去上游搜索并挑最匹配的项目;
				//   - name 既是 server_name 的别名(与桌面版一致),也可能被模型用来指插件名:
				//     先看它是不是一台已存在的服务器,再决定它的语义。
				name := str(a, "server_name")
				alias := str(a, "name")
				ref := firstNonEmpty(str(a, "id"), str(a, "slug"), str(a, "query"),
					str(a, "name_query"), str(a, "project"), str(a, "project_id"), str(a, "project_slug"))
				if alias != "" {
					_, aliasIsServer := s.svc.Get(alias)
					switch {
					case name == "" && (aliasIsServer || ref != ""):
						name = alias
					case ref == "" && !strings.EqualFold(alias, name) && !aliasIsServer:
						// {"name":"LuckPerms"} 或 {"server_name":"s1","name":"LuckPerms"}:
						// 这里的 name 是插件/模组名,不是服务器名。
						ref = alias
					}
				}
				if name == "" {
					if ref != "" {
						return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定要装到哪台服务器"+
							"(收到「%s」,已按要安装的插件/模组名理解)%s", ref, s.serverNameHint())
					}
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定目标服务器%s", s.serverNameHint())
				}
				rec, ok := s.svc.Get(name)
				if !ok {
					return nil, fmt.Errorf("服务器不存在: %s%s", name, s.serverNameHint())
				}
				serverDir, release, err := s.svc.AcquireDirectoryOperation(name, "AI 安装模组或插件")
				if err != nil {
					return nil, err
				}
				defer release()
				// 基岩版行为包/资源包:下载 .mcpack/.mcaddon 后按 manifest 分流安装。
				if strings.EqualFold(str(a, "category"), "bedrock_addon") {
					purl := str(a, "url")
					fileName := str(a, "file_name")
					if purl == "" && fileName == "" {
						return nil, fmt.Errorf("缺少 url 或 file_name(基岩版附加包直链)")
					}
					if fileName == "" {
						if idx := strings.LastIndex(purl, "/"); idx >= 0 && idx+1 < len(purl) {
							fileName = purl[idx+1:]
						}
					}
					// 文件名必须校验:直接 filepath.Join(os.TempDir(), "ccgsl-"+fileName) 时,
					// 一个带 ../ 的 URL 就能把临时文件写到 /tmp 之外。
					safe, serr := mods.SafeAddonFileName(fileName)
					if serr != nil {
						return nil, fmt.Errorf("%v(基岩版附加包请用 .mcpack/.mcaddon/.zip 的直链)", serr)
					}
					fileName = safe
					tmp := filepath.Join(os.TempDir(), "ccgsl-"+fileName)
					if err := downloadFileTo(ctx, purl, tmp); err != nil {
						return nil, fmt.Errorf("附加包下载失败: %w", err)
					}
					defer os.Remove(tmp)
					res := bedrock.InstallPack(serverDir, tmp, str(a, "world"))
					if okRes, _ := res["ok"].(bool); !okRes {
						msg, _ := res["error"].(string)
						return nil, fmt.Errorf("%s", msg)
					}
					return map[string]any{"ok": true, "server_name": name, "installed": res["installed"]}, nil
				}
				mc := firstNonEmpty(str(a, "mc_version"), str(a, "game_version"),
					str(a, "version"), rec.Version)
				cat := mods.NormalizeCategory(str(a, "category"))
				loader := firstNonEmpty(mods.NormalizeLoader(str(a, "loader")),
					mods.NormalizeLoader(str(a, "server_type")),
					mods.NormalizeLoader(str(a, "type")),
					mods.LoaderForServerType(rec.Type))
				src := strings.ToLower(strings.TrimSpace(str(a, "source")))
				versionKey := firstNonEmpty(str(a, "version_key"), str(a, "version_id"))
				prefer := mods.PreferAuto
				if b, _ := a["mcim"].(bool); b {
					prefer = mods.PreferMirror
				}
				// 直链分支:schema 里 advertised 的 url/file_name 也要认(文件名能直接从 URL
				// 推出来时不必再给)。
				if purl := strings.TrimSpace(str(a, "url")); purl != "" {
					fileName := firstNonEmpty(str(a, "file_name"), fileNameFromURL(purl))
					if fileName == "" {
						return nil, fmt.Errorf("给了 url 但推不出文件名:请同时给出 file_name" +
							"(例如 \"LuckPerms-Bukkit-5.5.71.jar\")")
					}
					dirName := mods.DirForCategory(cat, loader, rec.Type)
					maxBytes := 0 // 0 = 用 mods.MaxAddonBytes 默认上限
					if mb := intOf(a, "max_mb", 0); mb > 0 {
						maxBytes = mb << 20
					}
					dest, derr := mods.InstallAddonFromURL(ctx, serverDir, dirName,
						purl, fileName, int64(maxBytes), nil)
					if derr != nil {
						return nil, fmt.Errorf("按直链安装 %s 没成功:%w", fileName, derr)
					}
					return map[string]any{"ok": true, "server_name": name, "file": fileName,
						"dest": dest, "dir": dirName, "loader": loader, "mc_version": mc,
						"source": "url", "resolved": "按你给的直链安装(" + fileName + ")"}, nil
				}
				// 桌面契约的 CurseForge 分支(cf_slug / cf_project_id):Modrinth 没有的
				// CurseForge 独占模组(如 FTB Chunks)。桌面在 slug 为空时才走这里
				// (CCGSLMcpServerAddonInstall.cpp:238-289),这里同样让 slug/query 优先。
				if ref == "" {
					if cfSlug, cfPid := str(a, "cf_slug"), str(a, "cf_project_id"); cfSlug != "" || cfPid != "" {
						return s.installAddonFromCurseForge(ctx, name, rec, cfSlug, cfPid, mc, loader, cat)
					}
				}
				// 名字/slug/id → 可下载文件:搜索、挑最匹配、必要时按同族加载器或
				// 上游未声明的兼容区间放宽,并把"解析成了什么"回给模型/用户核对。
				req := mods.AddonRequest{
					Ref: ref, Source: src, Category: cat, MCVersion: mc, Loader: loader,
					ServerType: rec.Type, VersionKey: versionKey, Prefer: prefer,
				}
				res, rerr := mods.ResolveAddon(ctx, req)
				if rerr != nil {
					// 双保险:老路径(纯搜索,按 loader 推断出类型 facet 再搜一次)。
					// 两条路径的 facet 组合不同,命中面不完全重合。
					if slug := addonSlugFallback(ctx, ref, mc, loader, src); slug != "" && slug != ref {
						req.Ref = slug
						if res2, rerr2 := mods.ResolveAddon(ctx, req); rerr2 == nil {
							res, rerr = res2, nil
						}
					}
					if rerr != nil {
						return nil, rerr
					}
				}
				dest, derr := mods.InstallTo(ctx, serverDir, res.Dir, res.FileURL, res.FileName, nil)
				if derr != nil {
					return nil, fmt.Errorf("下载 %s 失败:%w;可稍后重试,或改用 url + file_name 直链安装", res.FileName, derr)
				}
				out := map[string]any{"ok": true, "server_name": name, "file": res.FileName,
					"dest": dest, "dir": res.Dir, "loader": res.Loader, "mc_version": res.MCVersion,
					"source": res.Source, "slug": res.Slug, "project_id": res.ProjectID,
					"title": res.Title, "resolved": res.Resolved}
				if versionKey != "" {
					out["version_key"] = versionKey
				}
				if len(res.Notes) > 0 {
					out["notes"] = res.Notes
				}
				return out, nil
			},
		},
	}
}

// installAddonFromCurseForge 走 CurseForge(cfwidget 无 key 代理,与
// ccgsl.curseforge_lookup 同一套查询)解析 cf_slug / cf_project_id 并安装:
// 取第一个 release 文件直下到 plugins/ 或 mods/。对应桌面
// CCGSLMcpServerAddonInstall.cpp:268-289 的 cf_slug/cf_project_id 分支。
func (s *Server) installAddonFromCurseForge(ctx context.Context, srvName string, rec server.Record,
	cfSlug, cfPid, mc, loader, cat string) (any, error) {
	lu, err := mcsearch.CurseforgeLookup(ctx, cfSlug, cfPid, mc, loader)
	if err != nil {
		return nil, err
	}
	versions, _ := lu["versions"].([]mcsearch.CFVersion)
	if len(versions) == 0 {
		return nil, fmt.Errorf("CurseForge 无可用版本:请用 ccgsl.curseforge_lookup 确认适配 %s 的文件", mc)
	}
	v := versions[0]
	if v.URL == "" || v.Name == "" {
		return nil, fmt.Errorf("CurseForge 版本缺少下载信息")
	}
	safe, serr := mods.SafeAddonFileName(v.Name)
	if serr != nil {
		return nil, serr
	}
	dirName := mods.DirForCategory(cat, loader, rec.Type)
	dest, derr := mods.InstallAddonFromURL(ctx, s.svc.Dir(srvName), dirName, v.URL, safe, 0, nil)
	if derr != nil {
		return nil, fmt.Errorf("按 CurseForge 直链安装 %s 没成功:%w", safe, derr)
	}
	title, _ := lu["title"].(string)
	return map[string]any{"ok": true, "server_name": srvName, "file": safe, "dest": dest,
		"dir": dirName, "loader": loader, "mc_version": mc, "source": "curseforge",
		"slug": cfSlug, "project_id": cfPid, "title": title,
		"resolved": fmt.Sprintf("CurseForge %s(%s,MC %s,file_id %d)", safe, v.Type, v.Version, v.FileID)}, nil
}

func (s *Server) addonListTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.list_installed_addons",
			Description: "列出服务器已安装的插件/模组。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
			}, "required": []string{"server_name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定目标服务器")
				}
				rec, ok := s.svc.Get(name)
				if !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				return map[string]any{"server_name": name, "addons": mods.ListInstalled(s.svc.Dir(name), rec.Type)}, nil
			},
		},
		{
			Name: "ccgsl.recommend_addons",
			Description: "按核心类型推荐常用插件/模组(与桌面版知识库一致,返回 name/purpose/category/source/slug)。" +
				"core_type 形如 paper/fabric/forge/velocity(可用 ccgsl.list_servers 查看现有服务器的类型)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"core_type": map[string]any{"type": "string"},
			}, "required": []string{"core_type"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				rec, ok := s.svc.Get(name)
				// 桌面版只给 core_type,不给服务器名:这里同样要能用。
				typeKey := loaderArg(a)
				if !ok {
					if strings.TrimSpace(typeKey) == "" {
						if name == "" {
							return nil, fmt.Errorf("请给 server_name(推荐哪台服务器的插件)或 core_type(如 paper);" +
								"可用 ccgsl.list_servers 查看现有服务器")
						}
						return nil, fmt.Errorf("服务器不存在: %s%s", name, s.serverNameHint())
					}
					rec = server.Record{Type: strings.ToLower(strings.TrimSpace(typeKey))}
				}
				type recAddon struct {
					Name     string `json:"name"`
					Purpose  string `json:"purpose"`
					Category string `json:"category"`
					Source   string `json:"source"`
					Slug     string `json:"slug"`
				}
				add := func(out *[]recAddon, n, purpose, category, source, slug string) {
					*out = append(*out, recAddon{n, purpose, category, source, slug})
				}
				var out []recAddon
				switch strings.ToLower(rec.Type) {
				case "folia":
					add(&out, "Chunky", "世界预生成,减轻玩家跑图卡顿(Folia 专用版)", "plugin", "modrinth", "chunky")
					add(&out, "LuckPerms", "权限管理", "plugin", "modrinth", "luckperms")
					add(&out, "MiniPlaceholders", "占位符扩展", "plugin", "modrinth", "miniplaceholders")
				case "paper", "purpur", "pufferfish", "leaves", "spigot":
					add(&out, "EssentialsX", "基础指令/经济/传送等必备插件", "plugin", "modrinth", "essentialsx")
					add(&out, "LuckPerms", "权限组管理", "plugin", "modrinth", "luckperms")
					add(&out, "Vault", "经济 API(多数插件依赖)", "plugin", "modrinth", "vault")
					add(&out, "CoreProtect", "方块/容器操作记录与回滚", "plugin", "modrinth", "coreprotect")
					add(&out, "ViaVersion", "允许新版本客户端进入", "plugin", "modrinth", "viaversion")
					add(&out, "Chunky", "世界预生成,减轻玩家跑图卡顿", "plugin", "modrinth", "chunky")
				case "forge", "neoforge":
					add(&out, "JEI / EMI", "物品配方查询", "mod", "modrinth", "jei")
					add(&out, "JourneyMap", "小地图与大地图", "mod", "modrinth", "journeymap")
					add(&out, "Chunky", "世界预生成", "mod", "modrinth", "chunky")
					add(&out, "Spark", "性能剖析", "mod", "modrinth", "spark")
				case "fabric", "quilt":
					add(&out, "Fabric API", "Fabric 模组基础依赖", "mod", "modrinth", "fabric-api")
					add(&out, "Lithium", "服务端性能优化", "mod", "modrinth", "lithium")
					add(&out, "FerriteCore", "内存占用优化", "mod", "modrinth", "ferrite-core")
					add(&out, "Chunky", "世界预生成", "mod", "modrinth", "chunky")
					add(&out, "Spark", "性能剖析", "mod", "modrinth", "spark")
				case "velocity", "waterfall", "bungeecord":
					add(&out, "ViaVersion", "跨版本转发(各后端需装)", "plugin", "modrinth", "viaversion")
					add(&out, "Geyser", "基岩版玩家接入 Java 版", "plugin", "modrinth", "geyser")
					add(&out, "LuckPerms", "群组级权限(需后端配合)", "plugin", "modrinth", "luckperms")
				default:
					add(&out, "LuckPerms", "权限组管理", "plugin", "modrinth", "luckperms")
				}
				return map[string]any{"core_type": strings.ToLower(rec.Type), "addons": out}, nil
			},
		},
	}
}

func (s *Server) taskTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.list_scheduled_tasks",
			Description: "列出定时任务(cron/输出匹配);不填 server_name 列出全部服务器的任务。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
			}, "required": []string{}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				// 桌面版语义:给了 server_name 只列这台服务器的任务,否则列全部。
				want := srvName(a)
				all := s.sched.List()
				if want == "" {
					return map[string]any{"tasks": all}, nil
				}
				out := make([]sched.Task, 0, len(all))
				for _, t := range all {
					if t.Server == want {
						out = append(out, t)
					}
				}
				return map[string]any{"server_name": want, "tasks": out}, nil
			},
		},
		{
			Name: "ccgsl.update_scheduled_tasks",
			Description: "覆盖保存服务器的定时任务列表(tasks 数组;写操作,须先征得用户同意)。" +
				"每条任务是一个对象:{name, type(cron/pattern/interval/once), cron(五段 分 时 日 月 周), pattern(输出匹配正则), " +
				"interval_seconds, run_at(一次性时间,RFC3339 或 Unix 秒), action(command/save/stop/start), value(action=command 的指令)};" +
				"只填了 cron/pattern/interval_seconds/run_at 之一时可以省略 type(自动推断)。",
			Write: true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"tasks":       map[string]any{"type": "array"},
			}, "required": []string{"server_name", "tasks"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				srv := firstNonEmpty(str(a, "server_name"), str(a, "server"), str(a, "server_id"))
				if srv == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name 指定任务作用在哪台服务器%s", s.serverNameHint())
				}
				if _, ok := s.svc.Get(srv); !ok {
					return nil, fmt.Errorf("服务器不存在: %s%s", srv, s.serverNameHint())
				}
				// 桌面形式认「键在不在」:带 tasks 就按整份覆盖走(值不是数组仍按老报错),
				// 这样老写法里同时带了 tasks 的调用**不会**被误判成单条追加。
				if _, hasTasks := a["tasks"]; !hasTasks {
					if flat, ok := legacyScheduledTaskArgs(a); ok {
						// 移植前的写法:平铺参数 = **追加一条**(绝不整份覆盖,
						// 老调用方点名的历史列表必须原样留着)。
						t, terr := scheduledTaskFromArg(flat, srv)
						if terr != nil {
							return nil, fmt.Errorf("单条任务无效: %v", terr)
						}
						created, aerr := s.sched.Add(t)
						if aerr != nil {
							return nil, aerr
						}
						return map[string]any{"ok": true, "id": created.ID, "type": created.Type,
							"server_name": created.Server, "append": true, "tasks": s.sched.List()}, nil
					}
					return nil, fmt.Errorf("缺少 tasks,也没有单条任务的字段:请二选一 —— " +
						"①覆盖整份列表(桌面形式):{\"server_name\":\"服务器名\",\"tasks\":[{\"name\":\"每天备份\"," +
						"\"type\":\"cron\",\"cron\":\"0 4 * * *\",\"action\":\"command\",\"value\":\"save-all\"}]};" +
						"②追加一条(旧写法):{\"server_name\":\"服务器名\",\"type\":\"cron\",\"cron\":\"0 4 * * *\"," +
						"\"action\":\"command\",\"value\":\"save-all\"}")
				}
				raw, ok := a["tasks"].([]any)
				if !ok {
					return nil, fmt.Errorf("tasks 必须是数组:每条任务一个对象,例如 " +
						"{\"tasks\":[{\"name\":\"每天备份\",\"type\":\"cron\",\"cron\":\"0 4 * * *\",\"action\":\"command\",\"value\":\"save-all\"}]}")
				}
				tasks := make([]sched.Task, 0, len(raw))
				for i, item := range raw {
					t, terr := scheduledTaskFromArg(item, srv)
					if terr != nil {
						return nil, fmt.Errorf("第 %d 条任务无效: %v", i+1, terr)
					}
					tasks = append(tasks, t)
				}
				// 覆盖语义与桌面版一致(CCGSLMcpServerToolsSteam.cpp:85 的 saveTasks(name, tasks)):
				// 整份列表替换,而不是"追加一条"。
				n, err := s.sched.Import(srv, tasks, true)
				if err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "server_name": srv, "count": n,
					"tasks": s.sched.List()}, nil
			},
		},
	}
}

func (s *Server) backupTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.backup_server",
			Description: "把整个服务器打包为 zip(dest 为目标路径;不给 dest 时存数据目录 Backups/。写操作,须先征得用户同意)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"dest":        map[string]any{"type": "string"},
			}, "required": []string{"server_name", "dest"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name 指定目标服务器")
				}
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				// 走任务注册表:任务中心能看到进度/能取消,而本工具仍然在本步拿到
				// 备份文件名(同步语义不变,见 task.go)。
				res, err := s.backupWithTask(ctx, name, false, str(a, "dest"))
				if err != nil {
					return nil, err
				}
				return backupPayload(res), nil
			},
		},
		{
			Name:        "ccgsl.backup_server_saves",
			Description: "把服务器存档(主世界/地狱/末地)打包为 zip(dest 为目标路径;不给 dest 时存数据目录 Backups/。写操作,须先征得用户同意)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"dest":        map[string]any{"type": "string"},
			}, "required": []string{"server_name", "dest"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name 指定目标服务器")
				}
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				// 同 backup_server:登记进任务中心,同时保持同步返回文件名。
				// ⚠ 产物仍是**整包**备份(«…-saves-….zip»),与桌面端「只打世界目录」不同,
				// 这是移植时就有的有意偏离(见 task.go 的说明),不在本次 schema 对齐范围内。
				res, err := s.backupWithTask(ctx, name, true, str(a, "dest"))
				if err != nil {
					return nil, err
				}
				return backupPayload(res), nil
			},
		},
	}
}

// backupPayload 是 backup_server / backup_server_saves 的结果载荷。
//
// 老键 dest / backup 保持原义(dest=交付路径、backup=交付文件名),新增的
// backup_path / backup_name / delivery 把**正本**也说清楚:正本永远留在
// <dataDir>/Backups/ 里(面板的备份列表只扫那里),dest 只是另外交付的一份。
func backupPayload(res backupResult) map[string]any {
	out := map[string]any{
		"ok":          true,
		"dest":        res.dest,
		"backup":      filepath.Base(res.dest),
		"backup_path": res.archive,
		"backup_name": filepath.Base(res.archive),
		"delivery":    res.delivery,
	}
	return out
}

func (s *Server) steamTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.list_steam_games",
			Description: "列出可部署的 Steam 游戏服务器类型(AppID/名称/端口/启动程序)。",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return map[string]any{"games": steam.LinuxGames(),
					"steamcmd_installed": s.steam.Ready()}, nil
			},
		},
		{
			Name: "ccgsl.create_steam_server",
			Description: "创建并部署 Steam 游戏服务器(需已安装 SteamCMD;部署后台进行;写操作)。" +
				"appid 给 eg 注册表里的 AppID(也接受内部键或中英文游戏名,如 rust / 腐蚀 / Rust / 258550)," +
				"name 给服务器名;可用 ccgsl.list_steam_games 查看可部署的游戏,进度用 ccgsl.get_steam_deploy_status 查询。",
			Write: true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"appid": map[string]any{"type": "string"},
				"name":  map[string]any{"type": "string"},
			}, "required": []string{"appid", "name"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				gameArg := firstNonEmpty(str(a, "game"), str(a, "game_key"), str(a, "game_name"),
					str(a, "appid"), str(a, "app_id"))
				name := firstNonEmpty(str(a, "server_name"), str(a, "name"))
				if gameArg == "" || name == "" {
					return nil, fmt.Errorf("缺少 game 或 server_name:game 给游戏名(如 Rust / 腐蚀)或 AppID," +
						"server_name 给服务器名;可用 ccgsl.list_steam_games 查看可部署的游戏")
				}
				game, gerr := resolveSteamGame(gameArg)
				if gerr != nil {
					return nil, gerr
				}
				if err := steam.ValidateDirectInstall(game, "", nil); err != nil {
					return nil, err
				}
				if rec, exists := s.svc.Get(name); exists && game.DirectInstall && !steam.MatchesDirectInstallRecord(game, rec.Type, rec.Version, rec.CoreFile) {
					return nil, fmt.Errorf("已有同名服务器使用其他启动方式，请选择新名称")
				}
				gameKey := game.Key
				dir := s.svc.Dir(name)
				rec := server.Record{
					Name: name, Type: "steam", Version: game.AppID,
					CoreFile: game.Program, Args: steam.ResolveArgs(game, nil),
					StopCommands: []string{game.StopCommand},
					OutputDecode: "utf-8", InputEncode: "follow",
					AppID: game.AppID, Ports: game.Ports,
				}
				if err := s.svc.Create(rec); err != nil {
					if !strings.Contains(err.Error(), "已存在") {
						return nil, err
					}
				}
				if err := s.steam.Deploy(ctx, name, gameKey, dir, nil); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "name": name, "game": gameKey,
					"appid": game.AppID, "status": "deploying"}, nil
			},
		},
		{
			Name:        "ccgsl.get_steam_deploy_status",
			Description: "查询 Steam 服务器部署进度(部署中/状态/日志尾部)与 SteamCMD 安装状态。",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return s.steam.Status(), nil
			},
		},
	}
}

func (s *Server) modpackTools() []Tool {
	return []Tool{
		{
			Name:        "ccgsl.import_modpack",
			Description: "导入整合包 zip(Modrinth modrinth.index.json 或 CurseForge manifest.json):解析→提取 overrides→按环境过滤下载模组→安装 Fabric/Forge/NeoForge 加载器→生成可启动服务器;CurseForge 需设置 ModpackConverter.CurseForgeApiKey;转换后台进行,进度用 get_modpack_status 查询。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"zip_path":    map[string]any{"type": "string"},
				"server_name": map[string]any{"type": "string"},
				"name":        map[string]any{"type": "string", "description": "server_name 的别名(与桌面版一致)"},
			}, "required": []string{"zip_path", "server_name"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				// zip_path 宽容:也接受 path/file/zip,可以是绝对路径、数据目录 Downloads/
				// 下的文件名,或一个 http(s) 直链(下载到 Downloads/ 再转换)。
				zipRaw := firstNonEmpty(str(a, "zip_path"), str(a, "path"), str(a, "file"),
					str(a, "zip"), str(a, "url"))
				name := firstNonEmpty(str(a, "server_name"), str(a, "name"))
				if zipRaw == "" || name == "" {
					return nil, fmt.Errorf("缺少整合包与服务器名:请给 zip_path(整合包 .zip 的路径/文件名/直链)" +
						"与 server_name(要建成的服务器名)")
				}
				zipPath := zipRaw
				if strings.HasPrefix(zipRaw, "http://") || strings.HasPrefix(zipRaw, "https://") {
					fname, ferr := mods.SafeAddonFileName(fileNameFromURL(zipRaw))
					if ferr != nil {
						return nil, fmt.Errorf("整合包直链需要能推出 .zip 文件名:%w;"+
							"也可以先手动下载到本地,再把本地路径给 zip_path", ferr)
					}
					dir := s.cfg.Path("Downloads")
					if err := os.MkdirAll(dir, 0o755); err != nil {
						return nil, err
					}
					dest := filepath.Join(dir, fname)
					if st, serr := os.Stat(dest); serr != nil || st.Size() == 0 {
						if derr := downloadFileTo(ctx, zipRaw, dest); derr != nil {
							return nil, fmt.Errorf("整合包下载失败:%w;可先手动下载到本地再给 zip_path", derr)
						}
					}
					zipPath = dest
				} else if !filepath.IsAbs(zipPath) {
					// 相对路径:先当"相对当前目录",再当"数据目录 Downloads/ 下的文件名"。
					if _, err := os.Stat(zipPath); err != nil {
						if cand := filepath.Join(s.cfg.Path("Downloads"), filepath.Base(zipPath)); func() bool {
							_, cerr := os.Stat(cand)
							return cerr == nil
						}() {
							zipPath = cand
						}
					}
				}
				if _, err := os.Stat(zipPath); err != nil {
					return nil, fmt.Errorf("整合包文件不存在: %s(可给绝对路径、数据目录 Downloads/ 下的文件名,"+
						"或 http(s) 直链)", zipPath)
				}
				if strings.ContainsAny(name, `/\`) {
					return nil, fmt.Errorf("服务器名无效")
				}
				javaPath := s.cfg.Str("Software", "javaPath", "java")
				apiKey := s.cfg.Str("ModpackConverter", "CurseForgeApiKey", "")
				// 清单声明的加载器与 MC 版本:转换前后都不下载文件,只读 zip 里的清单。
				// 记录的 server_type / mc_version 走与「界面导入」**同一个**决策(server.ModpackRecord)。
				packLoader, mcVersion := "", ""
				if info, _, ierr := modpack.Parse(zipPath); ierr == nil && info != nil {
					packLoader, mcVersion = info.Loader, info.MCVersion
				}
				register := func(coreFile string, coreLoader string) error {
					loader := packLoader
					if loader == "" {
						loader = coreLoader
					}
					if _, exists := s.svc.Get(name); exists {
						return nil
					}
					return s.svc.Create(server.ModpackRecord(name, coreFile, loader, mcVersion,
						javaPath, 1024, 4096))
				}
				if err := s.modpack.Convert(zipPath, s.svc.Dir(name), name, javaPath, apiKey, register, nil); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "server_name": name, "status": "converting"}, nil
			},
		},
		{
			Name:        "ccgsl.get_modpack_status",
			Description: "查询整合包转换进度(转换中/状态/日志尾部)。",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return s.modpack.Status(), nil
			},
		},
	}
}

// ⚠ 必须同时接受 JSON 解出的 float64 与**进程内调用方直接传进来的 Go 原生整数**:
// 走 JSON-RPC(/mcp、stdio)时数字一定是 float64,但 AI 开服方案流水线
// (ai.Session.runPlan)是在进程内直接 CallTool,参数是 Go 的 int。
// 只认 float64 会让 install_java 取不到 major(→「major 无效(8~30)」)、
// update_server 把内存写成 0。
func intOf(a map[string]any, key string, def int) int {
	if n, ok := intValue(a[key]); ok {
		return n
	}
	return def
}

func intValue(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case float32:
		return int(n), true
	case int:
		return n, true
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case uint:
		return int(n), true
	case uint8:
		return int(n), true
	case uint16:
		return int(n), true
	case uint32:
		return int(n), true
	case uint64:
		return int(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		if f, err := n.Float64(); err == nil {
			return int(f), true
		}
	}
	return 0, false
}

func intOfAny(a map[string]any, keys []string, def int) int {
	for _, k := range keys {
		if _, has := a[k]; !has {
			continue
		}
		if n, ok := intValue(a[k]); ok {
			return n
		}
	}
	return def
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// read_server_log 的 lines 语义与桌面版一致(core/CCGSLMcpServerToolsInfo.cpp:67-70:
// `args.value("lines", 100)` 再 clamp 到 1~500)。
const (
	defaultLogLines = 100
	minLogLines     = 1
	maxLogLines     = 500
	// maxLogTailBytes 是取行之前先截的字节窗口:窗口本身要够大,否则 lines=500 时
	// 长行日志会在取行之前就被砍掉(桌面版同样先按字节读尾部再取行)。
	maxLogTailBytes = 128 * 1024
)

func clampLogLines(n int) int {
	if n < minLogLines {
		return minLogLines
	}
	if n > maxLogLines {
		return maxLogLines
	}
	return n
}

// tailLines 取文本的最后 n 行(与桌面 readFileTail 的「取尾若干行」同义)。
func tailLines(text string, n int) string {
	if text == "" || n <= 0 {
		return text
	}
	ls := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

// coreyunKeyFor 把加载器/类型名转成创云镜像的类型键(paper→PAPER)。
// 认不出来时返回空串 —— 绝不默认成 Paper,免得把拼错的核心类型静默下成别的核心。
func coreyunKeyFor(typ string) string {
	t := strings.TrimSpace(typ)
	if t == "" {
		return ""
	}
	if k := coreyunTypeKey(strings.ToLower(t)); k != "" {
		return k
	}
	up := strings.ToUpper(t)
	for _, r := range up {
		ok := (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
		if !ok {
			return ""
		}
	}
	return up
}

// resolveCoreBuild 按 type/mc_version/build 在镜像里解析出唯一一个构建
// (buildName 为空取该版本最新构建)。解析报错文案是全站唯一的一份。
func resolveCoreBuild(ctx context.Context, typ, ver, buildName string) (source.Build, error) {
	key := coreyunKeyFor(typ)
	if key == "" {
		return source.Build{}, fmt.Errorf("无法识别的核心类型/加载器「%s」:请用 paper/purpur/fabric/forge/neoforge/spigot/folia/velocity/mohist/arclight 等", typ)
	}
	if strings.TrimSpace(ver) == "" {
		return source.Build{}, fmt.Errorf("缺少 mc_version:请给出游戏版本(例如 \"1.21.1\")")
	}
	bs, err := source.CoreYunBuilds(ctx, key, ver)
	if err != nil {
		return source.Build{}, fmt.Errorf("读取核心构建列表失败(%s %s): %v;请检查本机网络,或到「下载」页换一个镜像源", key, ver, err)
	}
	if len(bs) == 0 {
		return source.Build{}, fmt.Errorf("镜像里没有 %s %s 的可用构建(该版本可能尚未发布);可到「下载」页查看可用版本", key, ver)
	}
	pick := bs[0]
	if want := strings.TrimSpace(buildName); want != "" {
		found := false
		for i := range bs {
			if bs[i].Build == want {
				pick, found = bs[i], true
				break
			}
		}
		if !found {
			return source.Build{}, fmt.Errorf("构建不存在: %s;%s %s 的可用构建有 %s 等", want, key, ver, bs[0].Build)
		}
	}
	return pick, nil
}

// fetchCoreBuild 把已解析的构建落到 destDir(目录里已经有**大小一致**的同名核心时
// 直接复用,不重复下载)。srv 只是下载任务上的展示标签,可以为空。
func (s *Server) fetchCoreBuild(ctx context.Context, pick source.Build, srv, destDir string) (existed bool, err error) {
	if st, serr := os.Stat(filepath.Join(destDir, pick.File)); serr == nil && st.Size() > 0 && st.Size() == pick.Size {
		return true, nil
	}
	id, err := s.dl.Start(pick.URL, pick.File, srv, pick.Size, destDir)
	if err != nil {
		return false, fmt.Errorf("核心下载任务创建失败: %v", err)
	}
	t, err := s.dl.Wait(ctx, id, 30*time.Minute)
	if err != nil || t.Status != download.StatusDone {
		reason := t.Error
		if strings.TrimSpace(reason) == "" {
			reason = fmt.Sprint(err)
		}
		if strings.TrimSpace(reason) == "" || reason == "<nil>" {
			reason = "下载任务已结束(可能被用户取消)"
		}
		return false, fmt.Errorf("核心下载失败(%s): %s;可稍后重试,或到「核心下载」页手动下载", pick.File, reason)
	}
	return false, nil
}

// downloadCoreFor 把一个核心构建下载到某台服务器的目录(建服自动装核心、
// download_core、install_core 共用同一条下载与报错逻辑)。
func (s *Server) downloadCoreFor(ctx context.Context, typ, ver, buildName, srv string) (source.Build, error) {
	pick, err := resolveCoreBuild(ctx, typ, ver, buildName)
	if err != nil {
		return source.Build{}, err
	}
	if _, err := s.fetchCoreBuild(ctx, pick, srv, s.svc.Dir(srv)); err != nil {
		return source.Build{}, err
	}
	return pick, nil
}

// downloadCoreToDownloads 是**不绑定服务器**的核心下载:落数据目录 Downloads/
// (「已下载的核心」区,扫描逻辑见 api/downloadedCores),与桌面版
// core/CCGSLMcpServerCoreYun.cpp:498-525 的 downloadCoreImpl 同语义。
func (s *Server) downloadCoreToDownloads(ctx context.Context, typ, ver, buildName string) (any, error) {
	pick, err := resolveCoreBuild(ctx, typ, ver, buildName)
	if err != nil {
		return nil, err
	}
	dir := s.cfg.Path("Downloads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	existed, err := s.fetchCoreBuild(ctx, pick, "", dir)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "file": pick.File, "path": filepath.Join(dir, pick.File),
		"size": pick.Size, "existed": existed}, nil
}

// legacyFlatTaskKeys 是移植前 update_scheduled_tasks 的平铺参数名(旧的处理器逐个读过的
// 那些键)。广告面已按桌面契约收成 {server_name, tasks[]},但老调用方/老方案流水线还在用
// 这些平铺字段 —— 处理器必须继续认,且语义**只能是追加一条**。
var legacyFlatTaskKeys = []string{
	"type", "task_type", "schedule_type",
	"cron", "schedule", "every",
	"pattern", "match", "regex",
	"interval_seconds", "interval", "every_seconds", "seconds",
	"run_at", "at", "time",
	"action", "do", "operation",
	"value", "command", "cmd",
	"name", "task_name", // 任务名(注意:老写法里的 name 是任务名,不是服务器名)
}

// legacyTaskNameOnlyKeys 是上面那批键里**不足以判定**「这是老的单条写法」的弱信号:
// 单给 name/task_name 时形状太含糊(还可能是服务器名别名),报「两种形式都不认识」并
// 把两种形式都写清楚,比猜错成一次追加更安全。
var legacyTaskNameOnlyKeys = map[string]bool{"name": true, "task_name": true}

// legacyScheduledTaskArgs 判定这次调用是不是「移植前的平铺单条任务」写法,并把它收成
// scheduledTaskFromArg 能读的形状(只抄老处理器读过的键,不多认别的)。
//
// 返回 ok=false 表示既没有 tasks 数组,也没有任何触发/动作字段 —— 由调用方报错。
func legacyScheduledTaskArgs(a map[string]any) (map[string]any, bool) {
	flat := map[string]any{}
	triggered := false
	for _, k := range legacyFlatTaskKeys {
		v, has := a[k]
		if !has || v == nil {
			continue
		}
		if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
			continue // 空字符串等于没给(与 str/strAny 的语义一致)
		}
		flat[k] = v
		if !legacyTaskNameOnlyKeys[k] {
			triggered = true
		}
	}
	return flat, triggered
}

// scheduledTaskFromArg 把 update_scheduled_tasks 的 tasks 数组里的一条解析成 sched.Task。
//
// 两种形状都认(桌面版只声明 "array",元素形状由这里兜住):
//  1. 存储/GUI 形状(sched.Task 的 JSON:name/type/cron/pattern/action/value/enabled/extra_data);
//  2. 平铺简写形状(type/cron/pattern/interval_seconds/run_at/action/value)—— 与改版前
//     「单条新增」的参数名一致,老写法仍然能读,只是现在必须放进数组里。
func scheduledTaskFromArg(item any, srv string) (sched.Task, error) {
	m, ok := item.(map[string]any)
	if !ok {
		return sched.Task{}, fmt.Errorf("必须是任务对象(键值对),收到 %T", item)
	}
	var t sched.Task
	// 先整体按存储形状解码:extra_data 里的 interval_seconds / run_at 由它带进来。
	if b, err := json.Marshal(m); err == nil {
		_ = json.Unmarshal(b, &t)
	}
	t.Server = srv
	t.ID = ""
	t.Name = firstNonEmpty(strAny(m, "name", "task_name"), t.Name)
	if v := strings.ToLower(strAny(m, "type", "task_type", "schedule_type")); v != "" {
		t.Type = v
	}
	if v := strAny(m, "cron", "schedule", "every"); v != "" {
		t.Cron = v
	}
	if v := strAny(m, "pattern", "match", "regex"); v != "" {
		t.Pattern = v
	}
	if n, ok := numArg(m, "interval_seconds", "interval", "every_seconds", "seconds"); ok {
		t.Extra.IntervalSeconds = n
	}
	if v := strings.ToLower(strAny(m, "action", "do", "operation")); v != "" {
		t.Action = v
	}
	if v := firstNonEmpty(str(m, "value"), str(m, "command"), str(m, "cmd")); v != "" {
		t.Value = v
	}
	runAt := strAny(m, "run_at", "at", "time")
	// type 不给就按填了哪个字段推断(模型/用户常常只给 cron 或 interval)。
	if t.Type == "" {
		switch {
		case t.Cron != "":
			t.Type = "cron"
		case t.Pattern != "":
			t.Type = "pattern"
		case runAt != "":
			t.Type = "once"
		case t.Extra.IntervalSeconds > 0:
			t.Type = "interval"
		}
	}
	if t.Type == "" {
		return sched.Task{}, fmt.Errorf("不知道任务怎么触发:请给 type(cron/pattern/interval/once)并配上对应字段 —— " +
			"cron 配 cron(如 \"0 4 * * *\")、interval 配 interval_seconds、once 配 run_at、pattern 配 pattern")
	}
	if t.Action == "" {
		t.Action = "command"
	}
	if t.Type == "once" && t.Extra.RunAt <= 0 {
		if runAt == "" {
			return sched.Task{}, fmt.Errorf("type=once 需要 run_at(执行时间:RFC3339 或 Unix 秒)")
		}
		if tm, err := time.Parse(time.RFC3339, runAt); err == nil {
			t.Extra.RunAt = tm.Unix()
		} else if n, err := strconv.ParseInt(runAt, 10, 64); err == nil {
			t.Extra.RunAt = n
		} else {
			return sched.Task{}, fmt.Errorf("run_at 解析失败:%q(请用 RFC3339,如 2026-01-02T15:04:05+08:00,或 Unix 秒)", runAt)
		}
	}
	return t, nil
}

func downloadFileTo(ctx context.Context, url, dest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 CCGSL-Linux/1.0 (Bedrock)")
	client := &http.Client{Timeout: 30 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()
	buf := make([]byte, 128*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return nil
			}
			return rerr
		}
	}
}

func str(a map[string]any, key string) string {
	if v, ok := a[key].(string); ok {
		return v
	}
	return ""
}

// analyzeRules 本地错误规则逐行分析(与 Windows 版 CCGSLServerErrorHandler 对齐的子集)。
func analyzeRules(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		lower := strings.ToLower(line)
		var hit string
		switch {
		case strings.Contains(lower, "outofmemoryerror"):
			hit = "内存不足(OutOfMemoryError):请增大服务器内存分配或排查内存泄漏。"
		case strings.Contains(lower, "can't keep up"):
			hit = "服务器过载(Can't keep up):主线程卡顿,考虑优化实体/红石或升级硬件。"
		case strings.Contains(lower, "port") && strings.Contains(lower, "already in use"):
			hit = "端口被占用:请更换 server-port 或关闭占用进程。"
		case strings.Contains(lower, "unknown host"):
			hit = "DNS 解析失败(Unknown host):检查网络连接。"
		case strings.Contains(lower, "java.lang.noclassdeffounderror"):
			hit = "缺少依赖(NoClassDefFoundError):核心或插件依赖缺失。"
		}
		if hit != "" && !seen[hit] {
			seen[hit] = true
			out = append(out, hit)
		}
	}
	return out
}
