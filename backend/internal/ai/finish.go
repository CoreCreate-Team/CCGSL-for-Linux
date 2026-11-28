package ai

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// selfHealHint 为失败的建设类写操作追加一段"自救提示",直接进模型的工具结果。
func (s *Session) selfHealHint(tool string, args map[string]any, text string, callErr error, attempt int) string {
	failed := callErr != nil
	if !failed {
		var m map[string]any
		if json.Unmarshal([]byte(text), &m) == nil {
			if v, ok := m["ok"].(bool); ok && !v {
				failed = true
			}
			if e, ok := m["error"].(string); ok && strings.TrimSpace(e) != "" {
				failed = true
			}
		}
	}
	if !failed {
		return ""
	}
	if attempt >= maxSameCallRetries {
		return "\n\n[已到重试上限] 这一步用相同参数已经失败 " + strconv.Itoa(attempt) +
			" 次,不要再重试同一个调用。请改用其他工具或换参数完成同一目标;" +
			"如果确实做不到,就停手,并用一句话把**可执行的下一步**告诉用户" +
			"(写清服务器名/版本/去哪个页面做什么),不要写「重试或手动处理」这种空话。"
	}
	return "\n\n[自救提示] 这一步失败了(第 " + strconv.Itoa(attempt) + " 次)。" +
		diagnoseFailure(tool, text) +
		" 请不要原样重试;按上面的判断换工具或补齐参数后再试一次(相同参数最多再试 1 次)。"
}

func diagnoseFailure(tool, text string) string {
	has := func(ss ...string) bool {
		for _, s := range ss {
			if strings.Contains(text, s) {
				return true
			}
		}
		return false
	}
	switch {
	case tool == "ccgsl.install_addon" && has("没有找到", "无可用文件", "没有解析到", "未找到"):
		return "这通常是**插件名字不对或没有匹配该 MC 版本/加载器的版本**:先用 ccgsl.search_addons(query=插件名, mc_version=服务器版本) 查准确名字/slug,再用 ccgsl.install_addon(id=查到的 slug) 重装一次;若确实没有该版本的版本,换一个同类插件。"
	case tool == "ccgsl.install_addon" && has("缺少 id", "缺少 query"):
		return "要给出插件标识:ccgsl.install_addon(server_name, query=\"插件名\") 或 id=\"slug\"。"
	case tool == "ccgsl.install_addon" && has("缺少服务器名", "服务器不存在"):
		return "服务器名不对:先用 ccgsl.list_servers 确认名字(也可能需要先 ccgsl.create_server 建服)。"
	case tool == "ccgsl.install_core" || tool == "ccgsl.download_core":
		return "核心没装上:先用 ccgsl.list_core_versions / ccgsl.list_core_builds 核实该加载器是否有这个 MC 版本,再换 loader 或 mc_version 重试;也可以换用另一个等价工具(install_core ↔ download_core)。"
	case tool == "ccgsl.start_server" && has("核心文件", "还没有核心", "没有核心"):
		return "服务器缺核心:先 ccgsl.install_core(server_name, loader, mc_version) 补装核心,再启动。"
	case tool == "ccgsl.start_server" && has("端口", "占用", "address already in use"):
		return "端口被占用:先用 ccgsl.get_server_port 看当前端口,再换一个端口(ccgsl.update_server_settings)。"
	case tool == "ccgsl.start_server" && has("Java", "java"):
		return "Java 环境不符:先用 ccgsl.check_java(mc_version) 看要求的版本,再 ccgsl.install_java(major=...) 装好,然后重试启动。"
	case tool == "ccgsl.start_server" && has("内存"):
		return "内存不够:先把最大内存调小(ccgsl.update_server 的 max_memory_mb),再启动。"
	case tool == "ccgsl.create_server" && has("已存在", "exists"):
		return "同名服务器已存在:这是幂等冲突,不要重试建服;直接改用 ccgsl.install_core/install_addon 操作这台已有的服务器。"
	case tool == "ccgsl.install_java":
		return "Java 自动安装失败:确认网络可访问下载源;可以换一个 major 再试一次,仍失败就把「到 Java 下载页手动装 Java N」作为下一步告诉用户。"
	case tool == "ccgsl.update_server":
		return "参数没生效:先用 ccgsl.list_servers 确认服务器名,再按工具 schema 的参数名(如 min_memory_mb/max_memory_mb)重传一次。"
	}
	return "错误原文如上:先判断是**参数/工具选错**(换工具或补参重试一次)还是**环境确实不具备**(停手并把可执行的下一步告诉用户)。"
}

func (s *Session) finishRun(run *runState) {
	s.mu.Lock()
	steps := []StepEvent{}
	var snapshot *runSnapshot
	if run != nil {
		// 记录本轮结束时间:任务中心的「AI 执行」条目按它收尾(见 RunTask)。
		run.finished = time.Now()
		if !run.closed {
			run.closed = true
		}
		steps = append(steps, run.steps...)
		allow := map[string]bool{}
		if s.grant != nil { // 失败处理要在同一授权范围内续跑
			for k, v := range s.grant.Allow {
				allow[k] = v
			}
		}
		snapshot = &runSnapshot{ID: run.id, Total: run.total, Steps: steps, Msgs: run.msgs,
			Failed: append([]OpTool(nil), run.failedOps...), Allow: allow}
		for i, st := range steps {
			if st.Status == "failed" {
				snapshot.FailedI = append(snapshot.FailedI, i)
			}
		}
	}
	// 授权随本轮结束失效:下一次用户说话必须重新授权。
	s.grant = nil
	if snapshot != nil {
		s.lastRun = snapshot
	}
	s.mu.Unlock()
	s.setGrant(nil)
	s.publish(Event{Kind: "run", Data: runSummaryData(run, steps)})
	s.finish()
}

func (s *Session) finishStopped(run *runState) {
	s.mu.Lock()
	var steps []StepEvent
	if run != nil {
		for i := range run.steps {
			if run.steps[i].Status == "running" ||
				(run.steps[i].Status == "failed" && isCancellation(run.steps[i].Detail)) {
				run.steps[i].Status = "skipped"
				run.steps[i].Detail = firstNonEmptyStr(run.steps[i].Detail, "") + "(已停止,该步骤被中止)"
			}
		}
		steps = append(steps, run.steps...)
	}
	done, failed, skipped := 0, 0, 0
	for _, st := range steps {
		switch st.Status {
		case "ok":
			done++
		case "failed":
			failed++
		case "skipped":
			skipped++
		}
	}
	s.mu.Unlock()
	var sb strings.Builder
	fmt.Fprintf(&sb, "已停止执行。已完成的 %d 步保留、不会被回滚;未开始的步骤不再执行。", done)
	if skipped > 0 {
		fmt.Fprintf(&sb, "另有 %d 步被中止。", skipped)
	}
	if failed > 0 {
		fmt.Fprintf(&sb, "其中 %d 步失败。", failed)
	}
	if done == 0 && failed == 0 {
		sb.WriteString("本轮还没有开始执行任何写操作。")
	}
	sb.WriteString("\n要继续时,告诉我从哪一步接着做即可。")
	s.appendAssistant(sb.String())
	s.publish(Event{Kind: "status", Text: "已停止。"})
	s.finishRun(run)
}

func isCancellation(detail string) bool {
	for _, k := range []string{"请求已取消", "context canceled", "context deadline exceeded", "operation was canceled", "已停止"} {
		if strings.Contains(detail, k) {
			return true
		}
	}
	return false
}

func firstNonEmptyStr(s ...string) string {
	for _, v := range s {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
