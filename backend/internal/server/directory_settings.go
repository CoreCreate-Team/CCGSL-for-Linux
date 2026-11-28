package server

import (
	"errors"
	"sync"
)

// AcquireStoppedDirectoryForSettings permits the lease owner to update only
// this server while excluding ordinary file operations and startup.
func (m *Manager) AcquireStoppedDirectoryForSettings(name, operation string) (string, func(SettingsPatch) error, func(), error) {
	dir, release, err := m.AcquireStoppedDirectory(name, operation)
	if err != nil {
		return "", nil, nil, err
	}
	var mu sync.Mutex
	released := false
	return dir, func(patch SettingsPatch) error {
			mu.Lock()
			defer mu.Unlock()
			if released {
				return errors.New("服务器目录操作已结束")
			}
			return m.updateSettings(name, patch)
		}, func() {
			mu.Lock()
			defer mu.Unlock()
			if !released {
				released = true
				release()
			}
		}, nil
}
