package cloudsave

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 续传元数据(v2 单卷 / v3 多卷)。
//
// 权威:B1 §4.3 与桌面端
//
//	core/CCGSLCloudUpload.cpp:1820-1845        ← v2 的**唯一写点**(N==1 旧路径)
//	core/CCGSLCloudParts.cpp:391-442           ← v3 的**唯一写点**(cloudPartsMetaFromPlan)
//	core/CCGSLCloudBackupParts.cpp:137-154     ← markPartMeta(运行时改写 state/sizeBytes/uploadedBytes)
//	core/CCGSLCloudBackupParts.cpp:257-272     ← 首次声明(declaredOnServer/declaredBytes/declaredSha)读取
//	core/CCGSLCloudBackupParts.cpp:478-492     ← 首次声明的**唯一写点**(服务端确实采纳时才写)
//
// ⚠ B1 明确纠正过头注释:CCGSLCloudParts.h:170-173 那份"v3 草图"里的
// `createdAtLocal` / `remoteName` / `zipFileName` / `sliceSizePlanned` / 每卷 `sha256`/`md5`
// **构建器一个都不写** ⇒ 本实现按**构建器实际键集**对齐(见 V3Meta 的字段与
// TestV3MetaKeySetIsExactlyTheBuilderSet)。
//
// 两条纪律(与桌面端同形):
//  1. **文件位置**:`<data>/CCGSL/cloud_upload_<id>.meta`(id 必须过 cloudSafeID 白名单 ——
//     它直接进文件名);
//  2. **原子写**:同目录临时文件 + rename。半截 JSON 会让续传读到一个假的 offset,
//     比分片丢失更糟。

// UploadMetaDir 是续传元数据目录(<data>/CCGSL)。
func UploadMetaDir(dataDir string) string {
	return filepath.Join(dataDir, "CCGSL")
}

// UploadMetaPath 是一条续传元数据的路径;id 不合法 ⇒ 空串(调用方必须据此拒绝)。
func UploadMetaPath(dataDir, id string) string {
	if !validCloudSafeID(id) {
		return ""
	}
	return filepath.Join(UploadMetaDir(dataDir), "cloud_upload_"+id+".meta")
}

