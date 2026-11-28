// copyText.ts — 全站统一的「复制到剪贴板」入口(三级回退)。
// Chromium 在这种页面里**根本不暴露** navigator.clipboard(值就是 undefined),
// 所以不能用 `navigator.clipboard?.writeText(...)`:可选链会把「API 不存在」变成
// 「什么都不做」,再被空 catch 吞掉 ⇒ 所有复制入口点了都没反应且没有任何提示。
//   ② 临时 `textarea` + `document.execCommand('copy')` —— HTTP 下可用;
//   ③ 两者都不行时**弹出可全选的手动复制面板**并返回失败 —— 绝不静默无提示。
//
// 契约:任何调用方都必须把返回的 `message` 显示出来(状态行 / toast / 提示文本),
// 成功与失败都必须有可见反馈。
export type CopyMethod = 'clipboard' | 'execCommand' | 'manual'

export interface CopyResult {
  ok: boolean
  method: CopyMethod
  message: string
  text: string
}

export interface CopyOptions {
  label?: string
  manualFallback?: boolean
}

export const COPY_RESULT_EVENT = 'ccgsl-copy-result'

function emitResult(result: CopyResult): void {
  try {
    window.dispatchEvent(new CustomEvent<CopyResult>(COPY_RESULT_EVENT, { detail: result }))
  } catch {
  }
}

/** ① 异步剪贴板 API 是否可用(非安全上下文里 navigator.clipboard 是 undefined)。 */
export function canUseAsyncClipboard(): boolean {
  return (
    typeof window !== 'undefined' &&
    window.isSecureContext === true &&
    typeof navigator !== 'undefined' &&
    navigator.clipboard != null &&
    typeof navigator.clipboard.writeText === 'function'
  )
}

// ---- ② 临时 textarea + execCommand('copy') ----

interface SavedFocus {
  el: HTMLElement | null
  start?: number
  end?: number
  range?: Range | null
}

// 复制前后要保住用户原来的焦点与选区(临时 textarea 必须聚焦才能选中,
// 但绝不能因此把用户正在输入的输入框/内容区弄丢焦点、弄丢光标位置)。
function saveFocus(): SavedFocus {
  const saved: SavedFocus = { el: null, range: null }
  if (typeof document === 'undefined') return saved
  const el = document.activeElement as HTMLElement | null
  if (!el || el === document.body || !el.isConnected) return saved
  saved.el = el
  const tag = el.tagName
  if (tag === 'INPUT' || tag === 'TEXTAREA') {
    const field = el as HTMLInputElement | HTMLTextAreaElement
    try {
      saved.start = field.selectionStart ?? undefined
      saved.end = field.selectionEnd ?? undefined
    } catch {
    }
  } else if (el.isContentEditable) {
    const sel = window.getSelection?.()
    if (sel && sel.rangeCount > 0) saved.range = sel.getRangeAt(0).cloneRange()
  }
  return saved
}

function restoreFocus(saved: SavedFocus): void {
  const el = saved.el
  if (!el || !el.isConnected) return
  try {
    el.focus({ preventScroll: true })
    if (saved.start !== undefined && saved.end !== undefined && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA')) {
      ;(el as HTMLInputElement | HTMLTextAreaElement).setSelectionRange(saved.start, saved.end)
    } else if (saved.range) {
      const sel = window.getSelection?.()
      sel?.removeAllRanges()
      sel?.addRange(saved.range)
    }
  } catch {
  }
}

/**
 * 用临时 textarea + `document.execCommand('copy')` 复制一次。
 *
 *   - textarea 必须**在文档里**(只能 append 到 body,不能挂到应用根节点,免得被
 *     Vue 的 patch 或页面 CSS 影响);
 *   - 定位到**视口内**(fixed + 0,0 + 1×1 + opacity:0):既不改变页面滚动位置,
 *     也满足浏览器对「元素可见且在视口内」的要求(Safari/iOS 尤其严格);
 *   - `readonly` 避免弹出移动端软键盘、也避免误改内容;
 *   - 选中后立刻移除,不留残留节点。
 *
 * @param readOnly 首次用 true;个别浏览器/内核拒绝复制 readonly 元素时会再用 false 重试一次。
 */
