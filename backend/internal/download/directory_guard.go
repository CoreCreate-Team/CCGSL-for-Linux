package download

// SetDirectoryGuard connects shared file operations with the application's
// exclusive restore reservation. Configure before serving requests; replacing
// it never changes the release callback of an already running worker.
func (m *Manager) SetDirectoryGuard(guard func(server, dir string) (func(), error)) {
	m.mu.Lock()
	m.directoryGuard = guard
	m.mu.Unlock()
}

func (m *Manager) acquireDirectory(server, dir string) (func(), error) {
	m.mu.Lock()
	guard := m.directoryGuard
	m.mu.Unlock()
	if guard == nil {
		return func() {}, nil
	}
	release, err := guard(server, dir)
	if err != nil {
		return nil, err
	}
	if release == nil {
		release = func() {}
	}
	return release, nil
}
