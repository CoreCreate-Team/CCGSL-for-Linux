package cloudsave

import "strconv"

// 目录树 / 扫描的上限(桌面端 §7「目录树超上限」与「扫描上限 20 万条」;
// 值来自 B1 §7 与 core/CCGSLBackupTreeScan.h 的口径):
//
//	每目录最多 400 子项 / 最多 200000 节点 / 最大深度 24
//
// 超限时**降级(标注)而不是硬失败**:备份必须尽量做完,UI 用徽标把"这份清单不是全部"
// 说出来(与桌面端 degraded + 徽标同语义)。
const (
	// LimitEntriesPerDir 是每个目录最多列出的子项数。
	LimitEntriesPerDir = 400
	// LimitNodes 是一次扫描最多收下的节点数。
	LimitNodes = 200000
	// LimitDepth 是目录树的最大深度。
	LimitDepth = 24
)

// DegradedBadge 是降级徽标的短标签(桌面端「目录项太多」)。
const DegradedBadge = "目录项太多"

// DegradedNote 是降级徽标的 detail 原文(桌面端逐字):
// 「目录项太多:勾选树只列出前若干项(勾选按目录生效,未列出的项随父目录)」。
const DegradedNote = "目录项太多:勾选树只列出前若干项(勾选按目录生效,未列出的项随父目录)"

// BadgeServerDirUnreadable / BadgeServerDirMissing 是两条与"扫不动"有关的徽标
// (桌面端 §7 前两行;Linux 侧由 API 层投影给前端,本包只提供字面串以便两边不会漂)。
const (
	BadgeServerDirMissing    = "server-dir-missing"
	BadgeServerDirUnreadable = "server-dir-unreadable"
)

// Limits 是扫描上限。零值不是"无限制":零字段会被 DefaultLimits 的对应值补齐,
// 这样调用方只改一项时其余项仍是契约值。
type Limits struct {
	MaxEntriesPerDir int
	MaxNodes         int
	MaxDepth         int
}

// DefaultLimits 返回契约上限(400 / 200000 / 24)。
func DefaultLimits() Limits {
	return Limits{
		MaxEntriesPerDir: LimitEntriesPerDir,
		MaxNodes:         LimitNodes,
		MaxDepth:         LimitDepth,
	}
}

func (l Limits) withDefaults() Limits {
	if l.MaxEntriesPerDir <= 0 {
		l.MaxEntriesPerDir = LimitEntriesPerDir
	}
	if l.MaxNodes <= 0 {
		l.MaxNodes = LimitNodes
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = LimitDepth
	}
	return l
}

func appendReason(reasons []string, reason string) []string {
	for _, r := range reasons {
		if r == reason {
			return reasons
		}
	}
	return append(reasons, reason)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
