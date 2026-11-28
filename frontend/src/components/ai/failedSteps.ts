// failedSteps.ts — AI「失败处理条」的读模型映射(纯函数,可单测)。
// 放在组件层是为了能被 node 单测直接覆盖(AiPage.vue 的 <script setup> 不允许 export)。
export interface FailedStep {
  index: number
  tool: string
  title: string
  // 后端字段名(name)也留着,便于排查"到底读到的是哪个字段"。
  name?: string
  detail?: string
}

export interface RunFailedStep {
  name?: string
  tool?: string
  title?: string
  index?: number
  detail?: string
}

export interface StepTitleRow { tool?: string; title?: string }

// failedStepsFromRun 把后端的失败步骤映射成界面模型。
//
// 标题优先级:后端 title(中文动作名/更贴切的步骤标题)→ 步骤清单里同一工具的
// 中文标题 → 工具名(最后兜底:至少不是 undefined、不会显示成空白)。
export function failedStepsFromRun(failed: RunFailedStep[], steps?: StepTitleRow[]): FailedStep[] {
  const titleByTool = new Map<string, string>()
  for (const st of steps ?? []) {
    if (st && st.tool && st.title) titleByTool.set(st.tool, st.title)
  }
  return (failed ?? []).map((f, i) => {
    const tool = String(f.name ?? f.tool ?? '')
    const title = String(f.title || titleByTool.get(tool) || tool || '未知步骤')
    return { index: f.index ?? i + 1, tool, title, name: tool, detail: f.detail }
  })
}
