//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly

package snapshotfile

import "os"

func openRegularCandidate(path string) (*os.File, error) {
	return os.Open(path)
}
