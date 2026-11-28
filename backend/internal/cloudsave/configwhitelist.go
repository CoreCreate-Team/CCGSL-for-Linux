package cloudsave

import (
	"sort"
	"strconv"
)

// 每服务器配置的**键白名单**(桌面端 core/CCGSLConfigWhitelist.h/.cpp:9-200 的 Go 形态)。
//
// # 三条语义(用户可见行为,判据逐条钉住)
//
//  1. **白名单 = 默认拒绝**:表里没有的键**一律不进包**(并记进审计,不静默)。
//  2. 表里 decision == NeverBackUp 的键(机器相关路径 / 本机记账 / 运行期状态):
//     既不进包,恢复侧也**不许**被包内同名键覆盖。
//  3. 凭据形状另有一条**形状级**兜底:任何键名命中 secret 形状、或任何字符串值出现
//     `token=`/`Bearer ` 这类形态 ⇒ 判为违规(负向断言 = "令牌不进包")。
//
// ⚠ Linux 面板的每服配置文件(`serverconfig/<name>/CCGSLServerConfig.json`)键集与桌面端
// 不同(B1 §8「每服务器配置投影」末列:「未登记键不进包的判定要按 Linux 自己的键表重做」)。
// 因此本包只定义**规则类型 + 判定/投影实现**,**表本身**(17 行)由面板侧提供
// —— 见 internal/server/configwhitelist.go(那是"面板存每服务器配置"的地方)。
//
// 表行的 KeyPath 一律是**桌面端的点分键路径**(与 CCGSLConfigWhitelist.cpp 的 kTable
// 逐字一致,满足"键名级一致"的 parity 要求);LinuxKey 是同一个语义在面板配置文件里的
// 键("" = 面板没有对应键 ⇒ 包内允许出现但不落地,只记审计)。

// ConfigKeyDecision 是白名单判定(与桌面端 ConfigKeyDecision 同值域)。
type ConfigKeyDecision int

const (
	// ConfigKeyBackUp = 进包(每条都写清"为什么它是可携带的")。
	ConfigKeyBackUp ConfigKeyDecision = iota
	// ConfigKeyNeverBackUp = 绝不进包(机器相关路径 / 本机记账 / 运行期状态 / 凭据类)。
	ConfigKeyNeverBackUp
)

func (d ConfigKeyDecision) String() string {
	if d == ConfigKeyBackUp {
		return "BackUp"
	}
	return "NeverBackUp"
}

// ConfigKeyRule 是白名单表的一行。
type ConfigKeyRule struct {
	// KeyPath 是桌面端点分路径("name" / "extra_data.backup_content")。
	KeyPath string
	// LinuxKey 是面板每服配置里的对应键("" = 无对应键)。
	LinuxKey string
	Decision ConfigKeyDecision
	// Reason 是人话依据(可显示;不含凭据)。
	Reason string
	// Source 是依据出处(代码事实优先)。
	Source string
}

// ConfigUnlistedReason 是"表里没有这个键"的原因串(桌面端逐字:
// core/CCGSLConfigWhitelist.cpp:183-186)。
const ConfigUnlistedReason = "未登记键(白名单默认拒绝:没写进表就不进包)"

// ConfigKeyTable 是一份键白名单(行序 = 判定/审计的稳定序)。
type ConfigKeyTable struct {
	rules []ConfigKeyRule
}

// NewConfigKeyTable 造一份表(行序原样保留:计划行与审计行的顺序因此稳定)。
func NewConfigKeyTable(rules []ConfigKeyRule) ConfigKeyTable {
	return ConfigKeyTable{rules: append([]ConfigKeyRule(nil), rules...)}
}

// Rules 返回表的一份副本。
func (t ConfigKeyTable) Rules() []ConfigKeyRule {
	return append([]ConfigKeyRule(nil), t.rules...)
}

// Len 是表长(桌面端 17)。
func (t ConfigKeyTable) Len() int { return len(t.rules) }

// Decision 按**桌面端点分键路径**查判定;表里没有 ⇒ NeverBackUp + 未登记原因。
func (t ConfigKeyTable) Decision(keyPath string) ConfigKeyRule {
	for _, r := range t.rules {
		if r.KeyPath == keyPath {
			return r
		}
	}
	return ConfigKeyRule{KeyPath: keyPath, Decision: ConfigKeyNeverBackUp,
		Reason: ConfigUnlistedReason, Source: "ConfigKeyTable.Decision(白名单默认拒绝)"}
}

// RuleForLinuxKey 按**面板键**查表行。
func (t ConfigKeyTable) RuleForLinuxKey(linuxKey string) (ConfigKeyRule, bool) {
	for _, r := range t.rules {
		if r.LinuxKey != "" && r.LinuxKey == linuxKey {
			return r, true
		}
	}
	return ConfigKeyRule{}, false
}

