package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
)

// truncateHeadRunes 是留头尾截断时的头部长(与 opvalue.go 的 compactText 同一取法:
// 26 个头 + 「…」 + 剩下给尾),长路径/长错误最有信息量的两端都能留下。
const truncateHeadRunes = 26

// n 是**字符(rune)数上限**,不是字节数:按字节切会把中文切成半个字(留下 U+FFFD 替换字符);
// 超长时**留头尾**(与 compactText 同一种风格:长路径保留文件名、长错误保留结尾),而不是只留头。
func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= truncateHeadRunes+1 {
		return string(r[:n]) + "…"
	}
	tail := n - truncateHeadRunes - 1
	return string(r[:truncateHeadRunes]) + "…" + string(r[len(r)-tail:])
}

// Limit the provider error envelope before inspecting its machine code.
const maxUpstreamErrorBodyBytes = 64 << 10

// ---- 报文结构 ----

type openaiMsg struct {
	Role       string           `json:"role"`
	Content    string           `json:"content,omitempty"`
	ToolCalls  []openaiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	// ReasoningContent 只在"思考续写"时回填(桌面端 push assistant 时带 reasoning_content)。
	ReasoningContent string `json:"reasoning_content,omitempty"`
}

type openaiToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type toolSpec struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

// modelResult 是一次模型回合的累积结果(桌面端 struct StreamResult 的字段子集)。
type modelResult struct {
	Content   string
	Reasoning string
	ToolCalls []openaiToolCall
	// Finish 最后一次非空 finish_reason;"" 表示上游没给。
	Finish string
}

// completionEndpoint uses the provider's explicit API prefix, if present.
func completionEndpoint(base string) (string, error) {
	base = strings.TrimSpace(base)
	u, err := url.Parse(base)
	if u != nil {
		u.Scheme = strings.ToLower(u.Scheme)
	}
	if err != nil || strings.ContainsAny(base, " \\#\r\n\t") || u.User != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("AI 接口地址无效，请填写以 http:// 或 https:// 开头的地址。")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n <= 0 || n > 65535 {
			return "", fmt.Errorf("AI 接口端口无效，请检查设置。")
		}
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	if path == "" {
		path = "/v1"
	}
	if !strings.HasSuffix(path, "/chat/completions") {
		path += "/chat/completions"
	}
	u.RawPath = path
	u.Path, err = url.PathUnescape(path)
	if err != nil {
		return "", fmt.Errorf("AI 接口路径无效，请检查设置。")
	}
	return u.String(), nil
}

// Response read errors can include URL or provider details. Keep them out of UI and logs.
func responseReadError(err error) error {
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return fmt.Errorf("读取 AI 响应超时，请重试。")
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return errIncompleteAIStream
}

// Test 是设置页「测试连接」:发一条 "ping"(不进入会话)。
//
// 与桌面 CCGSLAiClient::test 逐条一致:非流式、max_tokens=8、temperature=0、
// 单条 user 消息。连接测试和聊天使用同一个端点。
func (s *Session) Test() error {
	pv, err := s.resolveProvider()
	if err != nil {
		return err
	}
	if pv.ObsoleteBaseURL {
		return fmt.Errorf("%s", kAiObsoleteAddressText)
	}
	if pv.Official {
		if !pv.Provisioned || pv.Key == "" {
			// 与 Ready()/resolveProvider 同一口径:拿不到凭据时按**模式**说话 ——
			// 服务端给过明确的机器码(anon_disabled / ai_unavailable / rate_limited …)
			// 就把那句话说出来(用户不该对着"请去登录"发愣);两份都没有才引导登录,
			// 而那句话说的是"免登录体验不可用",**不是**"必须先登录"。
			//
			// 池子拉取失败**自然也拉不到凭据**(失败不落盘),所以这一档必须先于
			// "两个凭据文件在不在" —— 按文件存在性分档会把整档跳过,只剩"请去登录"。
			if st := coreyun.AiLastAnonFetchState(); st != coreyun.AiAnonNotAnonymous {
				if txt := coreyun.AiAnonFailureTextForState(st); txt != "" {
					return &NotConfiguredError{Code: anonStateCode(st), Reason: txt}
				}
			}
			if s.anonCredentialReady() || s.credentialIsAnonymous() {
				return &NotConfiguredError{Code: "ai_credential_missing", Reason: coreyun.AiAnonPreparingText()}
			}
			if s.passportLoggedIn() {
				return &NotConfiguredError{Code: "ai_credential_missing", Reason: kAiCredentialMissingText}
			}
			return &NotConfiguredError{Code: "ai_login_required", Reason: kAiNeedUpgradeText}
		}
	}
	model := pv.Model
	if model == "" {
		model = selfHostedDefaultModel
	}
	// 用同一个端点发出小型探测请求。
	payload := map[string]any{
		"model":       model,
		"messages":    []openaiMsg{{Role: "user", Content: "ping"}},
		"max_tokens":  8,
		"temperature": 0,
	}
	raw, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(httpReceiveTimeoutSeconds)*time.Second)
	defer cancel()
	endpoint, err := completionEndpoint(pv.BaseURL)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if pv.Key != "" {
		req.Header.Set("Authorization", "Bearer "+pv.Key)
	}
	resp, err := doStaleRetry(s.client, req)
	if err != nil {
		return describeTransportError(err, pv.BaseURL, pv.Official)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamErrorBodyBytes))
		return describeHTTPError(resp.StatusCode, body, pv.BaseURL, pv.Official)
	}
	result, err := readModelResponse(resp.Body, nil)
	if err != nil {
		return err
	}
	if result.Content == "" && result.Reasoning == "" {
		return fmt.Errorf("AI 服务返回空响应。")
	}

	return nil
}

