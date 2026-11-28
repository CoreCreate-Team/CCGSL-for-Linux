package cloudsave

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

// 包内清单(zip 根级条目 `CCGSLBackupManifest.json`;
// 桌面端 core/CCGSLBackupManifest.h:50-157 + core/CCGSLBackupManifest.cpp:24-85)。
//
// 清单里有什么:
//  1. **哪台服务器** —— server_id(既有 id,不新造)+ server_name + server_id_registered;
//  2. **包含哪些条目** —— entries[] = {path, size, tree, explicit};
//     size 是**包里真实大小**(被凭据剥离/配置投影改写过的条目与磁盘大小不同);
//     explicit = 该条命中**用户自己的 include 清单**;
//  3. **本次生效的选择** —— selection{include, exclude, switches(8)} +
//     selection_source(哪一路真相源赢的)+ content{}(原文投影,可选)。
//
// **清单不带任何墙钟字段**(没有 packed_at / createdAt):备份时刻只记在包外。
// 这是"同一输入两次打包逐字节相同"的机器依据。
const (
	// ManifestEntryName 是包内清单的保留条目名(zip 根级)。
	ManifestEntryName = "CCGSLBackupManifest.json"
	// ManifestKind 是清单的 kind 值。
	ManifestKind = "ccgsl.backup.manifest"
	// ManifestVersion 是清单版本(不认识 ⇒ 读回时报错,不静默降级)。
	ManifestVersion = 1
)

// SelectionSource 说明"本次生效的选择"来自哪一路真相源(B1 §2.1 / §5.3):
// backup_content(该服务器自己的配置,权威) → legacy_auto_sel(旧全局 auto.sel,兜底)
// → contract_defaults(契约默认值)。
const (
	SourceBackupContent    = "backup_content"
	SourceLegacyAutoSel    = "legacy_auto_sel"
	SourceContractDefaults = "contract_defaults"
)

// ManifestEntry 是清单里的一条。
//
// 构建时用 Path/Size/Tree(输入);读回时 Path/Size/Tree/Explicit 都有效。
// BuildManifestJSON **自己**按用户清单判定 explicit(不读这个字段)——
// 单一实现:判定走 ListedAsUserEntry,调用方不许自己算好再塞进来。
type ManifestEntry struct {
	Path string
	Size int64
	Tree Tree
	// Explicit = 该条命中**用户自己的 include 清单**(读回时有效;写出去时由本层判定)。
	Explicit bool
}

// ManifestInput 是清单构建输入(全部由调用方喂进来 —— 本层不读文件系统、不读配置)。
type ManifestInput struct {
	ServerName string
	ServerID   string // 空 = 未登记(绝不新造 id)
	// Content 是 serverconfig/<name>/CCGSLServerConfig.json 的 extra_data.backup_content
	// **原文投影**(nil = 不写 content 键;桌面端只在 in.content.present 时写)。
	// 键名/类型由选择持久化那一层给出,本层原样带过去(含未认识的键)。
	Content map[string]any
	// Effective 是**本次真正生效**的选择(含 level-name 缺口补判)。
	Effective Selection
	// Source ∈ SourceBackupContent / SourceLegacyAutoSel / SourceContractDefaults。
	Source string
	// UserIncludes 是用户自己的 include 清单(explicit 的判定依据)。
	UserIncludes  []string
	PartIndex     int
	PartCount     int
	ExcludedCount int64
	Entries       []ManifestEntry
}

