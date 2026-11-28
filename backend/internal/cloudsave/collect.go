package cloudsave

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Tree 是条目来自哪棵树(与桌面端包内清单的 tree 字段同字面值:
// core/CCGSLBackupManifest.h:63-64)。
type Tree string

const (
	// TreeServer = <data>/Servers/<name>/ 这棵树(注意大写 S)。
	TreeServer Tree = "server"
	// TreeServerConfig = <data>/serverconfig/<name>/ 这棵兄弟树。默认包含、不受任何开关约束。
	TreeServerConfig Tree = "serverconfig"
)

// Entry 是一条**已通过判定**的备份条目。仅用于抵达显式包含项的目录不会生成条目。
type Entry struct {
	// Path 是包内路径(相对路径、正斜杠)。server 树 = 相对服务器目录;
	// serverconfig 树按 ConfigTreeMode 带/不带 `serverconfig/<name>/` 前缀。
	Path string
	// AbsPath 是磁盘上的绝对路径(打包时读它)。
	AbsPath string
	// Size 是**磁盘上的**字节数(目录为 0)。包内真实大小可能因凭据剥离/白名单投影而不同,
	// 那份大小由 staging 阶段的 StagedSize 给出。
	Size  int64
	Tree  Tree
	IsDir bool
}

// ConfigTreeMode 决定 serverconfig 树的第二条树在包内是否带 `serverconfig/<name>/` 前缀。
// 桌面端两条打包路径**形状不同**(B1 §5.3):
//
//   - ConfigTreePrefixed:单卷路径 core/CCGSLCloudBackup.cpp:713-731 —— 前缀在 rel 里 ⇒
//     包内 `serverconfig/<源名>/CCGSLServerConfig.json`;
//   - ConfigTreeBare:多卷路径 core/CCGSLCloudParts.cpp:617-628 + packBackupPart
//     (`payloadDir + "/" + f.rel`)⇒ 包内只有末段 `CCGSLServerConfig.json`。
//
// 恢复侧靠清单的 tree 字段判定落点(planRestoreLanding),不靠路径字面。
type ConfigTreeMode int

const (
	// ConfigTreePrefixed = 带前缀(单卷语义,默认)。
	ConfigTreePrefixed ConfigTreeMode = iota
	// ConfigTreeBare = 不带前缀(多卷语义)。
	ConfigTreeBare
)

// CollectStats 是收集结果。Entries 是**已经过判定**的条目(文件 + 目录),
// 顺序 = 遍历顺序(同层按文件名排序)。
type CollectStats struct {
	Entries   []Entry
	Excluded  int64
	Files     int64
	Bytes     int64 // 文件字节数之和(等于 manifest 的 entries_bytes,除非有改写)
	Largest   int64
	NodeCount int

	// Degraded 是"降级"信号(超上限 / 有目录读不动):打包照做,但 UI 必须挂徽标。
	Degraded        bool
	DegradedReasons []string
	// Truncated = 因为上限而**没有收完**(调用方要据此决定是否继续,绝不静默)。
	Truncated bool

	// Redacted 是被剥离凭据的条目数(收集阶段只统计;改写发生在 staging)。
	Redacted int64
	// RedactNotes 是剥离明细(人话,**不含凭据原文**;由 staging 阶段回填)。
	RedactNotes []string

	// EffectiveSelection 是**本次真正生效**的选择(含 level-name 缺口补判),
	// 包内清单的 selection 段就写它。
	EffectiveSelection Selection
	// LevelName 是本次读到的世界名(读不到 = "world")。
	LevelName string
}

// CollectOptions 是收集输入。
type CollectOptions struct {
	// ServerName 是服务器名(给清单与 staging 用;收集本身不依赖它)。
	ServerName string
	// ServerDir 是服务器目录;<data>/Servers/<name>。不存在 ⇒ 硬失败。
	ServerDir string
	// ServerConfigDir 是每服务器配置目录;<data>/serverconfig/<name>。
	// 不存在 ⇒ **静默跳过**(桌面端 `if (isDirectory(cfgRel))`)。
	ServerConfigDir string
	// Selection 是用户选择(未补 level-name 缺口的那一份)。
	Selection Selection
	// BypassFilter=true 时不做任何判定(全部收下;桌面端 bypassFilter)。
	BypassFilter bool
	// Limits 是扫描上限(零值 = 契约默认值)。
	Limits Limits
	// ConfigTreeMode 见 ConfigTreeMode(零值 = ConfigTreePrefixed)。
	ConfigTreeMode ConfigTreeMode
	// LevelNameOverride 非空时直接用它(自测注入用);空 = 读 server.properties。
	LevelNameOverride string
}

// ErrServerDirNotFound 是服务器目录不存在时的原因串模板(桌面端逐字:
// core/CCGSLCloudParts.cpp:507 `"server dir not found: " + serverDir`)。
const ErrServerDirNotFound = "server dir not found: "

// ErrCollectFailed / ErrCollectFailedServerConfig 是收集失败的两条原因串
// (桌面端 core/CCGSLCloudParts.cpp:614、:625)。
const (
	ErrCollectFailed             = "collect failed"
	ErrCollectFailedServerConfig = "collect failed (serverconfig)"
)

// Collect 按选择引擎收集两棵树。返回的错误文案与桌面端逐字一致
// (server dir not found: <dir> / collect failed / collect failed (serverconfig))。
func Collect(opts CollectOptions) (*CollectStats, error) {
	if opts.ServerDir == "" {
		return nil, errors.New(ErrServerDirNotFound)
	}
	st, err := os.Stat(opts.ServerDir)
	if err != nil || !st.IsDir() {
		return nil, errors.New(ErrServerDirNotFound + opts.ServerDir)
	}

	archivePrefix := ""
	if opts.ConfigTreeMode == ConfigTreePrefixed && opts.ServerName != "" {
		archivePrefix = "serverconfig/" + opts.ServerName
	}
	limits := opts.Limits.withDefaults()
	level := opts.LevelNameOverride
	if level == "" {
		level = ReadLevelName(opts.ServerDir)
	}
	if level == "" {
		level = DefaultLevelName
	}
	sel := WorldNameGap(opts.Selection, level)

	stats := &CollectStats{
		EffectiveSelection: sel,
		LevelName:          level,
	}
	w := &walker{opts: opts, limits: limits, sel: sel, stats: stats}

	// 第一棵树:服务器目录。rel 相对服务器目录 ⇒ 前缀空。
	if err := w.walk(opts.ServerDir, "", "", "", TreeServer, 1); err != nil {
		if stats.Degraded {
			// 读不动但已收到的条目仍然保留并说出原因(桌面端 server-dir-unreadable 语义)。
			return stats, nil
		}
		return nil, errors.New(ErrCollectFailed)
	}

	// 第二棵树:serverconfig/<name>/(兄弟目录)。不存在 ⇒ 静默跳过。
	//
	// 两个前缀必须分开(桌面端两条打包路径在这里**形状不同**,见 B1 §5.3):
	//   - decidePrefix **恒**是 `serverconfig/<name>`:内置排除 11/12 条要求"恰好三段"
	//     (core/CCGSLBackupFilter.cpp:282-295),单卷路径的 collectDir 正是带着
	//     `serverconfig/<name>` 前缀调 decideEntry 的(core/CCGSLCloudBackup.cpp:727-730);
	//   - archivePrefix 按 ConfigTreeMode:带前缀(单卷)或只有末段(多卷)。
	//
	// ⚠ 已知的桌面端不一致(本仓**按规则表的口径**统一,见交付说明):多卷路径
	//   把整棵 serverconfig 树用 rel="" 走一遍(core/CCGSLCloudParts.cpp:617-628),
	//   于是 ai_tasks.json / scheduler_config.json 的 childRel 只有末段 ⇒ 命中不了
	//   "恰好三段"的规则 11/12 ⇒ **多卷路径实际不会排除这两个文件**。
	//   本仓两种模式都排除(规则表说要排除、B1 §2.1 也这么写)。
	if opts.ServerConfigDir != "" {
		if cst, cerr := os.Stat(opts.ServerConfigDir); cerr == nil && cst.IsDir() {
			decidePrefix := archivePrefix
			if opts.ServerName != "" {
				decidePrefix = "serverconfig/" + opts.ServerName
			}
			if err := w.walk(opts.ServerConfigDir, "", decidePrefix, archivePrefix, TreeServerConfig, 1); err != nil {
				if !stats.Degraded {
					return nil, errors.New(ErrCollectFailedServerConfig)
				}
			}
		}
	}
	return stats, nil
}

type walker struct {
	opts   CollectOptions
	limits Limits
	sel    Selection
	stats  *CollectStats
}

// walk 递归收集一个目录。
//
//	rel           = 相对该树根的相对路径(正斜杠)
//	decidePrefix  = 判定用的前缀(**恒**为 `serverconfig/<name>`;server 树为空)
//	archivePrefix = 包内路径的前缀(按 ConfigTreeMode;server 树为空)
func (w *walker) walk(dir, rel, decidePrefix, archivePrefix string, tree Tree, depth int) error {
	if depth > w.limits.MaxDepth {
		w.markDegraded("超过最大深度 " + itoa(int64(w.limits.MaxDepth)) + ": " + rel + "(更深的条目未列出)")
		return nil
	}
	if w.stats.NodeCount >= w.limits.MaxNodes {
		w.stats.Truncated = true
		w.markDegraded("扫描上限 " + itoa(int64(w.limits.MaxNodes)) + " 条已到:后面的条目未列出")
		return nil
	}
	children, err := os.ReadDir(dir)
	if err != nil {
		// 目录读不动:保留已收到的条目并说出原因(绝不静默)。
		w.markDegraded(BadgeServerDirUnreadable + ": " + dir + "(" + err.Error() + ")")
		return err
	}
	// 同层按文件名的宽字符序排序后遍历(桌面端 collectDir / planBackupParts 的
	// `filename().wstring()` 比较)。Go 的 os.ReadDir 已按文件名排序,
	// 这里显式再排一次,保证与"顺序稳定 = 确定性"这条契约绑在一起。
	sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })

	if len(children) > w.limits.MaxEntriesPerDir {
		w.markDegraded(DegradedNote + "(目录 " + rel + " 有 " + itoa(int64(len(children))) + " 项)")
	}

	for _, child := range children {
		if w.stats.NodeCount >= w.limits.MaxNodes {
			w.stats.Truncated = true
			w.markDegraded("扫描上限 " + itoa(int64(w.limits.MaxNodes)) + " 条已到:后面的条目未列出")
			return nil
		}
		name := child.Name()
		if name == "" {
			continue
		}
		// **不跟随**符号链接/junction:避免自指/越界(桌面端 collectEntry:
		// `if (entry.is_symlink()) continue;`)。
		if child.Type()&os.ModeSymlink != 0 {
			continue
		}
		childRel := name
		if rel != "" {
			childRel = rel + "/" + name
		}
		isDir := child.IsDir()
		if !isDir && !child.Type().IsRegular() {
			continue // 设备/套接字/FIFO 不是可备份的条目
		}
		decidePath := childRel
		if decidePrefix != "" {
			decidePath = decidePrefix + "/" + childRel
		}
		include := true
		if !w.opts.BypassFilter {
			selection := w.sel
			if tree == TreeServerConfig && selection.UploadMode == UploadSmart {
				selection = ContractDefaultSelection()
			}
			if d := DecideEntry(decidePath, isDir, selection); !d.Include {
				w.stats.Excluded++
				if !d.traverseOnly {
					continue
				}
				include = false
			}
		}
		abs := filepath.Join(dir, name)
		archivePath := childRel
		if archivePrefix != "" {
			archivePath = archivePrefix + "/" + childRel
		}
		if IsCloudInitEntry(archivePath) {
			w.stats.Excluded++
			continue
		}
		w.stats.NodeCount++
		if isDir {
			if include {
				w.stats.Entries = append(w.stats.Entries, Entry{
					Path: archivePath, AbsPath: abs, Tree: tree, IsDir: true,
				})
			}
			if err := w.walk(abs, childRel, decidePrefix, archivePrefix, tree, depth+1); err != nil {
				if w.stats.Degraded {
					continue // 已说出原因,继续其它兄弟
				}
				return err
			}
			continue
		}
		var size int64
		if info, ierr := child.Info(); ierr == nil {
			size = info.Size()
		}
		w.stats.Entries = append(w.stats.Entries, Entry{
			Path: archivePath, AbsPath: abs, Size: size, Tree: tree,
		})
		w.stats.Files++
		w.stats.Bytes += size
		if size > w.stats.Largest {
			w.stats.Largest = size
		}
		if IsCredentialBearingFile(childRel) {
			w.stats.Redacted++
		}
	}
	return nil
}

