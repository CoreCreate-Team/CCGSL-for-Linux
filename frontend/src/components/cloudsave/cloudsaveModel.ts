// cloudsaveModel.ts —— 云存档页的读模型(纯函数,可被 node 单测直接覆盖)。
//
// 后端契约(只读来源):
//   ⚠ 指针**优先写函数/常量名**,行号只作定位参考(cloudsave_routes.go 还在被改,行号必再漂;
//     下面带行号的是 99e8ab0 的实测值,核对时间会被后续提交作废)。
//   backend/internal/api/cloudsave_routes.go  cloudsaveRoutes()         15 条路由(上传 / 清单 / 选择 / 恢复九阶段)
//   backend/internal/cloudsave/lifecycle.go:49-65      BackupRecord(… + note,服务端原话,可缺)
//   backend/internal/cloudsave/preflight.go:270-305    QuotaView(percent / text 逐字来自服务端)
//   backend/internal/cloudsave/resume.go               ResumableUpload / ListResumableUploads
//                                                      (uploadedBytes / plannedBytes / parts / readyParts;唯一计算在数据面)
//   backend/internal/coreyun/mock.go                   CloudSave mock 的 state 赋值点:handleCreateBackup
//                                                      → "uploading";handleCompleteBackup / handleCompletePart → "ready"
//   backend/internal/cloudsave/restore.go:61-125       RestoreStepName / RestoreStepMap(九阶段标签)
//   backend/internal/cloudsave/restore.go:363-396      两段逐字文案 + RestoreCancellableBoundaries(取消边界)
//   backend/internal/cloudsave/restoreapply.go:388-476 RestoreProgress / RestorePreview / RestoreRunResult
//   backend/internal/api/cloudsave_routes.go  csRestoreSession.view()  恢复会话视图(stage/stage_log/preview/result/
//                                                      cancelled… / confirm_timeout_sec / confirm_deadline_at / confirm_remaining_sec;
//                                                      99e8ab0 时 1302-1350)
//   backend/internal/api/cloudsave_routes.go  cloudSaveRestorePreview / Start / Confirm / Cancel / Status
//                                                      恢复五个端点(时限夹取集中在 csEffectiveConfirmTimeout:
//                                                      5..3600 秒,未给/非正 ⇒ 默认 600;99e8ab0 时 1636 / 1738 / 1922 / 1954 / 1985)
//   backend/internal/cloudsave/manifest.go:37-41       SourceBackupContent / SourceLegacyAutoSel / SourceContractDefaults
//                                                      (selection_source 三个取值)
//   backend/internal/api/cloudsave_routes.go:515-538   每服选择判定的对外形状
//
// 一份备份的 state 是服务端的状态机令牌(英文),不能直接显示给用户 —— 这里负责翻译。
// 阶段标签/文案一律**读后端给的**(stages / *_warning / cancellable),这里只做判定与展示映射,
// 绝不抄一份九阶段标签在本地(两份来源必然漂)。

/** 服务端 state → 中文标签。未知值按"未知状态"显示原样令牌(不假装它是完成的)。 */
export function backupStateLabel(state: string | undefined | null): string {
  switch ((state ?? '').trim().toLowerCase()) {
    case 'ready':
    case 'complete':
    case 'completed':
      return '已完成'
    case 'uploading':
      return '上传中'
    case 'pending':
    case 'incomplete':
      return '未完成'
    case 'aborted':
      return '已放弃'
    case 'trashed':
      return '已删除(回收站)'
    case '':
      return '状态未知'
    default:
      return state ?? '状态未知'
  }
}

/**
 * isUnfinishedBackup:这份备份还能不能「继续上传 / 放弃」。
 * 只有服务端说它还没到 ready 的备份才给这两个入口 —— 给一份已完成的备份显示
 * 「继续上传」按钮,点了必然被后端拒绝(体验上等于坏按钮)。
 */
export function isUnfinishedBackup(state: string | undefined | null): boolean {
  const s = (state ?? '').trim().toLowerCase()
  if (s === '') return false
  return s !== 'ready' && s !== 'complete' && s !== 'completed'
}

