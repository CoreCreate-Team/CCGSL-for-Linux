package ai

import (
	"errors"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/coreyun"
)

// 本文件是**端点解析 + 官方通道三段准入闸门**的唯一实现。
//
// 权威来源(只读):Windows 桌面 ccgsl @ d77b7d1
//   - core/CCGSLLocalAgent.cpp:1243-1284(resolveAiEndpoint)
//   - core/CCGSLAiSession.cpp:460-507(startChat 的三段闸门,**顺序不许调换**)

// NotConfiguredError 表示"当前无法发起 AI 请求",Reason 是可直接展示的中文原因。
// Code 供前端做分支(如 ai_login_required / ai_credential_missing / ai_not_configured)。
type NotConfiguredError struct {
	Code   string
	Reason string
}

func (e *NotConfiguredError) Error() string { return e.Reason }

// IsNotConfigured 兼容旧调用点:任何"不可用"错误都算。
func IsNotConfigured(err error) bool {
	var target *NotConfiguredError
	return errors.As(err, &target)
}

// ErrorCode 取"不可用"错误的机器码(供 API 层给前端做分支);无码给空串。
func ErrorCode(err error) string {
	var target *NotConfiguredError
	if errors.As(err, &target) {
		return target.Code
	}
	return ""
}

// providerConfig 是一次请求 episode 的端点模型(桌面端 struct AiEndpoint)。
type providerConfig struct {
	BaseURL string
	Model   string
	Key     string
	// Official 使用官方 AI 服务(用户未配置自己的 apiKey)。
	Official bool
	// Provisioned official && 本机**真的**拿到了凭据(ai_account.bin 里有虚拟 Key)。
	// official && !Provisioned = "还没登录通行证/还没开通" ⇒ 引导登录,
	// 而不是显示"端点无效"这种让人无从下手的错误。**绝不回退到任何共享 Key**。
	Provisioned bool
	// ObsoleteBaseURL 自备通道的 baseUrl 命中"已下线的自家部署地址" ⇒ 拒绝发请求。
	ObsoleteBaseURL bool
}

// readyReasonForCredential 给出"拦下新对话/新请求"时那句话,按**模式**分档。
//
//	① 服务端 noticeText 在场 ⇒ **逐字**用它(优先级不变);
//	② 匿名凭据 ⇒ 公共池那五句里对应的那一句(没有账号的人不许收到"请自行配置api"
//	   或"您的试用额度仍然保留"这种账号口径的话);
//	③ 账号凭据 ⇒ 原有的归因兜底(用户额度 / 官方服务侧 / 证据不足的中性话)。
func readyReasonForCredential(cred coreyun.AiCredential) string {
	if txt := strings.TrimSpace(aiCredentialNoticeText(cred)); txt != "" {
		return txt
	}
	// 旧 9 键部署:**没有** noticeText / note 码可言 ⇒ 用旧闸门那句(逐字不变)。
	if !cred.Anonymous {
		if txt := coreyun.AiCredentialGateOf(cred).Reason; strings.TrimSpace(txt) != "" {
			return txt
		}
	}
	if cred.Anonymous {
		if txt := coreyun.AiAnonFailureTextForState(coreyun.AiAnonStateOf(cred)); txt != "" {
			return txt
		}
		return coreyun.AiAnonPreparingText()
	}
	return coreyun.AiCredentialGateOf(cred).Reason
}

// quotaBlocksNewChat 报告"这条凭据该不该因为**额度用尽**拦住新对话"。
//
// **模式分开**:账号看自己的额度(coreyun.AiQuotaExhausted —— 旧 9 键部署的金额兜底也在
// 那里面,逐字保留)、匿名看当日公共额度(coreyun.AiCredentialBlocksNewChat 的匿名分支)。
// 它是唯一一条"拦住时文案已经产品定稿"的档位,所以单独摘出来,code 与文案都与修复前一致。
func quotaBlocksNewChat(cred coreyun.AiCredential) bool {
	if cred.Anonymous {
		return coreyun.AiCredentialBlocksNewChat(cred)
	}
	return coreyun.AiQuotaExhausted(cred)
}

