// eggStatusText.ts —— egg 清单「覆盖率 / 时延」这一行文案的纯函数。

export interface EggStatusTextFields {
  coverage_got?: number
  coverage_want?: number
  reused?: number
  elapsed_ms?: number
  degraded?: string
}

// 后端没给预期值(老数据/内嵌兜底)时返回空串 —— 不显示「已收录 0/0」这种空壳文案。
export function eggCoverageText(st: EggStatusTextFields | null | undefined): string {
  if (!st) return ''
  const want = st.coverage_want || 0
  if (want <= 0) return ''
  const got = st.coverage_got || 0
  const reuse = st.reused ? `,其中 ${st.reused} 款沿用上次` : ''
  return `已收录 ${got}/${want} 款${reuse}`
}

// eggElapsedText:本轮同步耗时(<1s 用毫秒,否则用秒,保留一位小数)。
export function eggElapsedText(st: EggStatusTextFields | null | undefined): string {
  if (!st) return ''
  const ms = st.elapsed_ms || 0
  if (ms <= 0) return ''
  return ms < 1000 ? `${ms} 毫秒` : `${(ms / 1000).toFixed(1)} 秒`
}

export function eggDegradedText(st: EggStatusTextFields | null | undefined): string {
  if (!st) return ''
  return (st.degraded || '').trim()
}
