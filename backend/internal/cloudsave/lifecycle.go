package cloudsave

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
)

// 生命周期:列举 / 改名 / 删除 / 放弃 / 保留策略。
//
// 权威:侦察报告 B1 §4.2、§5.1、§6 与桌面端
//
//	core/CCGSLCloudBackupStore.cpp:290-375  ← 分页跟随 `next`(上限 50 页)+ 缺 items 即报错
//	core/CCGSLCloudBackupStore.cpp:118-130  ← newerFirst 排序
//	core/CCGSLCloudBackupStore.cpp:435-489  ← deleteOnServer(404 也算成功;只读 note)
//	core/CCGSLCloudScheduler.cpp:355-375    ← enforceKeepCount
//	core/CCGSLCloudBackupParts.cpp:280-310  ← abandonPartsUpload(「放弃并删除」= DELETE + 清本地残留)

// ListPageSize 是每页条数(服务端上限 200,超出被夹取)。
const ListPageSize = coreyun.BackupListMaxLimit

// MaxListPages 是分页上限(200 × 50 = 10000 份)。**到上限还有游标 ⇒ 报错**,不静默截断。
const MaxListPages = 50

// 列举/改名的固定文案。
const (
	// ErrListPaginationPrefix 是"页数超过上限"的原因串前缀(桌面端逐字)。
	ErrListPaginationPrefix = "list pagination exceeded "
	// ErrListMissingItems 是"响应缺 items 数组"的原因串(桌面端逐字;**不会清空本地历史**)。
	ErrListMissingItems = "bad list response: missing items array (不会清空本地历史)"
	// ErrRenameInvalid 是名字不合法时的文案(B1 §5.1 的确认弹窗原文)。
	ErrRenameInvalid = "名字长度 1..80 个字符,不能包含控制字符。"
	// RenameNameMax 是显示名长度上限(字符数)。
	RenameNameMax = 80
)

// BackupRecord 是清单里我们认得的一条记录(桌面端 CloudBackupStore::recordFromJson)。
//
// 键名与本地历史文件逐字相同(见 BackupHistory)。
type BackupRecord struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Server     string `json:"server"`
	State      string `json:"state"`
	CreatedAt  string `json:"createdAt"`
	SizeBytes  int64  `json:"sizeBytes"`
	SHA256     string `json:"sha256"`
	PartCount  int    `json:"partCount"`
	PartsReady int    `json:"partsReady"`
	// Note 是服务端附在这一份备份上的**给人看的原话**(可选:服务端没有就**不出现**
	// 这个键 —— `omitempty` 保证既有 JSON 键一个都不变,纯增量)。
	//
	// ⚠ 与 DELETE/放弃回执里的 `note` 同一条纪律:只有 `note` 是文案,
	// `remoteDelete` 那类机器令牌**绝不能**当文案显示。
	Note string `json:"note,omitempty"`
}

// RecordFromSummary 把远端详情折成本地记录。
func RecordFromSummary(s coreyun.BackupSummary) BackupRecord {
	return BackupRecord{
		ID: s.ID, Name: s.Name, Server: s.Server, State: s.State, CreatedAt: s.CreatedAt,
		SizeBytes: s.SizeBytes, SHA256: s.SHA256,
		PartCount: len(s.Parts), PartsReady: countReadyParts(s.Parts),
		Note: s.Note,
	}
}

func countReadyParts(parts []coreyun.BackupPart) int {
	n := 0
	for _, p := range parts {
		if p.State == "ready" {
			n++
		}
	}
	return n
}

// NewerFirst 是**新→旧**排序(桌面端 newerFirst):
// createdAt 字符串倒序(字典序 = 时间序)、空时间戳排最后、同时间按 id 倒序。
func NewerFirst(records []BackupRecord) {
	sort.SliceStable(records, func(i, j int) bool {
		a, b := records[i], records[j]
		if a.CreatedAt != b.CreatedAt {
			if a.CreatedAt == "" {
				return false
			}
			if b.CreatedAt == "" {
				return true
			}
			return a.CreatedAt > b.CreatedAt
		}
		return a.ID > b.ID
	})
}

