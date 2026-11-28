package steam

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

// SetDirectInstallGuard reserves the stopped server exclusively while a verified
// direct release is prepared and published.
func (m *Manager) SetDirectInstallGuard(guard func(string, Game) (string, func(), error)) {
	m.mu.Lock()
	m.directInstallGuard = guard
	m.mu.Unlock()
}

func (m *Manager) acquireDeploymentDirectory(server, dir string, game Game) (string, func(), error) {
	if game.DirectInstall {
		m.mu.Lock()
		guard := m.directInstallGuard
		m.mu.Unlock()
		if guard != nil {
			return guard(server, game)
		}
	}
	release, err := m.acquireDirectory(server, dir)
	return dir, release, err
}
