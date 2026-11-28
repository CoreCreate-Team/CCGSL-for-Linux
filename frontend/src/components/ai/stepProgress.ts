// stepProgress.ts —— AI 执行步骤面板的进度读模型(纯函数,可被 node 单测覆盖)。
//
// 消费后端新字段 `step_total`(本轮**预期**步骤总数;0/缺失 = 未知):
//   backend/internal/ai/run.go:87-88   RunTaskInfo.StepTotal 的语义
//   backend/internal/ai/step.go:17,27  RunStatus() 里的 step_total(当前轮 / 最近一轮)
//   backend/internal/ai/run.go:157     run 事件携带的 step_total
//
// 为什么要单独算:步骤是**边跑边追加**的(后端每执行一步发一条 step 事件),
// 所以 `steps.length` 只在跑完后才等于总数。只看 steps.length 会把"5 步里的第 1 步"
// 显示成「1/1」—— 用户以为快完事了,其实还有 4 步。step_total 让"还剩几步"可见。

export interface StepLike {
  status?: string
  index?: number
}

export interface StepProgress {
  /** 已结束(成功或失败)的步骤数 —— 与既有面板的 doneCount 同口径。 */
  done: number
  /** 计划总数:step_total 与实际已出现的步骤数取大者(后端可能刚说总数,步骤还没开始)。 */
  total: number
  /** 还没开始的步骤数(未知总数时为 0,不编造)。 */
  remaining: number
  /** 展示用计数文本 `已结束/总数`。 */
  text: string
  /** 0..100 的百分比(总数未知或为 0 时不除零)。 */
  percent: number
  /** 后端是否给出过预期总数。 */
  totalKnown: boolean
}

/** stepProgress:把「已出现的步骤 + step_total」折成界面计数。 */
export function stepProgress(steps: StepLike[] | undefined | null, stepTotal?: number | null): StepProgress {
  const list = Array.isArray(steps) ? steps : []
  let done = 0
  for (const s of list) {
    if (s && (s.status === 'ok' || s.status === 'failed')) done++
  }
  const declared = Number(stepTotal)
  const declaredOk = Number.isFinite(declared) && declared > 0 ? Math.floor(declared) : 0
  const total = Math.max(declaredOk, list.length)
  const remaining = Math.max(0, total - list.length)
  const percent = total > 0 ? Math.floor((done * 100) / total) : 0
  return {
    done,
    total,
    remaining,
    text: done + '/' + total,
    percent,
    totalKnown: declaredOk > 0,
  }
}