// quotaBlockedError 给出"因**额度**拦住新对话"的那一个错误:code 与文案**都按模式分档**。
//
//	账号凭据 ⇒ 产品定稿那句 + ai_quota_exhausted(逐字节不变:老客户端按 code 分支、
//	            文案已定稿,已有测试逐字钉住);
//	公共池凭据 ⇒ 公共池那句 + anon_pool_exhausted —— 与 402 终态
//	            (failure.go 的 aiQuotaTerminalTextFor(anonymous=true))、前端 `anon` 档
//	            用的是**同一串字、同一个码**。
//
// 为什么匿名必须单独一支(2026-09-26 复核的缺陷 1):免登录用户**没有账号**、也没有试用
// 额度 ⇒「请自行配置api以继续使用Agent」既不是事实,也不是他该做的事(他该做的是等当天
// 00:00 重置或登录升级)。这不是措辞偏好:客户端的**状态缓存可能是冷的**(刚启动 / 没读过
// /api/ai/state),它只能拿这条 409 去渲染 ⇒ 分档必须在服务端这一层做对;而且 code 必须
// 不同,否则冷缓存客户端连"这是哪一档"都判不出来(两档的处置完全相反)。
//
// 故意**不**读服务端 noticeText 选句(与 402 终态同一条纪律):坏服务端/中间层在 noticeText
// 里塞账号那句话时,免登录用户仍然只读到公共池那句。
func quotaBlockedError(cred coreyun.AiCredential) *NotConfiguredError {
	if cred.Anonymous {
		return &NotConfiguredError{
			Code:   coreyun.AiCodeAnonPoolExhausted,
			Reason: coreyun.AiAnonFailureTextForState(coreyun.AiAnonPoolExhausted),
		}
	}
	return &NotConfiguredError{Code: coreyun.AiCodeQuotaExhausted, Reason: kAiQuotaExhaustedText}
}

// aiCredentialNoticeText 是 AiNoticeTextFor 的**兜底方向**包装:它同时覆盖
// "服务端 noticeText 逐字"与"机读码的本地兜底"两种情况,所以这里只需要一个非空判断。
func aiCredentialNoticeText(cred coreyun.AiCredential) string {
	return coreyun.AiNoticeTextFor(cred)
}

// readyCodeForCredential 给出"该拦但**不是**额度用尽"时的机器码:官方服务侧那一类。
//
// (额度用尽有它自己的 code —— coreyun.AiCodeQuotaExhausted / 匿名的
// coreyun.AiCodeAnonPoolExhausted —— 由 quotaBlocksNewChat 那一档负责,不会被这里盖掉。)
func readyCodeForCredential(cred coreyun.AiCredential) string {
	return coreyun.AiCodeServiceDegraded
}

