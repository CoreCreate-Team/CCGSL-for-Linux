package mods

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type ModInstallRequest struct {
	Source        string
	ProjectID     string
	MCVersion     string
	Loader        string
	VersionKey    string
	Prefer        string
	CurseForgeKey string
}

type ModInstall struct {
	request ModInstallRequest
	root    modRelease
}

type modDependency struct {
	project string
	version string
	name    string
}

type modArtifact struct {
	url  string
	name string
	sha1 string
}

type modRelease struct {
	project     string
	version     string
	environment string
	primary     modArtifact
	required    []modDependency
}

func ResolveModInstall(ctx context.Context, req ModInstallRequest) (ModInstall, error) {
	var root modRelease
	switch req.Source {
	case "modrinth":
		ver, err := modrinthSelectedVersion(ctx, req.ProjectID, req.MCVersion, req.Loader, req.VersionKey, req.Prefer)
		if err != nil {
			return ModInstall{}, err
		}
		if req.VersionKey != "" && ver.ProjectID != "" && ver.ProjectID != req.ProjectID {
			project, err := ModrinthProject(ctx, req.ProjectID, req.Prefer)
			if err != nil {
				return ModInstall{}, fmt.Errorf("校验所选项目失败: %w", err)
			}
			if project.ID != ver.ProjectID {
				return ModInstall{}, errors.New("所选发布版本不属于该 Modrinth 项目")
			}
		}
		root = modrinthRelease(req.ProjectID, ver)
	case "curseforge":
		file, err := curseForgeSelectedFile(ctx, req.ProjectID, req.MCVersion, req.Loader, req.VersionKey, req.CurseForgeKey)
		if err != nil {
			return ModInstall{}, err
		}
		root = curseForgeRelease(req.ProjectID, file)
	default:
		return ModInstall{}, fmt.Errorf("不支持的模组来源 %q", req.Source)
	}
	if len(root.required) > 0 && (strings.TrimSpace(req.MCVersion) == "" || strings.TrimSpace(req.Loader) == "") {
		return ModInstall{}, errors.New("补齐模组前置需要游戏版本和加载器，请先完善服务器配置或在自定义安装中选择")
	}
	name, err := SafeAddonFileName(root.primary.name)
	if err != nil {
		return ModInstall{}, err
	}
	root.primary.name = name
	return ModInstall{request: req, root: root}, nil
}

func (m ModInstall) FileName() string {
	return m.root.primary.name
}

func modrinthRelease(project string, v modrinthVersion) modRelease {
	if v.ProjectID != "" {
		project = v.ProjectID
	}
	f := v.primaryFile()
	release := modRelease{
		project: project, version: v.ID, environment: v.Environment,
		primary: modArtifact{f.URL, f.Filename, strings.ToLower(f.Hashes["sha1"])},
	}
	// Resolve pinned versions first so a second edge naming the same project
	// without a version can reuse the pinned release.
	for _, dep := range v.Dependencies {
		if dep.Type == "required" && dep.VersionID != "" {
			release.required = append(release.required, modDependency{dep.ProjectID, dep.VersionID, dep.FileName})
		}
	}
	for _, dep := range v.Dependencies {
		if dep.Type == "required" && dep.VersionID == "" {
			release.required = append(release.required, modDependency{dep.ProjectID, "", dep.FileName})
		}
	}
	return release
}

func curseForgeRelease(project string, f cfFile) modRelease {
	var digest string
	for _, h := range f.Hashes {
		if h.Algo == 1 { // CurseForge HashAlgo.Sha1
			digest = strings.ToLower(h.Value)
			break
		}
	}
	file := modArtifact{f.DownloadURL, f.FileName, digest}
	release := modRelease{
		project: project, version: strconv.FormatInt(f.ID, 10),
		primary: file,
	}
	for _, dep := range f.Dependencies {
		if dep.RelationType == 3 && dep.ModID > 0 { // CurseForge FileRelationType.RequiredDependency
			release.required = append(release.required, modDependency{project: strconv.FormatInt(dep.ModID, 10)})
		}
	}
	return release
}

type installedMod struct {
	name     string
	disabled bool
}

type installedMods struct {
	byName map[string][]installedMod
	byHash map[string][]installedMod
}

func readInstalledMods(ctx context.Context, dir string) (installedMods, error) {
	result := installedMods{make(map[string][]installedMod), make(map[string][]installedMod)}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		disabled, addon := classifyResource(entry.Name())
		if !addon || !entry.Type().IsRegular() {
			continue
		}
		digest, err := sha1File(filepath.Join(dir, entry.Name()))
		if err != nil {
			return result, fmt.Errorf("读取已安装的 %s: %w", entry.Name(), err)
		}
		name := entry.Name()
		if disabled {
			name = strings.TrimSuffix(name, filepath.Ext(name))
		}
		file := installedMod{name: entry.Name(), disabled: disabled}
		result.byName[name] = append(result.byName[name], file)
		result.byHash[digest] = append(result.byHash[digest], file)
	}
	return result, nil
}

