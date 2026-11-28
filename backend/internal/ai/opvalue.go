package ai

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

//
// 这一层是"绝不把 Go 语法搬到界面"的最后一层:任何形态的值经 humanValue 之后都不会
// 出现 map[...] / [a b] / {…}。摘要的**句式**(动作 + 对象 + 细节)在 opsummary.go。

const opValMaxRunes = 72

var opKeyLabels = map[string]string{
	"server_name": "服务器", "name": "服务器", "new_name": "改名为",
	"id": "id", "query": "搜索", "name_query": "名称", "slug": "slug",
	"loader": "加载器", "server_type": "类型", "type": "类型",
	"mc_version": "MC 版本", "game_version": "游戏版本",
	"min_memory_mb": "最小内存", "max_memory_mb": "最大内存",
	"min_memory": "最小内存", "max_memory": "最大内存", "memory_mb": "内存",
	"major": "Java 版本", "build": "构建号",
	"path": "路径", "file": "文件", "file_name": "文件名",
	"core_file_name": "核心文件", "core_file": "核心文件",
	"from": "源文件", "to": "目标",
	"command": "命令", "content": "内容",
	"settings": "设置项", "properties": "设置项", "restart": "改完重启",
	"zip_path": "整合包", "url": "下载地址", "source": "来源", "category": "分类",
	"version_id": "版本", "version_key": "版本", "world": "存档",
	"game": "游戏", "appid": "AppID", "max_mb": "大小上限(MB)",
	"cron": "cron", "interval_seconds": "间隔(秒)", "run_at": "执行时间",
	"action": "动作", "pattern": "匹配", "value": "值",
	"java_path": "Java 路径", "output_decoding": "输出编码",
	"accept_eula": "同意 EULA", "bedrock_version": "基岩版版本",
	"bedrock_download_source": "基岩版下载源", "lines": "行数",
}

func opKeyLabel(k string) string {
	if l, ok := opKeyLabels[k]; ok {
		return l
	}
	return k
}

func emptyArgValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return rv.Len() == 0
	case reflect.Ptr, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

// **保真原则**:字符串是用户/模型给的内容,一律原样呈现 —— 值里的 `[ ] { } ( ) %v` 都不做任何字符级改写。
func humanValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return compactText(x)
	case bool:
		if x {
			return "是"
		}
		return "否"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case json.Number:
		return x.String()
	case []any:
		return joinHumanValues(x)
	case map[string]any:
		return joinHumanEntries(x)
	}
	if s, ok := humanContainer(v); ok {
		return s
	}
	return sanitizeGoPrint(compactText(fmt.Sprint(v)))
}

// humanContainer 渲染**静态类型未知**的容器(经反射):切片/数组摊平成「a、b」,
// 映射摊平成「k=v、k=v」(键排序,保证同一输入渲染结果稳定)。
// 第二个返回值表示它到底是不是容器 —— 不是就让 humanValue 走兜底。
func humanContainer(v any) (string, bool) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		items := make([]string, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			items = append(items, humanValue(rv.Index(i).Interface()))
		}
		return joinNonEmpty(items), true
	case reflect.Map:
		entries := make([]string, 0, rv.Len())
		for _, k := range rv.MapKeys() {
			entries = append(entries, humanEntry(fmt.Sprint(k.Interface()), humanValue(rv.MapIndex(k).Interface())))
		}
		sort.Strings(entries)
		return joinNonEmpty(entries), true
	case reflect.Ptr, reflect.Interface:
		if rv.IsNil() {
			return "", true
		}
		return humanValue(rv.Elem().Interface()), true
	}
	return "", false
}

func joinHumanValues(items []any) string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, humanValue(it))
	}
	return joinNonEmpty(out)
}

func joinHumanEntries(m map[string]any) string {
	entries := make([]string, 0, len(m))
	for k, v := range m {
		entries = append(entries, humanEntry(k, humanValue(v)))
	}
	sort.Strings(entries)
	return joinNonEmpty(entries)
}

func humanEntry(k, v string) string {
	if v == "" {
		return k
	}
	return k + "=" + v
}

func joinNonEmpty(items []string) string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "、")
}

// 只动空白,不动其它任何字符:值内部的 `[ ] { } ( ) %` 与引号**逐字符保留**。
func compactText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= opValMaxRunes {
		return s
	}
	const head, tail = 26, opValMaxRunes - 27
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}

// opGoPrintMarkers 是 Go 打印器(fmt)会留下的标记。
//
// 只有"非字符串值"(容器之外的少数类型)才可能带上它们:数组/对象走 humanValue 的
// 结构化渲染,字符串走 compactText 原样保留 —— 所以这张表里没有任何"正常的括号"。
var opGoPrintMarkers = []string{"map[", "[]interface {}", "%!(EXTRA", "%!", "0x"}

// opUnprintableValue 是兜底占位:认不出的值宁可说"无法显示",也不把 Go 语法搬到界面上。
const opUnprintableValue = "(该参数值无法显示)"

// sanitizeGoPrint 是"Go 打印产物的最后一道闸",而且**只在检出 Go 打印标记时**整段替换。
func sanitizeGoPrint(s string) string {
	for _, m := range opGoPrintMarkers {
		if strings.Contains(s, m) {
			return opUnprintableValue
		}
	}
	return s
}

func flattenText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// 失败值的三种来源与处理:
//   - 字符串(err.Error() / 上游原文 / 工具返回里的 error 文本):压成一行后原样保留;
//   - error 接口:取 Error() 后同上;
//   - 结构化值(map/slice/其它):走 humanValue 摊平成「k=v、a、b」——
//     绝不落回 fmt.Sprint,那会把 `[x y]` / `map[…]` 直接印到用户眼前。
func failureText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return flattenText(x)
	case error:
		return flattenText(x.Error())
	}
	return flattenText(humanValue(v))
}
