// Package version 保存版本信息(单一来源):健康检查、关于页、更新检查共用。
package version

const Name = "CCGSL-Linux"

// Version 是当前版本号(发行版更新时递增)。
const Version = "1.5.5"

// ---- 更新源(内置发行版仓库) ----
//
// 更新源**写死在代码里**,不读配置、界面上也改不了:检查更新与下载发行包一律走下面这两个
// 常量;"换源"只可能是改代码 + 发版。
//
// 历史配置键 Other.updateBase / Other.updateRepo / Other.updateToken(与桌面版同名)仍**保留在
// 配置文件里不动**(不读、不改、不删):它们是用户数据,且桌面版与 Linux 版共用同一份配置结构。
//
// 更新检查的两条通道(GitHub Releases API / 仓库内 raw 清单)都在 updater 包里:两条都可用时取版本号
// 较新的那条,版本号相同时清单优先(它带附件 sha256),只有一条可用就用那一条(见 updater.Check)。
// updater 按平台过滤附件:只有发行版带 ccgsl-linux-<版本>.tar.gz
// (或 ccgsl-linux)才算检出更新。
const (
	// DefaultUpdateBase 是 Linux 版内置更新源站点。
	DefaultUpdateBase = "https://gitee.com"
	// DefaultUpdateRepo 是 Linux 版 Gitee 更新仓库(owner/name)。
	DefaultUpdateRepo = "shanghai-xinchuang-and-network/ccgsl-for-linux"

	// LegacyDesktopRepo 记录 Windows 的旧发行仓库。Linux 更新不使用它。
	LegacyDesktopRepo = "shanghai-xinchuang-and-network/ccgsl"

	// UpdateBaseKey / UpdateRepoKey / UpdateTokenKey 是历史配置键名(组 Other,与桌面版同名):
	// Linux 版不再读取它们,保留常量只为让配置文件里的旧值有据可查。
	UpdateBaseKey  = "updateBase"
	UpdateRepoKey  = "updateRepo"
	UpdateTokenKey = "updateToken"
)
