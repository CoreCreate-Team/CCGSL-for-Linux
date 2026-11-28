// netGuard.ts — 「请求绝不允许无限期排队」的兜底工具。
//
// 浏览器同源连接额度被长连接占满后,fetch **不会报错**,它会一直排队(没有超时),
// 页面表现就是"永久骨架屏,没有任何提示"。结构性的修法是 ssePolicy/sharedEvents 把
// 长连接压到 1~2 条,但"额度被别的页面吃光"仍可能发生,所以每一处"加载中"都必须有
// **超时 + 可读错误 + 可重试**。

// errText 剥掉 fetch 封装加上的 "Error: " 前缀(全站统一实现,避免同一段文案在有的页面是
// 「创建失败: 服务器名不能包含 ..」,在有的页面是「创建失败: Error: 服务器名不能包含 ..」)。
export function errText(e: unknown): string {
  // (只剥一层:后端文案里自己带的 "Error: " 不会再被吃掉,便于排查。)
  return String(e).replace(/^(?:[A-Za-z_$][\w$]*)?Error:\s*/, '')
}

// 兜底死线(毫秒)。普通请求基线是几十毫秒,15 秒还没返回只可能是排队/卡死。
export const REQUEST_DEADLINE_MS = 15000

export class RequestDeadlineError extends Error {
  readonly deadline = true
  constructor(what: string, ms: number) {
    super(`${what}超时(${Math.round(ms / 1000)} 秒未响应):浏览器与服务器的连接可能被其它标签页的长连接占满。请稍后点「重试」;若一直失败,关掉多余的标签页后重试。`)
    this.name = 'RequestDeadlineError'
  }
}

// withDeadline 给任意 Promise 加"请求超时":超时抛出可读的 RequestDeadlineError。
export function withDeadline<T>(p: Promise<T>, what = '请求', ms = REQUEST_DEADLINE_MS): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const timer = setTimeout(() => reject(new RequestDeadlineError(what, ms)), ms)
    p.then(
      (v) => { clearTimeout(timer); resolve(v) },
      (e) => { clearTimeout(timer); reject(e) },
    )
  })
}

export function isDeadlineError(e: unknown): boolean {
  return e instanceof RequestDeadlineError || (!!e && typeof e === 'object' && (e as { deadline?: boolean }).deadline === true)
}

// withRetryHint 只给"排队/超时"这类**可以重试**的错误补一句可操作的下一步;
// 普通业务错误(例如「服务器名不能包含 ..」)原文就是最清楚的说明,不再加尾巴。
export function withRetryHint(msg: string): string {
  if (!/超时/.test(msg)) return msg
  return msg.includes('重试') ? msg : msg + '(可点「重试」或刷新页面重新加载)'
}
