// restartFlow.ts —— 「在网页里点一下就重启」的纯逻辑(便于 node 单测)。
//
// 为什么单独成文件:重启期间的界面状态机(等恢复 / 已重启 / 超时 / 被拒绝)全是
// **判断与文案**,和 Vue 无关。放在这里就能用 node 直接钉住:
//   - 恢复与超时分别显示什么(超时必须可读,不能只说"失败了");
//
// 后端契约(见 backend/internal/api/restart.go):

export interface HealthSnapshot {
  version?: string
  instance_id?: string
  pid?: number
  started_at?: number
  listener_inherited?: boolean
  restarted_from?: string
}

export interface RestartStatus {
  state?: string 
  strategy?: string
  target?: string
  message?: string
  error?: string
  steps?: string[]
  plan?: { ok?: boolean; strategy?: string; target?: string; pending?: boolean; handoff?: boolean; message?: string }
}

export const RESTART_TIMEOUT_MS = 60_000

export const RESTART_CONFIRM_TEXT =
  '重启 CCGSL 会让 Web 界面短暂失去连接(通常 1 秒内自动恢复),重启后新版本立即生效。\n' +
  '正在运行的游戏服务器需要先停止:有服务器在运行时重启会被拒绝,并告诉你该怎么办。'

export const RESTART_FORCE_CONFIRM_TEXT =
  '有服务器正在运行。继续会先停止这些服务器,再重启 CCGSL(它们不会自动重新启动)。'

/**
 * restartedSince 判断"服务已经换成了新进程映像"。
 *
 * re-exec 会保留 PID,所以 PID 不能当判据:首选 instance_id;老后端没有该字段时
 * 退回「版本号变了 / pid 变了 / started_at 变了」;连这几样都拿不到就保守地认为"还没重启"
 * (宁可等到超时并给可读提示,也不能谎报"已重启")。
 *
 * 为什么把"版本号变了"也算:重启后由**另一个二进制**在服务(版本不同就是不同映像),
 * 这本身就是"重启生效"的直接证据;经典场景是目标镜像是比当前进程更早的构建
 * (例如更新到了旧的发行版),它没有 instance_id 字段 —— 这时只看身份字段会误报超时。
 */
export function restartedSince(before: HealthSnapshot | null, now: HealthSnapshot | null): boolean {
  if (!now) return false
  const a = before ?? {}
  if (a.instance_id && now.instance_id) return a.instance_id !== now.instance_id
  if (a.version && now.version && a.version !== now.version) return true
  if (a.pid !== undefined && now.pid !== undefined && a.pid !== now.pid) return true
  if (a.started_at !== undefined && now.started_at !== undefined && a.started_at !== now.started_at) return true
  return false
}

/** 秒数(一位小数),用于"用时 X 秒"这类可核对的数字。 */
export function secondsText(ms: number): string {
  return (Math.max(0, ms) / 1000).toFixed(1)
}

/** 重启期间的进度文案(界面上是"重启中",不是永久骨架)。 */
export function restartProgressText(elapsedMs: number): string {
  return `正在重启…(已等待 ${secondsText(elapsedMs)} 秒)`
}

/** 恢复后的文案:必须带版本号,便于用户确认"新版本真的生效了"。 */
export function restartDoneText(now: HealthSnapshot | null, elapsedMs: number): string {
  const ver = (now?.version ?? '').trim()
  const head = ver ? `已重启(版本 ${ver})` : '已重启(版本未知)'
  const tail = now?.listener_inherited ? ',监听未中断' : ''
  return `${head}${tail},用时 ${secondsText(elapsedMs)} 秒。`
}

/** 超时文案:可读的失败提示;能拿到后端原因(重启执行期的错误)就一并显示。 */
export function restartTimeoutText(elapsedMs: number, backendError?: string): string {
  const head = `重启超时:${secondsText(elapsedMs)} 秒内没有等到服务恢复。`
  const reason = (backendError ?? '').trim()
  if (reason) return `${head}服务端报告:${reason}`
  return `${head}请刷新本页;若仍打不开,请在服务器上查看 CCGSL 的运行状态与日志。`
}

/**
 * restartRejectedText 把后端拒绝(res.error)翻译成界面文案,并决定是否提供"强制重启"。
 *
 * 只有一种情况给强制入口:后端明确说"有服务器正在运行"。
 * 其它拒绝(权限不足、目标不可执行、正在更新中…)多给一个强推按钮既没用,也会误导。
 */
export function restartRejectedText(err: string): { text: string; offerForce: boolean } {
  const text = (err || '').trim() || '重启请求被拒绝,请稍后重试。'
  if (text.includes('有服务器正在运行')) {
    return { text: `${text}\n如果确实要现在重启,请点「停止服务器并重启」。`, offerForce: true }
  }
  if (text.includes('管理员')) {
    return { text: `${text}只有管理员账户可以重启 CCGSL。`, offerForce: false }
  }
  return { text, offerForce: false }
}

/**
 * restartStatusErrorText 从 GET /api/system/restart/status 里取出"重启没成功"的可读原因。
 * 没有失败记录(或没有原因)时返回空串 —— 界面不要凭空造一句失败。
 */
export function restartStatusErrorText(status: RestartStatus | null): string {
  if (!status || status.state !== 'failed') return ''
  const parts: string[] = []
  const msg = (status.message ?? '').trim()
  if (msg) parts.push(msg)
  const err = (status.error ?? '').trim()
  if (err && !parts.some((p) => p.includes(err))) parts.push(`具体原因:${err}`)
  const steps = (status.steps ?? []).filter((s) => s.trim() !== '')
  if (steps.length) parts.push(`已尝试:${steps.join(';')}`)
  return parts.join(' ')
}
