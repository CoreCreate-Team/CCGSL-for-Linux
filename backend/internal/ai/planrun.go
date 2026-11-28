package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mcp"
)

// 开服方案流水线:4 步固定 + 有插件/模组时第 5 步(桌面端 ui/AiTaskRunner.cpp:290-392
// 的 runPlanTask)。
//
// 与桌面端对齐的三件事实:
//  1. 步骤总数 = planStepTotal(p) = 4 + (hasAddons ? 1 : 0),五个标签逐字;
//  2. 「装插件/模组」是**一步**(内部按插件逐个执行,失败自救也在这一步里),不是每个插件一步;
//  3. 取消粒度 = 步骤边界:每步开始前检查 ctx/停止标记,**正在执行的工具调用会跑完**,
//     之后不再启动下一步(收尾时 running 的步骤会被标成 skipped)。
//
// 流水线不是终点:只要授权还在有效期且用户没按停止,就把执行结果作为上下文继续跑
// agent 循环 —— 模型因此能(a)对失败步骤自救,(b)接着完成用户需求里剩下的部分。
func (s *Session) runPlan(ctx context.Context, run *runState, p *Plan) {
	s.setRunTotal(run, planStepTotal(p))
	failures := []string{}
	installed := []string{}
	call := func(tool string, args map[string]any) map[string]any {
		res, err := s.mcp.CallTool(ctx, tool, args)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return mapOfAny(res)
	}
	step := func(tool string, args map[string]any, title string) map[string]any {
		idx := s.beginStep(run, tool, mcp.TrustTier(s.mcp.ToolTier(tool)))
		if run != nil && idx >= 0 && title != "" {
			s.mu.Lock()
			run.steps[idx].Title = title
			s.mu.Unlock()
		}
		res := call(tool, args)
		b, _ := json.Marshal(res)
		okVal, hasOK := res["ok"].(bool)
		failed := false
		if e, _ := res["error"].(string); strings.TrimSpace(e) != "" {
			failed = true
		} else if hasOK && !okVal {
			failed = true
		}
		if failed {
			s.recordFailed(run, tool, args)
		}
		if run != nil && idx >= 0 {
			s.mu.Lock()
			if failed {
				run.steps[idx].Status = "failed"
			} else {
				run.steps[idx].Status = "ok"
			}
			run.steps[idx].Detail = stepDetail(string(b))
			ev := run.steps[idx]
			s.mu.Unlock()
			s.publish(Event{Kind: "step", Data: ev})
		}
		s.rememberOp(opRecord{OpID: runID(run), Tool: tool, Args: canonArgs(args),
			Result: string(b), At: time.Now()})
		return res
	}
	stopped := func() bool { return ctx.Err() != nil || s.Stopped() }

	// 第 1 步:解析核心推荐
	rec := step("ccgsl.recommend_core", map[string]any{
		"requirements": "开服:" + p.Loader + " " + p.MCVersion,
		"mod_loader":   p.Loader,
		"mc_version":   p.MCVersion,
		"player_count": 0,
	}, planStepRecommend)
	if e, ok := rec["error"].(string); ok && e != "" {
		failures = append(failures, e)
	}
	typeKey, _ := rec["type_key"].(string)
	build, _ := rec["build"].(string)
	if v, ok := rec["mc_version"].(string); ok && v != "" {
		p.MCVersion = v
	}
	if typeKey == "" && len(failures) == 0 {
		failures = append(failures, "无法识别的加载器: "+p.Loader)
	}

	// 第 2 步:下载服务端核心(失败时在**同一步内**换 install_core 自救一次)
	if len(failures) == 0 && !stopped() {
		dl := step("ccgsl.download_core", map[string]any{
			"type": typeKey, "mc_version": p.MCVersion, "build": build, "server_name": p.ServerName,
		}, planStepDownloadCore)
		if ok, _ := dl["ok"].(bool); !ok {
			s.publish(Event{Kind: "status", Text: "核心下载失败,改用 install_core 再试一次…"})
			alt, altErr := s.mcp.CallTool(ctx, "ccgsl.install_core", map[string]any{
				"server_name": p.ServerName, "loader": p.Loader, "mc_version": p.MCVersion,
			})
			if altErr != nil || toolResultFailed(mapText(alt)) {
				failures = append(failures, "核心下载失败: "+failureText(dl["error"])+
					"(已改用 install_core 重试一次,仍失败: "+failureText(mapErr(alt, altErr))+")")
			}
		}
	}

	// 第 3 步:检测 Java(缺 JDK 时在**同一步内**自动安装)
	if len(failures) == 0 && !stopped() {
		jc := step("ccgsl.check_java", map[string]any{"mc_version": p.MCVersion}, planStepCheckJava)
		if ok, _ := jc["satisfied"].(bool); !ok {
			need := 21
			// ⚠ 这里是**进程内**工具返回值(Go 原生 int),不是 JSON 解出的 float64;
			// 两侧都必须按"任意数值类型"解析,否则 major 会被当成 0。
			if n := toolInt(jc["required_major"]); n > 0 {
				need = n
			}
			ji, jiErr := s.mcp.CallTool(ctx, "ccgsl.install_java", map[string]any{"major": need})
			if jiErr != nil || toolResultFailed(mapText(ji)) {
				failures = append(failures, failureLine("Java 安装失败: ", mapErr(ji, jiErr)))
			} else {
				// 同一步内的自救也算成功:把 Java 结果补进这一步的详情。
				s.mergeStepDetail(run, "ccgsl.check_java", mapOfAny(ji))
			}
		}
	}

	// 第 4 步:创建服务器(写入内存参数)
	if len(failures) == 0 && !stopped() {
		minMem := p.MemoryMB / 2
		if minMem < 1024 {
			minMem = 1024
		}
		up := step("ccgsl.update_server", map[string]any{
			"name": p.ServerName, "min_memory_mb": minMem, "max_memory_mb": p.MemoryMB,
		}, planStepCreate)
		if ok, _ := up["ok"].(bool); !ok {
			failures = append(failures, failureLine("服务器配置失败: ", up["error"]))
		}
	}

	// 第 5 步(仅当方案里有插件/模组):安装插件/模组 —— **一步**,内部逐个插件执行
	if len(p.Addons) > 0 && len(failures) == 0 && !stopped() {
		idx := s.beginStep(run, "ccgsl.install_addon", mcp.TrustConstructive)
		if run != nil && idx >= 0 {
			s.mu.Lock()
			run.steps[idx].Title = planStepInstallAddons
			s.mu.Unlock()
		}
		stepFailed := false
		for _, a := range p.Addons {
			if stopped() {
				break
			}
			r, rerr := s.mcp.CallTool(ctx, "ccgsl.install_addon", map[string]any{
				"server_name": p.ServerName, "query": a.Name,
				"category": a.Category, "mc_version": p.MCVersion,
				// loader 显式传:即使服务器记录里的类型是空/写错了,也按方案里的加载器
				// 选文件与目录(插件 → plugins/、模组 → mods/)。
				"loader": p.Loader,
			})
			if rerr == nil && !toolResultFailed(mapText(r)) {
				installed = append(installed, a.Name)
				continue
			}
			// 自救一次:先用 search_addons 解析准确 slug,再按 slug 重装。
			slug := ""
			if q, qerr := s.mcp.CallTool(ctx, "ccgsl.search_addons", map[string]any{
				"query": a.Name, "mc_version": p.MCVersion,
			}); qerr == nil {
				slug = firstAddonSlug(mapOfAny(q))
			}
			if slug != "" && !stopped() {
				r2, r2err := s.mcp.CallTool(ctx, "ccgsl.install_addon", map[string]any{
					"server_name": p.ServerName, "id": slug,
					"category": a.Category, "mc_version": p.MCVersion,
				})
				if r2err == nil && !toolResultFailed(mapText(r2)) {
					installed = append(installed, a.Name+"("+slug+")")
					continue
				}
				stepFailed = true
				failures = append(failures, failureLine(a.Name+": ", mapErr(r2, r2err)))
				continue
			}
			stepFailed = true
			failures = append(failures, failureLine(a.Name+": ", mapErr(r, rerr)))
		}
		detail := map[string]any{"ok": !stepFailed, "installed": installed}
		if stepFailed {
			detail["error"] = strings.Join(failures, "; ")
		}
		b, _ := json.Marshal(detail)
		if run != nil && idx >= 0 {
			s.mu.Lock()
			if stepFailed {
				run.steps[idx].Status = "failed"
				run.failedOps = append(run.failedOps, OpTool{Name: "ccgsl.install_addon",
					Args: map[string]any{"server_name": p.ServerName}})
			} else {
				run.steps[idx].Status = "ok"
			}
			run.steps[idx].Detail = stepDetail(string(b))
			ev := run.steps[idx]
			s.mu.Unlock()
			s.publish(Event{Kind: "step", Data: ev})
		}
	}

	var sb strings.Builder
	if len(failures) == 0 {
		fmt.Fprintf(&sb, "开服完成!服务器「%s」已创建(%s %s,内存 %d MB)。", p.ServerName, p.Loader, p.MCVersion, p.MemoryMB)
		if len(installed) > 0 {
			sb.WriteString("\n已安装: " + strings.Join(installed, "、"))
		}
		s.publish(Event{Kind: "done", Data: map[string]any{"server_name": p.ServerName}})
	} else {
		sb.WriteString("开服方案执行未全部成功:\n- " + strings.Join(failures, "\n- "))
	}
	s.appendAssistant(sb.String())
	s.mu.Lock()
	s.appendHistoryLocked(Msg{Role: "user", Content: "开服方案执行结果:" + sb.String(), Time: time.Now().Unix()})
	s.mu.Unlock()
	s.publish(Event{Kind: "history", Data: s.histCopy()})

	if stopped() {
		s.finishStopped(run)
		return
	}
	if s.grantActive() == nil {
		// 授权已失效(用户提前拒绝/超时):不再自动执行任何写操作,给可执行指引。
		if len(failures) > 0 {
			s.appendAssistant("下一步可以这样做:\n- " + strings.Join(planFailureTips(failures, p), "\n- "))
		}
		s.finishRun(run)
		return
	}

	msgs := []openaiMsg{{Role: "system", Content: s.buildSystemPrompt()}}
	msgs = append(msgs, histMsgs(s.histCopy())...)
	msgs = append(msgs, openaiMsg{Role: "user", Content: planFollowUpPrompt(p, failures, installed)})
	// 🚨 流水线这几步已经跑完 ⇒ "同意并安装"的那次批准就此作废:交回模型时它提出的任何
	// 写操作都要重新出卡等用户点(桌面端 runPlanTask 执行完就结束,Linux 的循环会继续,
	// 所以必须在这里把 oneShot 授权收掉)。
	s.consumeGrant()
	s.loop(ctx, msgs, run)
}

// mergeStepDetail 把同一个流水线步骤内部的"自救调用"结果并进该步的详情里。
func (s *Session) mergeStepDetail(run *runState, tool string, extra map[string]any) {
	if run == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(run.steps) - 1; i >= 0; i-- {
		if run.steps[i].Tool != tool {
			continue
		}
		merged := map[string]any{}
		for k, v := range extra {
			merged[k] = v
		}
		b, _ := json.Marshal(merged)
		run.steps[i].Detail = stepDetail(string(b))
		return
	}
}

// mapText 把工具返回值转成 JSON 文本(进程内返回值可能是具体类型,必须走 JSON 往返)。
func mapText(res any) string {
	if res == nil {
		return "{}"
	}
	b, err := json.Marshal(res)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func mapOfAny(res any) map[string]any {
	if m, ok := res.(map[string]any); ok {
		return m
	}
	out := map[string]any{}
	_ = json.Unmarshal([]byte(mapText(res)), &out)
	return out
}

// mapErr 把 (值, error) 折成 failureText 能吃的形状。
func mapErr(res any, err error) any {
	if err != nil {
		return err.Error()
	}
	if m := mapOfAny(res); m != nil {
		if e, ok := m["error"]; ok {
			return e
		}
	}
	return nil
}
