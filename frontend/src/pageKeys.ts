// pageKeys.ts —— 跨页交接用的 localStorage 键与读写(唯一来源)。
//
// 这些键名是**跨页协议**:下载页与新建页各自读写同一个键,任何一侧改成别的字符串
// 都不会报错,只会「交接数据读不到、界面没反应」。所以键名与读写集中在这里
// (原来在 DownloadPage.vue 与 ConfigurePage.vue 各定义一份,还有一处直接写裸字面量,
// 见 smell-check F-792)。
//  1. ccgsl-simple-mode = '1':新建页「新手模式」写入,下载页读取并负责清除
//     (退出新手模式 / 简易下载完成时清掉,是一次性标记);
//  2. ccgsl-pending-core = JSON:下载页「用这个核心新建服务器」/ 简易下载完成时写入,
//     新建页 onMounted 消费(读取 + 删除,见 takePendingCore)。
//  3. ccgsl-pending-ai-analyze = JSON:服务器详情窗口(独立标签页)点「错误分析」时写入,
//     主窗口(App.vue)收到原生 storage 事件后**消费**(= 给写入方的"已被接手"回执)
//     并切到「AI 开服」页。它比前两个多一层协议,所以除了 take 还导出**只读**取值:
//
// 键值语义固定,只能加不能改;新增交接项请在这里加键 + 读写函数。

export const SIMPLE_FLAG_KEY = 'ccgsl-simple-mode'
export const PENDING_CORE_KEY = 'ccgsl-pending-core'
export const PENDING_AI_ANALYZE_KEY = 'ccgsl-pending-ai-analyze'

export interface PendingCore {
  file?: string
  path?: string
  core_name?: string
  mc_version?: string
}

export function simpleFlagSet(): boolean {
  return localStorage.getItem(SIMPLE_FLAG_KEY) === '1'
}

export function setSimpleFlag(): void {
  localStorage.setItem(SIMPLE_FLAG_KEY, '1')
}

export function clearSimpleFlag(): void {
  localStorage.removeItem(SIMPLE_FLAG_KEY)
}

export function setPendingCore(core: PendingCore): void {
  localStorage.setItem(PENDING_CORE_KEY, JSON.stringify(core))
}

/**
 * takePendingCore 消费待处理核心:读到就删除(一次性),解析失败返回 null。
 * 与修复前一致:只要键存在就删掉,哪怕内容坏了(否则坏数据会一直卡在页面上)。
 */
export function takePendingCore(): PendingCore | null {
  const raw = localStorage.getItem(PENDING_CORE_KEY)
  if (!raw) return null
  localStorage.removeItem(PENDING_CORE_KEY)
  try {
    return JSON.parse(raw) as PendingCore
  } catch {
    return null
  }
}

/**
 * PendingAiAnalyze 是 ccgsl-pending-ai-analyze 里 JSON 的形状(服务器窗口写、主窗口读)。
 *
 * 字段都是跳转协议的组成部分,不要省略:
 *  - id     本次写入的令牌。写入方靠"键里换成了别人的 id / 键没了"判断这次交接的归属;
 *  - at     写入时刻。「AI 开服」页只在**新鲜**的交接上显示提示(见 aiAnalyzeNav.aiAnalyzeNote),
 *           否则一次没人消费的陈旧交接会让提示在很久以后冒出来;
 *  - server 服务器名。**只用来显示一句提示**,不是分析必需的上文 ——
 *           分析结果活在后端全局唯一的 AI 会话里,AI 页订阅 /api/ai/events 就能看到。
 */
export interface PendingAiAnalyze {
  id: string
  at: number
  server?: string
}

/** parsePendingAiAnalyze 解析键的原始值(坏 JSON / 形状不对一律 null,由调用方决定怎么办)。 */
export function parsePendingAiAnalyze(raw: string | null): PendingAiAnalyze | null {
  if (!raw) return null
  try {
    const p = JSON.parse(raw) as PendingAiAnalyze
    if (!p || typeof p !== 'object' || typeof p.id !== 'string' || p.id === '') return null
    return p
  } catch {
    return null
  }
}

/**
 * setPendingAiAnalyze 写入「请到 AI 开服页分析服务器 server」的交接,返回写入内容(含令牌)。
 * id/at 在这里生成(唯一来源),调用方不需要自己造。
 */
export function setPendingAiAnalyze(server: string, now: number = Date.now()): PendingAiAnalyze {
  const payload: PendingAiAnalyze = {
    id: `${now.toString(36)}-${Math.random().toString(36).slice(2, 10)}`,
    at: now,
    server,
  }
  localStorage.setItem(PENDING_AI_ANALYZE_KEY, JSON.stringify(payload))
  return payload
}

/**
 * takePendingAiAnalyze 消费交接:读到就删除(一次性),解析失败返回 null。
 * 与 takePendingCore 同一约定:只要键存在就删掉,哪怕内容坏了(否则坏数据会一直卡在那儿)。
 */
export function takePendingAiAnalyze(): PendingAiAnalyze | null {
  const raw = readPendingAiAnalyzeRaw()
  if (raw === null) return null
  localStorage.removeItem(PENDING_AI_ANALYZE_KEY)
  return parsePendingAiAnalyze(raw)
}

/**
 * readPendingAiAnalyzeRaw 只读不删。
 *
 * 存在的理由:写入方(服务器详情窗口)要轮询"这个键还在不在"来判断有没有主窗口接手,
 * 所以它**不能**用 take(那会把交接吃掉,主窗口就看不到了);还需要区分
 * 「键没了」(= 被消费)与「键在但是坏 JSON」(= 不能当成被接手,该走兜底)。
 */
export function readPendingAiAnalyzeRaw(): string | null {
  return localStorage.getItem(PENDING_AI_ANALYZE_KEY)
}
