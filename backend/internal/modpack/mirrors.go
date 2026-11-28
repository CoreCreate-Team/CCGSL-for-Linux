package modpack

// 本文件把「设置 → 下载设置 / 整合包转换」里的镜像开关接到实际下载路径上:
//
//   Download.useBMCLAPI              总开关
//   Download.useBMCLAPIForForge      Forge 安装器是否走 BMCLAPI
//   Download.useBMCLAPIForNeoForge   NeoForge 安装器是否走 BMCLAPI
//   ModpackConverter.MirrorBmclapi   整合包转换的镜像开关
//
// URL 改写规则:上游 maven 路径原样拼到 <bmclapiRoot>/maven 之后。

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
)

// bmclapiRoot BMCLAPI 根地址。
const bmclapiRoot = "https://bmclapi2.bangbang93.com"

// convertOptions 是「整合包转换」这次任务实际生效的开关快照(开始时从配置读一次,
// 之后不再变,日志里能复现当时的选择)。
type convertOptions struct {
	useBMCLAPI         bool
	bmclapiForForge    bool
	bmclapiForNeoForge bool
	mirrorBmclapi      bool
	filterHashModrinth bool
	filterMixin        bool
	filterMcmod        bool
	filterCommunityDb  bool
	communityDbURL     string
}

// optionsFromConfig 读取设置页里的开关(缺配置时用与设置页相同的默认值)。
func optionsFromConfig(cfg *config.Config) convertOptions {
	o := convertOptions{
		useBMCLAPI:         true,
		bmclapiForForge:    true,
		bmclapiForNeoForge: true,
		mirrorBmclapi:      true,
		filterHashModrinth: true,
		filterMixin:        true,
		filterMcmod:        false,
		filterCommunityDb:  false,
	}
	if cfg == nil {
		return o
	}
	o.useBMCLAPI = cfg.Bool("Download", "useBMCLAPI", true)
	o.bmclapiForForge = cfg.Bool("Download", "useBMCLAPIForForge", true)
	o.bmclapiForNeoForge = cfg.Bool("Download", "useBMCLAPIForNeoForge", true)
	o.mirrorBmclapi = cfg.Bool("ModpackConverter", "MirrorBmclapi", true)
	o.filterHashModrinth = cfg.Bool("ModpackConverter", "FilterHashModrinth", true)
	o.filterMixin = cfg.Bool("ModpackConverter", "FilterMixin", true)
	o.filterMcmod = cfg.Bool("ModpackConverter", "FilterMcmod", false)
	o.filterCommunityDb = cfg.Bool("ModpackConverter", "FilterCommunityDb", false)
	o.communityDbURL = strings.TrimSpace(cfg.Str("ModpackConverter", "CommunityDbUrl", ""))
	return o
}

// mirrorEnabledFor 报告某个加载器的安装器是否该走 BMCLAPI(ModpackConverter.MirrorBmclapi
// 与 Download.useBMCLAPI 是总闸,Forge / NeoForge 各有分开关),并给出「为什么没走」的可读原因。
func (o convertOptions) mirrorEnabledFor(loader string) (bool, string) {
	if !o.mirrorBmclapi {
		return false, "「整合包转换 → 镜像开关 BMCLAPI」已关闭"
	}
	if !o.useBMCLAPI {
		return false, "「下载设置 → 使用 BMCLAPI」已关闭"
	}
	switch loader {
	case "forge":
		if !o.bmclapiForForge {
			return false, "「下载设置 → Forge 使用 BMCLAPI」已关闭"
		}
	case "neoforge":
		if !o.bmclapiForNeoForge {
			return false, "「下载设置 → NeoForge 使用 BMCLAPI」已关闭"
		}
	}
	return true, ""
}

// mavenMirror 把上游 maven 地址改写成 BMCLAPI 的 maven 镜像(等价桌面端 mirrorUrl):
// https://maven.minecraftforge.net/net/... → https://bmclapi2.bangbang93.com/maven/net/...
func mavenMirror(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return bmclapiRoot + "/maven" + u.Path
}

// forgeInstallerURLs 返回安装器的候选地址(按顺序尝试):镜像在前,上游兜底。
func (o convertOptions) forgeInstallerURLs(loader, mcVersion, loaderVer string) []string {
	var upstream, mirror string
	if loader == "forge" {
		upstream = fmt.Sprintf(
			"https://maven.minecraftforge.net/net/minecraftforge/forge/%s-%s/forge-%s-%s-installer.jar",
			mcVersion, loaderVer, mcVersion, loaderVer)
		mirror = mavenMirror(upstream)
	} else {
		upstream = fmt.Sprintf(
			"https://maven.neoforged.net/releases/net/neoforged/neoforge/%s/neoforge-%s-installer.jar",
			loaderVer, loaderVer)
		// 上游多一段 releases/,BMCLAPI 的 maven 镜像没有,故两者分别写死。
		mirror = fmt.Sprintf(
			"https://bmclapi2.bangbang93.com/maven/net/neoforged/neoforge/%s/neoforge-%s-installer.jar",
			loaderVer, loaderVer)
	}
	if ok, _ := o.mirrorEnabledFor(loader); ok {
		return []string{mirror, upstream}
	}
	return []string{upstream}
}

// mirrorNoteFor 给出镜像开关对这个加载器的效果说明(日志里交代哪些开关不适用)。
func (o convertOptions) mirrorNoteFor(loader string) string {
	ok, why := o.mirrorEnabledFor(loader)
	if !ok {
		return "未使用 BMCLAPI 镜像(" + why + "),直接访问上游源"
	}
	return "使用 BMCLAPI 镜像(" + bmclapiRoot + "/maven)"
}

// fabricMirrorNote 说明 Fabric 分支为什么用不上 BMCLAPI:走的是 meta.fabricmc.net 的
// 预构建 server jar(/v2/versions/loader/<mc>/<loader>/1.0.1/server/jar),BMCLAPI 没有该端点镜像。
func (o convertOptions) fabricMirrorNote() string {
	if ok, _ := o.mirrorEnabledFor("fabric"); ok {
		return "Fabric 服务端使用 meta.fabricmc.net 的预构建 jar(BMCLAPI 未提供该端点镜像," +
			"「使用 BMCLAPI」对本分支无影响)"
	}
	return "Fabric 服务端使用 meta.fabricmc.net 的预构建 jar(镜像开关已关闭)"
}

// downloadFirst 依次尝试候选地址下载到 dest,失败自动换下一个;返回实际成功的地址。
func downloadFirst(ctx context.Context, urls []string, dest string, logf func(string, ...any)) (string, error) {
	var lastErr error
	for i, u := range urls {
		if err := downloadFile(ctx, u, dest); err == nil {
			if i > 0 {
				logf("镜像不可用,已回退到上游源: %s", u)
			}
			return u, nil
		} else {
			lastErr = err
			config.Debugf("下载失败(%s): %v", u, err)
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用的下载地址")
	}
	return "", lastErr
}