// resolveProvider 解析端点。
//
// 优先级(与桌面端 resolveAiEndpoint 逐条一致):
//  1. 用户填了 API Key → 完全用用户自己的地址/模型/Key,官方凭据不参与也不覆盖;
//  2. 未填 Key → 官方通道:凭据(baseUrl/model/virtualKey)来自通行证登录后的下发缓存,
//     两个兜底常量只在服务端没给这一项时生效。
//
// 空串按「未配置」处理:设置页输入即落盘,清空输入框写入的是 ""。
func (s *Session) resolveProvider() (providerConfig, error) {
	userKey := strings.TrimSpace(s.cfg.Str(officialTermsConfigGroup, "apiKey", ""))
	if userKey == "" {
		cred, ok := s.credential()
		// ★ 官方通道的第一段:没有凭据时**先尽力弄一份**(桌面
		// CCGSLLocalAgent.cpp:527-556 的 first-use bootstrap)——"未登录 ⇒ 请去登录"
		// 不再是这条路径的终点:免登录用户在这里拿到**公共池**凭据后照常发请求。
		// 只在"这段进程还没试过"时自动尝试一次
		// (见 coreyun.MarkOfficialCredentialBootstrapAttempted),避免每轮都打一次账号服务;
		// 用户登录 / 手动「重试获取」走的是显式刷新路径,不受这个标志限制。
		if !ok || strings.TrimSpace(cred.VirtualKey) == "" {
			// 进程级"这段会话已经尽力取过一次"标志(不是配置键:它只在内存里,
			// 面板重启后重新试一次是正确的)。
			if coreyun.MarkOfficialCredentialBootstrapAttempted() {
				fresh, _, _ := s.ensureOfficialCredential(false)
				if strings.TrimSpace(fresh.VirtualKey) != "" {
					cred, ok = fresh, true
				}
			}
		}
		pv := providerConfig{Official: true, Provisioned: ok && strings.TrimSpace(cred.VirtualKey) != ""}
		pv.Key = strings.TrimSpace(cred.VirtualKey)
		pv.BaseURL = strings.TrimSpace(cred.BaseURL)
		if pv.BaseURL == "" {
			pv.BaseURL = officialBaseURL
		}
		pv.Model = strings.TrimSpace(cred.Model)
		if pv.Model == "" {
			pv.Model = officialModel // 兜底;正常路径用服务端下发的 model
		}
		// ★ 官方通道的硬闸门(服务端 16 键契约的 `blocked`,唯一分支字段)。
		//
		// 放在 resolveProvider 而不是只放在 Ready():所有出站 AI 请求都要先解析端点
		// (loop.go:91 的循环入口、model.go:242 的「测试连接」),所以这里是**唯一**能保证
		// "该拦的时候一个 AI 字节都不发"的收口点。旧 9 键部署没有 blocked ⇒ 这里不拦,
		// 由 Ready() ②的 AiQuotaExhausted 照旧负责(老部署行为不变)。
		//
		// ⚠ **2026-09-26 的行为变更(故意,与桌面 aiCredentialBlocksNewChat 对齐)**:
		// 闸门从 `AiCredentialBlocked`(=`blocked` 原样)换成 `AiCredentialBlocksNewChat`:
		//   · **上游干涸不拦**(`state=service_degraded` / `pool=dry`):那是上游侧、可能随时
		//     恢复,拦了会让用户连"再试一次"都做不到,而它本来就有准确的失败文案。
		//     旧行为(Linux 2026-09-24 复核的"任何 blocked 都硬拦")会把一个能发出去的请求
		//     提前拒绝,并且拿着 14 键的旧文案说"暂时不可用"。
		//   · 仍然拦:**用户自己的额度用尽**(账号)/**当日公共额度用尽**(匿名)/
		//     "blocked 但没有已知理由"(证据不足时保守拦住)。
		//   风险与残留:干涸时真发出去,网关会把上游 402/401 **掩码成 500 + code:null**,
		//   那条路径由 limits.go 的**有界**重试(3 次 / 90 秒)兜底 —— 与桌面同一代价。
		//
		// ⚠ 两条**已知边界**(2026-09-24 复核确认;本批只记录、不改行为,要写进发行说明):
		//  1. 闸门是"这次 episode **入口**"的快照:循环进来后 providerConfig 不再重新解析
		//     (loop 的退避重试拿的是同一个端点快照),所以凭据在**退避重试已经在飞的时候**
		//     翻成 blocked,那一路重试会照旧跑完,**不会**被这条闸门中途掐断。
		//     要做到"翻 blocked 立刻收手"得重构重试循环,不在本次范围内。
		//  2. 用户点了「同意」的操作卡**仍会执行它自己的本地工具**:那条路一个 AI 请求都不发
		//     (0 字节),而这条闸门管的是"发不发 AI 请求",不是"本地工具能不能跑"
		//     (被拦住的是模型侧,不是已经批准的本地副作用)。
		// 判据顺序与 Ready() ②**逐条一致**(先把"额度用尽"摘出来,再问"还该不该拦"):
		//
		//  1. `quotaBlocksNewChat`:"用户/当日公共额度用尽" ⇒ 拦住,code 与文案都是
		//     今天已经在用的那一套(账号 ⇒ 产品定稿那句**逐字节不变**;匿名 ⇒ 公共池那句
		//     + `anon_pool_exhausted`,与 402 终态/前端 `anon` 档同一串字同一个码);
		//  2. 其余"该拦"的形态(证据不足的 blocked / 旧的 blocked 语义)⇒ 中性文案。
		//
		// ★ 上游干涸(`service_degraded` / `pool=dry`)**不再**落在这两条里 —— 见上面
		// 那段"行为变更"的说明。
		if quotaBlocksNewChat(cred) {
			return pv, quotaBlockedError(cred)
		}
		if coreyun.AiCredentialBlocksNewChat(cred) {
			return pv, &NotConfiguredError{Code: coreyun.AiCodeServiceDegraded, Reason: readyReasonForCredential(cred)}
		}
		return pv, nil
	}

	base := strings.TrimSpace(s.cfg.Str(officialTermsConfigGroup, "baseUrl", selfHostedDefaultBaseURL))
	if base == "" {
		base = selfHostedDefaultBaseURL
	}
	model := strings.TrimSpace(s.cfg.Str(officialTermsConfigGroup, "model", selfHostedDefaultModel))
	if model == "" {
		model = selfHostedDefaultModel
	}
	pv := providerConfig{BaseURL: base, Model: model, Key: userKey}
	// 存量配置里可能存着**已下线的自家旧官方地址**(源码里没有那个字面量,
	// 任何 grep 类检查都看不见)⇒ 在解析阶段就标出来,循环据此拒绝发请求。
	pv.ObsoleteBaseURL = aiAddressIsObsoleteOwnDeployment(base, officialBaseURL)
	if _, err := completionEndpoint(base); err != nil {
		return pv, &NotConfiguredError{Code: "ai_endpoint_invalid", Reason: err.Error()}
	}

	return pv, nil
}