func sha1File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha1.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// An enabled artifact takes precedence over a disabled match of the same release.
func (i installedMods) match(file modArtifact) (installedMod, bool) {
	matches := i.byHash[file.sha1]
	if file.sha1 == "" {
		matches = i.byName[file.name]
	}
	var disabled installedMod
	for _, match := range matches {
		if !match.disabled {
			return match, true
		}
		disabled = match
	}
	return disabled, disabled.name != ""
}

type modInstallPlan struct {
	request   ModInstallRequest
	installed installedMods
	selected  map[string]modRelease
	visiting  map[string]bool
	order     []modArtifact
}

func (p *modInstallPlan) visit(ctx context.Context, release modRelease, needsFile bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.visiting[release.project] {
		return fmt.Errorf("模组前置形成循环依赖: %s", release.project)
	}
	if selected, ok := p.selected[release.project]; ok {
		if selected.version != release.version {
			return fmt.Errorf("模组前置 %s 同时要求不同的发布版本 %s 和 %s", release.project, selected.version, release.version)
		}
		return nil
	}
	if len(p.selected) >= 128 {
		return errors.New("该模组的必需前置超过 128 个项目，请分批安装")
	}
	p.selected[release.project] = release
	p.visiting[release.project] = true
	defer delete(p.visiting, release.project)
	for _, dep := range release.required {
		if err := p.visitRequired(ctx, dep); err != nil {
			return err
		}
	}
	if needsFile {
		name, err := SafeAddonFileName(release.primary.name)
		if err != nil {
			return err
		}
		release.primary.name = name
		p.order = append(p.order, release.primary)
	}
	return nil
}

func (p *modInstallPlan) visitRequired(ctx context.Context, dep modDependency) error {
	if dep.project == "" && dep.version == "" {
		return fmt.Errorf("必需前置 %q 没有可下载的项目或版本，请从发布平台下载后手动安装", dep.name)
	}
	if selected, ok := p.selected[dep.project]; ok {
		if dep.version != "" && dep.version != selected.version {
			return fmt.Errorf("模组前置 %s 同时要求不同的发布版本 %s 和 %s", dep.project, selected.version, dep.version)
		}
		return p.visit(ctx, selected, false)
	}
	release, needsFile, err := p.resolveRequired(ctx, dep)
	if err != nil {
		id := dep.project
		if id == "" {
			id = dep.version
		}
		return fmt.Errorf("检查必需前置 %s: %w", id, err)
	}
	if release.project == "" { // Provider explicitly identifies a client-only project.
		return nil
	}
	return p.visit(ctx, release, needsFile)
}

func (p *modInstallPlan) resolveRequired(ctx context.Context, dep modDependency) (modRelease, bool, error) {
	// A version-only edge must be resolved first to learn its project and side.
	var exact modrinthVersion
	r := p.request
	if r.Source == "modrinth" && dep.version != "" {
		ver, err := modrinthVersionByID(ctx, dep.version, "", "", r.Prefer)
		if err != nil {
			return modRelease{}, false, err
		}
		if ver.ProjectID != "" && dep.project != "" && dep.project != ver.ProjectID {
			return modRelease{}, false, errors.New("前置发布版本与项目不符")
		}
		if modrinthClientEnvironment(ver.Environment) {
			return modRelease{}, false, nil
		}
		exact = ver
		if ver.ProjectID != "" {
			dep.project = ver.ProjectID
		}
	}
	if dep.project == "" {
		return modRelease{}, false, errors.New("前置发布版本缺少项目 ID")
	}

	if r.Source == "modrinth" {
		clientOnly, err := modrinthClientOnly(ctx, dep.project, r.Prefer)
		if err != nil || clientOnly {
			return modRelease{}, false, err
		}
	}
	candidates, err := r.compatibleReleases(ctx, dep.project)
	if err != nil {
		return modRelease{}, false, err
	}
	serverCandidates := make([]modRelease, 0, len(candidates))
	for _, candidate := range candidates {
		if !modrinthClientEnvironment(candidate.environment) {
			serverCandidates = append(serverCandidates, candidate)
		}
	}
	if dep.version == "" {
		if len(candidates) > 0 && len(serverCandidates) == 0 {
			return modRelease{}, false, nil
		}
		return p.pickRequired(serverCandidates, nil)
	}
	if !modrinthSupports(exact, r.MCVersion, r.Loader) {
		return modRelease{}, false, fmt.Errorf("指定的前置版本 %s 与 %s / %s 不匹配",
			dep.version, r.MCVersion, r.Loader)
	}
	return p.pickRequired([]modRelease{modrinthRelease(dep.project, exact)}, candidates)
}

func (r ModInstallRequest) compatibleReleases(ctx context.Context, project string) ([]modRelease, error) {
	var candidates []modRelease
	if r.Source == "modrinth" {
		versions, err := modrinthCompatibleVersions(ctx, project, r.MCVersion, r.Loader, r.Prefer)
		if err != nil {
			return nil, err
		}
		for _, v := range versions {
			if modrinthSupports(v, r.MCVersion, r.Loader) {
				candidates = append(candidates, modrinthRelease(project, v))
			}
		}
	} else {
		files, err := curseForgeFiles(ctx, project, r.MCVersion, r.Loader, r.CurseForgeKey)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			candidates = append(candidates, curseForgeRelease(project, f))
		}
	}
	return candidates, nil
}

