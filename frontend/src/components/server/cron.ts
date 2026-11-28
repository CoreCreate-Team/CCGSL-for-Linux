// cron.ts — 「计划任务」页签的触发方式词表、Cron 校验与下次执行推算。

// 触发方式顺序与 Windows 一致:输出匹配 (正则) 在最前且默认选中(SelectedIndex=0)。
export const triggerTypes = ['pattern', 'cron', 'interval', 'once']
export const triggerLabels = ['输出匹配 (正则)', '定时执行', '间隔执行', '延时单次']

export const taskActions = ['command', 'save', 'stop', 'start']
export const actionLabels = ['发送指令', '保存存档', '关闭服务器', '开启服务器']

export const CRON_PRESET_KEYS = [
  'every_minute', 'every_5min', 'every_10min', 'every_30min',
  'every_hour', 'daily', 'weekly', 'custom',
]
export const cronPresetLabels = ['每分钟', '每 5 分钟', '每 10 分钟', '每 30 分钟', '每小时', '每天固定时刻', '每周固定时刻', '自定义定时规则']
export const cronDowLabels = ['每周日', '每周一', '每周二', '每周三', '每周四', '每周五', '每周六']
export const cronDowValues = ['0', '1', '2', '3', '4', '5', '6']

export const intervalUnits = [{ label: '秒', tag: 1 }, { label: '分钟', tag: 60 }, { label: '小时', tag: 3600 }, { label: '天', tag: 86400 }]

export function intervalUnitFor(seconds: number): number {
  if (seconds > 0 && seconds % 86400 === 0) return 86400
  if (seconds > 0 && seconds % 3600 === 0) return 3600
  if (seconds > 0 && seconds % 60 === 0) return 60
  return 1
}

export function parseCronField(part: string, minValue: number, maxValue: number, out: Set<number>): string {
  const items = part.split(',')
  if (!items.length || (items.length === 1 && items[0] === '')) return '字段为空'
  for (let raw of items) {
    raw = raw.trim()
    let step = 1
    const slash = raw.indexOf('/')
    if (slash >= 0) {
      step = Number(raw.slice(slash + 1))
      if (!Number.isInteger(step) || step <= 0) return '步进值无效: ' + raw
      raw = raw.slice(0, slash)
    }
    if (raw === '*') {
      if (step > 1) {
        for (let v = minValue; v <= maxValue; v += step) out.add(v)
      } else {
        out.add(-1)
        for (let v = minValue; v <= maxValue; v++) out.add(v)
      }
      continue
    }
    let lo = 0
    let hi = 0
    const dash = raw.indexOf('-')
    if (dash >= 0) {
      lo = Number(raw.slice(0, dash))
      hi = Number(raw.slice(dash + 1))
    } else {
      lo = Number(raw)
      hi = lo
    }
    if (!Number.isInteger(lo) || !Number.isInteger(hi) || raw === '') return '数值无效: ' + raw
    if (lo < minValue || hi > maxValue || lo > hi) return '范围无效: ' + raw
    for (let v = lo; v <= hi; v += step) out.add(v)
  }
  if (minValue === 0 && maxValue === 7 && out.has(7)) out.add(0) 
  return ''
}

export function validateCron(expr: string): string {
  const parts = expr.trim() ? expr.trim().split(/\s+/) : []
  if (parts.length !== 5) return '需要 5 个字段(分 时 日 月 周)'
  const bounds: [number, number][] = [[0, 59], [0, 23], [1, 31], [1, 12], [0, 7]]
  for (let i = 0; i < 5; i++) {
    const set = new Set<number>()
    const err = parseCronField(parts[i], bounds[i][0], bounds[i][1], set)
    if (err) return err
    set.delete(-1)
  }
  return ''
}

export function cronFieldValues(part: string, minValue: number, maxValue: number): { star: boolean; values: Set<number> } {
  const set = new Set<number>()
  parseCronField(part, minValue, maxValue, set)
  return { star: set.has(-1), values: set }
}

// 与后端 sched.matches 一致的匹配(五段全部命中;不走 Windows 的 日/周 或逻辑)。
export function cronMatches(expr: string, d: Date): boolean {
  const parts = expr.trim().split(/\s+/)
  if (parts.length !== 5) return false
  const minute = cronFieldValues(parts[0], 0, 59)
  const hour = cronFieldValues(parts[1], 0, 23)
  const dom = cronFieldValues(parts[2], 1, 31)
  const month = cronFieldValues(parts[3], 1, 12)
  const dow = cronFieldValues(parts[4], 0, 7)
  return (minute.star || minute.values.has(d.getMinutes()))
    && (hour.star || hour.values.has(d.getHours()))
    && (dom.star || dom.values.has(d.getDate()))
    && (month.star || month.values.has(d.getMonth() + 1))
    && (dow.star || dow.values.has(d.getDay()))
}

// 下次执行时间(分钟粒度,最多向后找 366 天;Windows 用 4 年,这里收紧避免卡顿)。
export function cronNextRun(expr: string): number | null {
  if (validateCron(expr)) return null
  const start = new Date()
  start.setSeconds(0, 0)
  start.setMinutes(start.getMinutes() + 1)
  const limit = start.getTime() + 366 * 24 * 60 * 60 * 1000
  for (let t = start.getTime(); t <= limit; t += 60000) {
    if (cronMatches(expr, new Date(t))) return t
  }
  return null
}
