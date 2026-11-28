package cloudsave

import "strings"

// 恢复落点判定(桌面端 core/CCGSLRestoreFlow.cpp:1037-1094 的 planRestoreLanding)。
//
// 为什么必须是一个**纯函数**而不是"按路径字面落地":打包有两条路,同样一棵
// serverconfig 树写出**两种路径形状**(B1 §5.3 / §7「恢复落点」):
//
//	单卷(ConfigTreePrefixed):serverconfig/<源名>/CCGSLServerConfig.json
//	多卷(ConfigTreeBare)    :CCGSLServerConfig.json(只有末段)
//
// 桌面端原来按路径字面落地 ⇒ ① 多卷包的那份配置落进了**服务器目录**
// (SPEC 口径:用户服务器文件夹是 CCGSL 的零写入区);② 单卷包被套成
// serverconfig/<新名>/<源名>/…,而应用读的是 serverconfig/<新名>/CCGSLServerConfig.json
// ⇒ 两条都让"第 1 层自动补齐"没有落盘,而可见记录照旧写"已补齐"——文案与落盘打架。
// 这就是 B1 §5.3 点名的那条真实缺陷;Go 端口必须同判定。

// PerServerConfigFileName 是每服务器配置本体的文件名。
//
// 单一来源:打包侧的末段判定、恢复侧的三层合并判定、以及 internal/server 的
// perServerConfigPath 都读同一份口径(桌面端 kPerServerConfigName)。
const PerServerConfigFileName = "CCGSLServerConfig.json"

// PerServerConfigBoundaryFileName 是桌面端 CCGSLAiTaskStore / 调度器那两个**内置排除**
// 文件的末段名(B1 §2.4 规则 11/12)。恢复侧用它做一次防御性拒绝:这两个文件是**本机
// 运行期状态**,即使包里有也不落地(打包侧本来就排除它们)。
const (
	PerServerAiTasksFileName       = "ai_tasks.json"
	PerServerSchedulerFileName     = "scheduler_config.json"
	ServerConfigTreesPrefixInZips  = "serverconfig/"
	restoreLandingServerConfigRoot = "serverconfig"
)

// RestoreArea 是解压产物的一条相对路径**该落到哪棵树**。
type RestoreArea int

const (
	// AreaServerDir ⇒ <serverDir>/<rel>。
	AreaServerDir RestoreArea = iota
	// AreaPerServerConfigDir ⇒ serverconfig/<目标名>/<rel>(**不是**服务器目录)。
	AreaPerServerConfigDir
)

func (a RestoreArea) String() string {
	if a == AreaPerServerConfigDir {
		return "serverconfig"
	}
	return "server"
}

// RestoreLandingPlan 是一条恢复落点判定结果。
type RestoreLandingPlan struct {
	Area RestoreArea
	// Rel 是所属 Area 内的相对路径(已归一:反斜杠→正斜杠、去前导/尾随分隔符、去 "./")。
	Rel string
	// PerServerConfigBody = 这一条正是"每服务器配置本体":
	// **绝不整份覆盖**,必须走三层合并(见 ConfigApplyPlan)。
	// 同目录下的其它文件(false)按原样落地。
	PerServerConfigBody bool
}

