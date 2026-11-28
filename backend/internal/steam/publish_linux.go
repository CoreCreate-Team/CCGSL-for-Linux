//go:build linux && (amd64 || arm64)

package steam

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// Publish a complete sibling tree in one Linux syscall without replacing even
// an existing empty directory. syscall omits the number on Linux amd64.
func publishSteamDirectory(prepared, dest string) error {
	const (
		renameat2AMD64  = 316
		renameat2ARM64  = 276
		atFDCWD         = -100
		renameNoReplace = 1
	)
	trap := uintptr(renameat2AMD64)
	if runtime.GOARCH == "arm64" {
		trap = renameat2ARM64
	}
	dir := int(atFDCWD)
	oldPath, err := syscall.BytePtrFromString(prepared)
	if err != nil {
		return err
	}
	newPath, err := syscall.BytePtrFromString(dest)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall6(trap, uintptr(dir), uintptr(unsafe.Pointer(oldPath)),
		uintptr(dir), uintptr(unsafe.Pointer(newPath)), renameNoReplace, 0)
	if errno != 0 {
		return &os.LinkError{Op: "renameat2", Old: prepared, New: dest, Err: errno}
	}
	return nil
}
