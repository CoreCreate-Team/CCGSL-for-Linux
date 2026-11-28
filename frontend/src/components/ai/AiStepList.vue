<template>
  <div class="step-card" data-ai-steps="1">
    <div class="step-head">
      <WinProgressRing v-if="running" :IsActive="true" :Width="14" :Height="14" />
      <span class="step-title">{{ title }}</span>
      <!-- 计数 = 已结束/后端下发的本轮总数(step_total):步骤是边跑边追加的,
           只看 steps.length 会把"5 步里的第 1 步"显示成 1/1 —— 用户会以为快完事了。
           step_total 未知时回退到已出现的步骤数(不编造总数)。 -->
      <span class="step-count" data-ai-steps-count="1" :data-ai-steps-total="progress.total"
            :title="countTip">{{ progress.text }}</span>
    </div>
    <ol class="step-list" data-ai-step-list="1">
      <li v-for="(s, i) in rows" :key="`${i}-${s.tool}-${s.status}`"
          class="step-item" :class="`is-${s.status}`" :data-ai-step="`${i}-${s.status}`"
          :title="itemTitle(s)">
        <span class="item-head">
          <span class="dot" aria-hidden="true">{{ glyph(s.status) }}</span>
          <span class="name">{{ s.index }}. {{ s.title || s.tool }}</span>
          <span v-if="s.tier === 'confirm'" class="tag tag-danger">高风险 · 已单独确认</span>
          <span v-else-if="s.tier === 'constructive'" class="tag">授权内自动执行</span>
        </span>
        <span v-if="s.detail" class="detail">{{ s.detail }}</span>
      </li>
    </ol>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import WinProgressRing from '../../wui/WinProgressRing.vue'
import { fmtBytes } from '../server/serverFormat'
import { humanStepRows } from './stepDetail'
import { stepProgress } from './stepProgress'

export interface StepRow {
  run_id?: string
  index: number
  tool: string
  title: string
  status: string
  detail?: string
  tier?: string
}

const props = defineProps<{
  steps: StepRow[]
  running: boolean
  title?: string
  // stepTotal 是本轮**预期**步骤总数(后端 step_total;0/缺失 = 未知)。
  stepTotal?: number
}>()

const title = computed(() => props.title ?? 'AI 执行步骤')
// 读数逻辑在 stepProgress.ts(纯函数,有单测):这里只负责显示。
const progress = computed(() => stepProgress(props.steps, props.stepTotal))
const countTip = computed(() => {
  const p = progress.value
  if (!p.totalKnown) return `已完成 ${p.done} 步(本轮总步数由 AI 决定)`
  return `已完成 ${p.done} / 共 ${p.total} 步` + (p.remaining > 0 ? `,还有 ${p.remaining} 步尚未开始` : '')
})

// 关键输出一律读成中文人话:后端 stepDetail 认不出的返回形态会**原样回退成 JSON 文本**
// (如 write_server_file 的 {"ok":true,"path":"…","bytes":37}),直接显示就是机器话。
const rows = computed(() => humanStepRows(props.steps, { formatBytes: fmtBytes }))

function glyph(status: string) {
  switch (status) {
    case 'ok': return '✓'
    case 'failed': return '✕'
    case 'skipped': return '–'
    default: return '●'
  }
}

// 横排 chip 的空间有限:标题单行省略、关键输出最多 2 行,长内容靠**悬浮标题**看全文
// (:title)。省略一律交给 CSS(text-overflow / -webkit-line-clamp),不做手工字符截断 ——
// 按字符省略不会切出半个汉字/乱码。
function itemTitle(s: StepRow & { rawDetail?: string }) {
  const tag = s.tier === 'confirm' ? '(高风险 · 已单独确认)'
    : s.tier === 'constructive' ? '(授权内自动执行)' : ''
  return `${s.index}. ${s.title || s.tool}${tag}${s.detail ? `\n${s.detail}` : ''}`
}
</script>

