package config

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/snapshotfile"
)

const configName = "CCGSL_Config.json"
const configMaxBytes = 8 << 20

type fileSnapshot struct {
	info os.FileInfo
	hash [sha256.Size]byte
}

func configAt(dir string) *Config {
	if dir == "" {
		dir = "data"
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return &Config{Dir: dir, Root: map[string]map[string]any{}}
}

// Load retains the legacy convenience signature. An unreadable existing file
// leaves defaults in memory and disables writes. Production should use LoadChecked.
func Load(dir string) *Config {
	c, err := LoadChecked(dir)
	if err == nil {
		return c
	}
	c = configAt(dir)
	c.loadError = err
	c.applyDefaults()
	applyDevMode(false)
	return c
}

// LoadChecked loads a stable configuration or creates it with defaults. Existing
// bytes are preserved if the file cannot be read, parsed, or safely replaced.
func LoadChecked(dir string) (*Config, error) {
	c := configAt(dir)
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建配置目录失败: %w", err)
	}
	path := c.Path(configName)
	raw, state, err := readConfig(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置失败: %w", err)
	}
	c.loaded = state
	if state.info != nil {
		if err := json.Unmarshal(raw, &c.Root); err != nil {
			return nil, parseConfigError(err)
		}
		// JSON null is not a configuration tree. Null groups inside a valid
		// object keep their legacy behavior and receive defaults when applicable.
		if c.Root == nil {
			return nil, errors.New("配置必须是 JSON 对象")
		}
	}

	c.applyDefaults()
	if err := c.persist(c.Root); err != nil {
		return nil, err
	}
	applyDevMode(c.Bool("Software", "devMode", false))
	return c, nil
}

func parseConfigError(err error) error {
	var syntax *json.SyntaxError
	var invalidType *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Errorf("配置 JSON 语法错误（字节 %d）", syntax.Offset)
	case errors.As(err, &invalidType):
		return fmt.Errorf("配置 JSON 类型错误（字节 %d）", invalidType.Offset)
	default:
		return errors.New("配置 JSON 无法解析")
	}
}

func readConfig(path string) ([]byte, fileSnapshot, error) {
	before, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fileSnapshot{}, nil
	}
	if err != nil {
		return nil, fileSnapshot{}, err
	}
	raw, err := snapshotfile.Read(path, configMaxBytes)
	if err != nil {
		return nil, fileSnapshot{}, err
	}
	after, err := os.Lstat(path)
	if err != nil {
		return nil, fileSnapshot{}, err
	}
	if !sameFile(before, after) || after.Size() != int64(len(raw)) {
		return nil, fileSnapshot{}, errors.New("配置读取期间发生变化")
	}
	return raw, fileSnapshot{info: after, hash: sha256.Sum256(raw)}, nil
}

func sameFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() &&
		a.Mode() == b.Mode() && a.ModTime().Equal(b.ModTime())
}

// persist runs under the configuration write lock after LoadChecked. An
// external edit must be explicitly reloaded before this process writes again.
func (c *Config) persist(root map[string]map[string]any) error {
	if c.loadError != nil {
		return fmt.Errorf("原配置未成功读取，已禁止保存: %w", c.loadError)
	}
	raw, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return errors.New("配置含有无法编码的值")
	}
	if len(raw) > configMaxBytes {
		return errors.New("配置超过允许大小")
	}

	path := c.Path(configName)
	_, current, err := readConfig(path)
	if err != nil {
		return fmt.Errorf("保存前核对配置失败: %w", err)
	}
	if !sameFile(c.loaded.info, current.info) || c.loaded.hash != current.hash {
		return errors.New("配置已由其他进程修改，请重新加载")
	}
	nextHash := sha256.Sum256(raw)
	if current.info != nil && current.hash == nextHash && current.info.Mode().Perm() == 0o600 {
		return nil
	}
	if err := snapshotfile.Write(path, raw, 0o600); err != nil {
		return fmt.Errorf("保存配置失败: %w", err)
	}
	_, saved, err := readConfig(path)
	if err != nil {
		return fmt.Errorf("确认配置保存结果失败: %w", err)
	}
	if saved.info == nil || saved.hash != nextHash {
		return errors.New("配置保存后发生变化，请重新加载")
	}
	c.loaded = saved
	return nil
}

// Set persists a single setting. Its return value may be ignored by legacy
// callers, while callers that report success should check it.
func (c *Config) Set(group, key string, value any) error {
	return c.Apply(map[string]map[string]any{group: {key: value}})
}

// Apply persists all settings in a single transaction. Failed writes leave
// the in-memory settings unchanged.
func (c *Config) Apply(patch map[string]map[string]any) error {
	c.mu.Lock()
	next := copyTree(c.Root)
	for group, values := range patch {
		for key, value := range values {
			if next[group] == nil {
				next[group] = map[string]any{}
			}
			next[group][key] = copyValue(value)
		}
	}
	if err := c.persist(next); err != nil {
		c.mu.Unlock()
		return err
	}
	c.Root = next
	if on, ok := patch["Software"]["devMode"].(bool); ok {
		applyDevMode(on)
	}
	c.mu.Unlock()
	return nil
}
