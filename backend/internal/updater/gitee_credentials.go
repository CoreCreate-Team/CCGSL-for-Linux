package updater

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/version"
)

const giteeUpdateTokenFileEnv = "CCGSL_GITEE_UPDATE_TOKEN_FILE"

func newUpdateRequest(ctx context.Context, method, rawURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "CCGSL-Linux/"+version.Version)
	if tokenPath := os.Getenv(giteeUpdateTokenFileEnv); tokenPath != "" && giteeCredentialURL(req.URL) {
		token, err := readGiteeUpdateToken(tokenPath)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req, nil
}

func giteeCredentialURL(u *url.URL) bool {
	if u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "gitee.com") ||
		(u.Port() != "" && u.Port() != "443") || u.User != nil ||
		u.Opaque != "" || u.RawPath != "" || path.Clean(u.Path) != u.Path {
		return false
	}

	repoPath := "/" + version.DefaultUpdateRepo
	apiRepoPath := "/api/v5/repos" + repoPath
	apiReleasePath := apiRepoPath + "/releases"
	return u.Path == apiReleasePath ||
		strings.HasPrefix(u.Path, apiReleasePath+"/") ||
		strings.HasPrefix(u.Path, apiRepoPath+"/raw/") ||
		strings.HasPrefix(u.Path, apiRepoPath+"/contents/") ||
		strings.HasPrefix(u.Path, repoPath+"/raw/") ||
		strings.HasPrefix(u.Path, repoPath+"/releases/download/")
}

func readGiteeUpdateToken(tokenPath string) (string, error) {
	const maxTokenFileBytes = 4096
	privateFileError := errors.New("Gitee 更新凭据文件须为普通文件，且仅文件所有者可访问")
	original, err := os.Lstat(tokenPath)
	if err != nil || !original.Mode().IsRegular() || original.Mode().Perm()&0o077 != 0 {
		return "", privateFileError
	}
	file, err := os.Open(tokenPath)
	if err != nil {
		return "", errors.New("无法打开 Gitee 更新凭据文件")
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil || !os.SameFile(original, current) ||
		!current.Mode().IsRegular() || current.Mode().Perm()&0o077 != 0 {
		return "", privateFileError
	}
	data, err := io.ReadAll(io.LimitReader(file, maxTokenFileBytes+1))
	if err != nil {
		return "", errors.New("无法读取 Gitee 更新凭据文件")
	}
	token := strings.TrimSpace(string(data))
	if len(data) > maxTokenFileBytes || token == "" ||
		strings.ContainsFunc(token, func(r rune) bool { return r < '!' || r > '~' }) {
		return "", errors.New("Gitee 更新凭据文件应包含单行可打印令牌")
	}
	return token, nil
}

func newUpdateClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			previous := via[len(via)-1]
			targetGitee := strings.EqualFold(req.URL.Hostname(), "gitee.com")
			redirectFromGitee := strings.EqualFold(via[0].URL.Hostname(), "gitee.com") ||
				strings.EqualFold(previous.URL.Hostname(), "gitee.com")
			if (targetGitee || redirectFromGitee) && (req.URL.Scheme != "https" || req.URL.User != nil) {
				return errors.New("Gitee 更新请求拒绝不安全的重定向")
			}
			if req.URL.Scheme != previous.URL.Scheme ||
				!strings.EqualFold(req.URL.Host, previous.URL.Host) ||
				previous.Header.Get("Authorization") == "" ||
				(targetGitee && !giteeCredentialURL(req.URL)) {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}
}