function execCommandCopyOnce(text: string, readOnly: boolean): boolean {
  if (typeof document === 'undefined' || typeof document.execCommand !== 'function') return false
  const ta = document.createElement('textarea')
  ta.value = text
  ta.readOnly = readOnly
  ta.setAttribute('aria-hidden', 'true')
  ta.setAttribute('tabindex', '-1')
  ta.setAttribute('data-ccgsl-copy-helper', '1')
  const s = ta.style
  s.position = 'fixed'
  s.top = '0'
  s.left = '0'
  s.width = '1px'
  s.height = '1px'
  s.margin = '0'
  s.padding = '0'
  s.border = '0'
  s.outline = 'none'
  s.boxShadow = 'none'
  s.background = 'transparent'
  s.color = 'transparent'
  s.caretColor = 'transparent'
  s.opacity = '0'
  s.zIndex = '-1'
  s.pointerEvents = 'none'
  s.fontSize = '12px' 
  document.body.appendChild(ta)
  try {
    ta.focus({ preventScroll: true })
    ta.select()
    ta.setSelectionRange(0, text.length)
    return document.execCommand('copy') === true
  } catch {
    return false
  } finally {
    ta.remove()
  }
}

export function execCommandCopyAvailable(): boolean {
  return typeof document !== 'undefined' && typeof document.execCommand === 'function'
}


let manualPanel: HTMLElement | null = null
let manualPanelSaved: SavedFocus | null = null

export function closeManualCopyPanel(): void {
  if (!manualPanel) return
  const saved = manualPanelSaved
  manualPanel.remove()
  manualPanel = null
  manualPanelSaved = null
  if (saved) restoreFocus(saved)
}

export function showManualCopyPanel(text: string, label = '内容'): void {
  if (typeof document === 'undefined') return
  closeManualCopyPanel()
  manualPanelSaved = saveFocus()

  const overlay = document.createElement('div')
  overlay.setAttribute('data-copy-fallback', '1')
  overlay.style.cssText = [
    'position:fixed',
    'inset:0',
    'z-index:2147483000',
    'background:rgba(0,0,0,0.32)',
    'display:flex',
    'align-items:center',
    'justify-content:center',
    'padding:24px',
    'box-sizing:border-box',
  ].join(';')

  const panel = document.createElement('div')
  panel.setAttribute('role', 'dialog')
  panel.setAttribute('aria-modal', 'true')
  panel.setAttribute('aria-label', '请手动复制')
  panel.style.cssText = [
    'width:min(560px,100%)',
    'max-height:80vh',
    'display:flex',
    'flex-direction:column',
    'gap:10px',
    'padding:20px',
    'border-radius:8px',
    'box-sizing:border-box',
    'background:var(--fill-color-card-background-default,#fcfcfc)',
    'color:var(--text-primary,rgba(0,0,0,0.89))',
    'border:1px solid var(--stroke-color-card-default,#e6e6e6)',
    'box-shadow:0 8px 28px rgba(0,0,0,0.28)',
    "font-family:'Segoe UI','Microsoft YaHei',system-ui,sans-serif",
    'font-size:13px',
  ].join(';')

  const title = document.createElement('div')
  title.textContent = '请手动复制'
  title.style.cssText = 'font-size:16px;font-weight:600;'

  const hint = document.createElement('div')
  hint.textContent =
    `当前页面无法自动写入剪贴板(明文 HTTP 不是安全上下文,浏览器不提供剪贴板接口),` +
    `下面已选中${label},请按 Ctrl/⌘+C 手动复制。`
  hint.style.cssText = 'opacity:0.75;line-height:18px;'

  const area = document.createElement('textarea')
  area.setAttribute('data-copy-fallback-text', '1')
  area.readOnly = true
  area.value = text
  area.style.cssText = [
    'width:100%',
    'min-height:160px',
    'max-height:46vh',
    'resize:vertical',
    'box-sizing:border-box',
    'padding:8px',
    'border-radius:4px',
    'font-family:Consolas,Menlo,monospace',
    'font-size:12px',
    'line-height:18px',
    'white-space:pre',
    'overflow:auto',
    'color:var(--text-primary,rgba(0,0,0,0.89))',
    // 文本框与次要按钮:原来引用未定义的 --fill-color-control-default /
    // --stroke-color-control-default(深色下会退回白底),改用组件库真实的输入态令牌。
    'background:var(--ctrl-fill-input-active,rgba(255,255,255,0.7))',
    'border:1px solid var(--ctrl-border-accent,rgba(0,0,0,0.15))',
  ].join(';')

  const actions = document.createElement('div')
  actions.style.cssText = 'display:flex;justify-content:flex-end;gap:8px;'

  const makeButton = (labelText: string, accent: boolean, onClick: () => void) => {
    const b = document.createElement('button')
    b.type = 'button'
    b.textContent = labelText
    b.style.cssText = [
      'min-width:96px',
      'padding:6px 16px',
      'border-radius:4px',
      'font:inherit',
      'cursor:pointer',
      accent
        ? 'background:var(--fill-color-accent-default,#005fb8);color:var(--text-on-accent-primary,#ffffff);border:1px solid transparent'
        : 'background:var(--ctrl-fill-secondary,rgba(0,0,0,0.06));color:inherit;border:1px solid var(--ctrl-border-accent,rgba(0,0,0,0.15))',
    ].join(';')
    b.addEventListener('click', onClick)
    return b
  }

  const selectButton = makeButton('全选', false, () => {
    area.focus({ preventScroll: true })
    area.select()
    area.setSelectionRange(0, area.value.length)
  })
  const closeButton = makeButton('关闭', true, () => closeManualCopyPanel())

  actions.append(selectButton, closeButton)
  panel.append(title, hint, area, actions)
  overlay.appendChild(panel)
  overlay.addEventListener('click', (e) => {
    if (e.target === overlay) closeManualCopyPanel()
  })
  overlay.addEventListener('keydown', (e) => {
    const key = (e as KeyboardEvent).key
    if (key === 'Escape') {
      e.stopPropagation()
      closeManualCopyPanel()
    }
  })
  document.body.appendChild(overlay)
  manualPanel = overlay

  try {
    area.focus({ preventScroll: true })
    area.select()
    area.setSelectionRange(0, area.value.length)
  } catch {
  }
}


