// aiGate.ts —— 官方 AI 通道「三段闸门」的前端读模型(纯函数,可被 node 单测直接覆盖)。
//
// 后端契约(只读来源,逐字段对齐):
//   backend/internal/ai/provider.go:284-360  ProviderStatus() 的非秘密字段(含 public 的 16 键)
//   backend/internal/ai/provider.go:210-277  Ready() 的闸门**顺序**(凭据 → 额度 → 条款)
//   backend/internal/coreyun/aipolicy.go     AiLoginNeedOf / AiAnonStateOf / AiCredentialBlocksNewChat /
//                                            AiCredentialShowsExhausted / AiAnonFailureTextForState
//                                            与那批公共池文案常量(本文件里的兜底与它**逐字节同串**)
//   backend/internal/coreyun/service.go:1412-1462  StatusAI(/api/coreyun/status 的 ai 段)
//   backend/internal/api/coreyun_routes.go:346-406  页面入口的 ensure 与凭据摘要
//
// 为什么顺序不能换:反过来先问"请接受条款",未登录用户接受完还是用不了,他会把
// "官方服务坏了"当成结论。这里的 gate 顺序与 Ready() 完全一致。
//
// 另一个要点:额度显示读的是**剩余**百分比(percent_remaining),不是"已用";
// 判"用尽"读的是后端下发的状态(quota_exhausted / shows_exhausted),不是"百分比取整成 0"。
//
// ★ 2026-09-26 两条口径变更(后端 ccde7ab 起,前端本批跟上):
//
//  1. **登录是升级,不是门槛。** `login_need` 四态:`none | anonymous | credential_missing | upgrade`。
//     `anonymous`(生效凭据 = 免登录公共池)**是工作状态** —— 它不设闸门、不拦发送,只在界面上
//     给一个**非阻断**的升级入口(「登录后每天领 ¥10,且不限并发」)。旧值 `not_logged_in` 新后端
//     不再下发(老后端仍会下发 ⇒ 按 `upgrade` 渲染,但文案里不再有"必须先登录")。
//
//  2. **拦不拦由后端说。** 额度/池子那一维的判据是 `blocks_new_chat`,**不是** `blocked`,
//     也**不是** `ready`:上游干涸(service_degraded / pool=dry)时后端 `blocked=true` 而
//     `blocks_new_chat=false` —— 拦了用户连"再试一次"都做不到,而那时本来就有准确的失败文案。
//     判据见 aiBlocksNewChat / aiSendBlocked。

/** 匿名通道的 6 态机器码 + "不适用"档(后端 coreyun/aipolicy.go:341-358 同名同义)。 */
export type AiAnonState =
  | 'not_anonymous'
  | 'ready'
  | 'pool_exhausted'
  | 'pool_degraded'
  | 'disabled'
  | 'unavailable'
  | 'throttled'
  | (string & {})

/** 后端 /api/ai/state 的 provider 段(AiPage.vue / SettingsPage.vue 同一份协议)。 */
export interface AiProviderStatus {
  ready?: boolean
  reason?: string
  code?: string
  base_url?: string
  model?: string
  official?: boolean
  key_configured?: boolean
  // ---- 官方通道的登录 / 凭据 / 额度 / 条款状态 ----
  credential_ready?: boolean
  provisioned?: boolean
  passport_logged_in?: boolean
  /**
   * 四态(后端 provider.go:362-379 的 loginNeedName):
   *   none               自有服务商 / **账号**凭据已就绪(没什么要引导的)
   *   anonymous          公共池凭据在用 —— **工作状态**(能用!登录只是升级)
   *   credential_missing 已登录但账号凭据没取到 ⇒ 给「重试获取」,不是再登录一次
   *   upgrade            两份凭据都没有 ⇒ 登录入口(它同时是升级路径)
   * 旧值 `not_logged_in` 已从后端删除;老后端仍会下发 ⇒ 按 upgrade 渲染。
   */
  login_need?: 'none' | 'anonymous' | 'credential_missing' | 'upgrade' | 'not_logged_in' | (string & {})
  quota_exhausted?: boolean
  percent_remaining?: number
  granted_yuan?: number
  remaining_yuan?: number
  terms_accepted?: boolean
  obsolete_base_url?: boolean
  // ---- 服务端契约里后 5 个键(state / pool / blocked / notice / noticeText) ----
  //
  // 这 5 个键**官方通道与自备通道都会下发**,但只有官方通道的语义成立 ⇒ 本文件里一律
  // 先用 p.official === true 把自备通道排除(与 obsolete_base_url 等官方键同一口径)。
  // 旧后端一个都没有 ⇒ 全部可选,缺席时行为与从前逐字一致。
  /** `ready | exhausted | service_degraded`(旧部署下发空串)。 */
  state?: 'ready' | 'exhausted' | 'service_degraded' | (string & {})
  /** `ok | low | dry | unknown`;**只有等级,没有金额**(运营方余额不是客户的事)。 */
  pool?: 'ok' | 'low' | 'dry' | 'unknown' | (string & {})
  /** `blocked = (state !== 'ready')`:服务端自己写明的"唯一分支字段"(**证据**,不是闸门)。 */
  blocked?: boolean
  /** `trial_quota_exhausted | upstream_pool_low | upstream_pool_dry` 或 `anon_pool_*`;空 = 无。 */
  notice?: 'trial_quota_exhausted' | 'upstream_pool_low' | 'upstream_pool_dry' | null | (string & {})
  /** 服务端**逐字**中文(产品定稿):渲染时优先用它,不要自己改写或加前缀。 */
  notice_text?: string | null
  // ---- 免登录公共池(后端 provider.go:324-344;服务端 16 键契约的 anonymous/day) ----
  /** 生效凭据是不是**公共池**那一份(多人共享的免登录额度)。 */
  anonymous?: boolean
  /** 服务端算的"今天是哪一天"(Asia/Shanghai);**只作诊断**,客户端不做跨天推导。 */
  day?: string
  /** 生效凭据的模式:`account | anonymous | ""`(没有凭据)。 */
  mode?: 'account' | 'anonymous' | '' | (string & {})
  /** 6 态机器码(由 credential 的 state/pool/blocked/notice 派生,或拉取失败的机器码)。 */
  anon_state?: AiAnonState
  /**
   * 后端按匿名状态选定的那句中文(公共池那五句之一);账号模式下为空串。
   * ⚠ 2026-09-26 后端修复后,`reason` 在"当日公共额度用尽"那一支**也是**公共池那句
   * (与 `anon_message` 同串);本字段仍然更专一 —— 它只在匿名维度有值,账号模式永远是空串。
   * 老后端(修复前)才会在这里出现"reason 是账号那句、anon_message 是池子那句"的形态。
   */
  anon_message?: string | null
  /** **闸门**口径(与该不该拦新对话同义);与 blocked 的差别是故意的(上游干涸不拦)。 */
  blocks_new_chat?: boolean
  /** 额度条该不该画成"用尽"(匿名条与账号条口径不同,后端已分开算好)。 */
  shows_exhausted?: boolean
  /** 两个凭据文件各自的存在性(登录引导的输入)。 */
  account_credential_ready?: boolean
  anon_credential_ready?: boolean
}