// ListResult 是一次完整列举的结果。
type ListResult struct {
	Records []BackupRecord
	Pages   int
	Error   string
}

// ListAll 跟随 `next` 游标把全部页并起来(A 域)。
//
// 三条硬要求(桌面端第 16 次构建的审计点名):
//   - 游标是 base64.RawURLEncoding 的**不透明串**:原样透传,不二次编解码;
//   - 缺 `items` ⇒ **报错,绝不用空数组覆盖本地历史**;
//   - 到页数上限还有游标 ⇒ **明确报错**,不静默截断。
func ListAll(ctx context.Context, c *coreyun.Client, token string) ListResult {
	out := ListResult{}
	if c == nil {
		out.Error = "云客户端未初始化"
		return out
	}
	cursor := ""
	for page := 0; page < MaxListPages; page++ {
		res := c.ListBackups(ctx, token, ListPageSize, cursor)
		out.Pages++
		if !res.OK {
			out.Error = res.Error
			return out
		}
		for _, item := range res.Items {
			rec := RecordFromSummary(item)
			if rec.ID != "" {
				out.Records = append(out.Records, rec)
			}
		}
		cursor = res.Next
		if cursor == "" {
			NewerFirst(out.Records)
			return out
		}
		if page+1 == MaxListPages {
			out.Error = fmt.Sprintf("%s%d pages", ErrListPaginationPrefix, MaxListPages)
			return out
		}
	}
	// 逻辑上到不了(page 循环内已处理上限)。
	out.Error = fmt.Sprintf("%s%d pages", ErrListPaginationPrefix, MaxListPages)
	return out
}

// ListByServer 取某台服务器下的记录(新→旧;保留策略用)。
func ListByServer(records []BackupRecord, server string) []BackupRecord {
	out := []BackupRecord{}
	for _, r := range records {
		if r.Server == server {
			out = append(out, r)
		}
	}
	NewerFirst(out)
	return out
}

// ValidateBackupName 校验显示名:1..80 **字符**(不是字节)、不许控制字符
// (桌面端 UI 原文:「名字长度 1..80 个字符,不能包含控制字符。」)。
func ValidateBackupName(name string) string {
	if name == "" || utf8.RuneCountInString(name) > RenameNameMax {
		return ErrRenameInvalid
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return ErrRenameInvalid
		}
	}
	return ""
}

// Rename 改显示名(PATCH /api/v1/backups/{id},**A 域**;接受 200/204)。
func Rename(ctx context.Context, c *coreyun.Client, token, id, name string) string {
	if !coreyun.ValidCloudID(id) {
		return "备份 id 不合法"
	}
	if msg := ValidateBackupName(name); msg != "" {
		return msg
	}
	status, errText := c.RenameBackup(ctx, token, id, name)
	if errText != "" {
		return ConflictOrDefault(status, errText)
	}
	return ""
}

// DeleteResult 是一次删除的结果。
type DeleteResult struct {
	OK     bool
	Note   string // 服务端`note`**原话**(给人看的);remoteDelete 是机器令牌,**绝不**当文案
	Status int
	Error  string
}

// Delete 删除一份备份(DELETE /api/v1/backups/{id},**A 域**)。
// **404 视为成功**(幂等);`note` 原文直接给用户看,`remoteDelete` 不作为文案回退。
func Delete(ctx context.Context, c *coreyun.Client, token, id string) DeleteResult {
	out := DeleteResult{}
	if !coreyun.ValidCloudID(id) {
		out.Error = "备份 id 不合法"
		return out
	}
	note, _ /* remoteDelete:机器令牌,不当文案 */, status, err := c.DeleteBackup(ctx, token, id)
	if err != nil {
		out.Status = status
		out.Error = ConflictOrDefault(status, err.Error())
		return out
	}
	out.OK = true
	out.Note = note
	out.Status = status
	return out
}