// adoptFreshCredential 把一份**刚取回来**的凭据写回本轮的端点快照(402 重取之后)。
//
// 为什么要写回快照而不是用一个局部副本:loop 只在入口解析一次端点(`st.ep`),之后
// 每一次模型请求(重试、排队重发、后续轮次)都从 `st.ep` 取 BaseURL/Model/Key ⇒
// "只换这一次的副本"会让**后续每一轮**继续带旧 Key(正是缺陷 2:重取成功却等于没做)。
// 桌面端的等价动作是把新 Key 写回它外层的 `apiKey`(CCGSLLocalAgent.cpp:935
// `apiKey = fresh.account.virtualKey;`),那边 endpoint 已解析好,所以**基址/模型本对话不变**。
//
// 与桌面的**唯一**差异(有意):服务端若随新凭据下发了新的 baseUrl/model(换域名 / 换模型
// 这类运维动作),这里会跟进 —— `resolveProvider` 解析端点用的**就是**凭据里的 baseUrl/model,
// 凭据换了而地址不换会让"新 Key 发到旧地址"。空值不覆盖:服务端没给这一项时沿用本对话
// 已定的那一份(绝不回退到兜底常量 —— 那会把请求 redirect 到一个本对话没打算用的域)。
func adoptFreshCredential(ep *providerConfig, fresh coreyun.AiCredential) {
	if k := strings.TrimSpace(fresh.VirtualKey); k != "" {
		ep.Key = k
	}
	if base := strings.TrimSpace(fresh.BaseURL); base != "" {
		ep.BaseURL = base
	}
	if m := strings.TrimSpace(fresh.Model); m != "" {
		ep.Model = m
	}
	ep.Provisioned = ep.Key != ""
}