/**
 * /api/coreyun/status 的 `ai` 段(backend/internal/coreyun/service.go:1412-1462 的非秘密子集)。
 *
 * 为什么前端还要读它:`provider.anon_state` 是**从手上那份凭据**派生的,所以
 * `disabled / unavailable / throttled` 这三档(拉取凭据**失败**的机器码)在 provider 段里
 * 只以 `code` 的形式出现,而且只在"手上已经有凭据"时才说得出来;status 的 ai 段在
 * "一份凭据都没有"时也报得出这三个状态(service.go:1543-1554 的失败态兜底)。
 * 两处合起来,界面上才能把"没开放 / 暂时不可用 / 太频繁"分开说。
 */
export interface AiStatusAI {
  ready?: boolean
  anonymous?: boolean
  day?: string
  mode?: 'account' | 'anonymous' | '' | (string & {})
  anon_state?: AiAnonState
  blocks_new_chat?: boolean
  shows_exhausted?: boolean
  account_credential_ready?: boolean
  anon_credential_ready?: boolean
  state?: string
  pool?: string
  blocked?: boolean
  notice?: string | null
  notice_text?: string | null
}

/**
 * 界面上要渲染的闸门(单一状态)。
 *  - own        自有服务商:官方条款/额度都不参与,不显示任何官方引导
 *  - ready      官方通道可用(**含**未登录但公共池可用 —— 那是工作状态)
 *  - anon       当日**公共额**度用尽(可能被别人用完):拦住新对话,文案是公共池那一句
 *  - quota      用户**自己账号**的试用额度用尽(老文案:可以引导他配置自有服务)
 *  - degraded   官方服务侧暂时不可用(上游干涸 / 证据不足的 blocked):文案用后端那句话,
 *               **拦不拦由 aiBlocksNewChat 决定**(新后端在这一档不拦)
 *  - credential 已登录但账号凭据没取到(给「重试获取」,不是再登录一次)
 *  - upgrade    两份凭据都没有:登录入口 —— 它是**升级路径**,不是"必须先登录"
 *  - terms      条款未接受
 *  - obsolete   自备通道填了"已下线的自家地址"
 *  - blocked    其它不可用(地址非法 / 上游未配置)
 *  - unknown    状态还没拿到(不猜:不显示任何误导性的引导)
 */
export type AiGate =
  | 'own' | 'ready' | 'anon' | 'quota' | 'degraded' | 'credential' | 'upgrade'
  | 'terms' | 'obsolete' | 'blocked' | 'unknown'