/** fmtYuan 之外的字节格式化:与后端 FormatCloudBytes(1024 进制)同口径。 */
export function fmtCloudBytes(bytes: number | undefined | null): string {
  const n = Number(bytes)
  if (!Number.isFinite(n) || n <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  const shown = i === 0 ? String(Math.round(v)) : (Math.round(v * 10) / 10).toFixed(1)
  return shown + ' ' + units[i]
}

/** fmtCloudTime:createdAt 是服务端给的字符串(通常已是 ISO/RFC3339)。取不到就原样显示。 */
export function fmtCloudTime(createdAt: string | undefined | null): string {
  const raw = (createdAt ?? '').trim()
  if (!raw) return ''
  const d = new Date(raw)
  if (Number.isNaN(d.getTime())) return raw
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

/** BackupRow 是备份列表一行的只读视图。 */
export interface BackupRow {
  id: string
  title: string
  server: string
  sizeText: string
  timeText: string
  stateLabel: string
  unfinished: boolean
  partsText: string
  /**
   * note 是服务端附在这一份备份上的**给人看的原话**(可选)。
   * 服务端没给/给的是空白 ⇒ 空串 ⇒ 界面**什么都不显示**(不留空标签)。
   */
  note: string
}

/** backupRow:把一条 BackupRecord 折成界面行(不隐藏任何服务端字段)。 */
export function backupRow(rec: {
  id?: string
  name?: string
  server?: string
  state?: string
  createdAt?: string
  sizeBytes?: number
  partCount?: number
  partsReady?: number
  note?: string
}): BackupRow {
  const id = String(rec?.id ?? '')
  const name = String(rec?.name ?? '').trim()
  const parts = Number(rec?.partCount) || 0
  const ready = Number(rec?.partsReady) || 0
  return {
    id,
    title: name || id || '未命名备份',
    server: String(rec?.server ?? '').trim(),
    sizeText: fmtCloudBytes(rec?.sizeBytes),
    timeText: fmtCloudTime(rec?.createdAt),
    stateLabel: backupStateLabel(rec?.state),
    unfinished: isUnfinishedBackup(rec?.state),
    // 单卷备份不显示分卷信息(「1/1 卷」是噪声);多卷时给出已完成卷数。
    partsText: parts > 1 ? `${ready}/${parts} 卷` : '',
    // note 原话显示(**不翻译、不改写**):它是服务端写给用户看的;缺了就空串。
    note: String(rec?.note ?? '').trim(),
  }
}

/** resumeRow:本地可续传清单的一条(「继续上传」按钮的依据)。 */
export function resumeRow(item: {
  id?: string
  server?: string
  name?: string
  uploadedBytes?: number
  plannedBytes?: number
  parts?: number
  readyParts?: number
}): { id: string; title: string; text: string; percent: number } {
  const id = String(item?.id ?? '')
  const uploaded = Number(item?.uploadedBytes) || 0
  const planned = Number(item?.plannedBytes) || 0
  const parts = Number(item?.parts) || 0
  const ready = Number(item?.readyParts) || 0
  let percent = 0
  if (planned > 0) {
    percent = Math.floor((Math.max(0, uploaded) * 100) / planned)
    if (percent > 100) percent = 100
  }
  let text = fmtCloudBytes(uploaded) + ' / ' + fmtCloudBytes(planned)
  if (parts > 1) text += ` · ${ready}/${parts} 卷已完成`
  return { id, title: String(item?.name ?? '').trim() || id, text, percent }
}

/** quotaPercent:用量百分比(0..100;没有配额信息 ⇒ 0,不除零)。 */
export function quotaPercent(quota: { quotaBytes?: number; usedBytes?: number; percent?: number } | null | undefined): number {
  const q = Number(quota?.quotaBytes)
  if (Number.isFinite(q) && q > 0) {
    const used = Number(quota?.usedBytes)
    if (Number.isFinite(used)) {
      const pct = Math.floor((Math.max(0, used) * 100) / q)
      return pct > 100 ? 100 : pct < 0 ? 0 : pct
    }
  }
  const given = Number(quota?.percent)
  if (!Number.isFinite(given) || given <= 0) return 0
  return given > 100 ? 100 : Math.floor(given)
}

/** taskProgress:任务中心的进度(0-100;-1 = 不确定,WinProgressBar 走 IsIndeterminate)。 */
export function taskProgress(task: { progress?: number } | null | undefined): number {
  const p = Number(task?.progress)
  if (!Number.isFinite(p)) return -1
  if (p < 0) return -1
  return p > 100 ? 100 : p
}

/**
 * taskSettled:任务是否已经结束(taskBus 的状态机见 backend/internal/api/tasks.go:24)。
 * 只有结束之后才停轮询、才去重拉云端清单 —— 上传中反复拉清单只是白打网络。
 */
export function taskSettled(status: string | undefined | null): boolean {
  const s = (status ?? '').trim().toLowerCase()
  return s === 'done' || s === 'failed' || s === 'cancelled'
}

// ---------------------------------------------------------------------------
// Cloud 组的配置形状(与 backend/internal/cloudsave/settings.go 逐条对齐)
// ---------------------------------------------------------------------------

/**
 * parseStringList:配置里"JSON 数组字符串"的读取(等价后端的 cloudsave.ParseStringList)。
 * 不是 JSON 数组 ⇒ 回空表,绝不抛。
 */
export function parseStringList(raw: unknown): string[] {
  if (Array.isArray(raw)) return raw.map((x) => String(x))
  if (typeof raw !== 'string') return []
  const s = raw.trim()
  if (s === '') return []
  try {
    const arr = JSON.parse(s)
    if (!Array.isArray(arr)) return []
    return arr.map((x) => String(x))
  } catch {
    return []
  }
}

/** encodeStringList:写回配置用的 JSON 数组字符串(等价后端的 cloudsave.EncodeStringList)。 */
export function encodeStringList(list: string[] | null | undefined): string {
  return JSON.stringify(Array.isArray(list) ? list : [])
}

/** parseLines:多行/逗号分隔的输入 → 去空去重的列表(额外包含/排除、自动备份服务器)。 */
export function parseLines(text: string | undefined | null): string[] {
  const out: string[] = []
  for (const piece of String(text ?? '').split(/[\n,]/)) {
    const v = piece.trim()
    if (v && !out.includes(v)) out.push(v)
  }
  return out
}

/** linesText:列表 → 每行一条(编辑框的显示形态)。 */
export function linesText(list: string[] | undefined | null): string {
  return (Array.isArray(list) ? list : []).join('\n')
}

/** DAILY_AT_RE:与后端 cloudsave/settings.go:113 的 dailyAtRe 同口径(24 小时制 HH:MM)。 */
export const DAILY_AT_RE = /^([01][0-9]|2[0-3]):([0-5][0-9])$/

/** dailyAtValid:本地先判一次,避免把明显写错的时间存进配置(后端会静默回 04:00)。 */
export function dailyAtValid(s: string | undefined | null): boolean {
  return DAILY_AT_RE.test(String(s ?? '').trim())
}

/** normalizeDailyAt:与后端 NormalizeDailyAt 逐字一致:非法 ⇒ 契约默认 04:00。 */
export function normalizeDailyAt(s: string | undefined | null): string {
  const v = String(s ?? '').trim()
  return DAILY_AT_RE.test(v) ? v : '04:00'
}

// ---------------------------------------------------------------------------
// 恢复流:九阶段状态机(阶段 4 确认 / 取消边界 / 确认时限)
// ---------------------------------------------------------------------------
//
// 端点(cloudsave_routes.go 的 cloudSaveRestorePreview / Start / Confirm / Cancel / Status 五个):
//   POST /api/cloudsave/restore/preview  零写入预检(两段逐字文案 + 九阶段 + 可取消边界 + can_restore/blocked_reason)
//   POST /api/cloudsave/restore/start    启动九阶段恢复(异步任务)
//   POST /api/cloudsave/restore/confirm  阶段 4 确认继续
//   POST /api/cloudsave/restore/cancel   取消(边界语义由后端 CancelRestoreRun 判定)
//   GET  /api/cloudsave/restore/status   阶段 / 阶段序列 / 预览 / 记录 / 结果

/** RESTORE_STEP_CONFIRM_BEFORE_APPLY 是阶段 4「展示将要恢复什么并确认」的编号(cloudsave.StepConfirmBeforeApply)。 */
export const RESTORE_STEP_CONFIRM_BEFORE_APPLY = 4
/** RESTORE_STEP_APPLY_FILES 是阶段 6「落地文件」的编号 —— 取消语义在这里翻面(cloudsave.StepApplyFiles)。 */
export const RESTORE_STEP_APPLY_FILES = 6

/** RestoreStage 是后端给的阶段一行(cloudsave.RestoreStepMapEntry:step / name / spec_ref)。 */
export interface RestoreStage {
  step: number
  name: string
  specRef: string
}

/**
 * parseRestoreStages:只认后端给的阶段表。
 * 形状不对/缺失 ⇒ 空表 —— **绝不**在本地抄一份九阶段标签(两份来源必然漂)。
 */
export function parseRestoreStages(raw: unknown): RestoreStage[] {
  if (!Array.isArray(raw)) return []
  const out: RestoreStage[] = []
  for (const item of raw) {
    const o = (item ?? {}) as Record<string, unknown>
    const step = Math.floor(Number(o.step) || 0)
    const name = String(o.name ?? '').trim()
    if (step <= 0 || !name) continue
    out.push({ step, name, specRef: String(o.spec_ref ?? '').trim() })
  }
  return out.sort((a, b) => a.step - b.step)
}

/** RestoreTerminal 是一次恢复的终态('' = 还没结束)。 */
export type RestoreTerminal = '' | 'ok' | 'cancelled' | 'failed'

/** RestoreStageState 是阶段在界面上的一行状态。 */
export type RestoreStageState = 'done' | 'current' | 'pending' | 'failed' | 'cancelled'

export interface RestoreStageRow {
  step: number
  name: string
  specRef: string
  state: RestoreStageState
}

export interface RestoreStageInput {
  /** stage = 当前阶段号(status.stage)。 */
  stage?: number
  /** stage_log = 已进入过的阶段标签,按序(status.stage_log)。 */
  stageLog?: unknown
  /** terminal = 终态(restoreTerminal 的返回值;'' = 还在跑)。 */
  terminal?: RestoreTerminal
}

/**
 * restoreStageRows:把九个阶段折成"按序的一行行"。
 *   · 已进入过的阶段(= 在 stage_log 里,或编号在当前之前)⇒ done;
 *   · 当前阶段 ⇒ current(终态时按 ok/failed/cancelled 显示对应状态,不谎称"进行中");
 *   · 其余 ⇒ pending。
 * 后端没给阶段表(stages 为空)⇒ 返回空表:界面宁可什么都不画,也不自己编九条。
 */
export function restoreStageRows(
  stages: RestoreStage[] | unknown,
  input?: RestoreStageInput | null,
): RestoreStageRow[] {
  const list = Array.isArray(stages) ? (stages as RestoreStage[]) : []
  const cur = Math.floor(Number(input?.stage) || 0)
  const terminal: RestoreTerminal = input?.terminal ?? ''
  const log = (Array.isArray(input?.stageLog) ? input?.stageLog : []).map((x) => String(x ?? '').trim())
  return list.map((s) => {
    const step = Math.floor(Number(s?.step) || 0)
    const name = String(s?.name ?? '')
    const reached = log.includes(name)
    let state: RestoreStageState
    if (cur > 0 && step === cur) {
      state = terminal === 'ok' ? 'done'
        : terminal === 'cancelled' ? 'cancelled'
          : terminal === 'failed' ? 'failed'
            : 'current'
    } else if (reached || (cur > 0 && step < cur)) {
      state = 'done'
    } else {
      state = 'pending'
    }
    return { step, name, specRef: String(s?.specRef ?? ''), state }
  })
}

/**
 * restoreTerminal:判终态。**取消优先** —— 后端把"落地文件进行中被取消"如实报成
 * 取消(cloudsave/restoreflow.go:480-499 cancelledDuringApply),不会被当成失败。
 * 顶层 error 只在**非取消**失败时出现(cloudsave_routes.go:1258),所以取消的说明读 result.*。
 */
export function restoreTerminal(status: unknown): RestoreTerminal {
  const s = (status ?? {}) as Record<string, unknown>
  const r = (s.result ?? null) as Record<string, unknown> | null
  if (s.cancelled === true) return 'cancelled'
  if (r && r.cancelled === true) return 'cancelled'
  if (r && r.ok === true) return 'ok'
  if (r && r.ok === false) return 'failed'
  const taskStatus = String(((s.task ?? {}) as Record<string, unknown>).status ?? '').trim().toLowerCase()
  if (taskStatus === 'cancelled') return 'cancelled'
  if (taskStatus === 'failed') return 'failed'
  if (taskStatus === 'done') return 'ok'
  if (String(s.error ?? '').trim() !== '') return 'failed'
  return ''
}

/** restoreCancelBoundary 是"现在取消会发生什么"的判定(取值 → 界面上的固定文案)。 */
export type RestoreCancelBoundary = 'before-apply' | 'after-registration' | 'after-apply' | 'unknown'

/**
 * restoreCancelBoundary:阶段 6「落地文件」开始之前/之后的取消后果**不同**
 * (cloudsave.RestoreCancellableBoundaries 的单一口径):
 *   · 登记新服务器之前 ⇒ 目标目录零改动;
 *   · 阶段 5 登记的新服务器及初始文件保留;
 *   · 阶段 6 起 ⇒ 已经落地的文件保留,不回滚。
 */
export function restoreCancelBoundary(input?: { stage?: number; awaitingConfirmation?: boolean; targetIsNew?: boolean } | null): RestoreCancelBoundary {
  if (input?.awaitingConfirmation === true) return 'before-apply'
  const stage = Math.floor(Number(input?.stage) || 0)
  if (stage <= 0) return 'unknown'
  if (stage === RESTORE_STEP_APPLY_FILES - 1 && input?.targetIsNew) return 'after-registration'
  return stage >= RESTORE_STEP_APPLY_FILES ? 'after-apply' : 'before-apply'
}

/** restoreCancelBoundaryText:取消边界的固定文案(取消对话框里逐字显示这三句之一)。 */
export function restoreCancelBoundaryText(b: RestoreCancelBoundary): string {
  switch (b) {
    case 'before-apply':
      return '现在取消:还没进入「落地文件」这一步,目标目录一个字节都不会动。'
    case 'after-registration':
      return '现在取消，已登记的新服务器和初始文件会保留。'
    case 'after-apply':
      return '现在取消:已经进入「落地文件」这一步,已经落地的文件会保留(不回滚,不会删掉刚恢复的数据)。'
    default:
      return '取消的后果取决于进行到哪一步:在「落地文件」开始之前取消 —— 目标目录一个字节都不会动;开始之后取消 —— 已经落地的文件会保留(不回滚)。'
  }
}

/** RestoreCancelView 是终态取消时给用户的解释(落地之前 / 之后的后果分开说)。 */
export interface RestoreCancelView {
  /** zeroChanges = 目标目录一个字节都没动。 */
  zeroChanges: boolean
  headline: string
  /** detail 是后端给的原因原话(取消原因的**单一来源**,这里只做挑选,不改写)。 */
  detail: string
  /** landedFiles = 后端报的"已落地的文件数"(没给 ⇒ null,界面不编数字)。 */
  landedFiles: number | null
}

/**
 * restoreCancelView:终态取消的说明。
 *
 * 判定顺序(两条路都认,优先机器判据):
 *   ① `status.cancelled_after_partial_apply` —— 后端给的**稳定布尔**(取消落在落地开始之后);
 *   ② 没有它时退回 committed 代码里的字段:`result.zero_changes` / `result.cancelled_before_apply`。
 * 文案来源:`result.problems`(取消原因句,来自 cloudsave.CancelRestoreRun,追加在最后)优先,
 * 其次 `result.error`(落地中途取消时 = ErrCancelledDuringApply,落地之前 = ErrDownloadUserCancelled),
 * 最后回退到任务视图的 `task.detail`(taskBus 的取消收尾文案)。
 * 顶层 `error` **不用于取消**(cloudsave_routes.go 的 csRestoreSession.setResult() 只在非取消失败时才写它)。
 */
export function restoreCancelView(status: unknown): RestoreCancelView {
  const s = (status ?? {}) as Record<string, unknown>
  const r = (s.result ?? null) as Record<string, unknown> | null
  // 机器判据优先(后端加的那个稳定布尔);没有才由已提交字段推。
  const afterPartial = typeof s.cancelled_after_partial_apply === 'boolean' ? s.cancelled_after_partial_apply : null
  const afterRegistration = s.cancelled_after_registration === true
  const zeroChanges = !afterRegistration && (afterPartial !== null
    ? !afterPartial
    : (r ? (r.zero_changes === true || r.cancelled_before_apply === true) : s.zero_changes === true))
  const headline = afterRegistration
    ? '已取消，存档尚未写入。'
    : zeroChanges
    ? '取消成功:取消发生在「落地文件」开始之前,目标目录一个字节都没有改动。'
    : '已取消:取消发生在「落地文件」开始之后,已经落地的文件会保留(不会回滚删除)。'
  const landed = Number(s.landed_files)
  return {
    zeroChanges,
    headline,
    detail: restoreCancelDetail(s, r),
    landedFiles: Number.isFinite(landed) && landed > 0 ? Math.floor(landed) : null,
  }
}

/** restoreCancelDetail:后端给的那句取消原因(problems 最后一条含「取消」的;否则 error;否则任务收尾文案)。 */
function restoreCancelDetail(s: Record<string, unknown>, r: Record<string, unknown> | null): string {
  const problems = Array.isArray(r?.problems) ? (r?.problems as unknown[]) : []
  for (let i = problems.length - 1; i >= 0; i--) {
    const t = String(problems[i] ?? '').trim()
    if (t && t.includes('取消')) return t
  }
  const err = String(r?.error ?? '').trim()
  if (err) return err
  return String(((s.task ?? {}) as Record<string, unknown>).detail ?? '').trim()
}

/** restoreFailureText:失败原因(顶层 error 只在非取消失败时出现;取不到就回退结果里的 error)。 */
export function restoreFailureText(status: unknown): string {
  const s = (status ?? {}) as Record<string, unknown>
  const top = String(s.error ?? '').trim()
  if (top) return top
  return String(((s.result ?? {}) as Record<string, unknown>).error ?? '').trim()
}

/** RestoreChecklistItem 是阶段 4 启动前清单上的一项(键路径 + 后端给的原话)。 */
export interface RestoreChecklistItem {
  /** key = 桌面端点分键路径(confirm 的 decisions 用的就是它)。 */
  key: string
  /** text = 后端给的那行原话(`键路径:原因(建议值:…)`),原样显示。 */
  text: string
}

/**
 * restoreChecklistItems:把 preview.checklist(ConfigRestorePlan.ChecklistLines)折成可编辑项。
 * 每行形状是 `键路径:原因…`(configapply.go:265 checklistLineFor),键路径 = 第一个冒号之前。
 * 取不出键的行**丢掉**(宁可少一项,也不拿整行当键发回后端)。
 */
export function restoreChecklistItems(lines: unknown): RestoreChecklistItem[] {
  const out: RestoreChecklistItem[] = []
  const list = Array.isArray(lines) ? lines : []
  for (const raw of list) {
    const text = String(raw ?? '').trim()
    if (!text) continue
    const i = text.indexOf(':')
    const key = i >= 0 ? text.slice(0, i).trim() : ''
    if (!key) continue
    out.push({ key, text })
  }
  return out
}

/** 阶段 4 等待确认的时限:后端默认 10 分钟,start 端点可覆盖并**夹取** 5..3600 秒。 */
export const RESTORE_CONFIRM_TIMEOUT_DEFAULT_SEC = 600
export const RESTORE_CONFIRM_TIMEOUT_MIN_SEC = 5
export const RESTORE_CONFIRM_TIMEOUT_MAX_SEC = 3600

export interface ConfirmTimeoutState {
  /** minutes = 界面上那份(非法/缺省 ⇒ 10)。 */
  minutes: number
  /** seconds = 实际发给后端的 confirm_timeout_sec(已夹取)。 */
  seconds: number
  /** clamped = 用户填的值超出后端允许范围,已按边界处理(界面要说出这件事)。 */
  clamped: boolean
}

/** confirmTimeoutState:界面的"等确认时长(分钟)" → 发给后端的秒数(夹取 5..3600)。 */
export function confirmTimeoutState(minutes: unknown): ConfirmTimeoutState {
  const raw = Math.floor(Number(minutes) || 0)
  const safe = raw > 0 ? raw : RESTORE_CONFIRM_TIMEOUT_DEFAULT_SEC / 60
  const seconds = Math.min(RESTORE_CONFIRM_TIMEOUT_MAX_SEC, Math.max(RESTORE_CONFIRM_TIMEOUT_MIN_SEC, safe * 60))
  return { minutes: safe, seconds, clamped: seconds !== safe * 60 }
}

/** RESTORE_CONFIRM_TIMEOUT_TEXT 是阶段 4 的固定说明(数字在界面上单独显示:时限输入框)。 */
export const RESTORE_CONFIRM_TIMEOUT_TEXT = '停在「展示将要恢复什么并确认」这一步之后,本次恢复最多等你设置的时长;超过时限还没点「确认继续」,就会按取消处理 —— 此时还没落地任何文件,目标目录一个字节都没动。'

// ---------------------------------------------------------------------------
// 阶段 4 闸门:后端**回显的生效值**与剩余时间(99e8ab0 起的纯增量字段,缺了也必须能用)
// ---------------------------------------------------------------------------
//
// 字段来源(cloudsave_routes.go:夹取在 csEffectiveConfirmTimeout,回显在 csRestoreSession.view(),
// start 响应同值):
//   confirm_timeout_sec   生效的等待上限(**夹取后**的值 —— 不是界面请求的那串数字);
//   confirm_deadline_at   闸门截止时刻(RFC3339 UTC),**只在真的停在闸门时**给;
//   confirm_remaining_sec 后端算出的剩余秒数(同一时刻的快照),同上只在闸门时给。
//
// 剩余时间**按 confirm_deadline_at 本地重算**(1 秒一格):截止时刻是绝对量,面板与后端同机、
// 同一算式(向上取整到秒)⇒ 与后端回显的剩余秒数不会漂;而后端那个快照只在"轮询那一下"准,
// 轮询一慢(或指针停在闸门却没轮询)就冻住。**取不到截止时刻**时才退回快照(fromDeadline=false)。
// 没给时限字段(老后端 / 不在闸门)⇒ timeoutSec=null,界面退回"请求的值"并如实标注来源。

/** RestoreConfirmGateInput 是三处来源的原始字段(全部可选;缺省 = 后端没给,界面不许编)。 */
export interface RestoreConfirmGateInput {
  /** statusEchoSec = GET /restore/status 的 confirm_timeout_sec(面板重开后唯一还读得到的来源)。 */
  statusEchoSec?: unknown
  /** startEchoSec = POST /restore/start 响应的 confirm_timeout_sec(失会话后就没有了)。 */
  startEchoSec?: unknown
  /** requestedSec = 界面请求的值(两处回显都没有时的**降级**来源,界面会如实说这不是回显值)。 */
  requestedSec?: unknown
  /** deadlineAt = confirm_deadline_at(RFC3339 UTC)。 */
  deadlineAt?: unknown
  /** remainingSec = confirm_remaining_sec(后端快照;0 = 已经到点)。 */
  remainingSec?: unknown
  /** nowMs = 本地当前时刻(可注入,便于单测不依赖真实时钟;缺省用 Date.now())。 */
  nowMs?: unknown
}

/** RestoreConfirmGateView 是阶段 4 闸门在界面上的显示模型。 */
export interface RestoreConfirmGateView {
  /** timeoutSec = 生效的等待上限(秒);一处回显都没有、请求值也没有 ⇒ null。 */
  timeoutSec: number | null
  /** fromEcho = 这个值来自后端**回显**(false = 只是界面请求的值,界面要如实标注)。 */
  fromEcho: boolean
  /** timeoutNumber / timeoutUnit = 拆成"数字 + 单位"两个节点(整串「10 分钟」在英文界面翻不动)。 */
  timeoutNumber: string
  timeoutUnit: string
  /** timeoutText = 整串说法(「10 分钟」/「90 秒」;给测试与无障碍读,界面渲染上面两个节点)。 */
  timeoutText: string
  /** remainingSec = 还剩多少秒(整数,恒 ≥ 0);没有等待中的闸门 / 取不到 ⇒ null。 */
  remainingSec: number | null
  /** fromDeadline = 剩余时间是按截止时刻**本地重算**的(false = 用的后端快照)。 */
  fromDeadline: boolean
  /** remainingClock = 倒计时(mm:ss;到点显示 00:00,绝不出现负数)。 */
  remainingClock: string
  /** remainingText = 整串说法(「还剩 63 秒」/「已到点」;同上,只给测试与读屏)。 */
  remainingText: string
  /** expired = 已经到点(本地重算或后端快照为 0)⇒ 超时按取消处理(零改动)。 */
  expired: boolean
}

/** positiveInt:正整数(秒/字节这一类);非数字、0、负数 ⇒ null(不把"没有"当 0)。 */
function positiveInt(v: unknown): number | null {
  const n = Math.floor(Number(v))
  return Number.isFinite(n) && n > 0 ? n : null
}

/**
 * nonNegativeInt:非负整数(注意 0 在这里是**有意义**的值:confirm_remaining_sec=0 = 已经到点)。
 * 但 null / undefined / '' / 布尔一律当"没给"(Number(null) 是 0,不挡住就会把"没有"当成 0)。
 */
function nonNegativeInt(v: unknown): number | null {
  if (v === null || v === undefined || v === '' || typeof v === 'boolean') return null
  const n = Math.floor(Number(v))
  return Number.isFinite(n) && n >= 0 ? n : null
}

/**
 * fmtConfirmDurationText:秒数 → 给人看的时长说法(「10 分钟」/「90 秒」;取不到 ⇒ '')。
 * 口径与界面的"数字 + 单位"两个节点**完全一致**(整分说分钟,否则说秒)——
 * 同一份值只有一个说法,免得整串与拆开的节点互相矛盾。
 */
export function fmtConfirmDurationText(sec: unknown): string {
  const n = nonNegativeInt(sec)
  if (n === null) return ''
  if (n >= 60 && n % 60 === 0) return `${n / 60} 分钟`
  return `${n} 秒`
}

/**
 * restoreConfirmGate:阶段 4 的闸门显示模型。
 *
 * 生效上限的优先级:**status 回显 → start 回显 → 界面请求值**(前两个都是后端夹取后的值;
 * 第三个只是"请求",必须由界面标注,绝不能冒充生效值)。剩余时间:截止时刻优先(本地重算),
 * 缺了才用后端快照;两者都缺 ⇒ null(界面不画倒计时,也不编一个)。
 */
export function restoreConfirmGate(input?: RestoreConfirmGateInput | null): RestoreConfirmGateView {
  const echo = positiveInt(input?.statusEchoSec) ?? positiveInt(input?.startEchoSec)
  const requested = positiveInt(input?.requestedSec)
  const timeoutSec = echo ?? requested
  const fromEcho = echo !== null

  // 截止时刻只在是**非空字符串**时认(数字/对象一律当没给,免得 Date.parse 把垃圾解析成有效时间)。
  const rawDeadline = typeof input?.deadlineAt === 'string' ? input.deadlineAt.trim() : ''
  const deadlineMs = rawDeadline ? Date.parse(rawDeadline) : Number.NaN
  const useDeadline = Number.isFinite(deadlineMs)
  // 本地"现在":注入值只在是**真的数字**时用(Number(null) 是 0,不能把 1970 当现在)。
  const rawNow = input?.nowMs
  const nowNum = Number(rawNow)
  const now = rawNow === null || rawNow === undefined || rawNow === '' || !Number.isFinite(nowNum) ? Date.now() : nowNum

  let remainingSec: number | null
  if (useDeadline) {
    // 向上取整到秒:与后端 `math.Ceil(time.Until(deadline).Seconds())` 同一口径(不会互相漂)。
    remainingSec = Math.max(0, Math.ceil((deadlineMs - now) / 1000))
    // 客户端时钟偏了也不能显示比闸门可能给的更长的倒计时(生效上限是硬上界)。
    if (timeoutSec !== null && remainingSec > timeoutSec) remainingSec = timeoutSec
  } else {
    remainingSec = nonNegativeInt(input?.remainingSec)
  }

  const minutes = timeoutSec !== null && timeoutSec >= 60 && timeoutSec % 60 === 0
  const expired = remainingSec !== null && remainingSec <= 0
  const clockSec = remainingSec === null ? 0 : remainingSec
  return {
    timeoutSec,
    fromEcho,
    timeoutNumber: timeoutSec === null ? '' : String(minutes ? timeoutSec / 60 : timeoutSec),
    timeoutUnit: timeoutSec === null ? '' : (minutes ? '分钟' : '秒'),
    timeoutText: fmtConfirmDurationText(timeoutSec),
    remainingSec,
    fromDeadline: useDeadline,
    remainingClock: remainingSec === null ? '' : `${String(Math.floor(clockSec / 60)).padStart(2, '0')}:${String(clockSec % 60).padStart(2, '0')}`,
    remainingText: remainingSec === null ? '' : (expired ? '已到点' : `还剩 ${fmtConfirmDurationText(remainingSec)}`),
    expired,
  }
}

/** RESTORE_CONFIRM_GATE_LABEL 是"生效值来自后端回显"时的标签(数字/单位在右边单独显示)。 */
export const RESTORE_CONFIRM_GATE_LABEL = '本次恢复实际生效的等待上限:'
/** RESTORE_CONFIRM_GATE_LABEL_REQUESTED 是"只有界面请求值"时的标签(绝不冒充生效值)。 */
export const RESTORE_CONFIRM_GATE_LABEL_REQUESTED = '请求的等待上限(后端还没有回显生效值,以它为准):'
/** RESTORE_CONFIRM_REMAINING_LABEL 是倒计时那一格的标签(时间本身是 mm:ss,不受语言影响)。 */
export const RESTORE_CONFIRM_REMAINING_LABEL = '剩下的等待时间:'
/** RESTORE_CONFIRM_EXPIRED_TEXT 是倒计时归零后的说明(与 RESTORE_CONFIRM_TIMEOUT_TEXT 同一口径:超时=取消,零改动)。 */
export const RESTORE_CONFIRM_EXPIRED_TEXT = '等待时间已经到点:超过时限还没确认就按取消处理 —— 此时还没落地任何文件,目标目录一个字节都没动。点「刷新状态」看后端最终记下的结果。'

// ---------------------------------------------------------------------------
// 备份内容的 8 个开关(键名与默认值与 backend/internal/cloudsave/settings.go:68-84 逐字一致)
// ---------------------------------------------------------------------------

export interface SelectionSwitch {
  /** 键名(每服配置 backup_content.switches 与 Cloud 组同名的 8 个键)。 */
  key: string
  label: string
  hint: string
  /** 契约默认值(cloudsave.ContractDefaultSelection:T,T,T,T,F,F,F,F)。 */
  def: boolean
}

/**
 * SELECTION_SWITCHES 是「备份内容」的 8 个开关(顺序与后端 SelectionFromConfig 逐条对应)。
 * 放在这里而不是 .vue 里,是为了让单测能钉住"键名与默认值没漂"—— 键名写错不会报错,
 * 只会静默地不生效(开关点了没反应),这类缺陷只能靠单测抓。
 */
export const SELECTION_SWITCHES: SelectionSwitch[] = [
  { key: 'includeWorlds', label: '世界存档', hint: 'world / 世界文件夹(默认开)', def: true },
  { key: 'includeMods', label: '模组', hint: 'mods 目录(默认开)', def: true },
  { key: 'includePlugins', label: '插件', hint: 'plugins 目录(默认开)', def: true },
  { key: 'includeConfig', label: '配置文件', hint: 'server.properties 等配置(默认开)', def: true },
  { key: 'includeLibraries', label: '依赖库', hint: 'libraries 目录(默认关;重装时一般会自行下载)', def: false },
  { key: 'includeVersions', label: '核心版本文件', hint: 'versions 目录(默认关)', def: false },
  { key: 'includeCoreJar', label: '服务端核心 jar', hint: '服务器目录下的核心 jar(默认关)', def: false },
  { key: 'includeRunningData', label: '运行中数据', hint: '运行期产生的临时数据(默认关)', def: false },
]

/** SELECTION_DEFAULTS:键 → 契约默认值(界面在配置里没有这个键时按它显示)。 */
export const SELECTION_DEFAULTS: Record<string, boolean> = Object.fromEntries(
  SELECTION_SWITCHES.map((s) => [s.key, s.def]),
)

/** selectionDefault:取某个开关的契约默认值(未知键 ⇒ false)。 */
export function selectionDefault(key: string): boolean {
  return SELECTION_DEFAULTS[key] === true
}

// ---------------------------------------------------------------------------
// 每服务器「备份内容选择」(GET/POST /api/cloudsave/selection)
// ---------------------------------------------------------------------------

/** selection_source 的三个取值(cloudsave/manifest.go:37-41)。 */
export type SelectionSource = 'backup_content' | 'legacy_auto_sel' | 'contract_defaults' | ''

/** selectionSourceOf:把后端的字符串收敛到三个已知取值(不认识 ⇒ '';绝不猜成"已设置")。 */
export function selectionSourceOf(raw: unknown): SelectionSource {
  const s = String(raw ?? '').trim()
  if (s === 'backup_content' || s === 'legacy_auto_sel' || s === 'contract_defaults') return s
  return ''
}

/** SelectionLayerView 是"这份选择来自哪一层"的用户可见说法。 */
export interface SelectionLayerView {
  source: SelectionSource
  label: string
  hint: string
  /** own = 这份选择是**这台服务器自己**的(只有 backup_content 才是)。 */
  own: boolean
}

/**
 * selectionLayerView:如实说出选择来自哪一层。
 * contract_defaults 是**默认层**:界面必须说"还没有单独设置过",绝不能说"已生效/已保存"。
 */
export function selectionLayerView(source: unknown): SelectionLayerView {
  switch (selectionSourceOf(source)) {
    case 'backup_content':
      return {
        source: 'backup_content',
        label: '这台服务器自己的设置',
        hint: '这份备份范围单独保存在这台服务器的设置里;改下方「云存档设置」里的全局开关不会影响它。',
        own: true,
      }
    case 'legacy_auto_sel':
      return {
        source: 'legacy_auto_sel',
        label: '旧版本的全局设置(还没固定到这台服务器)',
        hint: '这份范围来自旧版本的全局选择。点「保存到这台服务器」可以把它固定到这台上,之后改全局开关不再影响它。',
        own: false,
      }
    case 'contract_defaults':
      return {
        source: 'contract_defaults',
        label: '默认范围(这台服务器还没有单独设置过)',
        hint: '这台服务器还没有单独保存过备份范围:当前按默认范围备份,下面显示的就是正在用的这一份。点「保存到这台服务器」可以为它单独设置。',
        own: false,
      }
    default:
      return {
        source: '',
        label: '来源未知',
        hint: '还看不出这份范围来自哪一层,刷新后再看。',
        own: false,
      }
  }
}

/** SelectionView 是 GET /api/cloudsave/selection 的读模型。 */
export interface SelectionView {
  server: string
  source: SelectionSource
  layer: SelectionLayerView
  switches: Record<string, boolean>
  includes: string[]
  excludes: string[]
  /** writable = 后端说这份每服配置写得进去(服务器已登记)。 */
  writable: boolean
  registered: boolean
  corrupt: boolean
  needsPersist: boolean
  detail: string
}

/** selectionView:把选择判定的对外形状折成界面模型(开关缺项 ⇒ 契约默认值,不假装关)。 */
export function selectionView(payload: unknown): SelectionView {
  const o = (payload ?? {}) as Record<string, unknown>
  const sel = (o.selection ?? {}) as Record<string, unknown>
  const raw = (sel.switches ?? {}) as Record<string, unknown>
  const switches: Record<string, boolean> = {}
  for (const s of SELECTION_SWITCHES) {
    const v = raw[s.key]
    switches[s.key] = typeof v === 'boolean' ? v : selectionDefault(s.key)
  }
  return {
    server: String(o.server ?? '').trim(),
    source: selectionSourceOf(o.selection_source),
    layer: selectionLayerView(o.selection_source),
    switches,
    includes: parseStringList(sel.include),
    excludes: parseStringList(sel.exclude),
    writable: o.writable === true,
    registered: o.server_registered === true,
    corrupt: o.content_corrupt === true,
    needsPersist: o.needs_persist === true,
    detail: String(o.detail ?? '').trim(),
  }
}

/** selectionRequest:POST /api/cloudsave/selection 的 `selection` 段(8 开关 + 两张清单)。 */
export function selectionRequest(
  switches: Record<string, boolean> | null | undefined,
  includes: string[] | null | undefined,
  excludes: string[] | null | undefined,
): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const s of SELECTION_SWITCHES) out[s.key] = switches?.[s.key] === true
  out.include = Array.isArray(includes) ? [...includes] : []
  out.exclude = Array.isArray(excludes) ? [...excludes] : []
  return out
}
