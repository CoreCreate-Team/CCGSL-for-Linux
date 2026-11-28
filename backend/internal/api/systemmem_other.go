//go:build !linux && !darwin

package api

// 其他平台(Windows/FreeBSD 等)的兜底实现:只保证能编译、不崩,内存显示为 0.0 GB;
// 若将来要在别的系统上跑,按同一组函数名补实现即可。
func systemMemoryKB() (totalKB, freeKB uint64) { return 0, 0 }

func kernelRelease() string { return "unknown" }