// Abandon 放弃一份**未完成**的备份(「放弃并删除」):
//
//	① DELETE /api/v1/backups/{id}(404 视为成功);
//	② 清本地残留:续传元数据(v2/v3 同名文件)+ 该备份的 staging 目录与卷 zip。
//
// 服务端那一步失败时**不**清本地(用户还能重试),文案里说清"云端没删掉"。
func Abandon(ctx context.Context, c *coreyun.Client, token, dataDir string, id string,
	tempRoot string, partIndexes []int, serverName string) DeleteResult {
	out := Delete(ctx, c, token, id)
	if !out.OK {
		out.Error = "放弃失败(云端删除没有成功):" + out.Error
		return out
	}
	ClearLocalResidue(dataDir, id, tempRoot, partIndexes, serverName)
	return out
}

// ClearLocalResidue 清一份备份的本地残留(续传元数据 + staging/卷 zip + 该上传自己的卷 zip)。**幂等**。
//
// staging 目录名由 (serverName, partIndex, pid) 决定,而 pid 未知 ⇒ 这里按前缀扫
// `stage_<sanitized>_*_p<NNN>/` 并把**名字匹配到的**删掉(只删白名单形状,不递归别处)。
//
// 卷 zip(`part_<NNN>_<ms>.zip`)直接躺在 tempRoot 下、文件名里**没有**服务器名,
// 所以"这份上传自己的卷 zip"必须**逐条取证**才能删(见 removeOwnVolumeZips):
//   - 名字里的卷号必须是这份上传自己的卷号;v2 更严 —— 元数据里点名了那个文件;
//   - zip 里**自己带的**包内清单必须证明它属于这台服务器/这个卷号/这个卷数(服务端/别的
//     服务器的同名文件删不得);
//   - 文件必须落在**这份上传活着的时间窗**内(晚于元数据最后一次写盘 ⇒ 属于更晚的另一次
//     上传,不删)。
//
// 取不到证 ⇒ **保留**(宁可少删,不可误删);>24h 的崩溃回收器仍会兜底清掉。
func ClearLocalResidue(dataDir, id string, tempRoot string, partIndexes []int, serverName string) {
	// 先把"这份上传是谁"读出来(元数据下面就要删)。读不出来 ⇒ 只按调用方给的参数清。
	var own ownUploadIdentity
	if raw, err := ReadUploadMeta(dataDir, id); err == nil {
		if intFromJSON(raw["version"]) >= 3 {
			if meta, perr := ParseV3Meta(raw); perr == nil {
				own.serverName = meta.Server
				own.serverID = meta.Manifest.ServerID
				own.partCount = len(meta.Parts)
				for _, p := range meta.Parts {
					own.partIndexes = append(own.partIndexes, p.Index)
				}
			}
		} else if meta, perr := ParseV2Meta(raw); perr == nil {
			own.serverName = meta.Server
			own.singleVolumeZip = meta.Path // v2 元数据**点名**了它自己那份 zip
		}
	}
	if p := UploadMetaPath(dataDir, id); own.sessionEnd.IsZero() {
		if st, err := os.Stat(p); err == nil {
			own.sessionEnd = st.ModTime() // 纳秒精度(见 ownUploadIdentity.sessionEnd 注释)
		}
	}
	if strings.TrimSpace(serverName) != "" {
		own.serverName = serverName // 调用方显式给的优先
	}
	if len(partIndexes) > 0 {
		own.partIndexes = append([]int(nil), partIndexes...)
	}
	_ = RemoveUploadMeta(dataDir, id)
	if tempRoot == "" {
		tempRoot = CloudBackupTempDir(dataDir)
	}
	if strings.TrimSpace(serverName) == "" && own.serverName == "" {
		// 服务器名未知 ⇒ **只清元数据**,不扫 staging/卷 zip:清理器宁可少删,不可误删
		// (staging 目录名只由 sanitized 服务器名决定,猜错就会删到别的服务器)。
		return
	}
	removeOwnVolumeZips(tempRoot, own)
	safe := StageServerName(own.serverName)
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		return
	}
	wantedParts := map[int]bool{}
	for _, i := range own.partIndexes { // 元数据里的卷号优先(调用方给的已在上面并进来)
		if i > 0 {
			wantedParts[i] = true
		}
	}
	prefix := StageDirPrefix + safe + "_"
	for _, e := range entries {
		name := e.Name()
		nameMatch := false
		if len(wantedParts) == 0 {
			// 不知道卷号 ⇒ 只删**同名服务器**的 staging(宁可少删)。
			nameMatch = strings.HasPrefix(name, prefix)
		} else if strings.HasPrefix(name, prefix) {
			for idx := range wantedParts {
				if strings.HasSuffix(name, fmt.Sprintf("_p%03d", idx)) {
					nameMatch = true
					break
				}
			}
		}
		if !nameMatch {
			continue
		}
		_ = os.RemoveAll(filepath.Join(tempRoot, name))
	}
}