/** aiGateOf:把 provider 状态折成一个闸门(顺序与 ai.Ready() 一致)。 */
export function aiGateOf(p: AiProviderStatus | null | undefined): AiGate {
  if (!p) return 'unknown'
  // 已下线的自家地址:即使协议合法,后端也**拒绝发请求**。
  if (p.obsolete_base_url === true || p.code === 'ai_obsolete_address') return 'obsolete'
  // 自备服务商不参与官方闸门(条款/额度都是官方通道的概念)。
  if (p.official === false) return 'own'
  if (officialOnly(p)) {
    // ⓪ 额度 / 池子那一维:**唯一判据是后端的 blocks_new_chat**
    //    (不是 blocked,也不是 ready —— 上游干涸时 blocked=true 而 blocks_new_chat=false)。
    if (aiBlocksNewChat(p)) {
      // **模式先于 code**:老后端的公共池用尽给的是 `ai_quota_exhausted`
      // (因为 quotaBlocksNewChat 对匿名就是"当日公共额度用尽"),而账号那句
      // (「您的试用额度用完,请自行配置api…」)对没有账号的人不是事实 ⇒ 先把匿名那一支摘出来。
      if (aiEffectiveMode(p) === 'anonymous') return 'anon'
      // ★ 2026-09-26 后端修复后,公共池用尽有**自己的** code(`anon_pool_exhausted`);
      // 再兜一层 code 判据:状态缓存是冷的时候(刚启动 / 只拿到 409 载荷)`mode` 可能缺席,
      // 但拿不到 mode 时按 `state==='exhausted'` 归因会把池子用尽读成账号额度用尽(两者处置相反)。
      if (p.code === 'anon_pool_exhausted') return 'anon'
      if (p.quota_exhausted === true || p.state === 'exhausted') return 'quota'
      // 其余"该拦"的形态(上游干涸 / 证据不足的 blocked)沿用 degraded 的渲染:
      // 后端的 reason 在那两档都是合适的那句话(池干句 / 中性句)。
      return 'degraded'
    }
    // 不拦,但"上游干涸"这件事仍然要**说出来**(后端自己那句话),只是不再挡发请求。
    if (aiUpstreamDry(p)) return 'degraded'
  }
  // ① 凭据
  //
  // `anonymous` 是**工作状态** ⇒ 这里没有它的分支(不设闸门)。
  const need = p.login_need
  if (need === 'credential_missing' && p.credential_ready !== true) return 'credential'
  // 老后端仍会下发 `not_logged_in`(新后端已删除):按 upgrade 渲染。
  if (need === 'upgrade' || need === 'not_logged_in') return 'upgrade'
  // 老后端/字段缺失时按 credential_ready 兜底(不要在界面上凭空造一个登录引导)。
  if (need === undefined && p.credential_ready === false && p.passport_logged_in === true) return 'credential'
  // ② 额度(账号那一支:判据是服务端状态,不是百分比)
  if (p.quota_exhausted === true) return 'quota'
  // ③ 条款
  if (p.terms_accepted === false) return 'terms'
  if (p.ready === true) return 'ready'
  if (p.ready === false) return 'blocked'
  return 'unknown'
}

/**
 * officialOnly:该状态是不是"官方通道"的状态。
 * 那些官方键**自备通道也会下发**(后端是无条件写进 map 的),但池子/额度/服务退化都是
 * 官方通道的概念 ⇒ 只有 official === true 时才许参与判定。
 * 用严格 === true:字段缺席(旧后端)等于"不确定",宁可退回旧行为也不凭空虚报状态。
 */
function officialOnly(p: AiProviderStatus): boolean {
  return p.official === true
}

/** aiCredentialUsable:手上是不是**已经有一份能用的生效凭据**(账号优先,池子兜底)。 */
function aiCredentialUsable(p: AiProviderStatus): boolean {
  return p.credential_ready === true || p.provisioned === true
}

/**
 * aiEffectiveMode:当前生效凭据的模式(账号 / 公共池 / 没有)。
 *
 * 后端 `mode` 字段是权威(aiCredentialModeName);它缺席时(老后端)用 `anonymous` 布尔兜底,
 * 再没有就按"有生效凭据 ⇒ 账号"理解 —— 老后端根本没有池子这一维。
 */
export function aiEffectiveMode(p: AiProviderStatus | null | undefined): 'account' | 'anonymous' | '' {
  if (!p) return ''
  if (p.official === false) return ''
  if (p.mode === 'anonymous' || p.mode === 'account') return p.mode
  if (p.anonymous === true) return 'anonymous'
  if (aiCredentialUsable(p)) return 'account'
  return ''
}

/**
 * aiBlocksNewChat:后端说"这份凭据该不该拦住新对话"(发送路径的**额度/池子**那一维)。
 *
 * ⚠ 这一行就是本批的**行为变更**:新后端的 `blocks_new_chat` **优先且唯一**
 * (上游干涸时 blocked=true 而 blocks_new_chat=false ⇒ **不拦**)。
 * 没有这个键的老后端退回旧判据(逐字保留:老部署的把关口径不变)。
 */
export function aiBlocksNewChat(p: AiProviderStatus | null | undefined): boolean {
  if (!p) return false
  if (p.official === false) return false
  if (typeof p.blocks_new_chat === 'boolean') return p.blocks_new_chat
  // —— 旧后端(没有 blocks_new_chat):旧判据原样,老部署行为不变 ——
  if (p.quota_exhausted === true) return true
  // `anon_pool_exhausted` 是 2026-09-26 批次新加的公共池 code(与 blocks_new_chat 同批下发);
  // 列在这里只为"键被中间层剥掉"的那一半形态:池子用尽同样要拦。
  if (p.code === 'ai_quota_exhausted' || p.code === 'ai_service_degraded' ||
    p.code === 'anon_pool_exhausted') return true
  if (p.blocked === true) return true
  if (p.pool === 'dry' && p.state !== 'exhausted') return true
  return false
}

/** aiUpstreamDry:有**明确证据**说"上游干涸"(与用户自己的额度无关)。 */
function aiUpstreamDry(p: AiProviderStatus): boolean {
  if (p.state === 'service_degraded' || p.pool === 'dry') return true
  if (p.notice === 'upstream_pool_dry') return true
  if (p.anon_state === 'pool_degraded') return true
  return false
}

// ---- 服务端逐字文案(本地兜底;服务端下发了 notice_text 就**逐字用它的**) ----
//
// 两句都逐字抄自账号站的产品定稿(credential.ts:66-70),连全角标点一起抄 ——
// 本地兜底与服务端下发的句子必须是**同一串**,否则同一种状态会因为"服务端有没有给
// notice_text"而显示成两句不同的话(英文界面也会因此多出一条不命中词典的文案)。

/** 运营方池子余额偏低(**请求仍然允许**,只是提前告知"下一次可能就没了")。 */
export const AI_POOL_LOW_TEXT = '官方 AI 服务当前余额偏低，可能很快无法使用；您的试用额度仍然有效'
/** 官方服务侧暂时不可用(池干)。**刻意没有**"请自行配置 api":用户的额度没花完。 */
export const AI_SERVICE_DEGRADED_TEXT = '官方 AI 服务当前额度不足，暂时无法使用；您的试用额度仍然保留'

