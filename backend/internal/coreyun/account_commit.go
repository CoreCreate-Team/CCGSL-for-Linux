package coreyun

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
)

// The API and AI credential provider can own different Service/Store instances
// for the same directory. Serialize only their short account-state commits;
// requests to the account service never hold this lock.
var accountStoreLocks sync.Map // canonical directory -> *sync.Mutex

var errAccountChanged = errors.New("通行证登录状态已改变,已忽略先前请求的响应")

func (s *Store) lockAccountState() func() {
	key, err := filepath.Abs(s.dir)
	if err != nil {
		key = filepath.Clean(s.dir)
	}
	if resolved, err := filepath.EvalSymlinks(key); err == nil {
		key = resolved
	}
	value, _ := accountStoreLocks.LoadOrStore(key, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// saveAccountIfCurrent commits a refresh only while its original passport is
// still current. Logout and account changes invalidate an in-flight response.
func (s *Store) saveAccountIfCurrent(expectedToken string, account Account) error {
	unlock := s.lockAccountState()
	defer unlock()
	if strings.TrimSpace(expectedToken) == "" || s.LoadAccount().Token != expectedToken {
		return errAccountChanged
	}
	return s.writeAtomic(accountFileName, account)
}

// saveAccountAIIfCurrent includes pool invalidation in the same account commit.
// A discarded account response must neither restore its key nor delete the
// anonymous credential that may have become active after logout.
func (s *Store) saveAccountAIIfCurrent(expectedToken string, account AiAccount) error {
	unlock := s.lockAccountState()
	defer unlock()
	if strings.TrimSpace(expectedToken) == "" || s.LoadAccount().Token != expectedToken {
		return errAccountChanged
	}
	if err := s.SaveAiAccount(account); err != nil {
		return err
	}
	if err := s.ClearAnonAiAccount(); err != nil {
		logf("coreyun: anon ai credential could not be cleared after account success")
	}
	return nil
}