// Ready 是"能不能开始一段新对话"的**三段闸门**,顺序与桌面端 startChat 一致:
//
//	① 有没有凭据(再分"未登录但公共池可用"、"已登录而账号凭据没取到"、"两份都没有");
//	② 额度是不是用完了(用完 ⇒ 拦住新对话,不白花一次往返);
//	③ 官方条款有没有接受。
//
// 反过来问("先接受条款")的后果:未登录用户先看到"请接受条款",接受完了还是用不了,
// 用户会把"官方服务坏了"当成结论。
//
// ★ 2026-09-26:①不再把"未登录"当准入条件 —— `resolveProvider` 里已经先尽力取了一份
// 凭据(未登录 ⇒ 免登录公共池),所以到这里 `pv.Provisioned` 为真就是**真的能用**;
// 拿不到时才按"已登录 / 未登录"给两种不同的引导(前者说重试获取,后者给升级入口)。
func (s *Session) Ready() error {
	pv, err := s.resolveProvider()
	if err != nil {
		return err
	}
	if !pv.Official {
		return nil // 自备服务商不参与官方闸门(条款/额度都是官方通道的概念)
	}
	cred, haveCred := s.credential()
	// ① 凭据
	if !pv.Provisioned || pv.Key == "" {
		// 拿不到凭据时分两段说话。
		//
		// ★ 第一段:进程级**公共池拉取失败态**优先(anon_disabled / ai_unavailable /
		// rate_limited / 池尽 / 池干)。它与"两个凭据文件在不在"是**两个**事实 ——
		// 拉取失败自然不落盘(失败后没有文件),所以按文件存在性分档会整段跳过,
		// 只剩"请去登录"这一句(用户可能刚登过,也不该永远等一个不会来的凭据;
		// 与 /api/coreyun/status 的 anon_state 同一个判据、同一串字,桌面
		// aiAnonFailureKeyForState 同一条)。没有失败文案的态 ⇒ 落到第二段。
		if st := coreyun.AiLastAnonFetchState(); st != coreyun.AiAnonNotAnonymous {
			if txt := coreyun.AiAnonFailureTextForState(st); txt != "" {
				return &NotConfiguredError{Code: anonStateCode(st), Reason: txt}
			}
		}
		// 第二段:没有失败态时按"手上有没有凭据"给两种引导(匿名那条是**工作状态**掉了
		// 之后的进度句,已登录那条说重试获取)。
		if haveCred && cred.Anonymous || s.anonCredentialReady() {
			return &NotConfiguredError{Code: "ai_credential_missing", Reason: coreyun.AiAnonPreparingText()}
		}
		if s.passportLoggedIn() {
			return &NotConfiguredError{Code: "ai_credential_missing", Reason: kAiCredentialMissingText}
		}
		return &NotConfiguredError{Code: "ai_login_required", Reason: kAiNeedUpgradeText}
	}
	// ② 额度(判据是服务端下发的 state/exhausted/remaining,以及**模式**:
	// 账号看自己的额度,匿名看当日公共额度 —— **不是**取整后的百分比)
	//
	// ⚠ 服务端下发了 blocked 且**理由已知**(额度尽/额度用尽)时,上面的 resolveProvider
	// 已经拦住了(文案来自服务端 noticeText / 公共池那五句)。这里是**第二道同意**:
	// 两道闸门必须对"能不能发"给出同一个答案,所以判据共用同一个纯函数
	// (coreyun.AiCredentialBlocksNewChat)。
	//
	// ★ 上游干涸(service_degraded / pool=dry)**故意不在这里拦**(桌面
	// aiCredentialBlocksNewChat 同一条):那是上游侧、可能随时恢复,拦了会让用户连
	// "再试一次"都做不到,而它本来就有准确的失败文案。
	//
	// ⚠ 旧的"额度用尽"判据(`s.officialQuotaExhausted()`)必须**逐字保留**:它是
	// ① 旧 9 键部署(没有 state/pool/blocked)唯一能识别"额度用完"的那条路,
	// ② 14 键契约里"state=exhausted 却没有 blocked"的形态。
	// code 与文案都与修复前逐字相同(有测试逐字钉住)。
	//
	// 走 quotaBlockedError(而不是就地写死那句账号文案):判据本身对**匿名**恒假
	// (coreyun.AiQuotaExhausted 第一行就为公共池早退),所以今天这里的行为一个字都不变;
	// 但两支共用同一个"按模式选句子"的出口,将来判据扩到匿名时不会再漏出账号口径的话。
	if s.officialQuotaExhausted() {
		return quotaBlockedError(cred)
	}
	// 第二道同意:两道闸门必须对"能不能发"给出同一个答案(判据是**同一个**纯函数),
	// 但不含上面那一档(它有自己的 code 与产品定稿文案,不许被这一档盖掉)。
	if coreyun.AiCredentialBlocksNewChat(cred) && !quotaBlocksNewChat(cred) {
		return &NotConfiguredError{Code: coreyun.AiCodeServiceDegraded, Reason: readyReasonForCredential(cred)}
	}

	// ③ 条款
	if !s.termsAccepted() {
		return &NotConfiguredError{Code: "ai_terms_required", Reason: kAiTermsRequiredText}
	}
	return nil
}

