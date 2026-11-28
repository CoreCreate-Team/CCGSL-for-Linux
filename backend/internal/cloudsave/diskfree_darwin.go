//go:build darwin

package cloudsave

import "syscall"

// VolumeAvailableBytes 返回 path 所在卷的**当前可用字节数**(非特权用户可用,bavail)。
// 取不到(路径不存在/系统调用失败)⇒ ok=false;调用方按 fail-closed 处理。
func VolumeAvailableBytes(path string) (int64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), true
}
