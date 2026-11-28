//go:build !linux && !darwin

package cloudsave

// VolumeAvailableBytes 在没有 statfs 可用实现的平台上返回 ok=false
// (预检因此 fail-closed:宁可拒绝,也不假装"磁盘够用")。
func VolumeAvailableBytes(path string) (int64, bool) {
	return 0, false
}