// ---- 免登录公共池的文案(**与后端 coreyun/aipolicy.go:123-155 逐字节同串**) ----
//
// 后端通过 anon_message / reason 把这些句子下发到界面;这里留一份兜底,是为了
// "后端只给了机器码没给句子"(例如 /api/coreyun/status 的 ai 段没有 message 字段)时
// 界面仍然说得出话。三条纪律(后端注释原文):
//   · 每句全局只有一份定义,代码里不许再抄字符串;
//   · 额度条铁律「只画条、不显示任何数字」:提到 ¥10 的只有**升级引导**那一句;
//   · 对没有账号的人**绝不**说「请自行配置api以继续使用Agent」。
//
// ⚠ aiGate.test.mjs 会把这些常量与 Go 源码里的字面量**逐字节比对**,改一边不改另一边就红。

/** 公共池额度条的标签(必须说出"多人共享"与"最多 2 人同时使用")。 */
export const AI_ANON_POOL_BAR_LABEL =
  '公共体验额度(多人共享):所有人共用同一份额度,别人在用时会变少;最多 2 人同时使用,其他人排队。'
/** 升级入口的按钮文案(登录是**升级**,不是门)。 */
export const AI_ANON_UPGRADE_BUTTON = '登录后每天领 ¥10,且不限并发'
/** 今天的公共额度用完(**可能是别人用完的**)。 */
export const AI_ANON_POOL_EXHAUSTED_TEXT =
  '今天的公共体验额度已用完(多人共享,可能被别人用完)。登录 CCGSL 通行证后,每个账号每天有自己的额度,' +
  '且不受并发限制;公共额度每天 00:00 重置。'
/** 上游干涸:所有人都一样 ⇒ 不许把"去登录"说成能解决。 */
export const AI_ANON_POOL_DEGRADED_TEXT =
  '官方 AI 服务当前额度不足,暂时无法使用(与您本人无关,所有人都一样)。请稍后重试,或登录使用属于你自己的额度。'
/** 服务暂时不可用(过一会儿会好 —— 与"没开"必须分开)。 */
export const AI_ANON_UNAVAILABLE_TEXT =
  '官方 AI 服务暂时不可用(服务端暂时出了问题),请稍后重试;也可以登录 CCGSL 通行证或改用自己配置的 OpenAI 兼容服务。'
/** 拿凭据太频繁(等一会儿,不是"没开")。 */
export const AI_ANON_THROTTLED_TEXT = '获取免登录体验凭据太频繁了,请稍等一会儿再试。'
/** 还没有任何失败码时的"正在获取"(断网/超时/服务端换了码 ⇒ 说"正在获取",**不编状态**)。 */
export const AI_ANON_PREPARING_TEXT = '正在获取官方 AI 服务的免登录体验凭据,请稍候再发送一次。'
/** 免登录入口**没开**(`anon_disabled`;服务端 NUXT_AI_ANON_ENABLED 默认 false ⇒ 生产上大概率是它)。 */
export const AI_ANON_DISABLED_TEXT =
  '官方 AI 服务的免登录体验当前未开放,请登录 CCGSL 通行证后使用;也可以在「设置 → AI 服务器助手」里填写自己的 OpenAI 兼容服务。'

/** aiAnonFallbackText:某个匿名失败态对应的本地兜底句(不是失败态 ⇒ 空串)。 */
export function aiAnonFallbackText(state: AiAnonState): string {
  switch (state) {
    case 'pool_exhausted': return AI_ANON_POOL_EXHAUSTED_TEXT
    case 'pool_degraded': return AI_ANON_POOL_DEGRADED_TEXT
    case 'disabled': return AI_ANON_DISABLED_TEXT
    case 'unavailable': return AI_ANON_UNAVAILABLE_TEXT
    case 'throttled': return AI_ANON_THROTTLED_TEXT
  }
  return ''
}

/**
 * withAnonFields:用 /api/coreyun/status 的 ai 段补齐 provider 里缺席/不说信息的匿名字段。
 *
 * 只在 provider **没有**说法时才覆盖(它自己的 anon_state 只要不是 `not_anonymous` 就是权威);
 * 空/undefined 的 ai 段 ⇒ 原样返回。这样界面只有一个状态入口,不需要两处各判一次。
 */
export function withAnonFields(
  p: AiProviderStatus | null | undefined,
  ai: AiStatusAI | null | undefined,
): AiProviderStatus | null {
  if (!p) return p ?? null
  if (!ai) return p
  const out: AiProviderStatus = { ...p }
  const anonUninformative = !out.anon_state || out.anon_state === 'not_anonymous'
  if (anonUninformative && ai.anon_state && ai.anon_state !== 'not_anonymous') out.anon_state = ai.anon_state
  if (out.mode === undefined && (ai.mode === 'anonymous' || ai.mode === 'account')) out.mode = ai.mode
  if (out.anonymous === undefined && typeof ai.anonymous === 'boolean') out.anonymous = ai.anonymous
  if (typeof out.blocks_new_chat !== 'boolean' && typeof ai.blocks_new_chat === 'boolean') {
    out.blocks_new_chat = ai.blocks_new_chat
  }
  if (typeof out.shows_exhausted !== 'boolean' && typeof ai.shows_exhausted === 'boolean') {
    out.shows_exhausted = ai.shows_exhausted
  }
  if (typeof out.account_credential_ready !== 'boolean' && typeof ai.account_credential_ready === 'boolean') {
    out.account_credential_ready = ai.account_credential_ready
  }
  if (typeof out.anon_credential_ready !== 'boolean' && typeof ai.anon_credential_ready === 'boolean') {
    out.anon_credential_ready = ai.anon_credential_ready
  }
  if (!out.day && typeof ai.day === 'string') out.day = ai.day
  if (!out.notice_text && ai.notice_text) out.notice_text = ai.notice_text
  return out
}