// validCloudSafeID 复刻桌面端 cloudSafeId:1..64 字符,字符集 [A-Za-z0-9_-]。
// (与 coreyun.ValidCloudID 同形;这里再写一份是为了让本包不依赖传输层就能自证——
// 元数据文件名直接由它派生。)
func validCloudSafeID(id string) bool {
	if len(id) < 1 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

// WriteUploadMeta 原子写一条续传元数据(tmp + rename)。v 会被编码成 2 空格缩进
// (与桌面端 `meta.dump(2)` 同形)。
func WriteUploadMeta(dataDir, id string, v any) error {
	path := UploadMetaPath(dataDir, id)
	if path == "" {
		return fmt.Errorf("备份 id 不合法,拒绝写续传元数据")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ReadUploadMeta 读一条续传元数据(原样 map;形状不符 ⇒ 错误)。
func ReadUploadMeta(dataDir, id string) (map[string]any, error) {
	path := UploadMetaPath(dataDir, id)
	if path == "" {
		return nil, fmt.Errorf("备份 id 不合法")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("续传元数据不是 JSON 对象: %w", err)
	}
	return m, nil
}

// RemoveUploadMeta 删一条续传元数据(不存在也算成功 —— 幂等)。
func RemoveUploadMeta(dataDir, id string) error {
	path := UploadMetaPath(dataDir, id)
	if path == "" {
		return fmt.Errorf("备份 id 不合法")
	}
	err := os.Remove(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(path + ".tmp")
	return nil
}

// ListUploadMetaIDs 列出本地全部续传元数据的 id(文件名形态固定)。
func ListUploadMetaIDs(dataDir string) []string {
	dir := UploadMetaDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := []string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "cloud_upload_") || !strings.HasSuffix(name, ".meta") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, "cloud_upload_"), ".meta")
		if validCloudSafeID(id) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// ResumableUpload 是一条本地可续传的清单摘要(「继续上传」按钮的依据)。
//
// JSON 键名是**对外契约**(前端 cloudsaveModel.resumeRow 直接读它们):
// id / version / server / name / uploadedBytes / plannedBytes / parts / readyParts。
type ResumableUpload struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Server  string `json:"server"`
	Name    string `json:"name"`
	// Uploaded 是本地记的已上传字节;Planned 是整份计划字节。
	Uploaded int64 `json:"uploadedBytes"`
	Planned  int64 `json:"plannedBytes"`
	Parts    int   `json:"parts"`
	// ReadyParts 是本地记的已完成卷数(v3 逐卷 state=="ready");v2 恒 0。
	ReadyParts int `json:"readyParts"`
}

// ListResumableUploads 扫本地续传元数据(v2 与 v3),**纯本地读取、不打网络**。
//
// ⚠ **唯一实现**:`GET /api/cloudsave/list` 与 `GET /api/cloudsave/upload/status` 都从
// 这一处取(两边各算一份的下场是"同一个本地状态,两个接口给出不同的数" ——
// 前端按任一接口渲染「继续上传」都会与另一个接口打架)。
//
// ⚠ 判据必须与**续传实际走的闸门**同一份(`runResume` / `cloudSaveResumePrecheck`):
// v3 光"能 ParseV3Meta"不算可续传 —— `Run` 还要 `PlanFromV3Meta` 通过(parts[] 为空、
// 卷里 files[] 为空、partsPlanned 对不上都会在那里被拒)。列表**不许**列出续不下去的项
// (否则「继续上传」按钮点下去必然得到 bad_local_plan,用户看到的只有死路)。
func ListResumableUploads(dataDir string) []ResumableUpload {
	out := []ResumableUpload{}
	for _, id := range ListUploadMetaIDs(dataDir) {
		raw, err := ReadUploadMeta(dataDir, id)
		if err != nil {
			continue
		}
		if intFromJSON(raw["version"]) >= 3 {
			meta, err := ParseV3Meta(raw)
			if err != nil {
				continue // 认不出来的元数据不算"可续传"(宁可少列,不假装能续)
			}
			if _, perr := PlanFromV3Meta(meta); perr != nil {
				// 能解析、但**续传规划**做不出来(例如 parts[] 为空)⇒ 与 Run 同判据:
				// 不列(宁可少列,不列一个点了必然失败的「继续上传」)。
				continue
			}
			item := ResumableUpload{ID: id, Version: 3, Server: meta.Server, Name: meta.Name,
				Planned: meta.SizePlanned, Parts: len(meta.Parts)}
			for _, p := range meta.Parts {
				if p.State == "ready" {
					item.ReadyParts++
					item.Uploaded += p.SizePlanned
					continue
				}
				item.Uploaded += p.UploadedBytes
			}
			out = append(out, item)
			continue
		}
		meta, err := ParseV2Meta(raw)
		if err != nil {
			continue
		}
		out = append(out, ResumableUpload{ID: id, Version: 2, Server: meta.Server, Name: meta.Name,
			Uploaded: meta.UploadedBytes, Planned: meta.SizeBytes, Parts: 1})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ---------------------------------------------------------------------------
// v2(单卷)
// ---------------------------------------------------------------------------

// V2Meta 是 N==1 旧路径的分片元数据,**键集逐字**对齐
// core/CCGSLCloudUpload.cpp:1834-1841(12 个键,一个不多一个不少)。
//
// 失败重试时被更新的只有 sliceSize / uploadedBytes / doneSlices;整份 complete 成功即删除。
type V2Meta struct {
	Version       int    `json:"version"` // 恒 2
	ID            string `json:"id"`
	Path          string `json:"path"` // 本地 zip 的绝对路径(认领同一份 zip 的依据之一)
	Server        string `json:"server"`
	Name          string `json:"name"`
	SizeBytes     int64  `json:"sizeBytes"`
	SHA256        string `json:"sha256"`
	MD5           string `json:"md5"`
	Mode          string `json:"mode"`
	SliceSize     int64  `json:"sliceSize"`
	UploadedBytes int64  `json:"uploadedBytes"`
	DoneSlices    []int  `json:"doneSlices"`
}

// NewV2Meta 造一条 v2(Version 恒 2;DoneSlices 恒为数组,绝不 null)。
func NewV2Meta(id, zipPath, server, name, mode string, sizeBytes, sliceSize, uploadedBytes int64,
	sha256Hex, md5Hex string, doneSlices []int) *V2Meta {
	if doneSlices == nil {
		doneSlices = []int{}
	}
	if mode == "" {
		mode = "proxy"
	}
	return &V2Meta{
		Version: 2, ID: id, Path: zipPath, Server: server, Name: name,
		SizeBytes: sizeBytes, SHA256: sha256Hex, MD5: md5Hex, Mode: mode,
		SliceSize: sliceSize, UploadedBytes: uploadedBytes, DoneSlices: doneSlices,
	}
}

// JSON 返回可写盘的形态(键序由 encoding/json 排序 —— 与桌面端 nlohmann 的 std::map 一致)。
func (m *V2Meta) JSON() map[string]any { return structToMap(m) }

// ParseV2Meta 从原样 map 读出 v2;version != 2 或缺必需键 ⇒ 错误。
func ParseV2Meta(raw map[string]any) (*V2Meta, error) {
	if intFromJSON(raw["version"]) != 2 {
		return nil, fmt.Errorf("不是 v2 续传元数据(version=%v)", raw["version"])
	}
	m := &V2Meta{
		Version:       2,
		ID:            stringFromJSON(raw["id"]),
		Path:          stringFromJSON(raw["path"]),
		Server:        stringFromJSON(raw["server"]),
		Name:          stringFromJSON(raw["name"]),
		SizeBytes:     int64FromJSON(raw["sizeBytes"]),
		SHA256:        stringFromJSON(raw["sha256"]),
		MD5:           stringFromJSON(raw["md5"]),
		Mode:          stringFromJSON(raw["mode"]),
		SliceSize:     int64FromJSON(raw["sliceSize"]),
		UploadedBytes: int64FromJSON(raw["uploadedBytes"]),
		DoneSlices:    intSliceFromJSON(raw["doneSlices"]),
	}
	if m.ID == "" || !validCloudSafeID(m.ID) {
		return nil, errors.New("v2 续传元数据缺少合法 id")
	}
	if m.SizeBytes <= 0 {
		return nil, errors.New("v2 续传元数据缺少 sizeBytes")
	}
	return m, nil
}

// FindResumableV2Meta 复刻桌面端 findResumableUploadId:**路径 + 大小 + 整包 sha256
// 三者都一致**才算同一次上传(换了内容就没法续 —— 服务端已收的前缀字节对不上)。
//
// 顺带说明"重打包漂移 ⇒ 一个分片都不发"在单卷路径上的落点:重打包后的 zip 若少一个字节,
// 这里就认领不到旧 meta ⇒ 走"重新 POST /backups",不会拿旧 id 发任何分片。
func FindResumableV2Meta(dataDir, zipPath string, sizeBytes int64, sha256Hex string) (string, *V2Meta) {
	for _, id := range ListUploadMetaIDs(dataDir) {
		raw, err := ReadUploadMeta(dataDir, id)
		if err != nil {
			continue
		}
		m, err := ParseV2Meta(raw)
		if err != nil {
			continue
		}
		if m.Path != zipPath || m.SizeBytes != sizeBytes || m.SHA256 != sha256Hex {
			continue
		}
		return id, m
	}
	return "", nil
}

// ---------------------------------------------------------------------------
// v3(多卷)
// ---------------------------------------------------------------------------

// V3File 是一卷里的一条文件(srcRoot + rel 才能定位;**两棵树**)。
type V3File struct {
	SrcRoot string `json:"srcRoot"`
	Rel     string `json:"rel"`
	Size    int64  `json:"size"`
	Tree    string `json:"tree"`
}

// V3Part 是一卷的续传状态。构建器基础键:
//
//	index / state / sizePlanned / sizeBytes / uploadedBytes / doneSlices / files
//
// 运行时由 markPartMeta 改写 state∈{pending,uploading,ready} / sizeBytes / uploadedBytes;
// **首次声明**三键(declaredOnServer/declaredBytes/declaredSha)只在服务端**确实采纳**过
// 本次声明时补写(桌面端唯一写点:CCGSLCloudBackupParts.cpp:478-492)——
// 写早 = 本地谎报"服务端已握有该声明"。
type V3Part struct {
	Index         int      `json:"index"`
	State         string   `json:"state"`
	SizePlanned   int64    `json:"sizePlanned"`
	SizeBytes     int64    `json:"sizeBytes"`
	UploadedBytes int64    `json:"uploadedBytes"`
	DoneSlices    []int    `json:"doneSlices"`
	Files         []V3File `json:"files"`

	DeclaredOnServer bool   `json:"declaredOnServer,omitempty"`
	DeclaredBytes    int64  `json:"declaredBytes,omitempty"`
	DeclaredSHA      string `json:"declaredSha,omitempty"`
}

// V3Manifest 是包内清单的**输入**(续传路径凭它逐字节复现同一份清单 ——
// 缺了它重打包得到的卷会比首次声明少一份清单,续传自检直接判 part_declared_size_changed)。
type V3Manifest struct {
	ServerName   string         `json:"serverName"`
	ServerID     string         `json:"serverId"`
	Source       int            `json:"source"` // SelectionSource 的序号(0/1/2)
	UserIncludes []string       `json:"userIncludes"`
	Effective    map[string]any `json:"effective"`
	Content      map[string]any `json:"content,omitempty"`
}

// V3Meta 是多卷的续传元数据(version=3)。
type V3Meta struct {
	Version         int        `json:"version"` // 恒 3
	ID              string     `json:"id"`
	Server          string     `json:"server"`
	Name            string     `json:"name"`
	PlanFingerprint string     `json:"planFingerprint"`
	SizePlanned     int64      `json:"sizePlanned"`
	PartsPlanned    int        `json:"partsPlanned"`
	ExcludedCount   int64      `json:"excludedCount"`
	Manifest        V3Manifest `json:"manifest"`
	CloudInitJSON   string     `json:"cloudInitJson,omitempty"`
	Parts           []V3Part   `json:"parts"`
}

// SelectionSourceOrdinal 把本包的 SelectionSource 字符串折成桌面端枚举序号
// (core/CCGSLBackupFilter.h:383-387:BackupContent=0 / LegacyAutoSelection=1 / ContractDefaults=2)。
func SelectionSourceOrdinal(source string) int {
	switch source {
	case SourceBackupContent:
		return 0
	case SourceLegacyAutoSel:
		return 1
	default:
		return 2
	}
}

// SelectionSourceFromOrdinal 是反方向(读回 v3 meta 时用)。
func SelectionSourceFromOrdinal(n int) string {
	switch n {
	case 0:
		return SourceBackupContent
	case 1:
		return SourceLegacyAutoSel
	default:
		return SourceContractDefaults
	}
}

// NewV3MetaFromPlan 复刻 cloudPartsMetaFromPlan 的键集:
// 每卷 state 初值 "pending"、sizeBytes/uploadedBytes 0、doneSlices 空数组、files 齐全。
//
// selection 是本次**生效**的选择(含 level-name 缺口补判后的那一份);
// content 是 extra_data.backup_content 的原文投影(nil ⇒ 不写 content 键)。
func NewV3MetaFromPlan(id, serverName, displayName, serverID, source string,
	selection Selection, userIncludes []string, content map[string]any,
	plan *BackupPlan) *V3Meta {
	parts := make([]V3Part, 0, len(plan.Parts))
	for _, p := range plan.Parts {
		files := make([]V3File, 0, len(p.Files))
		for _, f := range p.Files {
			files = append(files, V3File{
				SrcRoot: f.SrcRoot, Rel: f.Rel, Size: f.Size, Tree: string(f.Tree),
			})
		}
		parts = append(parts, V3Part{
			Index: p.Index, State: "pending", SizePlanned: p.PlannedZipBytes,
			SizeBytes: 0, UploadedBytes: 0, DoneSlices: []int{}, Files: files,
		})
	}
	if userIncludes == nil {
		userIncludes = []string{}
	}
	return &V3Meta{
		Version: 3, ID: id, Server: serverName, Name: displayName,
		PlanFingerprint: PlanFingerprint(serverName, plan),
		SizePlanned:     plan.TotalBytes,
		PartsPlanned:    plan.PartCount,
		ExcludedCount:   plan.ExcludedCount,
		Manifest: V3Manifest{
			ServerName:   serverName,
			ServerID:     serverID,
			Source:       SelectionSourceOrdinal(source),
			UserIncludes: userIncludes,
			Effective:    selectionJSON(selection),
			Content:      content,
		},
		Parts: parts,
	}
}

// JSON 返回可写盘形态。
func (m *V3Meta) JSON() map[string]any { return structToMap(m) }

// ParseV3Meta 从原样 map 读出 v3;version < 3 ⇒ 错误(v2 不被认领 —— §1.4)。
func ParseV3Meta(raw map[string]any) (*V3Meta, error) {
	if intFromJSON(raw["version"]) < 3 {
		return nil, fmt.Errorf("不是 v3 续传元数据(version=%v)", raw["version"])
	}
	m := &V3Meta{
		Version:         intFromJSON(raw["version"]),
		ID:              stringFromJSON(raw["id"]),
		Server:          stringFromJSON(raw["server"]),
		Name:            stringFromJSON(raw["name"]),
		PlanFingerprint: stringFromJSON(raw["planFingerprint"]),
		SizePlanned:     int64FromJSON(raw["sizePlanned"]),
		PartsPlanned:    intFromJSON(raw["partsPlanned"]),
		ExcludedCount:   int64FromJSON(raw["excludedCount"]),
	}
	if m.ID == "" || !validCloudSafeID(m.ID) {
		return nil, errors.New("v3 续传元数据缺少合法 id")
	}
	if rawRecipe, present := raw["cloudInitJson"]; present {
		data, ok := rawRecipe.(string)
		if !ok || data == "" {
			return nil, errors.New("续传环境清单形状无效")
		}
		if _, err := ParseCloudInit([]byte(data)); err != nil {
			return nil, err
		}
		m.CloudInitJSON = data
	}
	if mf, ok := raw["manifest"].(map[string]any); ok {
		m.Manifest = V3Manifest{
			ServerName:   stringFromJSON(mf["serverName"]),
			ServerID:     stringFromJSON(mf["serverId"]),
			Source:       intFromJSON(mf["source"]),
			UserIncludes: stringSliceFromJSON(mf["userIncludes"]),
			Content:      mapFromJSON(mf["content"]),
		}
		if eff, ok := mf["effective"].(map[string]any); ok {
			m.Manifest.Effective = eff
		}
	}
	rawParts, _ := raw["parts"].([]any)
	for _, rp := range rawParts {
		obj, ok := rp.(map[string]any)
		if !ok {
			continue
		}
		p := V3Part{
			Index:            intFromJSON(obj["index"]),
			State:            stringFromJSON(obj["state"]),
			SizePlanned:      int64FromJSON(obj["sizePlanned"]),
			SizeBytes:        int64FromJSON(obj["sizeBytes"]),
			UploadedBytes:    int64FromJSON(obj["uploadedBytes"]),
			DoneSlices:       intSliceFromJSON(obj["doneSlices"]),
			DeclaredOnServer: boolFromJSON(obj["declaredOnServer"], false),
			DeclaredBytes:    int64FromJSON(obj["declaredBytes"]),
			DeclaredSHA:      stringFromJSON(obj["declaredSha"]),
		}
		if rawFiles, ok := obj["files"].([]any); ok {
			for _, rf := range rawFiles {
				fo, ok := rf.(map[string]any)
				if !ok {
					continue
				}
				p.Files = append(p.Files, V3File{
					SrcRoot: stringFromJSON(fo["srcRoot"]),
					Rel:     stringFromJSON(fo["rel"]),
					Size:    int64FromJSON(fo["size"]),
					Tree:    stringFromJSON(fo["tree"]),
				})
			}
		}
		m.Parts = append(m.Parts, p)
	}
	return m, nil
}

// FindV3MetaByFingerprint 复刻 cloudFindPartsMetaByFingerprint:按 planFingerprint 认领
// 可续传的 meta(v2 不认领)。
func FindV3MetaByFingerprint(dataDir, fingerprint string) (string, *V3Meta) {
	if fingerprint == "" {
		return "", nil
	}
	for _, id := range ListUploadMetaIDs(dataDir) {
		raw, err := ReadUploadMeta(dataDir, id)
		if err != nil {
			continue
		}
		m, err := ParseV3Meta(raw)
		if err != nil {
			continue
		}
		if m.PlanFingerprint == fingerprint {
			return id, m
		}
	}
	return "", nil
}

// PartByIndex 取某一卷的状态。
func (m *V3Meta) PartByIndex(index int) (V3Part, bool) {
	for _, p := range m.Parts {
		if p.Index == index {
			return p, true
		}
	}
	return V3Part{}, false
}

// SetPart 就地替换某一卷的状态。
func (m *V3Meta) SetPart(p V3Part) {
	for i := range m.Parts {
		if m.Parts[i].Index == p.Index {
			m.Parts[i] = p
			return
		}
	}
	m.Parts = append(m.Parts, p)
}

// MarkPartMeta 复刻 markPartMeta:改写 state / sizeBytes / uploadedBytes(与 doneSlices)。
// state ∈ pending → uploading → ready。
func (m *V3Meta) MarkPartMeta(index int, state string, sizeBytes, uploadedBytes int64, doneSlices []int) {
	p, ok := m.PartByIndex(index)
	if !ok {
		p = V3Part{Index: index}
	}
	if state != "" {
		p.State = state
	}
	p.SizeBytes = sizeBytes
	p.UploadedBytes = uploadedBytes
	if doneSlices != nil {
		p.DoneSlices = append([]int(nil), doneSlices...)
	} else if p.DoneSlices == nil {
		p.DoneSlices = []int{}
	}
	m.SetPart(p)
}

// AdoptDeclaration 是**首次声明三键的唯一写点**:只有服务端**确实采纳**过本次声明
// (partInitAdoptedDeclaration)才允许写。写早 = 本地谎报"服务端已握有该声明",
// 后果是按一个服务端并不认的大小发分片 ⇒ 400 size_mismatch。
func (m *V3Meta) AdoptDeclaration(index int, sizeBytes int64, sha256Hex string) {
	p, ok := m.PartByIndex(index)
	if !ok {
		p = V3Part{Index: index}
	}
	p.DeclaredOnServer = true
	p.DeclaredBytes = sizeBytes
	p.DeclaredSHA = sha256Hex
	m.SetPart(p)
}

// PartDeclOf 读出某一卷的首次声明(判据的唯一输入)。
func (m *V3Meta) PartDeclOf(index int) PartDeclView {
	p, ok := m.PartByIndex(index)
	if !ok {
		return PartDeclView{}
	}
	return PartDeclView{
		DeclaredOnServer: p.DeclaredOnServer,
		DeclaredBytes:    p.DeclaredBytes,
		DeclaredSHA:      p.DeclaredSHA,
	}
}

// 续传拒绝的两条原因串(裁决 §7-M3;UI 只提供「放弃并删除」,**绝不假装续传**)。
// ErrNoLocalPlan / ErrBadLocalPlanPrefix 定义在 plan.go。

// PlanFromV3Meta 按 meta 重建可续传的计划(桌面端 planFromMeta)。
// 任何形状不符 ⇒ 错误(调用方加 `bad_local_plan: ` 前缀),**绝不用半份计划去发分片**。
func PlanFromV3Meta(m *V3Meta) (*BackupPlan, error) {
	if m == nil {
		return nil, errors.New("续传元数据为空")
	}
	if len(m.Parts) == 0 {
		return nil, errors.New("续传元数据里没有 parts[]")
	}
	if m.PartsPlanned > 0 && len(m.Parts) != m.PartsPlanned {
		return nil, fmt.Errorf("partsPlanned=%d 与 parts[] 长度 %d 不一致",
			m.PartsPlanned, len(m.Parts))
	}
	plan := &BackupPlan{PartBytes: 0, MaxParts: len(m.Parts), PartCount: len(m.Parts)}
	var total, sum int64
	for i, p := range m.Parts {
		if p.Index <= 0 {
			return nil, fmt.Errorf("第 %d 卷缺少 index", i+1)
		}
		if len(p.Files) == 0 {
			return nil, fmt.Errorf("第 %d 卷的 files[] 为空(无法重打包)", p.Index)
		}
		part := PlannedPart{Index: p.Index, PlannedZipBytes: p.SizePlanned}
		for _, f := range p.Files {
			if strings.TrimSpace(f.SrcRoot) == "" || strings.TrimSpace(f.Rel) == "" {
				return nil, fmt.Errorf("第 %d 卷有一条文件缺少 srcRoot/rel", p.Index)
			}
			part.Files = append(part.Files, PlanEntry{
				SrcRoot: f.SrcRoot, Rel: f.Rel, Size: f.Size, Tree: Tree(f.Tree),
				ArchivePath: archivePathFromV3File(f),
			})
			part.RawBytes += f.Size
		}
		plan.Parts = append(plan.Parts, part)
		total += part.RawBytes
		sum += part.PlannedZipBytes
	}
	plan.TotalBytes = total
	plan.ExcludedCount = m.ExcludedCount
	if m.SizePlanned > 0 && sum != m.SizePlanned {
		return nil, fmt.Errorf("planFingerprint 对应的大小计划不一致:Σ planned=%d != sizePlanned=%d",
			sum, m.SizePlanned)
	}
	plan.OK = true
	return plan, nil
}

// archivePathFromV3File 由 (tree, srcRoot, rel) 推出包内路径:
// serverconfig 树在包内**带** `serverconfig/<name>/` 前缀(单卷形态;
// 多卷形态见 B1 §5.3 —— 落点判定在恢复侧,不在打包侧)。
func archivePathFromV3File(f V3File) string {
	if Tree(f.Tree) == TreeServerConfig {
		// srcRoot 的末段就是服务器名(serverconfig/<name>/),与打包侧一致。
		return "serverconfig/" + baseName(strings.ReplaceAll(f.SrcRoot, `\`, "/")) + "/" + f.Rel
	}
	return f.Rel
}

// ---------------------------------------------------------------------------
// 「字节水位 → 已完成片」——唯一实现(桌面端纪律 43)
// ---------------------------------------------------------------------------

// SlicesFromWatermark 复刻 cloudSlicesFromWatermark(CCGSLCloudUploadDetail.h:371-382):
//
//	k = floor(uploadedBytes / sliceSize),已完成片 = 1..min(k, sliceCount)
//
// 负数/零片大小/零片数的入参一律回空表(绝不回负数片号)。
// ⚠ 多卷路径**必须**走这里:真服务端在 parts/{i}/init 上从不发 uploadedSlices,
// 只认那个字段就等于"被中断的分卷整卷重传"(桌面端第 16 次构建修 A2)。
func SlicesFromWatermark(uploadedBytes, sliceSize int64, sliceCount int) []int {
	out := []int{}
	if uploadedBytes <= 0 || sliceSize <= 0 || sliceCount <= 0 {
		return out
	}
	whole := uploadedBytes / sliceSize
	if whole > int64(sliceCount) {
		whole = int64(sliceCount)
	}
	for n := 1; n <= int(whole); n++ {
		out = append(out, n)
	}
	return out
}

// MergeSlices 取并集并排序(桌面端把"本地 meta 记的已完成片"与"服务端水位反推的片"并起来)。
func MergeSlices(lists ...[]int) []int {
	seen := map[int]bool{}
	out := []int{}
	for _, list := range lists {
		for _, n := range list {
			if n <= 0 || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// PartInitReceipt 是该卷 init 的**只读回执**(桌面端 PartInitReceipt)。
type PartInitReceipt struct {
	OK              bool
	UploadedBytes   int64
	SizeEchoPresent bool
	SizeEchoBytes   int64
	ResetEvidence   bool
	SessionExisted  bool
	Reused          bool
}

// ParsePartInitReceipt 只读 init 回执里参与判据的键。
//
// ⚠ `resetBytes` **恒在**(未重启时 0)⇒ 判据必须**按值**(桌面端第 16 次构建修 A1:
// 曾经写成"键在不在"的存在性测试 ⇒ 恒真 ⇒ 重置分支把服务端如实上报的水位强制归零)。
func ParsePartInitReceipt(receipt map[string]any, ok bool) PartInitReceipt {
	r := PartInitReceipt{OK: ok}
	if receipt == nil {
		return r
	}
	r.UploadedBytes = int64FromJSON(receipt["uploadedBytes"])
	if raw, present := receipt["sizeBytes"]; present {
		if _, isNum := raw.(float64); isNum {
			r.SizeEchoPresent = true
			r.SizeEchoBytes = int64FromJSON(raw)
		}
	}
	r.SessionExisted = boolFromJSON(receipt["sessionExisted"], false)
	r.Reused = boolFromJSON(receipt["reuse"], false)
	r.ResetEvidence = boolFromJSON(receipt["restarted"], false) ||
		boolFromJSON(receipt["reset"], false) ||
		int64FromJSON(receipt["resetBytes"]) > 0
	return r
}

// AdoptedDeclaration 复刻 partInitAdoptedDeclaration:
//
//	① 回执明确重置(restarted/reset/resetBytes>0)⇒ 认 —— 但要求自洽:重置必须同时把水位归零;
//	② 否则必须由"echo 的 sizeBytes == 本次声明 && 水位为 0"来证明服务端按本次声明从头开始;
//	③ 其余一律不认(尤其"回执没有 sizeBytes、水位仍是旧值"这种)⇒ 调用方必须停下,一个分片都不发。
func AdoptedDeclaration(r PartInitReceipt, wantBytes int64) bool {
	if !r.OK {
		return false
	}
	if r.ResetEvidence {
		return r.UploadedBytes == 0
	}
	return r.SizeEchoPresent && wantBytes > 0 && r.SizeEchoBytes == wantBytes && r.UploadedBytes == 0
}

// ---------------------------------------------------------------------------
// 小工具(JSON 形状容错;与 manifest.go 的同名工具同口径)
// ---------------------------------------------------------------------------

func structToMap(v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func intSliceFromJSON(v any) []int {
	out := []int{}
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, item := range arr {
		n := intFromJSON(item)
		if n > 0 {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

func stringSliceFromJSON(v any) []string {
	out := []string{}
	arr, ok := v.([]any)
	if !ok {
		return out
	}
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func mapFromJSON(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}
