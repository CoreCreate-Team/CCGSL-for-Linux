// aiAnalyzeNavEnv.ts —— 把 aiAnalyzeNav.ts 的抽象环境接到真实的浏览器 API 上。
// 真实实现必须 import pageKeys.ts 的读写函数(键名是跨页协议、唯一来源在那儿),
// 所以它放在这里;逻辑与真实 API 之间只隔一个 AiNavEnv 接口。
import { AI_PAGE_HASH, type AiNavEnv } from './aiAnalyzeNav'
import { readPendingAiAnalyzeRaw, setPendingAiAnalyze } from './pageKeys'

export function realAiNavEnv(): AiNavEnv {
  return {
    writePending: (server) => setPendingAiAnalyze(server),
    readPendingRaw: () => readPendingAiAnalyzeRaw(),
    openTab: (url) => window.open(url, '_blank'),
    setHash: (hash) => { location.hash = hash },
    aiPageUrl: () => location.pathname + AI_PAGE_HASH,
    now: () => Date.now(),
    sleep: (ms) => new Promise<void>((resolve) => window.setTimeout(() => resolve(), ms)),
  }
}
