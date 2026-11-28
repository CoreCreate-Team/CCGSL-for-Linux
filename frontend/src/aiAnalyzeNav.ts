// aiAnalyzeNav.ts —— 「错误分析」跳到「AI 开服」页的跨窗口交接(唯一来源)。
//
// 为什么需要它(修的是一条死代码):服务器详情是**独立标签页**
// (ServersPage 用 window.open(location.pathname + '#/server/<名字>/<页签>') 打开),
// 该路由下整个标签页就是详情窗口、不套主壳层(App.vue 的 isServerWindow 分支,
// 'server' 不在 pages 表里)。所以 ServerAiTab 原来按主壳层
// `document.querySelector('.ccgsl-nav')` 判断"能不能请壳层切页"的判据**在本窗口恒为假**:
//
// 现在的协议(复用仓库既有的跨页交接范式:localStorage 键 + 读一次就删,见 pageKeys.ts):
//   ③ 写入方轮询该键:ACK 窗口内被消费 → 有人接管,结束;没人消费 → 兜底把「AI 开服」
//      页打开(新标签页 #/ai;被弹窗拦截则把本标签页切到 #/ai,见 goToAiPage)。
//
// 跳转不需要传任何分析上下文:分析结果活在后端全局唯一的 AI 会话里,AI 页一订阅
// /api/ai/events(外加 onMounted 的 GET /api/ai/run)就能看到全部步骤与输出。

import type { PendingAiAnalyze } from './pageKeys'

export const AI_NAV_ACK_MS = 1500
export const AI_NAV_POLL_MS = 50
export const AI_PAGE_HASH = '#/ai'
export const AI_ANALYZE_NOTE_TTL_MS = 60_000

export const AI_NAV_TAKEN_OVER = 'taken-over' 
export const AI_NAV_OPENED_TAB = 'opened-tab' 
export const AI_NAV_SELF_HASH = 'self-hash' 

/**
 * AiNavEnv 是这段逻辑用到的浏览器能力(全部可注入,便于单测把"另一个窗口的行为"脚本化)。
 * 真实实现见 aiAnalyzeNavEnv.ts 的 realAiNavEnv()。
 */
export interface AiNavEnv {
  /** 写交接(返回写入内容;localStorage 不可用时由调用方吞掉异常)。 */
  writePending: (server: string) => PendingAiAnalyze
  /** 只读交接键的原始值(null = 键不存在 = 已被消费)。 */
  readPendingRaw: () => string | null
  /** 打开新标签页(返回 null 表示被弹窗拦截)。 */
  openTab: (url: string) => unknown
  /** 把本标签页切到某个哈希。 */
  setHash: (hash: string) => void
  /** 新标签页要打开的地址(带 #/ai 深链)。 */
  aiPageUrl: () => string
  now: () => number
  sleep: (ms: number) => Promise<void>
}

/** idOf 取载荷里的令牌;键没了/坏 JSON/没有 id 一律空串。 */
function idOf(raw: string | null): string {
  if (!raw) return ''
  try {
    const p = JSON.parse(raw) as { id?: unknown }
    if (!p || typeof p !== 'object' || typeof p.id !== 'string' || p.id === '') return ''
    return p.id
  } catch {
    return ''
  }
}

/**
 * waitForAiPageTakeover 等主窗口把这个键消费掉(= 回执)。
 *
 * 判"已被接手"的两种情况:
 *  - 键不存在了:主窗口读一次就删,删掉即表示它正在切到 AI 开服页;
 *  - 键里的 id 换成了别人的:说明另一个写入方(另一个服务器窗口)已经写了新的交接,
 *    当前这份会被处理,不必再叠加一个新标签页。
 * 坏 JSON(键在、但读不出 id)不算接手 —— 宁可走兜底,也不能让用户停在"点了没反应"。
 */
export async function waitForAiPageTakeover(
  token: string,
  env: AiNavEnv,
  timeoutMs: number = AI_NAV_ACK_MS,
  pollMs: number = AI_NAV_POLL_MS,
): Promise<boolean> {
  if (!token) return false
  const deadline = env.now() + timeoutMs
  for (;;) {
    const raw = env.readPendingRaw()
    if (raw === null) return true
    const cur = idOf(raw)
    if (cur !== '' && cur !== token) return true
    if (env.now() >= deadline) return false
    await env.sleep(pollMs)
  }
}

/**
 * goToAiPage 请「AI 开服」页接管这次错误分析。返回走了哪条路(AI_NAV_* 常量)。
 *
 * 兜底为什么是新标签页而不是直接改本标签页的哈希:本标签页是**服务器详情窗口**,
 * 把它改成主壳层 AI 页会让用户手里的服务器详情(控制台/文件页签状态)当场消失。
 * 新标签页是主窗口语义(与 ServersPage 打开详情窗口用的是同一个 window.open 约定)。
 * 但 window.open 可能被拦(且它发生在 await 之后,不再有"用户手势"保证),所以
 * 拦截时再退回改哈希 —— 两条兜底都不成功等于"点了没反应",那是禁止的结果。
 */
export async function goToAiPage(server: string, env: AiNavEnv): Promise<string> {
  let token = ''
  try {
    token = env.writePending(server)?.id ?? ''
  } catch {
    // localStorage 不可用(隐私模式/配额):别的窗口不可能收到交接,直接走兜底。
    token = ''
  }
  if (token !== '' && (await waitForAiPageTakeover(token, env))) return AI_NAV_TAKEN_OVER
  if (env.openTab(env.aiPageUrl())) return AI_NAV_OPENED_TAB
  env.setHash(AI_PAGE_HASH)
  return AI_NAV_SELF_HASH
}

export function aiAnalyzeNote(handoff: PendingAiAnalyze | null, now: number = Date.now()): string {
  if (!handoff || !handoff.server) return ''
  if (typeof handoff.at === 'number' && now - handoff.at > AI_ANALYZE_NOTE_TTL_MS) return ''
  return `正在分析服务器「${handoff.server}」的日志…`
}

//
// 只登记一次意图(取走即清),所以 ServerAiTab 同时挂在 onMounted 与 onActivated 上
// 也不会发起两次(KeepAlive 首挂会先后触发这两个钩子)。
let analyzeOnTabWanted = false

/** requestAnalyzeOnTab 登记"切到错误分析页签后请自动发起一次分析"。 */
export function requestAnalyzeOnTab(): void {
  analyzeOnTabWanted = true
}

/** takeAnalyzeOnTab 取走登记(取走即清);没有登记时返回 false。 */
export function takeAnalyzeOnTab(): boolean {
  if (!analyzeOnTabWanted) return false
  analyzeOnTabWanted = false
  return true
}