func (w *walker) markDegraded(reason string) {
	w.stats.Degraded = true
	w.stats.DegradedReasons = appendReason(w.stats.DegradedReasons, reason)
}

// FileEntries 返回条目里的文件(目录条目对判定有意义,但打包/规划只算文件)。
func FileEntries(entries []Entry) []Entry {
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir {
			out = append(out, e)
		}
	}
	return out
}

// SortedEntries 按 (Path, Tree) 稳定排序 —— 与包内清单的 entries 排序同一把尺子。
func SortedEntries(entries []Entry) []Entry {
	out := append([]Entry(nil), entries...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return string(out[i].Tree) < string(out[j].Tree)
	})
	return out
}

// IsCredentialBearingFile 判定该条目是否"可能承载凭据"(按**末段名**,ASCII 小写精确匹配)。
// 收集期用它决定"必须走复制 + 剥离"而不是硬链接(改写硬链接会连带改掉用户的原始文件)。
func IsCredentialBearingFile(relativePath string) bool {
	base := asciiLower(lastSegment(relativePath))
	for _, k := range sensitiveKeys {
		if base == k.fileBase {
			return true
		}
	}
	return false
}

func lastSegment(path string) string {
	path = strings.ReplaceAll(path, `\`, "/")
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[i+1:]
	}
	return path
}
