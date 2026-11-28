package ai

import (
	"encoding/json"
	"strings"
	"time"
)

type PlanAddon struct {
	Name     string `json:"name"`
	Category string `json:"category"`
}

// Plan 是「AI 开服方案」卡片(五步流水线:推荐核心→下载核心→Java→建服→装插件)。
type Plan struct {
	ID         string      `json:"id"`
	Summary    string      `json:"summary"`
	ServerName string      `json:"server_name"`
	Loader     string      `json:"loader"`
	MCVersion  string      `json:"mc_version"`
	MemoryMB   int         `json:"memory_mb"`
	Addons     []PlanAddon `json:"addons"`
	Steps      []string    `json:"steps"`
}

// ---- AI 开服方案 ----

func planFromArgs(a map[string]any) *Plan {
	p := &Plan{}
	if v, ok := a["server_name"].(string); ok {
		p.ServerName = strings.TrimSpace(v)
	}
	if v, ok := a["loader"].(string); ok {
		p.Loader = strings.ToLower(strings.TrimSpace(v))
	}
	if v, ok := a["mc_version"].(string); ok {
		p.MCVersion = strings.TrimSpace(v)
	}
	switch v := a["memory_mb"].(type) {
	case float64:
		p.MemoryMB = int(v)
	case int:
		p.MemoryMB = v
	}
	if v, ok := a["summary"].(string); ok {
		p.Summary = strings.TrimSpace(v)
	}
	if list, ok := a["addons"].([]any); ok {
		for _, it := range list {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			name, _ := m["name"].(string)
			if strings.TrimSpace(name) == "" {
				continue
			}
			cat, _ := m["category"].(string)
			if cat == "" {
				cat = "plugin"
			}
			p.Addons = append(p.Addons, PlanAddon{Name: strings.TrimSpace(name), Category: cat})
		}
	}
	if p.ServerName == "" {
		p.ServerName = "mcserver"
	}
	if p.Loader == "" {
		p.Loader = "paper"
	}
	if p.MemoryMB <= 0 {
		p.MemoryMB = 4096
	}
	return p
}

// planSteps 是开服流水线的**五个字面标签**(桌面端 ui/AiTaskRunner.cpp:290-392 逐字):
// 4 步固定 + 有插件/模组时第 5 步。步骤总数 = 4 + (hasAddons ? 1 : 0)。
// 方案卡上的预览与任务中心的步骤标题共用这一份。
func planSteps(p *Plan) []string {
	steps := []string{
		planStepRecommend,
		planStepDownloadCore,
		planStepCheckJava,
		planStepCreate,
	}
	if len(p.Addons) > 0 {
		steps = append(steps, planStepInstallAddons)
	}
	return steps
}

// 五个字面标签(桌面端逐字)。
const (
	planStepRecommend     = "正在解析核心推荐…"
	planStepDownloadCore  = "正在下载服务端核心…"
	planStepCheckJava     = "正在检测 Java 环境…"
	planStepCreate        = "正在创建服务器…"
	planStepInstallAddons = "正在安装插件/模组…"
)

// planStepTotal 是流水线步骤总数 = 4 + (hasAddons ? 1 : 0)(桌面端 :296)。
func planStepTotal(p *Plan) int {
	if len(p.Addons) > 0 {
		return 5
	}
	return 4
}

