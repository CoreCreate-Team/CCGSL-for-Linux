package backup

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// ZIP's standard comment records type without taking any user filename or
// adding a file to the restored server. Older readers simply ignore it.
const archiveMetadataNamespace = "CCGSL_BACKUP_V"
const archiveMetadataV1 = archiveMetadataNamespace + "1\n"

type archiveMetadata struct {
	Kind      string `json:"kind"`
	LevelName string `json:"level_name,omitempty"`
}

func setArchiveMetadata(w *zip.Writer, kind, level string) error {
	meta := archiveMetadata{Kind: kind}
	if kind == "saves" {
		var err error
		meta.LevelName, err = canonicalWorldLevel(level)
		if err != nil {
			return err
		}
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return w.SetComment(archiveMetadataV1 + string(b))
}

func canonicalWorldLevel(level string) (string, error) {
	if level == "" || strings.ContainsAny(level, "\\\x00") {
		return "", fmt.Errorf("level-name不是安全的相对目录")
	}
	for _, part := range strings.Split(level, "/") {
		if part == ".." {
			return "", fmt.Errorf("level-name不能包含上级目录")
		}
	}
	level = filepath.Clean(filepath.FromSlash(level))
	if level == "." || !filepath.IsLocal(level) || strings.Contains(strings.Split(filepath.ToSlash(level), "/")[0], ":") {
		return "", fmt.Errorf("level-name不是安全的相对目录")
	}
	return level, nil
}

func archiveIsSaves(comment, name, target string) (bool, error) {
	if !strings.HasPrefix(comment, archiveMetadataNamespace) {
		// Legacy archives have no independent type metadata. Keep the narrow
		// convention and strict world-member validation; ambiguous old full names
		// must be inspected/renamed by the owner rather than guessed as full.
		return savesBackupName.MatchString(strings.ToLower(filepath.Base(name))), nil
	}
	if !strings.HasPrefix(comment, archiveMetadataV1) {
		return false, fmt.Errorf("不支持的备份类型元数据版本")
	}
	var meta archiveMetadata
	d := json.NewDecoder(strings.NewReader(strings.TrimPrefix(comment, archiveMetadataV1)))
	d.DisallowUnknownFields()
	if err := d.Decode(&meta); err != nil {
		return false, fmt.Errorf("备份类型元数据无效: %w", err)
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		return false, fmt.Errorf("备份类型元数据包含多余内容")
	}
	switch meta.Kind {
	case "full":
		if meta.LevelName != "" {
			return false, fmt.Errorf("完整备份不能声明存档目录")
		}
		return false, nil
	case "saves":
		archived, err := canonicalWorldLevel(meta.LevelName)
		if err != nil {
			return false, err
		}
		current, err := canonicalWorldLevel(LevelName(target))
		if err != nil {
			return false, err
		}
		if archived != current {
			return false, fmt.Errorf("备份的世界目录与当前level-name不同，请核对目标配置后再恢复")
		}
		return true, nil
	default:
		return false, fmt.Errorf("备份类型元数据无效")
	}
}