// NormalizeZipRelPath 归一一条**包内相对路径**(与桌面端 normalizeRel 同口径)。
//
// 注意:这里**不**做 ASCII 小写折叠(与 NormalizeRelPath 不同)——落点判定要保留
// 真实大小写去写盘;小写折叠只用于"判定是否被排除"那条路(= 集合语义)。
func NormalizeZipRelPath(raw string) string {
	p := strings.ReplaceAll(raw, `\`, "/")
	for strings.HasPrefix(p, "/") {
		p = p[1:]
	}
	for strings.HasPrefix(p, "./") {
		p = p[2:]
	}
	for strings.HasSuffix(p, "/") {
		p = p[:len(p)-1]
	}
	return p
}

// PlanRestoreLanding 判定一条解压产物相对路径的落点。
//
// rel 是**解压产物相对路径**(可带 serverconfig/ 前缀,也可以只有末段)。
// 判定只认路径形状、**不认盘上状态** ⇒ 可以在任何平台上跑红/绿。
func PlanRestoreLanding(rel string) RestoreLandingPlan {
	norm := NormalizeZipRelPath(rel)
	if slash := strings.Index(norm, "/"); slash < 0 {
		// 只有末段(多卷打包路径的形状)。只有"每服务器配置本体"这个名字走配置目录,
		// 其余顶层文件仍然落服务器目录(不许把包里的任意同名文件当配置)。
		if norm == PerServerConfigFileName {
			return RestoreLandingPlan{Area: AreaPerServerConfigDir, Rel: norm, PerServerConfigBody: true}
		}
		return RestoreLandingPlan{Area: AreaServerDir, Rel: norm}
	}
	if strings.HasPrefix(norm, ServerConfigTreesPrefixInZips) && len(norm) > len(ServerConfigTreesPrefixInZips) {
		rest := norm[len(ServerConfigTreesPrefixInZips):]
		if !strings.Contains(rest, "/") {
			// serverconfig/<X>:两种形状共用这一条路径形状 ——
			//   X == 每服务器配置本体名 ⇒ 多卷打包路径的形状(只有末段);
			//   否则 X 就是**源服务器名那一段** ⇒ 它映射到配置目录**根**(rel 空),
			//   整段换掉。
			if rest == PerServerConfigFileName {
				return RestoreLandingPlan{Area: AreaPerServerConfigDir, Rel: rest, PerServerConfigBody: true}
			}
			return RestoreLandingPlan{Area: AreaPerServerConfigDir}
		}
		// serverconfig/<源名>/<余下...>:源名这一段整段换掉,余下的子目录结构保留。
		afterSrc := rest[strings.Index(rest, "/")+1:]
		return RestoreLandingPlan{
			Area:                AreaPerServerConfigDir,
			Rel:                 afterSrc,
			PerServerConfigBody: afterSrc == PerServerConfigFileName,
		}
	}
	return RestoreLandingPlan{Area: AreaServerDir, Rel: norm}
}

// RestoreLandingTarget 把落点判定折成**绝对目标路径**。
//
// serverDir / configDir 由调用方给出(数据面不猜面板的目录布局;桌面端用
// CCGSLServerManager::serverDir(name) 与 serverConfigFilePath(name,""))。
func RestoreLandingTarget(plan RestoreLandingPlan, serverDir, perServerConfigDir string) string {
	if plan.Area == AreaPerServerConfigDir {
		if plan.Rel == "" {
			return perServerConfigDir
		}
		return joinSlash(perServerConfigDir, plan.Rel)
	}
	if plan.Rel == "" {
		return serverDir
	}
	return joinSlash(serverDir, plan.Rel)
}

// joinSlash 用 '/' 拼绝对路径的最后一段(结果交给 filepath.FromSlash 使用侧归一)。
func joinSlash(dir, rel string) string {
	return strings.TrimRight(dir, `/\`) + "/" + rel
}

// IsRestoreFileRejected 是恢复侧的**防御性拒绝**:这几类条目即使出现在包里也不落地。
//
//   - 每服配置目录里的 ai_tasks.json / scheduler_config.json:本机运行期状态
//     (打包侧本来就内置排除,B1 §2.4 规则 11/12);
//   - 包内清单自身(CCGSLBackupManifest.json 是 zip 根级保留条目,不是负载)。
func IsRestoreFileRejected(plan RestoreLandingPlan, rel string) (bool, string) {
	norm := NormalizeZipRelPath(rel)
	if norm == ManifestEntryName {
		return true, "包内清单(zip 根级保留条目)不是负载,不落地"
	}
	if plan.Area == AreaPerServerConfigDir {
		seg := plan.Rel
		if i := strings.LastIndex(seg, "/"); i >= 0 {
			seg = seg[i+1:]
		}
		switch strings.ToLower(seg) {
		case PerServerAiTasksFileName:
			return true, "每服配置目录里的 ai_tasks.json 是本机运行期状态,不落地"
		case PerServerSchedulerFileName:
			return true, "每服配置目录里的 scheduler_config.json 是本机运行期状态,不落地"
		}
	}
	return false, ""
}