// ownUploadIdentity 是"这份上传是谁"的取证素材(ClearLocalResidue 用它判定卷 zip 归属)。
type ownUploadIdentity struct {
	serverName      string
	serverID        string
	partIndexes     []int
	partCount       int
	singleVolumeZip string
	// sessionEnd 是这份上传最后一次写盘的时刻(v3/v2 元数据的 mtime;零值 = 未知)。
	//
	// ⚠ 必须保留**纳秒精度**:截断到毫秒再比较时,"与元数据最后一次写盘落在同一毫秒"的
	// 文件会被判成"这次上传的" ⇒ 误删更晚那份上传的卷 zip(实测 3% 的误删窗口:
	// 测试夹具里诱饵与元数据写盘同毫秒,30 次跑出 1 次误删)。判据改成
	// "严格早于 sessionEnd 才算这一份的" ⇒ 同一毫秒/更晚的一律保留(宁可少删)。
	sessionEnd time.Time
}

// removeOwnVolumeZips 删掉**这份上传自己的**卷 zip(`part_<NNN>_<ms>.zip`,直接躺在 tempRoot 下)。
//
// 为什么不能按前缀一把梭:文件名里既没有上传 id 也没有服务器名,而 tempRoot 是所有服务器共用的
// ⇒ 按 `part_001_*` 删会删到**别的服务器/另一次上传**正在用的卷 zip。逐条取证:
//
//	① 名字严格是 `part_<3 位卷号>_<毫秒>.zip`,卷号 ∈ 这份上传自己的卷号;
//	   v2(单卷)更严:只认元数据里**点名的那个文件**;
//	② zip 内自带的包内清单(`CCGSLBackupManifest.json`)必须证明它属于这台服务器
//	   (server_name / server_id)+ 这个卷号(+ 卷数,若已知)——这是"文件自己说它是谁的";
//	③ 文件 mtime **严格早于**这份上传最后一次写盘(元数据 mtime)⇒ 落在**这次上传活着的
//	   时间窗**内;同一毫秒或更晚 = 更晚的另一次上传的文件,**不删**(纳秒精度比较,见
//	   ownUploadIdentity.sessionEnd)。
//
// 取不到证(读不出清单/名字不符/时间窗不符)⇒ **保留**(宁可少删,不可误删)。
// 不做任何递归删除;只删 tempRoot 直属的、名字严格匹配的普通文件。
func removeOwnVolumeZips(tempRoot string, own ownUploadIdentity) {
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		return
	}
	// v2:元数据点名的那一份(只有它)。
	if own.singleVolumeZip != "" {
		p := filepath.Clean(own.singleVolumeZip)
		if filepath.Dir(p) == filepath.Clean(tempRoot) && ownVolumeZipInSession(p, own) {
			if idx, ok := partIndexOfZipName(filepath.Base(p)); ok &&
				ownVolumeZipMatches(p, own, idx) {
				_ = os.Remove(p)
			}
		}
	}
	if len(own.partIndexes) == 0 {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		idx, ok := partIndexOfZipName(name)
		if !ok || !containsInt(own.partIndexes, idx) {
			continue
		}
		full := filepath.Join(tempRoot, name)
		st, serr := os.Stat(full)
		if serr != nil || st.IsDir() {
			continue
		}
		if !ownVolumeZipInSession(full, own) {
			continue // 与本次上传同期或更晚(另一次上传留下的)⇒ 不是这一份的
		}
		if !ownVolumeZipMatches(full, own, idx) {
			continue
		}
		_ = os.Remove(full)
	}
}