/**
 * aiAnonStateOf:匿名通道的 6 态机器码。
 *
 * 优先级:后端 `anon_state` **逐字** > 拉取失败的机器码(`code`)。
 * 拿不到任何机器码 ⇒ `not_anonymous`(不许替服务端编一个状态)。
 */
export function aiAnonStateOf(p: AiProviderStatus | null | undefined): AiAnonState {
  if (!p) return 'not_anonymous'
  const s = p.anon_state
  if (typeof s === 'string' && s) return s
  switch (p.code) {
    case 'anon_disabled': return 'disabled'
    case 'ai_unavailable':
    case 'ai_secret_drift':
    case 'ai_key_revoked':
    case 'ai_provision_failed':
    case 'unauthorized': return 'unavailable'
    case 'rate_limited': return 'throttled'
    case 'anon_pool_exhausted': return 'pool_exhausted'
    case 'anon_pool_degraded': return 'pool_degraded'
  }
  return 'not_anonymous'
}

/**
 * aiAnonMessage:匿名通道该显示的那句**后端文案**(没有 ⇒ 空串)。
 *
 * 顺序:`anon_message`(后端按匿名状态选的那五句)> `notice_text`(服务端逐字)> `reason`。
 * ⚠ `reason` 排最后是**故意的**:后端 resolveProvider 在"额度用尽"那一支给的是**账号**那句
 * 产品定稿文案(「您的试用额度用完,请自行配置api…」),它对没有账号的人不是事实 ⇒
 * 只有前面两个都没有时才会用到它。
 */
export function aiAnonMessage(p: AiProviderStatus | null | undefined): string {
  const am = p?.anon_message
  if (typeof am === 'string' && am.trim()) return am
  const nt = p?.notice_text
  if (typeof nt === 'string' && nt.trim()) return nt
  const r = p?.reason
  if (typeof r === 'string' && r.trim()) return r
  return ''
}

/** aiAnonShowsExhausted:公共池的额度条该不该画成"用尽"。 */
export function aiAnonShowsExhausted(p: AiProviderStatus | null | undefined): boolean {
  if (!p) return false
  if (typeof p.shows_exhausted === 'boolean') return p.shows_exhausted
  // 老后端(没有 shows_exhausted):只认机器码派生出来的 pool_exhausted。
  // **绝不**看 percent_remaining:契约里 remainingYuan 缺失时它会算成 0%,
  // 把"没有信息"画成"用完了"是把用户吓跑的最快办法。
  return aiAnonStateOf(p) === 'pool_exhausted'
}

/** 匿名通道里"这条额度条不该画满"的几档(用尽 / 干涸 / 没开 / 暂不可用 / 太频繁)。 */
const ANON_BAR_EMPTY_STATES = ['pool_exhausted', 'pool_degraded', 'disabled', 'unavailable', 'throttled']

/** AiAnonNotice 是匿名通道的**非阻断**状态提示(与闸门卡不同:它不拦发送)。 */
export interface AiAnonNotice {
  /** 6 态机器码(界面据 data-ai-anon-state 可核对)。 */
  state: AiAnonState
  /** 一句话标题(每档不同 —— 三档的处置不一样,不能合并成一句)。 */
  title: string
  /** 后端那句原话(缺席才用本地兜底,与后端常量逐字节同串)。 */
  text: string
  /**
   * 可做的动作:
   *   retry —— 过一会儿会好 / 太频繁 ⇒ 「重试获取凭据」;
   *   login —— 这个入口当前**没开**,重试再多也没用 ⇒ 给登录(升级)入口。
   */
  action: 'retry' | 'login'
}

/** 「没开放」那一句的标题(不是"服务挂了",也不是用户做错了什么)。 */
export const AI_ANON_DISABLED_TITLE = '免登录体验当前未开放'
/** 「暂时不可用」那一句的标题(过一会儿会好)。 */
export const AI_ANON_UNAVAILABLE_TITLE = '官方 AI 服务暂时不可用'
/** 「太频繁」那一句的标题(等一会儿,不是"没开")。 */
export const AI_ANON_THROTTLED_TITLE = '获取免登录凭据太频繁'
/** 「上游干涸」那一句的标题(所有人都一样)。 */
export const AI_ANON_DEGRADED_TITLE = '官方 AI 服务当前额度不足'

const ANON_NOTICE_SPEC: Record<string, { title: string; action: 'retry' | 'login' }> = {
  // 「没开放」那一档**不能**给"重试":重试再多次也一样,能立刻解决的只有登录。
  disabled: { title: AI_ANON_DISABLED_TITLE, action: 'login' },
  unavailable: { title: AI_ANON_UNAVAILABLE_TITLE, action: 'retry' },
  throttled: { title: AI_ANON_THROTTLED_TITLE, action: 'retry' },
  pool_degraded: { title: AI_ANON_DEGRADED_TITLE, action: 'retry' },
}