// ProviderStatus 返回服务商状态,供界面显示可行动指引、并区分「官方通道」与
// 「自有第三方 Key」(自有 Key 不参与官方条款/额度门)。
//
// 只上报**非秘密**量:最终生效的地址/模型、是否已填自己的 Key 的布尔值、凭据是否就绪、
// 登录引导状态与额度百分比。**绝不**回传 Key 本身或其任何片段。
func (s *Session) ProviderStatus() map[string]any {
	userKey := strings.TrimSpace(s.cfg.Str(officialTermsConfigGroup, "apiKey", ""))
	pv, err := s.resolveProvider()
	cred, credentialReady := s.credential()
	st := map[string]any{
		"base_url":       pv.BaseURL,
		"model":          pv.Model,
		"official":       pv.Official,
		"key_configured": userKey != "",
		"ready":          err == nil,
		// ---- 官方通道的登录/额度/条款状态(桌面端 AI 页的三个状态面) ----
		"credential_ready":         credentialReady,
		"provisioned":              pv.Provisioned,
		"passport_logged_in":       s.passportLoggedIn(),
		"login_need":               loginNeedName(s.LoginNeed(pv.Official)),
		"quota_exhausted":          s.officialQuotaExhausted(),
		"percent_remaining":        s.QuotaPercentRemaining(),
		"granted_yuan":             cred.GrantedYuan,
		"remaining_yuan":           cred.RemainingYuan,
		"terms_accepted":           s.termsAccepted(),
		"obsolete_base_url":        pv.ObsoleteBaseURL,
		"max_conversation_seconds": int(localAgentMaxDuration.Seconds()),
		"max_rounds":               maxRounds,
		"tool_result_max_bytes":    toolResultTruncateBytes,
		// ---- 服务端 14 键契约的后 5 个键(2026-09-23 5d15c85)原样透出 ----
		//
		// 前端据此能区分三件以前分不开的事:
		//   · blocked=true  ⇒ 服务端**说**"现在不能用"(证据)。它**不等于** ready=false:
		//     上游干涸(service_degraded / pool=dry)时 blocked=true 而 ready=true ——
		//     闸门口径看 `blocks_new_chat`,文案看 reason/notice_text(池干时**绝不许**
		//     引导用户"配置自己的 API");
		//   · pool="low"    ⇒ **仍然可用**,只是要显示预警(notice=upstream_pool_low);
		//   · pool="unknown"⇒ 服务端探针坏了,**不是**停机,照常用。
		// 全部为非秘密状态;virtualKey 依旧只在进程内(见 TestProviderStatusNeverReturnsKey)。
		"state":       cred.State,
		"pool":        cred.Pool,
		"blocked":     coreyun.AiCredentialBlocked(cred),
		"notice":      cred.Notice,
		"notice_text": coreyun.AiNoticeTextFor(cred),

		// ---- 免登录公共池(2026-09-26;服务端 16 键契约的 anonymous/day + 本机派生)----
		//
		// 前端据此能画出"你正在用公共体验额度(多人共享)"这一支,并按**模式**选文案:
		//   · mode="anonymous" ⇒ 用公共池那五句(绝不出现"请自行配置api");
		//   · anon_state       ⇒ 6 态机器码(ready/pool_exhausted/pool_degraded/
		//     disabled/unavailable/throttled/not_anonymous),anon_disabled 那一支
		//     **必须**能显示出来(生产默认就是它),而不是让用户一直等凭据;
		//   · anonymous        ⇒ 生效凭据是不是池子那一份(登录引导的升级入口据此出现);
		//   · blocks_new_chat  ⇒ **闸门**口径(与 blocked 的区别是故意的:
		//     上游干涸时 blocked=true 而 blocks_new_chat=false);
		//   · login_need="anonymous" ⇒ **工作状态**(不拦发送,只给升级入口)。
		"anonymous":  cred.Anonymous,
		"day":        cred.Day,
		"mode":       coreyun.AiCredentialModeName(cred.Anonymous),
		"anon_state": anonStateName(coreyun.AiAnonStateOf(cred)),
		"anon_message": coreyun.AiAnonFailureTextForState(
			coreyun.AiAnonStateOf(cred)),
		"blocks_new_chat":          coreyun.AiCredentialBlocksNewChat(cred),
		"shows_exhausted":          coreyun.AiCredentialShowsExhausted(cred),
		"account_credential_ready": s.accountCredentialReady(),
		"anon_credential_ready":    s.anonCredentialReady(),
	}
	if err == nil {
		// 自备通道命中"已下线的自家地址"时,即使协议合法也必须报不可用(拒绝发请求)。
		if pv.ObsoleteBaseURL {
			st["ready"] = false
			st["code"] = "ai_obsolete_address"
			st["reason"] = kAiObsoleteAddressText
		}
		return st
	}
	st["reason"] = err.Error()
	if code := ErrorCode(err); code != "" {
		st["code"] = code
	}
	return st
}

