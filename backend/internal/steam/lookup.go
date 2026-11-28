// 本文件实现 Steam 商店 AppID → 游戏名查询(自定义 AppID 部署时展示名称)。
package steam

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// LookupAppName 查询 AppID 对应的游戏名(Steam 商店公开接口,简体中文优先)。
func LookupAppName(ctx context.Context, appid string) (string, error) {
	url := "https://store.steampowered.com/api/appdetails?appids=" + appid + "&l=schinese"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "CCGSL-Linux/1.0")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var doc map[string]struct {
		Success bool `json:"success"`
		Data    struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return "", fmt.Errorf("响应解析失败")
	}
	entry, ok := doc[appid]
	if !ok || !entry.Success || entry.Data.Name == "" {
		return "", fmt.Errorf("AppID %s 不存在或不是游戏", appid)
	}
	return entry.Data.Name, nil
}
