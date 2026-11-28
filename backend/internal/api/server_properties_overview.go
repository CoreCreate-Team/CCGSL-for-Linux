package api

// server_properties_overview.go —— 「配置概览」的元数据接口。
//
// 前端拿到的 `GET /api/servers/{name}/properties` 是一个 map(键→值):Go 的 encoding/json
// 按 key 排序输出,配置项的**文件顺序**就丢了;而"哪些项被改过、默认值是多少"只有读盘时
// 才知道。本接口补上注释文本(键上方连续的 # 行)与「是否偏离默认值」:逐行读
// server.properties(跳过 # 注释行、按 `=` 切分、保持文件顺序、true/false 显示为开关)。
//
// 挂载方式遵循仓库约定(不动 api.go,用 routes_features.go 的挂载点):
//
//	GET /api/servers/{name}/properties/overview

import (
	"bufio"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

type propEntry struct {
	Key string `json:"key"`
	// Value 是 server.properties 里的原始值(前端保存时按原样写回)。
	Value string `json:"value"`
	// Default / HasDefault:原版默认值(仅收录有把握的键,没收录的 has_default=false,
	// 前端不会把"不知道默认值"的项误标成已修改)。
	Default    string `json:"default"`
	HasDefault bool   `json:"has_default"`
	// Modified 表示当前值偏离了原版默认值(用于「已修改优先」排序)。
	Modified bool `json:"modified"`
	// Comment 是键上方紧邻的 # 注释(多行用空格连起来;没有则为空)。
	Comment string `json:"comment"`
	// Order 是文件中的出现顺序(与桌面端一致按文件顺序展示)。
	Order int `json:"order"`
	// Line 是 1 起的行号(便于对照文件里第几行)。
	Line int `json:"line"`
	// Kind 由值推断:bool / number / text(桌面端用 value=="true"/"false" 判断开关)。
	Kind string `json:"kind"`
}

// defaultProps 是原版(Java 版 1.20/1.21 与基岩版 BDS)server.properties 的默认值。
// 只收录确定的键:猜错的默认值会把用户的配置误标成"已修改",得不偿失。
var defaultProps = map[string]string{
	// —— Java 版(vanilla/Paper/Fabric/Forge 生成的文件一致)——
	"server-ip":                         "",
	"server-port":                       "25565",
	"max-players":                       "20",
	"level-name":                        "world",
	"level-seed":                        "",
	"level-type":                        `minecraft\:normal`,
	"gamemode":                          "survival",
	"difficulty":                        "easy",
	"hardcore":                          "false",
	"pvp":                               "true",
	"force-gamemode":                    "false",
	"allow-flight":                      "false",
	"allow-nether":                      "true",
	"spawn-monsters":                    "true",
	"spawn-animals":                     "true",
	"spawn-npcs":                        "true",
	"generate-structures":               "true",
	"view-distance":                     "10",
	"simulation-distance":               "10",
	"spawn-protection":                  "16",
	"online-mode":                       "true",
	"white-list":                        "false",
	"enforce-whitelist":                 "false",
	"enable-command-block":              "false",
	"max-tick-time":                     "60000",
	"max-world-size":                    "29999984",
	"op-permission-level":               "4",
	"function-permission-level":         "2",
	"player-idle-timeout":               "0",
	"enable-rcon":                       "false",
	"rcon.port":                         "25575",
	"rcon.password":                     "",
	"broadcast-rcon-to-ops":             "true",
	"broadcast-console-to-ops":          "true",
	"enable-query":                      "false",
	"query.port":                        "25565",
	"enable-status":                     "true",
	"hide-online-players":               "false",
	"motd":                              "A Minecraft Server",
	"network-compression-threshold":     "256",
	"resource-pack":                     "",
	"resource-pack-prompt":              "",
	"resource-pack-sha1":                "",
	"require-resource-pack":             "false",
	"max-chained-neighbor-updates":      "1000000",
	"sync-chunk-writes":                 "true",
	"entity-broadcast-range-percentage": "100",
	"rate-limit":                        "0",
	"log-ips":                           "true",
	"prevent-proxy-connections":         "false",
	"use-native-transport":              "true",
	"enforce-secure-profile":            "true",
	"snooper-enabled":                   "true",
	"enable-jmx-monitoring":             "false",
	"text-filtering-config":             "",
	"initial-enabled-packs":             "vanilla",
	"initial-disabled-packs":            "",
	"bug-report-link":                   "",
	// —— 基岩版 BDS(桌面端 configLabelZh 也收录了这些键)——
	"server-name":                          "Dedicated Server",
	"server-portv6":                        "19132",
	"allow-cheats":                         "false",
	"allow-list":                           "false",
	"default-player-permission-level":      "member",
	"tick-distance":                        "4",
	"max-threads":                          "8",
	"compression-threshold":                "1",
	"compression-algorithm":                "zlib",
	"server-authoritative-movement":        "server-auth",
	"correct-player-movement":              "false",
	"server-authoritative-block-breaking":  "false",
	"texturepack-required":                 "false",
	"content-log-file-enabled":             "false",
	"player-position-acceptance-threshold": "0.5",
}

// parseServerProperties 逐行解析 server.properties:
// 跳过空行与 # 注释行;`键=值` 按第一个 `=` 切分;键上方紧邻的注释行归属该键。
// 顺序即文件顺序(桌面端 LoadConfigOverview 同样的规则)。
func parseServerProperties(content string) []propEntry {
	out := []propEntry{}
	var pendingComment []string
	sc := bufio.NewScanner(strings.NewReader(content))
	// server.properties 里偶有很长的 values(resource-pack 等),放宽扫描缓冲。
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		raw := strings.TrimRight(sc.Text(), "\r")
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			pendingComment = nil
			continue
		}
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") {
			if text := strings.TrimSpace(strings.TrimLeft(trimmed, "#!")); !isHeaderComment(text) {
				pendingComment = append(pendingComment, text)
			}
			continue
		}
		key, value, ok := strings.Cut(trimmed, "=")
		if !ok {
			pendingComment = nil
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			pendingComment = nil
			continue
		}
		e := propEntry{
			Key:     key,
			Value:   strings.TrimSpace(value),
			Comment: strings.Join(pendingComment, " "),
			Order:   len(out),
			Line:    lineNo,
			Kind:    propKind(strings.TrimSpace(value)),
		}
		pendingComment = nil
		if def, has := defaultProps[key]; has {
			e.Default = def
			e.HasDefault = true
			e.Modified = !strings.EqualFold(strings.TrimSpace(e.Value), def)
		}
		out = append(out, e)
	}
	return out
}

