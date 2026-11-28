package cloudsave

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// staging 布局(桌面端 core/CCGSLCloudParts.cpp:313-341 与 :760-905):
//
//	<temp>/stage_<sanitized-serverName≤40>_<pid>_p<3 位序号>/
//	    owner.json          ← 清理器靠它判存活(**留在 staging 根**)
//	    payload/            ← **被 zip 的子树**
//
// 为什么被 zip 的必须是**子目录 payload**:owner.json 里带 pid 与 createdAtMs(墙钟),
// 进了包就毁掉"同一输入两次打包逐字节相同" —— 这是桌面端第 12 次构建的真机缺陷根因
// (实测同一份内容两次打包 700815 vs 700816 字节,后果是续传时服务端 400 size_mismatch,
//
//	以及"秒传/去重"的前提不成立)。
const (
	// CloudBackupTempRel 是临时目录相对数据根的位置。
	CloudBackupTempRel = "CCGSL/CloudBackupTemp"
	// StageDirPrefix 是 staging 目录名前缀。
	StageDirPrefix = "stage_"
	// PayloadDirName 是被 zip 的子目录名。
	PayloadDirName = "payload"
	// OwnerMarkerName 是存活标记文件名(**绝不进包**)。
	OwnerMarkerName = "owner.json"
	// PartZipPrefix 是分卷 zip 的文件名前缀。
	PartZipPrefix = "part_"
)

// StageLayout 是一个分卷的 staging 布局。
type StageLayout struct {
	Root      string // stage_<name>_<pid>_p<NNN>
	Payload   string // Root/payload(被 zip 的子树)
	OwnerPath string // Root/owner.json(不进包)
}

// SanitizeForPath 把任意名字变成可安全进路径的名字:只留 [A-Za-z0-9_-],
// 其余一律换成 '_',最多 max 个字符;全被换掉则返回空串(调用方给兜底名)。
func SanitizeForPath(name string, max int) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '-'
		if ok {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= max {
			break
		}
	}
	return b.String()
}

// StageServerName 是 staging 目录里用的服务器名(桌面端 cloudPartStageServerName/
// cloudPartStageDir 的 sanitize:≤40 字符、非白名单字符 → '_';空 ⇒ "srv")。
func StageServerName(serverName string) string {
	safe := SanitizeForPath(serverName, 40)
	if safe == "" {
		safe = "srv"
	}
	return safe
}

// NewStageLayout 计算一卷的 staging 路径。tempRoot 通常是 <data>/CCGSL/CloudBackupTemp。
func NewStageLayout(tempRoot, serverName string, partIndex, pid int) StageLayout {
	root := filepath.Join(tempRoot, fmt.Sprintf("%s%s_%d_p%03d",
		StageDirPrefix, StageServerName(serverName), pid, partIndex))
	return StageLayout{
		Root:      root,
		Payload:   filepath.Join(root, PayloadDirName),
		OwnerPath: filepath.Join(root, OwnerMarkerName),
	}
}

// CloudBackupTempDir 是数据根下的临时目录(绝对路径)。
func CloudBackupTempDir(dataDir string) string {
	return filepath.Join(dataDir, filepath.FromSlash(CloudBackupTempRel))
}

// OwnerMarker 是 owner.json 的形状(桌面端 cloudWriteOwnerMarker,
// core/CCGSLCloudParts.cpp:83-111)。键名逐字相同。
//
// Linux 侧的存活判定:pid 存活用 /proc/<pid>(或 pidfd),进程启动时刻用
// /proc/<pid>/stat 的第 22 字段(替代 Win32 的进程启动时刻 + 2s 容差)。
type OwnerMarker struct {
	PID                int   `json:"pid"`
	ProcessStartTimeMs int64 `json:"processStartTimeMs"`
	CreatedAtMs        int64 `json:"createdAtMs"`
}

// OwnerMarkerJSON 生成 owner.json 的内容(2 空格缩进;与桌面端 j.dump(2) 同形)。
func OwnerMarkerJSON(pid int, processStartMs, createdAtMs int64) []byte {
	b, err := json.MarshalIndent(OwnerMarker{
		PID:                pid,
		ProcessStartTimeMs: processStartMs,
		CreatedAtMs:        createdAtMs,
	}, "", "  ")
	if err != nil {
		return []byte("{}")
	}
	return b
}

// WriteOwnerMarker 把存活标记写到 staging **根**(不是 payload 里)。
func WriteOwnerMarker(layout StageLayout, pid int, processStartMs, createdAtMs int64) error {
	if layout.Root == "" {
		return fmt.Errorf("staging root empty")
	}
	if err := os.MkdirAll(layout.Root, 0o755); err != nil {
		return err
	}
	return os.WriteFile(layout.OwnerPath, OwnerMarkerJSON(pid, processStartMs, createdAtMs), 0o644)
}

// ReadOwnerMarker 读回存活标记(崩溃残留清理用;判定策略见 OwnerMarker 注释)。
func ReadOwnerMarker(root string) (OwnerMarker, error) {
	var m OwnerMarker
	b, err := os.ReadFile(filepath.Join(root, OwnerMarkerName))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	return m, nil
}

// NowMs 是分卷 zip 文件名用的 epoch 毫秒(墙钟**只**进文件名,绝不进包内字节 ——
// 包内清单没有时间字段,条目头是固定 DOS 时间)。
func NowMs() int64 { return time.Now().UnixMilli() }