// ownVolumeZipInSession 判定一个卷 zip 是否落在这次上传**活着的时间窗**内:
// 文件 mtime 必须**严格早于**元数据最后一次写盘(纳秒精度)。
//
// 取不到元数据 mtime(零值)⇒ 无时间窗可判 ⇒ **保守放行**(false):
// 不能证明属于这份上传就不删(宁可少删;>24h 的崩溃回收器仍会兜底)。
func ownVolumeZipInSession(fullPath string, own ownUploadIdentity) bool {
	if own.sessionEnd.IsZero() {
		return false
	}
	st, err := os.Stat(fullPath)
	if err != nil || st.IsDir() {
		return false
	}
	return st.ModTime().Before(own.sessionEnd)
}

// ownVolumeZipMatches 用**包内清单**证明这个卷 zip 属于 `own`(读不出/对不上 ⇒ false)。
func ownVolumeZipMatches(fullPath string, own ownUploadIdentity, index int) bool {
	m, errText := ReadZipManifest(fullPath)
	if errText != "" || m == nil {
		return false
	}
	if index > 0 && m.PartIndex != index {
		return false
	}
	if own.partCount > 0 && m.PartCount > 0 && m.PartCount != own.partCount {
		return false
	}
	if own.serverName != "" && m.ServerName != "" && m.ServerName != own.serverName {
		return false
	}
	if own.serverID != "" && m.ServerID != "" && m.ServerID != own.serverID {
		return false
	}
	// 服务器名与 server_id 都取不到证 ⇒ 不算证明(宁可少删)。
	return own.serverName != "" || own.serverID != ""
}

// partIndexOfZipName 解 `part_<3 位卷号>_<毫秒>.zip`(只看形状,不看内容)。
func partIndexOfZipName(name string) (int, bool) {
	if !isPartZipName(name) {
		return 0, false
	}
	body := strings.TrimSuffix(strings.TrimPrefix(name, PartZipPrefix), ".zip")
	us := strings.LastIndexByte(body, '_')
	if us != 3 { // 卷号固定 3 位(PartZipName 的形状)
		return 0, false
	}
	digits := body[:us]
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0, false
	}
	return n, true
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// KeepCountNotes 是保留策略的执行记录(与桌面端 notes 同形:pruned=/prune-failed=)。
type KeepCountNotes []string

// EnforceKeepCount 复刻 enforceKeepCount:保留**最新 N 份**,从第 N 条起删更旧的。
//
//	keepCount <= 0 ⇒ 不限制(直接返回);
//	records 必须是**该服务器**的记录(调用方用 ListByServer 过滤;新→旧)。
//
// 每条记 `pruned=<短id>` 或 `prune-failed=<短id>(原因)` —— 与桌面端逐字同形。
func EnforceKeepCount(ctx context.Context, c *coreyun.Client, token string,
	keepCount int, records []BackupRecord) KeepCountNotes {
	notes := KeepCountNotes{}
	if keepCount <= 0 {
		return notes // 0/负数 = 不限制保留份数
	}
	if len(records) <= keepCount {
		return notes
	}
	for i := keepCount; i < len(records); i++ {
		res := Delete(ctx, c, token, records[i].ID)
		if res.OK {
			notes = append(notes, "pruned="+ShortID(records[i].ID))
			continue
		}
		notes = append(notes, "prune-failed="+ShortID(records[i].ID)+"("+res.Error+")")
	}
	return notes
}