export async function copyTextToClipboard(text: string, options: CopyOptions = {}): Promise<CopyResult> {
  const value = text ?? ''
  const label = options.label ?? ''
  const manualFallback = options.manualFallback !== false
  const suffix = label ? label : '内容'

  if (!value) {
    const result: CopyResult = { ok: false, method: 'manual', message: `没有可复制的${suffix}`, text: value }
    emitResult(result)
    return result
  }

  // ① 异步剪贴板 API:仅安全上下文(HTTPS / localhost)可用。
  if (canUseAsyncClipboard()) {
    try {
      await navigator.clipboard.writeText(value)
      const result: CopyResult = {
        ok: true,
        method: 'clipboard',
        message: label ? `已复制${label}` : '已复制',
        text: value,
      }
      emitResult(result)
      return result
    } catch {
      // 权限被拒 / 窗口失焦等:继续走 ②,不能就此静默失败。
    }
  }

  // ② 临时 textarea + execCommand('copy')(HTTP 明文页面的主路径)。
  const saved = saveFocus()
  let ok = false
  try {
    ok = execCommandCopyOnce(value, true)
    if (!ok) ok = execCommandCopyOnce(value, false)
  } catch {
    ok = false
  }
  restoreFocus(saved)
  if (ok) {
    const result: CopyResult = {
      ok: true,
      method: 'execCommand',
      message: label ? `已复制${label}` : '已复制',
      text: value,
    }
    emitResult(result)
    return result
  }

  // ③ 两条自动路径都失败:给用户可操作的结果(可全选的文本框),绝不静默。
  if (manualFallback) showManualCopyPanel(value, suffix)
  const result: CopyResult = {
    ok: false,
    method: 'manual',
    message: manualFallback
      ? `浏览器不允许自动复制${suffix}:已弹出文本框,请手动复制(Ctrl/⌘+C)`
      : `复制${suffix}失败,请手动复制`,
    text: value,
  }
  emitResult(result)
  return result
}

export default copyTextToClipboard