// ---- 对话/agent 路径(永远是流式) ----

// callModelStream 发一次对话请求并累积流式结果。
//
// 与桌面端 CCGSLLocalAgent.cpp:552-737 的报文完全一致:
//   - URL  = completionEndpoint(base);
//   - headers = Content-Type: application/json / Accept: text/event-stream /
//     Authorization: Bearer <key>(key 为空时不带)/ User-Agent: CCGSL-LocalAgent/1.0;
//   - body  = {model, messages, max_tokens:1024, stream:true [, tools, tool_choice:"auto"]};
//   - **没有 temperature / top_p / stream_options**(桌面端对话路径没有这些键)。
func (s *Session) callModelStream(ctx context.Context, ep providerConfig, offerTools bool,
	msgs []openaiMsg, onDelta func(content, reasoning string)) (modelResult, error) {
	var out modelResult
	if ep.ObsoleteBaseURL {
		// 已下线的自家部署地址:**在发请求之前**拒绝,而不是让它打到一个死地址上。
		return out, fmt.Errorf("%s", kAiObsoleteAddressText)
	}
	model := ep.Model
	if model == "" {
		model = selfHostedDefaultModel
	}
	tokens := customMaxTokens
	if ep.Official {
		tokens = officialMaxTokens
	}
	payload := map[string]any{
		"model":      model,
		"messages":   msgs,
		"max_tokens": tokens,
		"stream":     true,
	}
	if offerTools {
		payload["tools"] = s.wireTools()
		payload["tool_choice"] = "auto"
	}
	raw, _ := json.Marshal(payload)
	endpoint, err := completionEndpoint(ep.BaseURL)
	if err != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(httpReceiveTimeoutSeconds)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", agentUserAgent)
	if ep.Key != "" {
		req.Header.Set("Authorization", "Bearer "+ep.Key)
	}
	resp, err := doStaleRetry(s.client, req)
	if err != nil {
		// 没拿到响应 ⇒ NetworkUnreachable(保留长期预算重试),带着分类往上抛。
		return out, &httpFailureError{
			Status: 0,
			Kind:   classifyAIHTTPFailure(0, nil),
			Err:    describeTransportError(err, ep.BaseURL, ep.Official),
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamErrorBodyBytes))
		return out, &httpFailureError{
			Status: resp.StatusCode,
			Kind:   classifyAIHTTPFailure(resp.StatusCode, b),
			Body:   b,
			Err:    describeHTTPError(resp.StatusCode, b, ep.BaseURL, ep.Official),
		}
	}
	result, err := readModelResponse(resp.Body, onDelta)
	if err != nil {
		return out, err
	}
	return result, nil
}

// agentUserAgent 是桌面端 WinHTTP 的 UA(WinHttpOpen(L"CCGSL-LocalAgent/1.0"))。
const agentUserAgent = "CCGSL-LocalAgent/1.0"

