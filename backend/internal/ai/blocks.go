package ai

import (
	"encoding/json"
	"regexp"
	"strings"
)

// 方案块 / 操作卡的解析与容错。
//
// 权威来源(只读):Windows 桌面 ccgsl @ d77b7d1
//   - core/CCGSLAiSession.cpp:39-75(extractTaggedJsonBlock:剥 markdown 围栏 + 修尾逗号,
//     多个块取**第一个合法块**,display 返回剥掉该块的正文)
//   - :200-226(parsePlanBlock:[CCGSL_PLAN] 要求 server_name 是字符串)
//   - :438-451(parseOpBlock:标签**大小写不敏感**,要求 title 是字符串 + tools 是非空数组)
//   - :614-632(标签在、但解析不出来 ⇒ **只纠错一轮**)

var (
	// planTagRe 方案块标签(桌面端是大小写敏感的 [CCGSL_PLAN])。
	planTagRe = regexp.MustCompile(`(?s)\[CCGSL_PLAN\](.*?)\[/CCGSL_PLAN\]`)
	// opTagRe 操作卡标签(桌面端逐字符大小写宽容)。
	opTagRe = regexp.MustCompile(`(?is)\[[Cc][Cc][Gg][Ss][Ll]_[Oo][Pp]\](.*?)\[/[Cc][Cc][Gg][Ss][Ll]_[Oo][Pp]\]`)
	// 仅用于"标签在不在"的判断(大小写不敏感)。
	planTagOpenRe = regexp.MustCompile(`(?i)\[CCGSL_PLAN\]`)
	opTagOpenRe   = regexp.MustCompile(`(?i)\[CCGSL_OP\]`)
	// 尾逗号修容(桌面端 ,\s*} → } / ,\s*] → ])。
	trailingCommaObjRe = regexp.MustCompile(`,\s*\}`)
	trailingCommaArrRe = regexp.MustCompile(`,\s*\]`)
)

// parsePlanBlock 解析 [CCGSL_PLAN]…[/CCGSL_PLAN];display 是剥掉方案块后的正文。
func parsePlanBlock(raw string) (display, planJSON string) {
	return extractTaggedJSONBlock(raw, planTagRe, func(doc map[string]any) bool {
		s, ok := doc["server_name"].(string)
		return ok && strings.TrimSpace(s) != ""
	})
}

// parseOpBlock 解析 [CCGSL_OP]…[/CCGSL_OP](大小写不敏感);display 是剥掉操作卡后的正文。
func parseOpBlock(raw string) (display, opJSON string) {
	return extractTaggedJSONBlock(raw, opTagRe, func(doc map[string]any) bool {
		title, ok := doc["title"].(string)
		if !ok || strings.TrimSpace(title) == "" {
			return false
		}
		tools, ok := doc["tools"].([]any)
		return ok && len(tools) > 0
	})
}

// malformedTag 判断正文里**出现了标签但没解析出合法块**时该纠错哪一种块。
// 方案块优先(桌面端 hasOp 只在没有 plan 标签时才算操作卡)。
func malformedTag(raw string) (string, bool) {
	hasPlan := planTagOpenRe.MatchString(raw)
	hasOp := opTagOpenRe.MatchString(raw)
	switch {
	case hasPlan:
		return "方案块", true
	case hasOp:
		return "操作卡", true
	default:
		return "", false
	}
}

// extractTaggedJSONBlock 是"取标签块 → 剥围栏 → 修尾逗号 → 校验"的单一实现。
// 返回剥掉**所有**该标签块之后的正文(与桌面端 regex_replace(raw, tagRe, "") 一致)。
func extractTaggedJSONBlock(raw string, re *regexp.Regexp,
	validate func(map[string]any) bool) (display, jsonOut string) {
	display = re.ReplaceAllString(raw, "")
	for _, m := range re.FindAllStringSubmatch(raw, -1) {
		if len(m) < 2 {
			continue
		}
		t := stripFences(strings.TrimSpace(m[1]))
		t = trailingCommaArrRe.ReplaceAllString(trailingCommaObjRe.ReplaceAllString(t, "}"), "]")
		var doc map[string]any
		if json.Unmarshal([]byte(t), &doc) != nil || doc == nil {
			continue
		}
		if validate(doc) {
			return display, t
		}
	}
	return display, ""
}

// stripFences 剥掉 ```lang\n … ``` 代码围栏(桌面端只在块以 ``` 开头时才剥)。
func stripFences(t string) string {
	if len(t) < 6 || !strings.HasPrefix(t, "```") {
		return t
	}
	nl := strings.Index(t, "\n")
	if nl < 0 {
		return t
	}
	t = t[nl+1:]
	if fence := strings.LastIndex(t, "```"); fence >= 0 {
		t = t[:fence]
	}
	return strings.TrimSpace(t)
}

// planFromJSON 把方案块的 JSON 文本折成 *Plan(校验已在上一步做过)。
func planFromJSON(planJSON string) *Plan {
	var doc map[string]any
	if json.Unmarshal([]byte(planJSON), &doc) != nil {
		return nil
	}
	return planFromArgs(doc)
}

// opBlock 是操作卡块的解析结果(桌面端把 opJson 原样存下来,UI 侧再解析)。
type opBlock struct {
	Title   string   `json:"title"`
	Summary string   `json:"summary"`
	Tools   []OpTool `json:"tools"`
}

// opBlockFromJSON 解析操作卡块:tools[].name 与 tools[].arguments。
// 工具名统一**还原成内部真实名**(模型看到的是下划线形式,可能照抄)。
func opBlockFromJSON(opJSON string) *opBlock {
	var raw struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
		Tools   []struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"tools"`
	}
	if json.Unmarshal([]byte(opJSON), &raw) != nil {
		return nil
	}
	out := &opBlock{Title: strings.TrimSpace(raw.Title), Summary: strings.TrimSpace(raw.Summary)}
	for _, t := range raw.Tools {
		name := internalToolName(strings.TrimSpace(t.Name))
		if name == "" {
			continue
		}
		args := t.Arguments
		if args == nil {
			args = map[string]any{}
		}
		out.Tools = append(out.Tools, OpTool{Name: name, Args: args})
	}
	if len(out.Tools) == 0 {
		return nil
	}
	return out
}
