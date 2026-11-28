// 本文件补齐与 Windows 版对齐的 MCP 工具(CCGSLMcpTools.h 的全部工具名):
// 技能知识库、服务器文件读写/移动/删除、服务器状态与端口、服务器配置更新、
// 核心推荐、mc-search 聚合搜索、CurseForge 查询、启动器更新检查。
// 参数名同时接受 Windows 版用法(server_name / name)以保持客户端兼容。
package mcp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mcsearch"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/mods"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/skills"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/source"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/updater"
)

func srvName(a map[string]any) string {
	if v := str(a, "server_name"); v != "" {
		return v
	}
	return str(a, "name")
}

// safeRel 校验相对路径,拒绝绝对路径与 .. 穿越。
func safeRel(rel string) (string, error) {
	rel = strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	if rel == "" {
		return "", fmt.Errorf("缺少 path")
	}
	if strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
		return "", fmt.Errorf("路径不允许(相对路径,无 .. 穿越)")
	}
	return strings.TrimPrefix(rel, "./"), nil
}

func (s *Server) registerExtraTools() {
	s.tools = append(s.tools,
		// ---- 内置技能知识库 ----
		Tool{
			Name:        "ccgsl.list_skills",
			Description: "列出内置技能(MC 内容搜索、服务器运维、模组/插件开发、数据包、WorldEdit 等),按需用 ccgsl.read_skill 读取全文。",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return map[string]any{"skills": skills.Index()}, nil
			},
		},
		Tool{
			Name: "ccgsl.read_skill",
			Description: "读取指定技能的完整说明(file 默认 SKILL.md,可指定 references/xxx.md)。" +
				"技能名大小写/空格/下划线写法都能认(如 \"Minecraft Server Admin\" → minecraft-server-admin)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"name": map[string]any{"type": "string"},
				"file": map[string]any{"type": "string"},
			}, "required": []string{"name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				raw := firstNonEmpty(str(a, "name"), str(a, "skill"), str(a, "id"))
				if raw == "" {
					return nil, fmt.Errorf("缺少 name:请给技能名;可用 ccgsl.list_skills 查看全部技能")
				}
				name := skills.Match(raw)
				if name == "" {
					return nil, fmt.Errorf("没有叫「%s」的技能;可用 ccgsl.list_skills 查看全部技能名"+
						"(例如 minecraft-server-admin、minecraft-essentials-ops)", raw)
				}
				file := strAny(a, "file", "path", "ref")
				switch {
				case file == "" || strings.EqualFold(file, "skill.md"):
					file = "SKILL.md"
				case !strings.HasPrefix(file, "references/") && strings.HasSuffix(strings.ToLower(file), ".md"):
					// 模型常常只写文件名(如 "copper.md"):按 references/ 下的文件理解。
					file = "references/" + file
				}
				content, err := skills.Read(s.cfg.Dir, name, file)
				if err != nil {
					return nil, err
				}
				if file == "" {
					file = "SKILL.md"
				}
				return map[string]any{"name": name, "file": file, "content": content}, nil
			},
		},

		// ---- 服务器文件 ----
		Tool{
			Name:        "ccgsl.list_server_files",
			Description: "递归列出服务器目录内的文件与文件夹(相对路径/大小,最多 1000 项)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"path":        map[string]any{"type": "string"},
			}, "required": []string{"server_name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				rec, ok := s.svc.Get(name)
				if !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				base := s.svc.Dir(name)
				sub := ""
				if strAny(a, "path", "file", "dir", "relative_path", "target") != "" {
					rel, err := serverRelPath(base, a)
					if err != nil {
						return nil, err
					}
					sub = rel
					base = filepath.Join(base, filepath.FromSlash(rel))
					if st, serr := os.Stat(base); serr != nil || !st.IsDir() {
						return nil, fmt.Errorf("目录不存在: %s(不填 path 就是列出服务器根目录)", rel)
					}
				}
				type entry struct {
					Path string `json:"path"`
					Dir  bool   `json:"dir"`
					Size int64  `json:"size"`
				}
				out := []entry{}
				_ = filepath.Walk(base, func(p string, info os.FileInfo, err error) error {
					if err != nil || p == base {
						return nil
					}
					if len(out) >= 1000 {
						return filepath.SkipAll
					}
					rel, err := filepath.Rel(s.svc.Dir(name), p)
					if err != nil {
						return nil
					}
					e := entry{Path: filepath.ToSlash(rel), Dir: info.IsDir()}
					if !info.IsDir() {
						e.Size = info.Size()
					}
					out = append(out, e)
					return nil
				})
				return map[string]any{"server_name": name, "server_type": rec.Type,
					"path": sub, "files": out, "count": len(out)}, nil
			},
		},
		Tool{
			Name:        "ccgsl.read_server_file",
			Description: "读取服务器目录内的文本文件(相对路径,无 .. 穿越;lines 可选,只取尾部若干行)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"path":        map[string]any{"type": "string"},
				"lines":       map[string]any{"type": "integer"},
			}, "required": []string{"server_name", "path"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				rel, err := serverRelPath(s.svc.Dir(name), a)
				if err != nil {
					return nil, err
				}
				b, err := os.ReadFile(filepath.Join(s.svc.Dir(name), filepath.FromSlash(rel)))
				if err != nil {
					return nil, fmt.Errorf("文件不存在: %s(可用 ccgsl.list_server_files 查看目录内容)", rel)
				}
				if len(b) > 256*1024 {
					return nil, fmt.Errorf("文件过大(>256KB)")
				}
				content := string(b)
				if n := intArg(a, []string{"lines", "tail", "limit", "last_lines"}, 0); n > 0 {
					if n > 2000 {
						n = 2000
					}
					ls := strings.Split(strings.TrimRight(content, "\n"), "\n")
					if len(ls) > n {
						ls = ls[len(ls)-n:]
					}
					content = strings.Join(ls, "\n")
				}
				return map[string]any{"server_name": name, "path": rel, "content": content}, nil
			},
		},
		Tool{
			Name:        "ccgsl.delete_server_file",
			Description: "删除服务器目录内的文件或空文件夹(相对路径;写操作,须先征得用户同意)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"path":        map[string]any{"type": "string"},
			}, "required": []string{"server_name", "path"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				rel, err := serverRelPath(s.svc.Dir(name), a)
				if err != nil {
					return nil, err
				}
				dir, release, err := s.svc.AcquireDirectoryOperation(name, "AI 删除服务器文件")
				if err != nil {
					return nil, err
				}
				defer release()
				root, err := os.OpenRoot(dir)
				if err != nil {
					return nil, err
				}
				defer root.Close()
				if _, err := root.Lstat(filepath.FromSlash(rel)); err != nil {
					return nil, fmt.Errorf("路径不存在: %s(可用 ccgsl.list_server_files 查看目录内容)", rel)
				}
				if err := root.Remove(filepath.FromSlash(rel)); err != nil {
					return nil, fmt.Errorf("删除失败: %w", err)
				}
				return map[string]any{"ok": true, "server_name": name, "path": rel}, nil
			},
		},
		Tool{
			Name:        "ccgsl.move_server_file",
			Description: "移动/重命名服务器目录内的文件或文件夹(相对路径;写操作,须先征得用户同意)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"from":        map[string]any{"type": "string"},
				"to":          map[string]any{"type": "string"},
			}, "required": []string{"server_name", "from", "to"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				from, err := serverRelPath(s.svc.Dir(name), map[string]any{
					"path": strAny(a, "from", "source", "src", "path")})
				if err != nil {
					return nil, fmt.Errorf("源路径有问题:%w", err)
				}
				to, err := serverRelPath(s.svc.Dir(name), map[string]any{
					"path": strAny(a, "to", "target", "dest", "destination", "new_name", "new_path")})
				if err != nil {
					return nil, fmt.Errorf("目标路径有问题:%w", err)
				}
				dir, release, err := s.svc.AcquireDirectoryOperation(name, "AI 移动服务器文件")
				if err != nil {
					return nil, err
				}
				defer release()
				src := filepath.Join(dir, filepath.FromSlash(from))
				dst := filepath.Join(dir, filepath.FromSlash(to))
				if _, err := os.Stat(src); err != nil {
					return nil, fmt.Errorf("源路径不存在: %s", from)
				}
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return nil, err
				}
				if err := os.Rename(src, dst); err != nil {
					return nil, fmt.Errorf("移动失败: %w", err)
				}
				return map[string]any{"ok": true, "server_name": name, "from": from, "to": to}, nil
			},
		},

		// ---- 服务器状态 ----
		Tool{
			Name:        "ccgsl.get_server_status",
			Description: "查询服务器运行状态:是否运行、PID、在线玩家、控制台输出尾部。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
			}, "required": []string{"server_name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				pid, players, tail, running := s.svc.Runtime(name)
				out := map[string]any{"server_name": name, "running": running}
				if running {
					out["pid"] = pid
					out["online_players"] = players
					if len(tail) > 8000 {
						tail = tail[len(tail)-8000:]
					}
					out["console_tail"] = tail
				}
				return out, nil
			},
		},
		Tool{
			Name:        "ccgsl.get_server_port",
			Description: "读取服务器端口(server.properties / velocity.toml / 基岩版默认 19132)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
			}, "required": []string{"server_name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				rec, ok := s.svc.Get(name)
				if !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				dir := s.svc.Dir(name)
				out := map[string]any{"server_name": name, "source": "", "port": 0}
				if p := propertyPort(filepath.Join(dir, "server.properties")); p > 0 {
					out["port"] = p
					out["source"] = "server.properties"
				} else if p := velocityPort(filepath.Join(dir, "velocity.toml")); p > 0 {
					out["port"] = p
					out["source"] = "velocity.toml"
				} else if strings.EqualFold(rec.Type, "bedrock") {
					out["port"] = 19132
					out["source"] = "default(bedrock)"
				} else {
					out["port"] = 25565
					out["source"] = "default(java)"
				}
				if strings.EqualFold(rec.Type, "bedrock") {
					out["protocol"] = "udp"
				} else {
					out["protocol"] = "tcp"
				}
				return out, nil
			},
		},
		Tool{
			Name:        "ccgsl.update_server_settings",
			Description: "批量更新服务器 server.properties 键值对(可选 restart=true 重启生效;写操作,须先征得用户同意)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"server_name": map[string]any{"type": "string"},
				"settings":    map[string]any{"type": "object"},
				"restart":     map[string]any{"type": "boolean"},
			}, "required": []string{"server_name", "settings"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s%s", name, s.serverNameHint())
				}
				// 键名宽容:settings / properties / props / 直接平铺的键值对。
				raw, _ := a["settings"].(map[string]any)
				if len(raw) == 0 {
					for _, key := range []string{"properties", "props", "values"} {
						if m, ok := a[key].(map[string]any); ok && len(m) > 0 {
							raw = m
							break
						}
					}
				}
				if len(raw) == 0 {
					return nil, fmt.Errorf("settings 必须是非空对象:请给要写入 server.properties 的键值对," +
						"例如 {\"settings\": {\"motd\": \"我的服务器\", \"max-players\": 20}}")
				}
				props := map[string]string{}
				for k, v := range raw {
					props[k] = fmt.Sprintf("%v", v)
				}
				dir, release, err := s.svc.AcquireDirectoryOperation(name, "AI 修改服务器属性")
				if err != nil {
					return nil, err
				}
				defer release()
				if err := mergeProperties(filepath.Join(dir, "server.properties"), props); err != nil {
					return nil, err
				}
				restarted := false
				if b, _ := boolArg(a, "restart", "restart_server", "reboot"); b {
					if _, _, _, running := s.svc.Runtime(name); running {
						if err := s.svc.Stop(name); err != nil {
							return nil, fmt.Errorf("重启失败(停止阶段): %w", err)
						}
						for i := 0; i < 30; i++ {
							if _, _, _, r := s.svc.Runtime(name); !r {
								break
							}
							time.Sleep(time.Second)
						}
						if err := s.svc.Start(name); err != nil {
							return nil, fmt.Errorf("重启失败(启动阶段): %w", err)
						}
						restarted = true
					}
				}
				return map[string]any{"ok": true, "server_name": name,
					"updated": len(props), "restarted": restarted}, nil
			},
		},
		Tool{
			Name:        "ccgsl.update_server",
			Description: "编辑服务器:改名 new_name / 调整内存 min_memory_mb、max_memory_mb / 更换 Java 路径 java_path(另外也接受 loader、mc_version、core_file_name 等 Linux 侧扩展字段);运行中拒绝。写操作,须先征得用户同意。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"name":          map[string]any{"type": "string"},
				"new_name":      map[string]any{"type": "string"},
				"min_memory_mb": map[string]any{"type": "integer"},
				"max_memory_mb": map[string]any{"type": "integer"},
				"java_path":     map[string]any{"type": "string"},
			}, "required": []string{"name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少服务器名:请用 server_name(或 name)指定要修改的服务器%s", s.serverNameHint())
				}
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s%s", name, s.serverNameHint())
				}
				patch := server.SettingsPatch{}
				// 只改名(new_name)也是有效改动:桌面版同样接受「只有 new_name」的调用,
				// 所以要不要落盘不能只看 patch 字段。
				changed := strAny(a, "new_name", "rename_to") != ""
				if v := str(a, "java_path"); v != "" {
					patch.JavaPath = v
					changed = true
				}
				// 内存:三种写法都要认(min/max 分开、只给一个 memory_mb、字符串数字)。
				if n, ok := numArg(a, "min_memory_mb", "min_memory", "memory_min_mb"); ok {
					patch.MinMemMB = &n
					changed = true
				}
				if n, ok := numArg(a, "max_memory_mb", "max_memory", "memory_max_mb"); ok {
					patch.MaxMemMB = &n
					changed = true
				}
				if n, ok := numArg(a, "memory_mb", "memory", "ram_mb"); ok {
					min := n / 2
					if min < 1024 {
						min = 1024
					}
					patch.MinMemMB, patch.MaxMemMB = &min, &n
					changed = true
				}
				// 服务器类型 / 游戏版本 / 核心文件:方案流水线与模型都可能只给这几个之一。
				if v := loaderArg(a); v != "" {
					patch.Type = strings.ToLower(strings.TrimSpace(v))
					changed = true
				}
				if v := versionArg(a); v != "" {
					patch.Version = v
					changed = true
				}
				if v := strAny(a, "core_file_name", "core_file", "core"); v != "" {
					patch.CoreFile = v
					changed = true
				}
				if v := str(a, "output_decoding"); v != "" {
					patch.OutputDecode = v
					changed = true
				}
				if !changed {
					return nil, fmt.Errorf("没有需要修改的字段:可改 new_name、min_memory_mb/max_memory_mb" +
						"(或 memory_mb)、java_path,以及 loader(服务器类型)、mc_version、core_file_name")
				}
				if err := s.svc.UpdateSettings(name, patch); err != nil {
					return nil, err
				}
				finalName := name
				if nn := strAny(a, "new_name", "rename_to"); nn != "" && nn != name {
					if err := s.svc.Rename(name, nn); err != nil {
						return nil, err
					}
					finalName = nn
				}
				rec, _ := s.svc.Get(finalName)
				return map[string]any{"ok": true, "name": finalName, "server_type": rec.Type,
					"mc_version": rec.Version, "core_file_name": rec.CoreFile,
					"min_memory_mb": rec.MinMemMB, "max_memory_mb": rec.MaxMemMB}, nil
			},
		},
		Tool{
			Name:        "ccgsl.delete_server",
			Description: "删除服务器(连带其目录文件,运行中拒绝;危险写操作,执行前必须征得用户同意)。",
			Write:       true,
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"name": map[string]any{"type": "string"},
			}, "required": []string{"name"}},
			Handler: func(_ context.Context, a map[string]any) (any, error) {
				name := srvName(a)
				if name == "" {
					return nil, fmt.Errorf("缺少 name")
				}
				if _, ok := s.svc.Get(name); !ok {
					return nil, fmt.Errorf("服务器不存在: %s", name)
				}
				if _, _, _, running := s.svc.Runtime(name); running {
					return nil, fmt.Errorf("服务器正在运行或关闭中,请先通过 ccgsl.stop_server 停止并稍候几秒再删除")
				}
				if err := s.svc.Delete(name); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "name": name, "files_removed": true}, nil
			},
		},

		// ---- 核心推荐 / 内容搜索 / CurseForge / 更新检查 ----
		Tool{
			Name:        "ccgsl.recommend_core",
			Description: "按用户需求推荐核心(加载器/版本/构建)并给出 Java 要求。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"requirements": map[string]any{"type": "string"},
				"mc_version":   map[string]any{"type": "string"},
				"mod_loader":   map[string]any{"type": "string"},
				"player_count": map[string]any{"type": "integer"},
			}, "required": []string{"requirements"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				// requirements 非必填:模型常常只给 loader + mc_version,信息已经够了。
				req := strAny(a, "requirements", "requirement", "need", "query", "text")
				explicit := firstNonEmpty(str(a, "mod_loader"), loaderArg(a))
				mc := firstNonEmpty(versionArg(a), firstVersionIn(req))
				if req == "" && explicit == "" && mc == "" {
					return nil, fmt.Errorf("缺少需求信息:请给 requirements(用户原话,如 \"开一个 1.21.1 的 Paper 服\")" +
						"或直接给 mod_loader + mc_version")
				}
				loader := inferLoader(req, explicit)
				players := intArg(a, []string{"player_count", "players"}, 0)
				typeKey := coreyunTypeKey(loader)
				if typeKey == "" {
					return nil, fmt.Errorf("无法识别的加载器: %q(可用 paper/purpur/folia/spigot/forge/neoforge/"+
						"fabric/quilt/velocity/mohist/arclight)", loader)
				}
				out := map[string]any{
					"loader": loader, "type_key": typeKey, "player_count": players,
					"reasons":            recommendReasons(loader, players),
					"recommended_addons": recommendAddonsFor(loader),
				}
				if vs, err := source.CoreYunVersions(ctx, typeKey); err == nil && len(vs) > 0 {
					chosen := mc
					found := false
					for _, v := range vs {
						if v == chosen {
							found = true
							break
						}
					}
					if chosen == "" || !found {
						chosen = vs[0]
					}
					out["mc_version"] = chosen
					if builds, err := source.CoreYunBuilds(ctx, typeKey, chosen); err == nil && len(builds) > 0 {
						b := builds[0]
						out["build"] = b.Build
						out["file"] = b.File
						out["url"] = b.URL
						out["size"] = b.Size
						out["build_count"] = len(builds)
					}
				}
				out["java_required_major"] = minJavaMajor(mc)
				return out, nil
			},
		},
		Tool{
			Name:        "ccgsl.mc_search",
			Description: "Minecraft 内容聚合搜索(MC百科/Modrinth/原版 wiki,中英双语):content_type 可选 mod/item/modpack/shader/resourcepack/vanilla/entity/biome/dimension。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"query":          map[string]any{"type": "string"},
				"content_type":   map[string]any{"type": "string"},
				"max_per_source": map[string]any{"type": "integer"},
			}, "required": []string{"query"}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				q := strAny(a, "query", "q", "keyword", "name", "search")
				if q == "" {
					return nil, fmt.Errorf("缺少 query:请给出要搜索的 Minecraft 内容关键词(中文/英文都可以)")
				}
				return mcsearch.Search(ctx, q, strAny(a, "content_type", "type", "kind"),
					intArg(a, []string{"max_per_source", "limit", "max"}, 5))
			},
		},
		Tool{
			Name: "ccgsl.curseforge_lookup",
			Description: "查询 CurseForge 项目(cfwidget 无 key 代理)的可用文件:按 MC 版本与加载器过滤、release 优先," +
				"返回 file_id 与 mediafilez 直链;slug 索引不全时用 cf_project_id(数字项目 id,可经 web_search 查得);" +
				"用于 Modrinth 没有的 CurseForge 独占模组(如 FTB Chunks)。",
			Schema: map[string]any{"type": "object", "properties": map[string]any{
				"slug":          map[string]any{"type": "string"},
				"cf_project_id": map[string]any{"type": "string"},
				"mc_version":    map[string]any{"type": "string"},
				"loader":        map[string]any{"type": "string"},
			}, "required": []string{}},
			Handler: func(ctx context.Context, a map[string]any) (any, error) {
				return mcsearch.CurseforgeLookup(ctx, strAny(a, "slug", "id", "project", "query", "name"),
					strAny(a, "cf_project_id", "project_id"), versionArg(a), loaderArg(a))
			},
		},
		Tool{
			Name:        "ccgsl.check_update",
			Description: "检查启动器自身更新(GitHub Releases);只读,返回 has_update/latest/current。",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return checkUpdate(ctx), nil
			},
		},
	)
}