<style scoped>
/* 步骤面板的尺寸契约(修复「被下面的输入框顶上去」+「只有一半宽」的关键一环):
   · flex: 0 0 auto —— **不参与纵向压缩**:面板永远按内容高度显示(横排后内容高只有
     约一条 chip,129px 上下),既不会被输入框顶出可视区,也不会反过来把聊天区压成 0;
   · 宽度:align-self:stretch + width:100%,**不再有 max-width:600px** ——
     否则面板会比同一时刻的聊天区/输入框窄;它必须与
     .chat-panel、.input-row 共用同一对左右边界(同一个 .ai-mid 满宽容器);
   · overflow-y:auto —— 兜底:窗口极矮时面板内容仍能滚动,而不是被静默裁掉。 */
.step-card {
  align-self: stretch;
  flex: 0 0 auto;
  width: 100%;
  padding: 10px 12px;
  border-radius: 8px;
  box-sizing: border-box;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  overflow-y: auto;
  overscroll-behavior: contain;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.step-head { display: flex; align-items: center; gap: 8px; }
.step-title {
  flex: 1 1 auto;
  font-size: 12px;
  font-weight: 600;
  color: var(--text-primary, rgba(0, 0, 0, 0.89));
}
.step-count { font-size: 11px; color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }

/* 横向步骤条:一行 chip,不换行、不随步骤数长高;步骤多时在**列表内部横向滚动**。
   flex:0 0 auto —— 纵向不参与压缩(面板不够高时由面板自己的纵向滚动兜底)。 */
.step-list {
  list-style: none;
  margin: 0;
  padding: 0 0 2px;
  display: flex;
  flex-direction: row;
  flex-wrap: nowrap;
  align-items: stretch;
  gap: 8px;
  flex: 0 0 auto;
  overflow-x: auto;
  overflow-y: hidden;
  overscroll-behavior-x: contain;
  scroll-snap-type: x proximity;
}
.step-item {
  flex: 0 0 auto;
  scroll-snap-align: start;
  box-sizing: border-box;
  min-width: 150px;
  max-width: 260px;
  padding: 6px 10px;
  border-radius: 6px;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  border-left: 3px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--ctrl-fill-tertiary, rgba(0, 0, 0, 0.02));
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: 12px;
}
.step-item .item-head { display: flex; align-items: center; gap: 6px; min-width: 0; }
.step-item .dot { flex: 0 0 auto; width: 12px; text-align: center; font-size: 11px; line-height: 16px; }
.step-item .name {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--text-primary, rgba(0, 0, 0, 0.89));
}
.step-item .detail {
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
  font-size: 11px;
  word-break: break-word;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.step-item .tag {
  flex: 0 0 auto;
  white-space: nowrap;
  font-size: 10px;
  padding: 1px 6px;
  border-radius: 8px;
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
  background: var(--ctrl-fill-secondary, rgba(0, 0, 0, 0.05));
}
.step-item .tag-danger {
  color: var(--system-fill-color-critical, #c42b1c);
  background: var(--system-fill-color-critical-background, #fde7e9);
}
.step-item.is-running { border-left-color: var(--fill-color-accent-default, #005fb8); }
.step-item.is-ok { border-left-color: var(--system-fill-color-success, #0f7b0f); }
.step-item.is-failed {
  border-left-color: var(--system-fill-color-critical, #c42b1c);
  background: var(--system-fill-color-critical-background, #fde7e9);
}
.step-item.is-skipped { border-left-color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }
.step-item.is-running .dot { color: var(--fill-color-accent-default, #005fb8); }
.step-item.is-ok .dot { color: var(--system-fill-color-success, #0f7b0f); }
.step-item.is-failed .dot,
.step-item.is-failed .name { color: var(--system-fill-color-critical, #c42b1c); }
.step-item.is-skipped .dot { color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }
</style>