// wireTools 组装本次 advertised 的工具数组。
//
// 每个条目的形状 = {type:"function", function:{name,description,parameters}},
// name 是**消毒后**的安全名(点号 → 下划线,无条件),parameters = MCP 注册表里的
// inputSchema 原样。工具名单仍走本包的 allow-map(工具**schema**与桌面目录
// 逐条对齐是后续批次的范围)。
func (s *Session) wireTools() []toolSpec {
	tools := make([]toolSpec, 0, len(aiToolAllowList)+1)
	for _, t := range s.mcp.ToolList() {
		if !aiToolAllowList[t.Name] {
			continue
		}
		sp := toolSpec{Type: "function"}
		sp.Function.Name = wireToolName(t.Name)
		sp.Function.Description = t.Description
		sp.Function.Parameters = t.Schema
		tools = append(tools, sp)
	}
	// 方案卡工具:由会话内部拦截(不是真正的 MCP 工具)。名字本身就是下划线形态。
	planTool := toolSpec{Type: "function"}
	planTool.Function.Name = proposePlanToolName
	planTool.Function.Description = "提出「AI 开服方案」(不执行任何操作):软件会渲染成方案卡,用户点同意后自动按四~五步流水线开服。用户想开新服务器时优先调用本工具。"
	planTool.Function.Parameters = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"server_name": map[string]any{"type": "string", "description": "服务器名称(英文/数字)"},
			"loader":      map[string]any{"type": "string", "description": "paper/purpur/fabric/forge/neoforge/velocity 等"},
			"mc_version":  map[string]any{"type": "string", "description": "Minecraft 版本,如 1.21.1"},
			"memory_mb":   map[string]any{"type": "integer", "description": "最大内存(MB),默认 4096"},
			"summary":     map[string]any{"type": "string", "description": "一句话说明方案"},
			"addons": map[string]any{
				"type": "array", "description": "要安装的插件/模组",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":     map[string]any{"type": "string"},
						"category": map[string]any{"type": "string", "enum": []string{"plugin", "mod"}},
					},
					"required": []string{"name"},
				},
			},
		},
		"required": []string{"server_name", "loader", "summary"},
	}
	tools = append(tools, planTool)
	return tools
}

// proposePlanToolName 是会话内部拦截的"方案卡工具"(不存在于 MCP 注册表)。
const proposePlanToolName = "ccgsl_propose_plan"

// aiToolAllowList 是暴露给模型的工具白名单(与 Windows 版 AI 会话一致;新增工具在此登记)。
// 值为 true 的条目会以消毒名 advertised。名单本身与桌面端 44 条目录的逐条对齐
// (含 schema)属后续"工具 schema"批次的范围。
var aiToolAllowList = map[string]bool{
	"ccgsl.list_cores": true, "ccgsl.list_core_versions": true,
	"ccgsl.list_core_builds": true, "ccgsl.list_servers": true,
	"ccgsl.create_server": true, "ccgsl.start_server": true,
	"ccgsl.stop_server": true, "ccgsl.send_server_command": true,
	"ccgsl.read_server_log": true, "ccgsl.analyze_server_log": true,
	"ccgsl.check_java": true, "ccgsl.install_java": true,
	"ccgsl.download_core": true, "ccgsl.read_server_properties": true,
	"ccgsl.install_core":      true,
	"ccgsl.write_server_file": true, "ccgsl.get_launcher_settings": true,
	"ccgsl.update_launcher_settings": true, "ccgsl.search_addons": true,
	"ccgsl.install_addon": true, "ccgsl.list_installed_addons": true,
	"ccgsl.recommend_addons": true, "ccgsl.list_scheduled_tasks": true,
	"ccgsl.update_scheduled_tasks": true, "ccgsl.backup_server": true,
	"ccgsl.backup_server_saves": true, "ccgsl.list_bedrock_versions": true,
	"ccgsl.list_steam_games": true, "ccgsl.create_steam_server": true,
	"ccgsl.get_steam_deploy_status": true, "ccgsl.import_modpack": true,
	"ccgsl.get_modpack_status": true, "ccgsl.recommend_core": true,
	"ccgsl.get_server_status": true, "ccgsl.get_server_port": true,
	"ccgsl.list_server_files": true, "ccgsl.read_server_file": true,
	"ccgsl.delete_server_file": true, "ccgsl.move_server_file": true,
	"ccgsl.delete_server": true, "ccgsl.update_server": true,
	"ccgsl.update_server_settings": true, "ccgsl.mc_search": true,
	"ccgsl.curseforge_lookup": true, "ccgsl.list_skills": true,
	"ccgsl.read_skill": true,
}
