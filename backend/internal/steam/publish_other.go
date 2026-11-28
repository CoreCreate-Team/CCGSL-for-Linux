//go:build !linux || (!amd64 && !arm64)

package steam

import "os"

// Managed installers ship only on Linux amd64 and arm64. Other builds use
// this helper for isolated staging and publication tests.
func publishSteamDirectory(prepared, dest string) error {
	if _, err := os.Lstat(dest); err == nil {
		return &os.LinkError{Op: "rename", Old: prepared, New: dest, Err: os.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(prepared, dest)
}