/**
 * aiAnonNotice:匿名通道要不要显示一条**非阻断**的状态条(不要 ⇒ null)。
 *
 * 覆盖 `disabled`(没开)/ `unavailable`(暂不可用)/ `throttled`(太频繁)/ `pool_degraded`(上游干涸)。
 * 三件**不许**:
 *   · `pool=low` 必须**静默**(契约:low 对匿名调用方不产生 notice,不许为它编一条消息)
 *     ⇒ `ready` 档不在这里,`aiPoolWarning` 也对匿名模式返回空串;
 *   · 闸门卡已经把同一句话说出来了(池干 ⇒ degraded 卡)时**不叠第二条**;
 *   · 拿不到任何机器码时不给横幅(不许替服务端编状态)。
 */
export function aiAnonNotice(p: AiProviderStatus | null | undefined): AiAnonNotice | null {
  if (!p) return null
  if (p.official !== true) return null // 自备通道:公共池的状态与他无关
  const state = aiAnonStateOf(p)
  // hasOwnProperty 而不是直接取值:state 可能来自服务端下发的字符串,
  // 直接索引会把 `constructor` / `toString` 这类原型属性当成"命中了一档"。
  if (!Object.prototype.hasOwnProperty.call(ANON_NOTICE_SPEC, state)) return null
  const spec = ANON_NOTICE_SPEC[state]
  // 池干那一档:闸门卡(标题「官方 AI 服务暂时不可用」)已经逐字说了后端那句话 ⇒ 不重复。
  if (state === 'pool_degraded' && aiGateOf(p) === 'degraded') return null
  const text = aiAnonMessage(p) || aiAnonFallbackText(state)
  if (!text) return null
  return { state, title: spec.title, text, action: spec.action }
}

/**
 * aiUpgradeVisible:登录**升级**入口该不该出现(它是非阻断的:出现不拦任何东西)。
 *
 * 出现条件只有一个 —— 生效凭据是公共池(`login_need === 'anonymous'`,一个**工作状态**)。
 * 已经登录 / 账号凭据就绪 / 两份凭据都没有(那是 upgrade 闸门)时都不给它。
 */
export function aiUpgradeVisible(p: AiProviderStatus | null | undefined): boolean {
  if (!p) return false
  if (p.official !== true) return false
  if (p.login_need === 'anonymous') return true
  // 字段缺失(老后端)时的兜底:确实在池子上、也确实没登录 ⇒ 给升级入口。
  if (p.login_need === undefined && aiEffectiveMode(p) === 'anonymous' && p.passport_logged_in === false) return true
  return false
}

/** 升级条上的那句说明(非阻断:用户现在**能用**,这只是一条可选的路)。 */
export const AI_ANON_UPGRADE_HINT =
  '你正在使用多人共享的公共体验额度:别人使用时可能会变慢或排队。'
/** 升级入口展开的通行证组件标题。 */
export const AI_ANON_UPGRADE_LOGIN_TITLE = '登录 CCGSL 通行证,领取你自己的额度'

/**
 * aiNoticeText:服务端 notice_text **逐字**优先;缺席(或只有空白)才用本地兜底那句。
 * 不做 trim/拼接:服务端那句话是产品定稿,任何"顺手加工"都会让它与服务端对不上。
 */
export function aiNoticeText(p: AiProviderStatus | null | undefined, fallback: string): string {
  const raw = p?.notice_text
  if (typeof raw === 'string' && raw.trim()) return raw
  return fallback
}

/**
 * aiPoolWarning:官方服务的**非阻断**预警文案('' = 一个提示都不显示)。
 *
 * 只有一种情况要显示:官方通道 + **账号**凭据 + 服务端 pool === 'low'。此时请求仍然会成功,
 * 所以它是一条预警横幅、绝不禁用发送(与 degraded 闸门是两回事)。
 * 另外几档按语义各自处理:
 *   · **匿名(公共池)模式:一个提示都不给** —— 契约里 `pool=low` 对匿名调用方**不产生 notice**
 *     ("不许为它编一条消息");池子的健康度由 anon_state 那一套单独表达;
 *   · 'ok'      —— 没提示;
 *   · 'dry'     —— 已经由闸门拦住并给出服务端原话,这里不叠第二层;
 *   · 'unknown' —— 服务端自己的探针坏了,**故意**不等于 dry ⇒ 界面上绝不能当成停机提示。
 * 已拦住(blocked)时也不显示:那时闸门已经说过原因,再叠一条"偏低"会被读成"还能用"。
 */
export function aiPoolWarning(p: AiProviderStatus | null | undefined): string {
  if (!p) return ''
  if (p.official !== true) return '' // 自备通道:官方池子的健康度与他无关
  if (aiEffectiveMode(p) === 'anonymous') return '' // 公共池:low 是静默档
  if (p.blocked === true) return '' // 已经拦住了(池干 / 额度尽):预警会被误读成"仍然可用"
  if (p.pool !== 'low') return '' // ok / dry / unknown / 缺席 都不显示
  return aiNoticeText(p, AI_POOL_LOW_TEXT)
}

/** gateBlocksSend:这个**闸门**是否应该拦住发送(凭据 / 条款那两维)。 */
export function gateBlocksSend(g: AiGate): boolean {
  switch (g) {
    case 'anon':      // 当日公共额度用尽(后端 blocks_new_chat=true)
    case 'quota':     // 账号自己的额度用尽
    case 'credential':
    case 'upgrade':
    case 'terms':
    case 'obsolete':
    case 'blocked':
      return true
    default:
      // own / ready 当然不拦;degraded 也**不拦**(上游干涸时后端 blocks_new_chat=false,
      // 拦了用户连"再试一次"都做不到);unknown 交给后端 409 + 可读原因。
      return false
  }
}

