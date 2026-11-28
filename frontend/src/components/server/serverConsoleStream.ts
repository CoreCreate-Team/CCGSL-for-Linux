// serverConsoleStream.ts — 快捷终端的「控制台行缓冲 + SSE 订阅」。
//   - 行缓冲跨页签共享(切走再回来日志还在),所以它不能挂在子组件的生命周期上。
import { nextTick, ref, type Ref } from 'vue'
import { subscribeEvents } from '../../api'

const CONSOLE_MAX_LINES = 2000
const CONSOLE_MAX_BYTES = 200 * 1024

export interface ConsoleStream {
  lines: Ref<string[]>
  queue: (text: string) => void
  flush: () => void
  replace: (text: string) => void
  append: (line: string) => void
  open: () => void
  close: () => void
  startTimer: () => void
  stopTimer: () => void
  setScrollTarget: (fn: (() => void) | null) => void
}

export function createConsoleStream(serverName: () => string): ConsoleStream {
  const lines = ref<string[]>([])
  let scrollTarget: (() => void) | null = null
  let unsub: (() => void) | null = null
  let flushTimer: ReturnType<typeof setInterval> | null = null
  let pendingOut = ''
  let pendingLine = ''
  let bytes = 0

  function queue(text: string) {
    pendingOut += text
    if (pendingOut.length > 128 * 1024) pendingOut = pendingOut.slice(-128 * 1024)
  }
  function flush() {
    if (!pendingOut) return
    const text = pendingOut
    pendingOut = ''
    const parts = (pendingLine + text).split('\n')
    pendingLine = parts.pop() ?? ''
    const added = parts.slice(-4000).map((l) => (l.endsWith('\r') ? l.slice(0, -1) : l))
    for (const l of added) {
      lines.value.push(l)
      bytes += l.length + 1
    }
    while (lines.value.length > CONSOLE_MAX_LINES) {
      const l = lines.value.shift() ?? ''
      bytes -= l.length + 1
    }
    while (bytes > CONSOLE_MAX_BYTES && lines.value.length > 1) {
      const l = lines.value.shift() ?? ''
      bytes -= l.length + 1
    }
    void nextTick(() => { scrollTarget?.() })
  }
  // 用后端补发的整段历史整体替换控制台内容(leader 换人 / 重连时)。
  function replace(text: string) {
    lines.value = []
    bytes = 0
    pendingLine = ''
    pendingOut = ''
    queue(text)
    flush()
  }
  function append(line: string) {
    queue((pendingLine ? '\n' : '') + line + '\n')
    flush()
  }
  // SSE:只在「快捷终端」标签页打开,并叠加「页面不可见就断开」(见外壳的 onVisibilityChange)。
  // 每个服务器详情窗口因此最多占 1 条 HTTP/1.1 连接:否则开 3~4 个详情窗口就打满浏览器
  // 6 条/主机的连接池,之后所有请求永久排队。返回标签页时后端会重发整段历史缓冲,不丢日志。
  function open() {
    if (document.hidden) return
    close()
    lines.value = []
    bytes = 0
    pendingLine = ''
    pendingOut = ''
    unsub = subscribeEvents(serverName(),
      (text) => queue(text),
      (text) => replace(text))
  }
  function close() {
    if (unsub) { unsub(); unsub = null }
  }
  function startTimer() {
    flushTimer = setInterval(flush, 200)
  }
  function stopTimer() {
    if (flushTimer) clearInterval(flushTimer)
    flushTimer = null
  }
  return { lines, queue, flush, replace, append, open, close, startTimer, stopTimer,
    setScrollTarget: (fn) => { scrollTarget = fn } }
}
