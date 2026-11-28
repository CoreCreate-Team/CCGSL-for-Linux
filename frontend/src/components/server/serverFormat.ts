// serverFormat.ts — 服务器详情页里的纯格式化函数。
export function fmtBytes(n: number) {
  if (n >= 1024 * 1024) return (n / 1024 / 1024).toFixed(1) + ' MB'
  if (n >= 1024) return Math.round(n / 1024) + ' KB'
  return n + ' B'
}

export function fmtSize(n: number) {
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MB'
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(0) + ' KB'
  return String(n) + ' B'
}

// 内存: 超过 1024MB 用 GB 显示(与 Windows fmtMb 一致)。
export function fmtMemMb(mb: number) {
  if (mb >= 1024) return (mb / 1024).toFixed(1) + ' GB'
  return Math.round(mb) + ' MB'
}

export function fmtBps(bps: number) {
  if (bps >= 1 << 20) return (bps / (1 << 20)).toFixed(1) + ' MB/s'
  if (bps >= 1 << 10) return (bps / (1 << 10)).toFixed(0) + ' KB/s'
  return bps.toFixed(0) + ' B/s'
}

export function hhmmss(t: number) {
  const d = new Date(t * 1000)
  return [d.getHours(), d.getMinutes(), d.getSeconds()]
    .map((n) => String(n).padStart(2, '0')).join(':')
}

// 秒数 → 人类可读时长(3660 → "1 小时 1 分钟",与 TaskFormat.cpp 一致)。
export function formatDuration(seconds: number): string {
  if (!(seconds > 0)) return '0 秒'
  const d = Math.floor(seconds / 86400)
  const h = Math.floor((seconds % 86400) / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  const s = seconds % 60
  let out = ''
  if (d > 0) out += d + ' 天 '
  if (h > 0) out += h + ' 小时 '
  if (m > 0) out += m + ' 分钟 '
  if (s > 0 || !out) out += s + ' 秒'
  return out.trimEnd()
}

export function fmtDateTime(ts: number): string {
  const d = new Date(ts * 1000)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}
