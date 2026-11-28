package api

import (
	"errors"
	"os"
	"syscall"
)

type csCloudDirectoryID struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

func cloudDirectoryID(dir string) (csCloudDirectoryID, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return csCloudDirectoryID{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || st.Ino == 0 {
		return csCloudDirectoryID{}, errors.New("服务器目录身份无效")
	}
	return csCloudDirectoryID{Device: uint64(st.Dev), Inode: st.Ino}, nil
}