func (s *Session) ApprovePlan(id string) {
	s.mu.Lock()
	plan := s.plan
	if plan == nil || plan.ID != id {
		s.mu.Unlock()
		return
	}
	s.plan = nil
	s.busy = true
	s.mu.Unlock()

	// 「同意并安装」= 批准**这条流水线自己要执行的那几步**:
	//
	//	· 流水线(download_core / install_java / update_server / install_addon 等)由 runPlan
	//	  直接调用工具,用户点"同意并安装"时卡片上的步骤清单就是它们的逐条授权
	//	  (移植前的行为,未改动);
	//	· 这里的 Allow 只描述"这次批准覆盖了哪些写工具",并且是 **oneShot** 的:
	//	  流水线跑完立刻作废(runPlan → consumeGrant)。高风险名单(start_server /
	//	  stop_server / …)由 setGrant 硬过滤掉,永远不在范围内。
	//	⇒ 模型在流水线之后要启动服务器之类的动作,会**重新出操作卡**等用户点同意,
	//	  不会因为点过一次"同意并安装"就被顺带放行。
	s.setGrant(&grant{
		ID:        "grant-" + plan.ID,
		Title:     "AI 开服方案:" + plan.ServerName,
		Allow:     planWriteAllow(plan),
		ExpiresAt: time.Now().Add(grantTTL),
	})
	s.publishAll(
		Event{Kind: "plan", Data: nil},
		Event{Kind: "busy", Text: "true"},
		Event{Kind: "status", Text: "开始执行开服方案…"},
	)
	go func() {
		ctx, run := s.startRun()
		s.runPlan(ctx, run, plan)
	}()
}

func (s *Session) RejectPlan(id string) {
	s.mu.Lock()
	if s.plan == nil || s.plan.ID != id {
		s.mu.Unlock()
		return
	}
	s.plan = nil
	s.mu.Unlock()
	s.setGrant(nil)
	s.publish(Event{Kind: "plan", Data: nil})
	s.appendAssistant("已放弃该开服方案。你可以继续调整需求,我再生成新的方案。")
}

// planWriteAllow 是「同意并安装」这一次批准覆盖的写工具集合 = 开服流水线**自己会执行**
// 的那几个写工具(见 planrun.go 的 runPlan 步骤)。它不包含任何高风险工具:
// setGrant 还会再过滤一遍,download_core / install_java 因此在授权范围之外(流水线直接
// 调用它们,靠的是用户对"卡片上那几步"的点击,而不是这份授权)。
func planWriteAllow(p *Plan) map[string]bool {
	allow := map[string]bool{
		"ccgsl.download_core": true, // 第 2 步
		"ccgsl.install_java":  true, // 第 3 步(Java 不符时)
		"ccgsl.update_server": true, // 第 4 步:建服并写内存参数
	}
	if len(p.Addons) > 0 {
		allow["ccgsl.install_addon"] = true // 第 5 步
	}
	return allow
}

func planFollowUpPrompt(p *Plan, failures, installed []string) string {
	var sb strings.Builder
	sb.WriteString("开服方案的自动流水线已经跑完,以上是每一步的真实结果。现在请你接手:\n")
	if len(failures) > 0 {
		sb.WriteString("1. 先处理失败的步骤:按「失败自救」的规则自己诊断,换工具或补齐参数重试一次;")
		sb.WriteString("确实做不到才停手,并把可执行的下一步写给用户。\n")
	} else {
		sb.WriteString("1. 用只读工具核实结果(例如 ccgsl.list_servers / ccgsl.list_installed_addons)。\n")
	}
	sb.WriteString("2. 检查用户的原始需求里还有哪些没做完(例如「然后启动」→ 用 ccgsl.start_server)。")
	sb.WriteString("只读工具随时可以直接调用;需要写操作时**照常直接调用,不要停下来问用户** —— ")
	sb.WriteString("本次点击只批准了流水线里那几步(授权已用完),所以软件会为新的写操作弹操作卡,")
	sb.WriteString("由用户点同意决定。\n")
	sb.WriteString("3. 需要的话等服务器启动完成后用 ccgsl.read_server_log 确认出现「Done」,最后给简短总结。")
	return sb.String()
}

// ⚠ 必须走 JSON 往返再断言:addons 是 []mods.Addon 这样的具体切片类型,
// 直接断言 []any 永远不成立,自救链路会静默失效。
func firstAddonSlug(res map[string]any) string {
	b, err := json.Marshal(res["addons"])
	if err != nil {
		return ""
	}
	var list []map[string]any
	if json.Unmarshal(b, &list) != nil {
		return ""
	}
	for _, m := range list {
		for _, k := range []string{"slug", "id"} {
			if s, _ := m[k].(string); strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
