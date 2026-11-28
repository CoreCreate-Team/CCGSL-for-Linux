package config

import (
	"net/url"
	"slices"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/version"
)

func copyTree(root map[string]map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any, len(root))
	for group, values := range root {
		if values == nil {
			out[group] = nil
			continue
		}
		copied := make(map[string]any, len(values))
		for key, value := range values {
			copied[key] = copyValue(value)
		}
		out[group] = copied
	}
	return out
}

func copyValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		if v == nil {
			return v
		}
		out := make(map[string]any, len(v))
		for key, value := range v {
			out[key] = copyValue(value)
		}
		return out
	case []any:
		if v == nil {
			return v
		}
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = copyValue(item)
		}
		return out
	case []string:
		return slices.Clone(v)
	default:
		return v
	}
}

// Snapshot returns a detached copy of the configuration tree.
func (c *Config) Snapshot() map[string]map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return copyTree(c.Root)
}

const redacted = "***"

var secretSettings = [][2]string{
	{"AiDirect", "apiKey"},
	{"MCP", "token"},
	{"ModpackConverter", "CurseForgeApiKey"},
	{"Steam", "steamGridDbApiKey"},
	{"Modpack", "curseForgeApiKey"},
	{"Cloud", "appKey"},
	{"Other", version.UpdateTokenKey},
}

var endpointSettings = [][2]string{
	{"AiDirect", "baseUrl"},
	{"Cloud", "baseUrl"},
	{"Cloud", "transferBaseUrl"},
	{"ModpackConverter", "CommunityDbUrl"},
	{"Other", version.UpdateBaseKey},
}

// RedactedSnapshot preserves the key tree while hiding credentials in settings
// shown to non-admin browsers or returned through MCP.
func (c *Config) RedactedSnapshot() map[string]map[string]any {
	snapshot := c.Snapshot()
	for _, field := range secretSettings {
		if values := snapshot[field[0]]; values != nil {
			if _, exists := values[field[1]]; exists {
				values[field[1]] = redacted
			}
		}
	}
	for _, field := range endpointSettings {
		values := snapshot[field[0]]
		if value, ok := values[field[1]].(string); ok && endpointHasCredential(value) {
			values[field[1]] = redacted
		}
	}
	return snapshot
}

func endpointHasCredential(value string) bool {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		// Invalid custom URLs can still contain the intended credential.
		return strings.Contains(value, "@") || strings.Contains(value, "?")
	}
	if u.User != nil {
		return true
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return true
	}
	for key := range query {
		key = strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(key))
		switch key {
		case "key", "apikey", "appkey", "accesskey", "token", "accesstoken",
			"authtoken", "secret", "password", "signature", "sig":
			return true
		}
	}
	return false
}
