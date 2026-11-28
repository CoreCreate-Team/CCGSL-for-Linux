// Package snapshotfile reads bounded configuration snapshots and publishes complete files.
package snapshotfile

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

var errUnstable = errors.New("文件在读取过程中发生变化")

func read(path string, limit int64) ([]byte, os.FileInfo, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > limit {
		return nil, nil, errors.New("配置必须是大小受限的普通文件")
	}
	file, err := openRegularCandidate(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, nil, errUnstable
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, nil, err
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() ||
		!before.ModTime().Equal(after.ModTime()) || int64(len(data)) != after.Size() || int64(len(data)) > limit {
		return nil, nil, errUnstable
	}
	return data, after, nil
}

// Read returns matching snapshots of a regular file. A known partial read
// never becomes the caller's new configuration.
func Read(path string, limit int64) ([]byte, error) {
	for i := 0; i < 4; i++ {
		first, a, err := read(path, limit)
		if err != nil && !errors.Is(err, errUnstable) {
			return nil, err
		}
		if err == nil {
			second, b, err := read(path, limit)
			if err == nil && os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && bytes.Equal(first, second) {
				return second, nil
			}
		}
		if i < 3 {
			time.Sleep(15 * time.Millisecond)
		}
	}
	return nil, errUnstable
}

// Write publishes a synchronized sibling file atomically. Readers see the old
// or new bytes, including while the program saves several records in a row.
func Write(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ccgsl-snapshot-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	defer f.Close()
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