/**
 * aiSendBlocked:发送路径的**唯一**拦截判据(与后端 Ready() + resolveProvider 同口径)。
 *
 * 两个来源取或:
 *   ① aiBlocksNewChat —— 后端说"这份凭据该拦住新对话"(额度/池子那一维;
 *      老后端退回旧判据,所以老部署行为不变);
 *   ② gateBlocksSend —— 凭据缺失 / 条款未接受 / 地址失效这些**没有 Key 可取**的档,
 *      发出去只会拿回一句 409 并丢掉用户已经打好的那句话。
 *
 * ⚠ 不能用 `blocked`、也不能用 `ready` 单判:`blocked=true` 在上游干涸时**不拦**,
 * 而 `ready=false` 也有"公共池可用但账号话术未就绪"这类不该拦的形态。
 */
export function aiSendBlocked(p: AiProviderStatus | null | undefined): boolean {
  return aiBlocksNewChat(p) || gateBlocksSend(aiGateOf(p))
}

/** AiGateView 是闸门该用哪种**渲染**。 */
export type AiGateView = 'none' | 'card' | 'login'

/**
 * aiGatePresentation:闸门的渲染形态(把"画不画卡"的判据留在模型里,页面只管摆位置)。
 *  - login  `upgrade`:两份凭据都没有 ⇒ 直接摆通行证登录组件(它就是升级入口)
 *  - none   own / ready / unknown:没有要说的事
 *  - card   其余:一张状态卡(标题 + 说明 + 动作)
 */
export function aiGatePresentation(g: AiGate): AiGateView {
  if (g === 'upgrade') return 'login'
  if (g === 'own' || g === 'ready' || g === 'unknown') return 'none'
  return 'card'
}

/** aiGateTitle:闸门的一句话标题(给用户看的,不用开发者词汇)。 */
export function aiGateTitle(g: AiGate): string {
  switch (g) {
    case 'upgrade':
      // ⚠ 旧标题(「…需要先登录 CCGSL 通行证」)已删除:登录是**升级**,
      // 免登录公共池才是"能不能用"的那条路。
      return '登录后即可继续使用官方 AI 服务'
    case 'anon':
      return '今天的公共体验额度已用完'
    case 'credential':
      return '已登录,但还没有取到 AI 服务凭据'
    case 'quota':
      return '官方 AI 额度已用完'
    case 'degraded':
      // 官方服务侧的问题(**不是**用户的额度):标题只说"暂时不可用",不归因到用户头上。
      return '官方 AI 服务暂时不可用'
    case 'terms':
      return '需要先接受《CCGSL AI服务条款》'
    case 'obsolete':
      return 'AI 接口地址已停止服务'
    case 'blocked':
      return 'AI 对话暂不可用'
    default:
      return ''
  }
}

/** aiGateDetail:闸门下的操作说明。后端原话优先透出。 */
export function aiGateDetail(g: AiGate, p?: AiProviderStatus | null): string {
  const reason = (p?.reason ?? '').trim()
  switch (g) {
    case 'upgrade':
      // 说清三件事:为什么现在不能用、登录能得到什么、以及**不登录**也还有别的路。
      return '免登录的公共体验额度当前不可用。登录 CCGSL 通行证即可获得你自己账号的额度,' +
        '且不受并发限制(一次登录,AI 开服与云存档共用)。' + (reason ? '\n' + reason : '')
    case 'anon':
      // 公共池当日用尽:文案是**后端那五句之一**(anon_message 逐字优先),
      // 绝不用账号那句(它说"你的试用额度用完",对没有账号的人不是事实)。
      return aiAnonMessage(p) || aiAnonFallbackText('pool_exhausted')
    case 'credential':
      return '账号已登录,只是本机还没取到凭据(常见于首次下发失败或服务端繁忙)。' +
        '点「重试获取凭据」即可,不需要重新登录。' + (reason ? '\n' + reason : '')
    case 'quota':
      // ⚠ 这一支是**账号**额度用尽:**逐字节保持原样**(产品定稿)。
      return '官方 AI 的赠送额度已经用完,新的对话会被拦下(不会白花一次请求)。' +
        '可以等额度刷新,或在「设置 → AI 服务器助手」里填写自己的 API Key 改用自有服务。' +
        (reason ? '\n' + reason : '')
    case 'degraded': {
      // 公共池那条:后端的 anon_message / notice_text 比 reason 贴切(账号那句不适用);
      // 账号那条:reason 优先(逐字),再 notice_text,最后本地兜底 —— 与从前逐字一致。
      if (aiEffectiveMode(p) === 'anonymous') {
        return aiAnonMessage(p) || aiNoticeText(p, AI_SERVICE_DEGRADED_TEXT)
      }
      // 服务端原话优先:reason 就是它自己的那句话(池干时 = notice_text 逐字)。
      // **绝不**在这里给"配置自己的 API"的建议 —— 用户的试用额度还在。
      return reason || aiNoticeText(p, AI_SERVICE_DEGRADED_TEXT)
    }
    case 'terms':
      return '首次使用官方 AI 服务需要接受《CCGSL AI服务条款》。接受后即可继续本次对话。'
    case 'obsolete':
      return reason || '你填写的 API 地址是本软件的旧地址,已经停止服务。' +
        '请在「设置 → AI 服务器助手」改成你自己的服务商地址,或清空「API Key」改用官方 AI 服务。'
    case 'blocked':
      return reason || 'AI 服务当前不可用。'
    default:
      return reason
  }
}

// ---------------------------------------------------------------------------
// 额度条:账号条与**公共池条**口径不同,必须分开取数
// ---------------------------------------------------------------------------

