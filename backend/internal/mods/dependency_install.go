package mods

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func installModFiles(ctx context.Context, dir string, files []modArtifact, installRoot bool, progress func(string, int64, int64), beginCommit func() bool) ([]string, error) {
	if len(files) == 0 {
		return nil, ctx.Err()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(dir, ".ccgsl-install-")
	if err != nil {
		return nil, err
	}
	stagedDir := filepath.Join(stage, resDirMods)
	defer func() {
		for _, file := range files {
			_ = os.Remove(filepath.Join(stagedDir, file.name))
		}
		_ = os.Remove(stagedDir)
		_ = os.Remove(stage)
	}()

	seen := make(map[string]bool)
	for i, file := range files {
		if seen[file.name] {
			return nil, fmt.Errorf("不同模组使用同一个文件名 %s，无法安装", file.name)
		}
		seen[file.name] = true
		if err := checkModDestination(dir, file.name, installRoot && i == len(files)-1); err != nil {
			return nil, err
		}
	}
	for _, file := range files {
		update := func(received, total int64) {
			if progress != nil {
				progress(file.name, received, total)
			}
		}
		update(0, -1)
		stagedPath, err := InstallTo(ctx, stage, resDirMods, file.url, file.name, update)
		if err != nil {
			return nil, fmt.Errorf("下载 %s: %w", file.name, err)
		}
		if file.sha1 != "" {
			digest, err := sha1File(stagedPath)
			if err != nil {
				return nil, err
			}
			if digest != file.sha1 {
				return nil, fmt.Errorf("文件 %s 的 SHA-1 与发布平台记录不匹配", file.name)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if beginCommit != nil && !beginCommit() {
		return nil, context.Canceled
	}

	added := make([]string, 0, len(files))
	for i, file := range files {
		root := installRoot && i == len(files)-1
		src := filepath.Join(stagedDir, file.name)
		dest := filepath.Join(dir, file.name)
		err := checkModDestination(dir, file.name, root)
		if err == nil {
			if root {
				err = os.Rename(src, dest)
			} else {
				// Link creates the destination only if it does not already exist.
				err = os.Link(src, dest)
			}
		}
		if err != nil {
			for _, name := range added {
				removeLinkedMod(stagedDir, dir, name)
			}
			return nil, fmt.Errorf("安装 %s: %w", file.name, err)
		}
		if !root {
			added = append(added, file.name)
		}
	}
	return added, nil
}

func checkModDestination(dir, name string, root bool) error {
	if _, err := os.Lstat(filepath.Join(dir, name+lockSuffix)); err == nil {
		return fmt.Errorf("%s 已禁用，请先启用或移除该文件", name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	existing, err := os.Lstat(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !root || !existing.Mode().IsRegular() {
		return fmt.Errorf("%s 已存在，无法覆盖", name)
	}
	return nil
}

func removeLinkedMod(staged, dest, name string) {
	original, err := os.Lstat(filepath.Join(staged, name))
	if err != nil {
		return
	}
	path := filepath.Join(dest, name)
	if current, err := os.Lstat(path); err == nil && os.SameFile(original, current) {
		_ = os.Remove(path)
	}
}
