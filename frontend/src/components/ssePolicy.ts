// ssePolicy.ts — 「一个浏览器最多占几条长连接」的纯策略函数(无副作用、可单测)。
//
// 浏览器对**同一个主机**只允许 6 条 HTTP/1.1 连接,长连接(SSE)会把这些额度一直占着,
// 占满之后**整站**普通请求(fetch)全部排队,页面表现是"永久骨架屏、无报错"。
// 连接数是硬约束,所以"开哪条连接/哪条流降级成轮询"的判断必须能被测试。
//   ① 后端支持多路复用流(/api/events/mux)时:**整个浏览器 1 条连接**携带全部流;
//   ② 后端是旧版本(没有 mux)时:只由**全局唯一的 leader 窗口**开直连 SSE,
//      并且**总数受 budget 限制**(缺省 2),超出的流降级为轮询;
//   ③ 某条流的 SSE 反复失败(broken)时:该流降级为轮询(绝不让它拖住别人的额度)。
//
// 关键不变量(单测锁死):`connections <= budget`,`connections <= 浏览器上限`。

// 长连接硬上限:整个浏览器(同源)最多同时持有的 SSE 条数。
//
// 取 2 而不是 6:额度是**全站共享**的 —— 浏览器还要用它发普通请求
// (/api/servers、/api/settings…),留 4 条给普通请求。
export const CONNECTION_BUDGET = 2

// 浏览器对同一主机的 HTTP/1.1 连接上限(Chromium/Firefox 均为 6)。
export const BROWSER_PER_HOST_LIMIT = 6

export interface PlanInput {
  // 本浏览器当前真的有订阅者的流(去重后的流名)。
  wanted: string[]
  // 允许的长连接上限(缺省 CONNECTION_BUDGET)。
  budget?: number
  // 后端是否支持 /api/events/mux(探测成功才为 true)。
  mux: boolean
  // SSE 反复失败、已判定不可用的流(这些一律走轮询)。
  broken?: string[]
}

export interface PlanResult {
  // 用 mux:开 1 条连接携带全部流。
  mux: boolean
  // 走直连 SSE 的流名。
  sse: string[]
  poll: string[]
  // 本窗口将要持有的长连接条数(硬约束:<= budget 且 <= 浏览器上限)。
  connections: number
}

export function planConnections(input: PlanInput): PlanResult {
  // 预算只能**收紧**,不能放大:全站共享的额度上限就是 CONNECTION_BUDGET,
  // 传更大的值(例如 4)会被夹回上限 —— 否则"全浏览器 <= 2 条"这条不变量就守不住。
  const budget = Math.max(0, Math.min(input.budget ?? CONNECTION_BUDGET, CONNECTION_BUDGET, BROWSER_PER_HOST_LIMIT))
  const wanted = [...new Set(input.wanted.filter((s) => !!s))]
  const broken = new Set(input.broken ?? [])
  const usable = wanted.filter((s) => !broken.has(s))
  if (wanted.length === 0) return { mux: false, sse: [], poll: [], connections: 0 }
  // 预算为 0 表示显式禁用长连接:一律轮询(连 mux 也不开)。
  if (budget === 0) return { mux: false, sse: [], poll: [...wanted], connections: 0 }
  // ① 多路复用可用:全部流走同一条连接(只用 1 个额度)。
  if (input.mux) {
    return { mux: true, sse: [], poll: [], connections: 1 }
  }
  // ②/③ 旧后端或 mux 不可用:直连 SSE 受额度限制,超出的流轮询。
  const sse = usable.slice(0, budget)
  const poll = [...broken].filter((s) => wanted.includes(s)).concat(usable.slice(budget))
  const pollSet = new Set(poll)
  return {
    mux: false,
    sse,
    poll: wanted.filter((s) => pollSet.has(s) && !sse.includes(s)),
    connections: sse.length,
  }
}