/** quotaVisible:额度条只在官方通道且凭据就绪时显示(没开通就显示 0% 会误导)。 */
export function quotaVisible(p: AiProviderStatus | null | undefined): boolean {
  if (!p) return false
  if (aiGateOf(p) === 'own') return false
  return p.credential_ready === true || p.provisioned === true
}

/** quotaPercent:剩余额度百分比(0..100)。取整后的 0% **不等于**用尽。 */
export function quotaPercent(p: AiProviderStatus | null | undefined): number {
  const raw = Number(p?.percent_remaining)
  if (!Number.isFinite(raw)) return 0
  if (raw <= 0) return 0
  if (raw >= 100) return 100
  return Math.floor(raw)
}

/**
 * quotaText:额度条旁的一句话。
 *
 * **公共池用池子那句标签**(多人共享 / 排队),不是百分比 —— 池子的额度是所有人共用的,
 * 给这个用户画一个"剩余 N%"既不是他的额度,也会被误读成"这是我的"。
 * 账号那一支保持原样(用尽与"信息缺失"分开说)。
 */
export function quotaText(p: AiProviderStatus | null | undefined): string {
  if (aiEffectiveMode(p) === 'anonymous') return AI_ANON_POOL_BAR_LABEL
  if (p?.quota_exhausted === true) return '额度已用完'
  if (!quotaVisible(p)) return '额度信息暂不可用'
  return '剩余额度 ' + quotaPercent(p) + '%'
}

/** quotaDetailText:额度数字明细(服务端没给赠送额时不编造)。 */
export function quotaDetailText(p: AiProviderStatus | null | undefined): string {
  const parts = quotaDetailParts(p)
  return [parts.left, parts.right].filter(Boolean).join(' / ')
}

/**
 * quotaDetailParts:额度数字明细拆成左右两段。
 * 为什么拆开:界面上的中文是靠「整串匹配」翻译的,拼在一起的动态串(剩余 ¥8.2 / 共 ¥10)
 * 在英文界面里无法翻译;拆成两个文本节点后,各自的**前缀键**('剩余 ¥' / '共 ¥')都能命中。
 */
export function quotaDetailParts(p: AiProviderStatus | null | undefined): { left: string; right: string } {
  const granted = Number(p?.granted_yuan)
  const remaining = Number(p?.remaining_yuan)
  if (!Number.isFinite(granted) || granted <= 0) return { left: '', right: '' }
  const left = Number.isFinite(remaining) ? Math.max(0, remaining) : 0
  return { left: '剩余 ¥' + fmtYuan(left), right: '共 ¥' + fmtYuan(granted) }
}

/** AiQuotaBar:额度条的完整取数模型(页面只负责把字段摆到 DOM 上)。 */
export interface AiQuotaBar {
  /** pool = 公共池条(标签/取数都与账号条不同);none = 不显示。 */
  kind: 'none' | 'pool' | 'account'
  /** 条上的标签(公共池 = 共享/排队那句;账号 = 剩余额度 N% / 额度已用完)。 */
  label: string
  /** 进度条的值(0..100)。 */
  percent: number
  /** 是否该画成"用尽"(账号:后端 quota_exhausted;池子:后端 shows_exhausted)。 */
  exhausted: boolean
  detailLeft: string
  detailRight: string
}

/**
 * aiQuotaBar:额度条的**唯一**取数口。
 *
 * ★ 公共池条的铁律:**不许**用 percentRemaining 推百分比 ——
 *   · 契约里 `remainingYuan` 缺失时它会被算成 0%,把"没有信息"画成"用完了";
 *   · 而且它算的是**池子**的余额,不是这个用户的额度。
 *   所以池子条的"满/空"只由后端字段派生:`shows_exhausted`(用尽)+ `anon_state`(那几档
 *   不该画满)。金额明细在池子模式下一律**不显示**(额度和别人共用,画"剩余 ¥8.2"是假的归属)。
 * 账号条保持原样:百分比 + 金额明细 + quota_exhausted 的告警配色(产品定稿)。
 */
export function aiQuotaBar(p: AiProviderStatus | null | undefined): AiQuotaBar {
  const none: AiQuotaBar = { kind: 'none', label: '', percent: 0, exhausted: false, detailLeft: '', detailRight: '' }
  if (!p) return none
  if (p.official === false) return none // 自有服务商:官方额度与它无关
  const gate = aiGateOf(p)
  if (gate === 'upgrade') return none // 一份凭据都没有:谈额度没有意义
  if (!quotaVisible(p) && gate !== 'quota' && gate !== 'anon') return none
  if (aiEffectiveMode(p) === 'anonymous') {
    const exhausted = aiAnonShowsExhausted(p)
    const empty = exhausted || ANON_BAR_EMPTY_STATES.includes(String(aiAnonStateOf(p)))
    return {
      kind: 'pool',
      label: AI_ANON_POOL_BAR_LABEL,
      percent: empty ? 0 : 100,
      exhausted,
      detailLeft: '',
      detailRight: '',
    }
  }
  const parts = quotaDetailParts(p)
  return {
    kind: 'account',
    label: quotaText(p),
    percent: quotaPercent(p),
    exhausted: p.quota_exhausted === true,
    detailLeft: parts.left,
    detailRight: parts.right,
  }
}

/** fmtYuan:金额最多两位小数,去掉无意义的尾零(¥2.50 → 2.5、¥3.00 → 3)。 */
export function fmtYuan(v: number): string {
  if (!Number.isFinite(v) || v <= 0) return '0'
  const s = (Math.round(v * 100) / 100).toFixed(2)
  return s.replace(/\.?0+$/, '')
}