// BuildManifestJSON 生成清单文本:JSON、**2 空格缩进**、键名/类型与桌面端逐字相同、
// **无墙钟**(同一输入两次调用逐字节相同)。
//
// 键序说明:桌面端用 nlohmann::json(底层 std::map)⇒ 键按字典序输出;Go 的
// encoding/json 对 map 也是字典序 ⇒ 两边一致,不需要额外的有序结构。
// 值里的中文原样输出(不转义):Go 默认会转义 < > & ⇒ 这里显式 SetEscapeHTML(false)。
func BuildManifestJSON(in ManifestInput) (string, error) {
	entries := append([]ManifestEntry(nil), in.Entries...)
	// 空 tree **先**统一落成 "server"(与桌面端 entryTreeOrDefault 一致),
	// 再排序 —— 排序键与写出去的值必须是同一个,否则会出现"看起来乱序"的清单。
	for i := range entries {
		if entries[i].Tree == "" {
			entries[i].Tree = TreeServer
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Path != entries[j].Path {
			return entries[i].Path < entries[j].Path
		}
		return entries[i].Tree < entries[j].Tree
	})

	entryList := make([]any, 0, len(entries))
	var bytesTotal int64
	for _, e := range entries {
		entryList = append(entryList, map[string]any{
			"path":     e.Path,
			"size":     e.Size,
			"tree":     string(e.Tree),
			"explicit": ListedAsUserEntry(in.UserIncludes, e.Path),
		})
		bytesTotal += e.Size
	}

	source := in.Source
	switch source {
	case SourceBackupContent, SourceLegacyAutoSel, SourceContractDefaults:
	default:
		source = SourceContractDefaults
	}

	root := map[string]any{
		"manifest_version":     ManifestVersion,
		"manifest_kind":        ManifestKind,
		"server_name":          in.ServerName,
		"server_id":            in.ServerID,
		"server_id_registered": in.ServerID != "",
		"part_index":           in.PartIndex,
		"part_count":           in.PartCount,
		"excluded_count":       in.ExcludedCount,
		"selection_source":     source,
		"selection":            selectionJSON(in.Effective),
		"entries":              entryList,
		"entries_count":        len(entries),
		"entries_bytes":        bytesTotal,
	}
	if in.Content != nil {
		root["content"] = in.Content
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(root); err != nil {
		return "", fmt.Errorf("清单序列化失败:%w", err)
	}
	// Encoder.Encode 会补一个换行;桌面端是 root.dump(2)(**没有**尾换行)⇒ 去掉。
	return string(bytes.TrimSuffix(buf.Bytes(), []byte("\n"))), nil
}

// selectionJSON 是 selection 段(键名与桌面端 backupSelectionToJson 逐字相同:
// include / exclude / switches;切片 nil ⇒ 必须是 [] 而不是 null)。
func selectionJSON(sel Selection) map[string]any {
	include := sel.ExtraIncludes
	if include == nil {
		include = []string{}
	}
	exclude := sel.ExtraExcludes
	if exclude == nil {
		exclude = []string{}
	}
	result := map[string]any{
		"include":  include,
		"exclude":  exclude,
		"switches": SwitchSnapshot(sel),
	}
	if sel.UploadMode == UploadSmart || sel.UploadMode == UploadFull {
		result["cloudUploadMode"] = sel.UploadMode
	}
	return result
}

// BackupManifest 是读回来的清单(恢复侧的前置)。
type BackupManifest struct {
	Version            int
	Kind               string
	ServerName         string
	ServerID           string
	ServerIDRegistered bool
	PartIndex          int
	PartCount          int
	ExcludedCount      int64
	SelectionSource    string
	EntriesBytes       int64
	Entries            []ManifestEntry
	HasContent         bool
	Content            map[string]any
	Selection          Selection
}

// 读回时的错误串(与桌面端 parseBackupManifest 逐字一致;B1 §7 的两条:
// 「清单版本不认识:<n>」/「不是本仓的包内清单(manifest_kind=…)」)。
const (
	ErrManifestEmpty         = "清单文本为空"
	ErrManifestNotJSONPrefix = "清单不是合法 JSON:"
	ErrManifestNotObject     = "清单根不是对象"
	ErrManifestKindPrefix    = "不是本仓的包内清单(manifest_kind="
	ErrManifestVersionPrefix = "清单版本不认识:"
	ErrManifestNoEntries     = "清单里没有 entries 数组"
	ErrManifestEntryNoPath   = "entries 里有一条没有 path"
)

// ParseManifest 读回清单。err 非空 = 形状不符 / 版本不认识(绝不静默降级)。
func ParseManifest(text string) (*BackupManifest, error) {
	if text == "" {
		return nil, fmt.Errorf("%s", ErrManifestEmpty)
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.UseNumber()
	var anyRoot any
	if err := dec.Decode(&anyRoot); err != nil {
		return nil, fmt.Errorf("%s%v", ErrManifestNotJSONPrefix, err) // 不回显清单片段(可能含凭据)
	}
	raw, ok := anyRoot.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s", ErrManifestNotObject) // 根不是对象(数组/标量都走这条)
	}
	kind, _ := raw["manifest_kind"].(string)
	if kind != ManifestKind {
		return nil, fmt.Errorf("%s%s)", ErrManifestKindPrefix, kind)
	}
	version := intFromJSON(raw["manifest_version"])
	if version != ManifestVersion {
		return nil, fmt.Errorf("%s%d", ErrManifestVersionPrefix, version)
	}
	out := &BackupManifest{
		Version:         version,
		Kind:            kind,
		ServerName:      stringFromJSON(raw["server_name"]),
		ServerID:        stringFromJSON(raw["server_id"]),
		PartIndex:       intFromJSON(raw["part_index"]),
		PartCount:       intFromJSON(raw["part_count"]),
		ExcludedCount:   int64FromJSON(raw["excluded_count"]),
		SelectionSource: stringFromJSON(raw["selection_source"]),
		EntriesBytes:    int64FromJSON(raw["entries_bytes"]),
	}
	out.ServerIDRegistered = out.ServerID != ""
	if sel, ok := raw["selection"].(map[string]any); ok {
		parseSelection(sel, &out.Selection)
	}
	if content, ok := raw["content"].(map[string]any); ok {
		out.HasContent = true
		out.Content = content
	}
	list, ok := raw["entries"].([]any)
	if !ok {
		return nil, fmt.Errorf("%s", ErrManifestNoEntries)
	}
	for _, item := range list {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s", ErrManifestEntryNoPath)
		}
		p, ok := obj["path"].(string)
		if !ok {
			return nil, fmt.Errorf("%s", ErrManifestEntryNoPath)
		}
		tree := stringFromJSON(obj["tree"])
		if tree == "" {
			tree = string(TreeServer)
		}
		out.Entries = append(out.Entries, ManifestEntry{
			Path:     p,
			Size:     int64FromJSON(obj["size"]),
			Tree:     Tree(tree),
			Explicit: boolFromJSON(obj["explicit"], false),
		})
	}
	return out, nil
}

