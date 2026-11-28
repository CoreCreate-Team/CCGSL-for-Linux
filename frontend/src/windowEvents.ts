// windowEvents.ts —— 跨窗口/跨页的自定义事件协议(唯一来源)。
//
// 这些事件名是跨模块协议:发送方与订阅方分散在各页面(App.vue 的壳层、下载页、
// 新建页、AI 页、设置页、api.ts),改名时只能靠 grep,漏一处就静默断链
// (smell-check F-782)。事件名与 detail 形状集中在这里,并配一组**成对**的
// 发送/订阅助手:订阅助手返回取消订阅函数,add/remove 不会再写错名字。
//
// 事件与 detail 契约(不许改):

export const EVT_NAV = 'ccgsl-nav'
export const EVT_UNAUTHORIZED = 'ccgsl-unauthorized'
export const EVT_FORBIDDEN = 'ccgsl-forbidden'
export const EVT_AI_PENDING = 'ccgsl-ai-pending'
export const EVT_PASSWORD = 'ccgsl-password'


export function requestNav(tag: string): void {
  window.dispatchEvent(new CustomEvent(EVT_NAV, { detail: tag }))
}

export function emitUnauthorized(message: string): void {
  window.dispatchEvent(new CustomEvent(EVT_UNAUTHORIZED, { detail: { message } }))
}

// 权限不足(后端 403 «需要管理员权限»):页面已经按 canWrite 隐藏了写控件,所以这条
// 只在**角色过期**时才可能出现(登录后被降级)。它必须有可见出口 —— 之前每个写接口
// 后面跟着的 `.catch(() => {})` 会让「没保存」静默变成「看起来保存了」。
export function emitForbidden(message: string): void {
  window.dispatchEvent(new CustomEvent(EVT_FORBIDDEN, { detail: { message } }))
}

export function emitAiPending(text: string): void {
  window.dispatchEvent(new CustomEvent(EVT_AI_PENDING, { detail: text }))
}

export function emitPasswordRequest(): void {
  window.dispatchEvent(new CustomEvent(EVT_PASSWORD))
}


export function onNav(fn: (tag: string) => void): () => void {
  const h = (e: Event) => fn((e as CustomEvent<string>).detail)
  window.addEventListener(EVT_NAV, h)
  return () => window.removeEventListener(EVT_NAV, h)
}

export function onUnauthorized(fn: (message: string) => void): () => void {
  const h = (e: Event) => fn((e as CustomEvent<{ message?: string }>).detail?.message ?? '')
  window.addEventListener(EVT_UNAUTHORIZED, h)
  return () => window.removeEventListener(EVT_UNAUTHORIZED, h)
}

export function onForbidden(fn: (message: string) => void): () => void {
  const h = (e: Event) => fn((e as CustomEvent<{ message?: string }>).detail?.message ?? '')
  window.addEventListener(EVT_FORBIDDEN, h)
  return () => window.removeEventListener(EVT_FORBIDDEN, h)
}

export function onAiPending(fn: (text: string) => void): () => void {
  const h = (e: Event) => fn((e as CustomEvent<string>).detail)
  window.addEventListener(EVT_AI_PENDING, h)
  return () => window.removeEventListener(EVT_AI_PENDING, h)
}

export function onPasswordRequest(fn: () => void): () => void {
  const h = () => fn()
  window.addEventListener(EVT_PASSWORD, h)
  return () => window.removeEventListener(EVT_PASSWORD, h)
}