// isHeaderComment 过滤原版自动生成的两行文件头:它们紧挨着第一个键,不收掉的话
// 第一个配置项的提示里会挂一串文件头噪音。
func isHeaderComment(text string) bool {
	if strings.HasPrefix(text, "Minecraft server properties") {
		return true
	}
	_, err := time.Parse("Mon Jan 02 15:04:05 MST 2006", text)
	return err == nil
}

// propKind 粗判值的类型:桌面端只看 "true"/"false" 决定用开关还是文本框,这里再
// 细分出数字,方便前端做输入校验与右对齐。
func propKind(v string) string {
	switch strings.ToLower(v) {
	case "true", "false":
		return "bool"
	}
	if v == "" {
		return "text"
	}
	num := 0
	for i, c := range v {
		switch {
		case c >= '0' && c <= '9':
			num++
		case c == '-' || c == '+':
			if i != 0 {
				return "text"
			}
		default:
			return "text"
		}
	}
	if num == 0 {
		return "text"
	}
	return "number"
}

// propertiesOverview 返回配置概览所需的元数据(文件顺序 + 注释 + 默认值/是否修改)。
// 文件不存在时返回 found=false 而不是 404:前端据此显示
// 「未找到 server.properties(启动服务器后自动生成)」,与桌面端文案一致。
func (h *Handler) propertiesOverview(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	dir, ok := h.serverDir(w, name)
	if !ok {
		return
	}
	rel := "server.properties"
	b, err := readServerFile(dir, rel)
	if err != nil {
		writeJSON(w, map[string]any{
			"server_name": name, "path": rel, "found": false,
			"entries": []propEntry{}, "total": 0, "modified_count": 0,
		})
		return
	}
	entries := parseServerProperties(string(b))
	modified := 0
	for _, e := range entries {
		if e.Modified {
			modified++
		}
	}
	writeJSON(w, map[string]any{
		"server_name":    name,
		"path":           rel,
		"found":          true,
		"entries":        entries,
		"total":          len(entries),
		"modified_count": modified,
	})
}

// previewLimit 是"文件预览"的字节上限,与桌面端 ServerFilesPage.xaml.cpp 的
// kMaxPreviewBytes(256 KB)一致:超过就只读回开头一段并在响应里标记 truncated,
// 前端据此禁用保存(api.go 的 GET /file 对大文件直接 413,那是"打不开")。
const previewLimit = 256 * 1024

// trimPartialRune 砍掉末尾不完整的 UTF-8 码点,避免 JSON 里出现非法字节。
func trimPartialRune(b []byte) []byte {
	for i := 0; i < 4 && len(b) > 0; i++ {
		if utf8.Valid(b) {
			return b
		}
		b = b[:len(b)-1]
	}
	if utf8.Valid(b) {
		return b
	}
	return []byte(strings.ToValidUTF8(string(b), ""))
}

// serverFilePreview 返回文本文件的只读预览:
// 小于上限 → 完整内容(truncated=false,前端可正常编辑保存);
// 大文件     → 前 previewLimit 字节(truncated=true,前端只读并禁用保存)。
//
// 开新路由而不改 api.go:按仓库约定新接口走 routes_features.go 的挂载点。
func (h *Handler) serverFilePreview(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	dir, ok := h.serverDir(w, name)
	if !ok {
		return
	}
	rel := strings.ReplaceAll(strings.TrimSpace(r.URL.Query().Get("path")), "\\", "/")
	if !safeTextPath(rel) {
		writeErr(w, 400, "非法路径")
		return
	}
	f, err := openServerFile(dir, rel, os.O_RDONLY)
	if err != nil {
		writeErr(w, 404, "文件不存在或路径不可访问")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		writeErr(w, 404, "文件不存在: "+rel)
		return
	}
	size := st.Size()
	limit := int64(previewLimit)
	if size <= limit {
		b, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil {
			writeErr(w, 500, "读取失败: "+err.Error())
			return
		}
		writeJSON(w, map[string]any{
			"server_name": name, "path": rel, "content": string(b),
			"size": size, "limit": limit, "truncated": false,
		})
		return
	}
	buf := make([]byte, limit)
	n, _ := io.ReadFull(f, buf)
	writeJSON(w, map[string]any{
		"server_name": name, "path": rel,
		"content": string(trimPartialRune(buf[:n])),
		"size":    size, "limit": limit, "truncated": true,
	})
}

func serverPropertiesRoutes(mux *http.ServeMux, h *Handler) {
	mux.HandleFunc("GET /api/servers/{name}/properties/overview", h.propertiesOverview)
	mux.HandleFunc("GET /api/servers/{name}/file/preview", h.serverFilePreview)
}