func parseSelection(obj map[string]any, sel *Selection) {
	if mode := stringFromJSON(obj["cloudUploadMode"]); ValidUploadMode(mode) {
		sel.UploadMode = mode
	}
	sel.ExtraIncludes = stringListFromJSON(obj["include"])
	sel.ExtraExcludes = stringListFromJSON(obj["exclude"])
	if sw, ok := obj["switches"].(map[string]any); ok {
		sel.IncludeWorlds = boolFromJSON(sw["includeWorlds"], sel.IncludeWorlds)
		sel.IncludeMods = boolFromJSON(sw["includeMods"], sel.IncludeMods)
		sel.IncludePlugins = boolFromJSON(sw["includePlugins"], sel.IncludePlugins)
		sel.IncludeConfig = boolFromJSON(sw["includeConfig"], sel.IncludeConfig)
		sel.IncludeLibraries = boolFromJSON(sw["includeLibraries"], sel.IncludeLibraries)
		sel.IncludeVersions = boolFromJSON(sw["includeVersions"], sel.IncludeVersions)
		sel.IncludeCoreJar = boolFromJSON(sw["includeCoreJar"], sel.IncludeCoreJar)
		sel.IncludeRunningData = boolFromJSON(sw["includeRunningData"], sel.IncludeRunningData)
	}
}

func stringListFromJSON(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func stringFromJSON(v any) string {
	s, _ := v.(string)
	return s
}

func boolFromJSON(v any, def bool) bool {
	b, ok := v.(bool)
	if !ok {
		return def
	}
	return b
}

func intFromJSON(v any) int { return int(int64FromJSON(v)) }

func int64FromJSON(v any) int64 {
	switch t := v.(type) {
	case json.Number:
		n, err := t.Int64()
		if err != nil {
			return 0
		}
		return n
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	}
	return 0
}