// ShortID 是 id 的短形态(日志/notes 用;桌面端 cloudShortId)。
func ShortID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

// ---------------------------------------------------------------------------
// 本地历史(<data>/CCGSL/cloud_backups.json)
// ---------------------------------------------------------------------------

// BackupHistory 是本地缓存文件:`{"version":1,"backups":[…],"auto":{…}}`。
//
// ⚠ 纪律:列举失败(**缺 items / 分页超限 / 网络错**)**绝不**覆盖这个文件 ——
// 只有"一次完整成功的列举"才 Replace。
type BackupHistory struct {
	// Version 恒 1(桌面端 kFileVersion)。
	Version int `json:"version"`
	// Backups 是清单记录(新→旧)。
	Backups []BackupRecord `json:"backups"`
	// Auto 是自动备份配置与上次运行记录(原文保留,不在本切片解析)。
	Auto map[string]any `json:"auto,omitempty"`
	// Extra 保留本文件里我们不认识的顶层键(**绝不**因为重写而丢用户数据)。
	Extra map[string]json.RawMessage `json:"-"`
}

// HistoryPath 是本地历史的路径(<data>/CCGSL/cloud_backups.json)。
func HistoryPath(dataDir string) string {
	return filepath.Join(UploadMetaDir(dataDir), "cloud_backups.json")
}

// LoadHistory 读本地历史;文件不存在/坏 ⇒ 空历史(绝不抛)。
func LoadHistory(dataDir string) *BackupHistory {
	h := &BackupHistory{Version: 1, Backups: []BackupRecord{}, Extra: map[string]json.RawMessage{}}
	raw, err := os.ReadFile(HistoryPath(dataDir))
	if err != nil {
		return h
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return h
	}
	for k, v := range top {
		switch k {
		case "version":
			var n int
			if json.Unmarshal(v, &n) == nil && n > 0 {
				h.Version = n
			}
		case "backups":
			_ = json.Unmarshal(v, &h.Backups)
		case "auto":
			_ = json.Unmarshal(v, &h.Auto)
		default:
			h.Extra[k] = v
		}
	}
	if h.Backups == nil {
		h.Backups = []BackupRecord{}
	}
	return h
}

// Save 原子写回(同目录 tmp + rename)。Extra 里的未知键原样保留。
func (h *BackupHistory) Save(dataDir string) error {
	out := map[string]any{"version": h.Version, "backups": h.Backups}
	if h.Version == 0 {
		out["version"] = 1
	}
	if h.Auto != nil {
		out["auto"] = h.Auto
	}
	for k, v := range h.Extra {
		out[k] = v
	}
	path := HistoryPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(out, "", "  ")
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

// RefreshHistory 拉一次完整清单并**成功时才**覆盖本地历史。
// 返回 (记录, 页面数, 错误串);出错时**磁盘上的历史一个字节都不动**。
func RefreshHistory(ctx context.Context, c *coreyun.Client, token, dataDir string) ([]BackupRecord, int, string) {
	res := ListAll(ctx, c, token)
	if res.Error != "" {
		return nil, res.Pages, res.Error
	}
	h := LoadHistory(dataDir)
	h.Backups = res.Records
	if err := h.Save(dataDir); err != nil {
		return res.Records, res.Pages, "写本地历史失败: " + err.Error()
	}
	return res.Records, res.Pages, ""
}