// ---- 辅助 ----

var portRe = regexp.MustCompile(`(?m)^\s*server-port\s*=\s*(\d+)`)

func propertyPort(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	if m := portRe.FindStringSubmatch(string(b)); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

var bindRe = regexp.MustCompile(`bind\s*=\s*"[^"]*:(\d+)"`)

func velocityPort(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	if m := bindRe.FindStringSubmatch(string(b)); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// mergeProperties 把键值对合并进 server.properties(保留注释与顺序,追加新键)。
func mergeProperties(path string, props map[string]string) error {
	b, err := readAnchoredServerText(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return fmt.Errorf("server.properties 不存在")
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	done := map[string]bool{}
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		k, _, ok := strings.Cut(trim, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if v, want := props[key]; want {
			lines[i] = key + "=" + v
			done[key] = true
		}
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		if !done[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		lines = append(lines, k+"="+props[k])
	}
	return writeAnchoredServerText(filepath.Dir(path), filepath.Base(path), []byte(strings.Join(lines, "\n")+"\n"))
}

// ---- 推荐规则(与 Windows 版 CCGSLMcpServer.cpp 对齐)----

// inferLoaderHints 是 MCP 推荐侧的加载器优先级
// (与 Windows 版 CCGSLMcpServer.cpp 的推荐规则一致:模组加载器优先,最终退回 paper)。
// 关键词与名字的对应关系来自 mods 包(唯一来源),这里只表达优先级。
var inferLoaderHints = []mods.LoaderHint{
	{Keywords: []string{mods.LoaderNeoForge}, Loader: mods.LoaderNeoForge},
	{Keywords: []string{mods.LoaderForge}, Loader: mods.LoaderForge},
	{Keywords: []string{mods.LoaderFabric}, Loader: mods.LoaderFabric},
	{Keywords: []string{mods.LoaderQuilt}, Loader: mods.LoaderQuilt},
	{Keywords: []string{mods.LoaderVelocity}, Loader: mods.LoaderVelocity},
	{Keywords: []string{mods.LoaderFolia}, Loader: mods.LoaderFolia},
	{Keywords: []string{mods.LoaderPurpur}, Loader: mods.LoaderPurpur},
	{Keywords: []string{mods.LoaderPaper}, Loader: mods.LoaderPaper},
}

func inferLoader(req, explicit string) string {
	if explicit != "" {
		return strings.ToLower(explicit)
	}
	return mods.FirstLoaderHint(strings.ToLower(req), inferLoaderHints, mods.LoaderPaper)
}

var mcVerRe = regexp.MustCompile(`\b(1\.\d{1,2}(?:\.\d{1,2})?)\b`)

func firstVersionIn(s string) string {
	if m := mcVerRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

func coreyunTypeKey(loader string) string {
	switch strings.ToLower(loader) {
	case mods.LoaderPaper:
		return "PAPER"
	case mods.LoaderPurpur:
		return "PURPUR"
	case mods.LoaderFolia:
		return "FOLIA"
	case mods.LoaderSpigot:
		return "SPIGOT"
	case mods.LoaderForge:
		return "FORGE"
	case mods.LoaderNeoForge:
		return "NEOFORGE"
	case mods.LoaderFabric:
		return "FABRIC"
	case mods.LoaderQuilt:
		return "QUILT"
	case mods.LoaderVelocity:
		return "VELOCITY"
	case mods.LoaderMohist:
		return "MOHIST"
	case mods.LoaderArclight:
		return "ARCLIGHT"
	}
	return ""
}

func recommendReasons(loader string, players int) []string {
	out := []string{}
	switch strings.ToLower(loader) {
	case mods.LoaderPaper:
		out = append(out, "Paper:性能与插件生态最佳的高版本首选,兼容 Bukkit/Spigot 插件")
	case mods.LoaderPurpur:
		out = append(out, "Purpur:Paper 之上的可配置增强(大量开关),适合想要更多自定义的服")
	case mods.LoaderFolia:
		out = append(out, "Folia:多线程区域化服务端,适合高并发大服;插件需 Folia 兼容")
	case mods.LoaderSpigot:
		out = append(out, "Spigot:生态广但性能不如 Paper,一般建议换 Paper")
	case mods.LoaderFabric:
		out = append(out, "Fabric:轻量模组加载器,适合技术类/性能向模组服")
	case mods.LoaderForge:
		out = append(out, "Forge:模组生态最全,适合大型整合包服")
	case mods.LoaderNeoForge:
		out = append(out, "NeoForge:1.20.2+ 的 Forge 继任者,新版本模组首选")
	case mods.LoaderQuilt:
		out = append(out, "Quilt:Fabric 分支,兼容 Fabric 模组")
	case mods.LoaderVelocity:
		out = append(out, "Velocity:现代代理端,适合多子服群组网络")
	}
	if players > 0 {
		if players >= 50 {
			out = append(out, fmt.Sprintf("预计 %d 人在线:建议提高 -Xmx 内存并预生成世界(Chunky)", players))
		} else if players >= 10 {
			out = append(out, fmt.Sprintf("预计 %d 人在线:4-8GB 内存可满足,注意开启 view-distance 调优", players))
		}
	}
	return out
}

func recommendAddonsFor(loader string) []map[string]string {
	add := func(n, p string) map[string]string { return map[string]string{"name": n, "purpose": p} }
	switch strings.ToLower(loader) {
	case mods.LoaderFolia:
		return []map[string]string{
			add("Chunky", "世界预生成,减轻玩家跑图卡顿(Folia 专用版)"),
			add("LuckPerms", "权限管理"),
			add("MiniPlaceholders", "占位符扩展"),
		}
	case mods.LoaderVelocity:
		return []map[string]string{
			add("LuckPerms", "跨子服权限管理"),
			add("VelocityPowerCmd", "代理端命令扩展"),
			add("Geyser", "让基岩版客户端接入 Java 服"),
		}
	case mods.LoaderFabric, mods.LoaderQuilt, mods.LoaderForge, mods.LoaderNeoForge:
		return []map[string]string{
			add("Lithium/Sodium 系性能模组", "服务端/客户端性能优化"),
			add("JEI/REI", "物品配方查询"),
			add("FTB Chunks", "区块认领与加载"),
			add("Spark", "性能诊断"),
		}
	default:
		return []map[string]string{
			add("EssentialsX", "基础指令/经济/传送等必备插件"),
			add("LuckPerms", "权限组管理"),
			add("WorldEdit", "地图编辑"),
			add("Chunky", "世界预生成"),
			add("Spark", "性能诊断"),
			add("ViaVersion", "允许更高版本客户端进入"),
		}
	}
}

// minJavaMajor 返回该 MC 版本所需的 Java 大版本(与 Windows 版判定一致)。
func minJavaMajor(mc string) int {
	switch {
	case mc == "":
		return 21
	case strings.HasPrefix(mc, "1.7"), strings.HasPrefix(mc, "1.8"),
		strings.HasPrefix(mc, "1.9"), strings.HasPrefix(mc, "1.10"),
		strings.HasPrefix(mc, "1.11"), strings.HasPrefix(mc, "1.12"),
		strings.HasPrefix(mc, "1.13"), strings.HasPrefix(mc, "1.14"),
		strings.HasPrefix(mc, "1.15"), strings.HasPrefix(mc, "1.16"):
		return 8
	case strings.HasPrefix(mc, "1.17"):
		return 16
	case strings.HasPrefix(mc, "1.18"), strings.HasPrefix(mc, "1.19"),
		strings.HasPrefix(mc, "1.20.0"), strings.HasPrefix(mc, "1.20.1"),
		strings.HasPrefix(mc, "1.20.2"), strings.HasPrefix(mc, "1.20.3"),
		strings.HasPrefix(mc, "1.20.4"):
		return 17
	default:
		return 21
	}
}

// checkUpdate 委托给 updater 包(GitHub Releases 版本比较)。
func checkUpdate(ctx context.Context) map[string]any {
	return updaterMap(updater.Check(ctx))
}

func updaterMap(r updater.Result) map[string]any {
	out := map[string]any{
		"ok": r.OK, "current": r.Current, "latest": r.Latest,
		"has_update": r.HasUpdate, "repo": r.Repo,
	}
	if r.ReleaseURL != "" {
		out["release_url"] = r.ReleaseURL
	}
	if len(r.Assets) > 0 {
		assets := make([]map[string]string, 0, len(r.Assets))
		for _, a := range r.Assets {
			assets = append(assets, map[string]string{"name": a.Name, "url": a.URL})
		}
		out["assets"] = assets
	}
	if r.Error != "" {
		out["error"] = r.Error
	}
	return out
}