// loginNeedName 把四态判据折成前端可分支的字符串。
//
//	"anonymous"        公共池凭据在用:**工作状态**(能用!登录是**升级**,不是门)
//	"credential_missing" 已登录但账号凭据没取到 ⇒ 重试获取
//	"upgrade"          两份凭据都没有 ⇒ 登录入口(它同时是升级路径)
//	"none"             自有服务商 / 账号凭据已就绪
func loginNeedName(n coreyun.AiLoginNeed) string {
	switch n {
	case coreyun.AiLoginAnonymous:
		return "anonymous"
	case coreyun.AiLoginCredentialMissing:
		return "credential_missing"
	case coreyun.AiLoginUpgrade:
		return "upgrade"
	default:
		return "none"
	}
}

// anonStateName 把匿名状态折成前端可分支的字符串(与 coreyun 侧同一词表)。
func anonStateName(s coreyun.AiAnonState) string {
	return coreyun.AiAnonStateName(s)
}

// anonStateCode 把匿名失败态折成前端可分支的机器码。
//
// 空串 = "没有已知的机器码"(NotAnonymous / Ready),调用方据此退回"正在获取…",
// **不许**替服务端编一个状态。
func anonStateCode(s coreyun.AiAnonState) string {
	switch s {
	case coreyun.AiAnonDisabled:
		return "anon_disabled"
	case coreyun.AiAnonUnavailable:
		return "ai_unavailable"
	case coreyun.AiAnonThrottled:
		return "rate_limited"
	case coreyun.AiAnonPoolExhausted:
		return coreyun.AiCodeAnonPoolExhausted
	case coreyun.AiAnonPoolDegraded:
		return coreyun.AiCodeAnonPoolDegraded
	}
	return ""
}