func modrinthSupports(v modrinthVersion, mc, loader string) bool {
	return (mc == "" || containsFold(v.GameVersions, mc)) &&
		(!IsModrinthLoader(loader) || containsFold(v.Loaders, loader))
}

func (p *modInstallPlan) pickRequired(candidates, alternatives []modRelease) (modRelease, bool, error) {
	var disabled string
	for _, release := range candidates {
		if file, ok := p.installed.match(release.primary); ok {
			if !file.disabled {
				return release, false, nil
			}
			disabled = file.name
		}
	}
	if disabled != "" {
		return modRelease{}, false, fmt.Errorf("必需前置 %s 已禁用，请先启用它", disabled)
	}
	for _, release := range alternatives {
		if file, ok := p.installed.match(release.primary); ok {
			return modRelease{}, false, fmt.Errorf("已存在不同版本的前置 %s，所需发布版本为 %s", file.name, candidates[0].version)
		}
	}
	for _, release := range candidates {
		if release.primary.url != "" {
			return release, true, nil
		}
	}
	return modRelease{}, false, fmt.Errorf("没有可直接下载且匹配 %s / %s 的前置版本，请检查发布平台",
		p.request.MCVersion, p.request.Loader)
}

func modrinthClientOnly(ctx context.Context, projectID, prefer string) (bool, error) {
	path := "/project/" + url.PathEscape(projectID)
	bases := modrinthBases(prefer)
	type projectSide struct {
		ServerSide   string   `json:"server_side"`
		Environments []string `json:"environments"`
	}
	var project projectSide
	firstErr := getJSON(ctx, bases[0]+path, nil, &project)
	if firstErr != nil {
		project = projectSide{}
		if err := getJSON(ctx, bases[1]+path, nil, &project); err != nil {
			return false, allFailedError(bases[0], firstErr, bases[1], err)
		}
	}
	if len(project.Environments) > 0 {
		for _, env := range project.Environments {
			if !modrinthClientEnvironment(env) {
				return false, nil
			}
		}
		return true, nil
	}
	return project.ServerSide == "unsupported", nil
}

func modrinthClientEnvironment(env string) bool {
	return env == "client_only" || env == "singleplayer_only"
}

type ModInstallResult struct {
	File             string
	AlreadyInstalled bool
	Dependencies     []string
}

func (m ModInstall) findInstalledRoot(ctx context.Context, installed installedMods) (modRelease, installedMod, error) {
	var disabled installedMod
	if file, ok := installed.match(m.root.primary); ok {
		if !file.disabled {
			return m.root, file, nil
		}
		disabled = file
	}
	if len(installed.byName) > 0 {
		releases, err := m.request.compatibleReleases(ctx, m.root.project)
		if err != nil {
			return modRelease{}, installedMod{}, err
		}
		for _, release := range releases {
			file, ok := installed.match(release.primary)
			if !ok {
				continue
			}
			if file.disabled {
				continue
			}
			if strings.TrimSpace(m.request.VersionKey) != "" && release.version != m.root.version {
				return modRelease{}, installedMod{}, fmt.Errorf("已存在该模组的其他版本 %s，请先移除或禁用它", file.name)
			}
			return release, file, nil
		}
	}
	// Do not silently replace the release the user deliberately disabled.
	if disabled.name != "" {
		return modRelease{}, installedMod{}, fmt.Errorf("%s 已禁用，请先启用或移除该文件", disabled.name)
	}
	return m.root, installedMod{}, nil
}

// Install resolves and stages every missing file before modifying the server.
// beginCommit atomically closes the task's cancellation window in the caller.
func (m ModInstall) Install(ctx context.Context, serverDir string, progress func(string, int64, int64), beginCommit func() bool) (ModInstallResult, error) {
	dir := filepath.Join(serverDir, resDirMods)
	installed, err := readInstalledMods(ctx, dir)
	if err != nil {
		return ModInstallResult{}, err
	}
	root, existing, err := m.findInstalledRoot(ctx, installed)
	if err != nil {
		return ModInstallResult{}, err
	}
	plan := modInstallPlan{
		request: m.request, installed: installed,
		selected: make(map[string]modRelease), visiting: make(map[string]bool),
	}
	rootMissing := existing.name == ""
	if err := plan.visit(ctx, root, rootMissing); err != nil {
		return ModInstallResult{}, err
	}
	added, err := installModFiles(ctx, dir, plan.order, rootMissing, progress, beginCommit)
	if err != nil {
		return ModInstallResult{}, err
	}
	if rootMissing {
		existing.name = root.primary.name
	}
	return ModInstallResult{File: existing.name, AlreadyInstalled: !rootMissing, Dependencies: added}, nil
}