// PackagedKeys 是"包内允许落地"的键集合,按两种形状给出:
// 桌面端点分键路径 + 面板键(供恢复侧解析任意一种形状的包内配置)。
//
// 去重:有的行两种形状**是同一个键**(如 `extra_data.backup_content` —— 面板的每服配置
// 也把这一项记在同一个点分路径下),重复项对调用方没有意义。
func (t ConfigKeyTable) PackagedKeys() []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(t.rules)*2)
	add := func(k string) {
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, k)
	}
	for _, r := range t.rules {
		add(r.KeyPath)
		add(r.LinuxKey)
	}
	sort.Strings(out)
	return out
}

// ConfigProjection 是一次白名单投影的结果。
type ConfigProjection struct {
	// Projected 只含白名单里 BackUp 的键(嵌套只在该层投影)。
	Projected map[string]any
	// BackedUpKeys 是实际进包的键(**面板键名**,审计用)。
	BackedUpKeys []string
	// DroppedKeys 是被白名单挡下的键(审计;**不含值**)。
	DroppedKeys []string
	// DroppedReasons 是每个被挡下的键的原因(形如 "java_path(机器相关路径:…)")。
	DroppedReasons []string
	// SecretKeys 是命中凭据形状的键(响亮;**不含值**)。
	SecretKeys []string
}

// HasSecrets 表示这次投影里出现了凭据形状的键/值 ⇒ fail-closed(不许进包)。
func (p ConfigProjection) HasSecrets() bool { return len(p.SecretKeys) > 0 }

// ProjectConfigForBackup 把一份**每服务器配置**投影成"可进包的那一份"。
//
//   - 只保留白名单里 decision == BackUp 的键;
//   - `extra_data` 只保留它下面登记的键(桌面端同形);
//   - **值原样**带过去(不做脱敏改写:该丢的整条丢,免得留下半截值);
//   - 审计里**只写键名**,不写值(值可能是凭据)。
//
// 入参 raw 可以是两种形状:面板形状(`{name,server_type,…}`)或桌面端形状
// (`{name,server_type,…,extra_data:{server_id,…}}`)。两种都认 —— 恢复侧要能吃
// 桌面端产出的包。
func ProjectConfigForBackup(raw map[string]any, table ConfigKeyTable) ConfigProjection {
	out := ConfigProjection{Projected: map[string]any{}}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := raw[k]
		if k == "extra_data" {
			sub, ok := v.(map[string]any)
			if !ok {
				out.DroppedKeys = append(out.DroppedKeys, k)
				out.DroppedReasons = append(out.DroppedReasons, k+"(extra_data 不是对象:整段不进包)")
				continue
			}
			inner := map[string]any{}
			subKeys := make([]string, 0, len(sub))
			for sk := range sub {
				subKeys = append(subKeys, sk)
			}
			sort.Strings(subKeys)
			for _, sk := range subKeys {
				path := "extra_data." + sk
				rule := table.Decision(path)
				if secret := secretShapeReason(path, sub[sk]); secret != "" {
					out.SecretKeys = append(out.SecretKeys, path)
					continue
				}
				if rule.Decision != ConfigKeyBackUp {
					out.DroppedKeys = append(out.DroppedKeys, path)
					out.DroppedReasons = append(out.DroppedReasons, path+"("+rule.Reason+")")
					continue
				}
				inner[sk] = sub[sk]
				out.BackedUpKeys = append(out.BackedUpKeys, path)
			}
			if len(inner) > 0 {
				out.Projected["extra_data"] = inner
			}
			continue
		}
		if secret := secretShapeReason(k, v); secret != "" {
			out.SecretKeys = append(out.SecretKeys, k)
			continue
		}
		// 先按面板键查(面板文件的形状),查不到再按桌面端点分路径查。
		rule, found := table.RuleForLinuxKey(k)
		if !found {
			rule = table.Decision(k)
		}
		if rule.Decision != ConfigKeyBackUp {
			out.DroppedKeys = append(out.DroppedKeys, k)
			out.DroppedReasons = append(out.DroppedReasons, k+"("+rule.Reason+")")
			continue
		}
		out.Projected[k] = v
		out.BackedUpKeys = append(out.BackedUpKeys, k)
	}
	sort.Strings(out.BackedUpKeys)
	sort.Strings(out.DroppedKeys)
	sort.Strings(out.DroppedReasons)
	sort.Strings(out.SecretKeys)
	return out
}

// secretShapeReason 是凭据形状的**形状级**兜底(键名 + 字符串值;递归查一层对象/数组)。
// 返回非空 = 命中(原因串,不含值)。
func secretShapeReason(keyName string, v any) string {
	if LookLikeSecretKeyName(keyName) {
		return keyName + "(键名命中凭据形状)"
	}
	switch t := v.(type) {
	case string:
		if LookLikeSecretValue(t) {
			return keyName + "(值命中凭据形状)"
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if r := secretShapeReason(keyName+"."+k, t[k]); r != "" {
				return r
			}
		}
	case []any:
		for i, item := range t {
			if r := secretShapeReason(keyName+"["+strconv.Itoa(i)+"]", item); r != "" {
				return r
			}
		}
	}
	return ""
}
