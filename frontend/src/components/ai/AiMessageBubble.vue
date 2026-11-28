<template>
  <div class="msg-row" :class="role" :data-ai-msg="role">
    <span v-if="showMarker" class="msg-marker" :title="markerTitle" aria-hidden="true">
      <svg v-if="role === 'assistant'" class="icon16" width="16" height="16" viewBox="0 0 1024 1024">
        <path :d="SPARK_PATH" stroke="none" />
      </svg>
      <span v-else class="icon16 glyph">&#xE77B;</span>
    </span>

    <div class="msg-col">
      <div class="bubble" :class="[role, { 'is-error': isError, 'is-streaming': streaming }]">
        <!-- 深度思考过程:默认折叠,点击展开(14px 火花 + 字数提示)。 -->
        <div v-if="showReasoning" class="think">
          <button class="think-toggle" type="button" :aria-expanded="reasoningOpen" @click="toggleReasoning">
            <svg class="icon14" width="14" height="14" viewBox="0 0 1024 1024" aria-hidden="true">
              <path :d="SPARK_PATH" stroke="none" />
            </svg>
            <span>{{ reasoningLabel }}</span>
          </button>
          <pre v-if="reasoningOpen" class="think-body">{{ reasoning }}</pre>
        </div>

        <div v-if="content" class="md" v-html="html" @click="onMdClick"></div>
        <div v-else-if="streaming" class="md stream-hint" aria-hidden="true"></div>
        <span v-if="streaming" class="stream-caret" aria-hidden="true"></span>
      </div>

      <div class="bubble-actions">
        <button class="copy-link" type="button" :title="copyTitle" @click="copyFull">{{ copyLabel }}</button>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { renderMarkdown } from './markdown'
import { copyTextToClipboard } from '../../copyText'

const props = withDefaults(
  defineProps<{
    role: 'user' | 'assistant'
    content: string
    reasoning?: string
    isError?: boolean
    streaming?: boolean
    showMarker?: boolean
    reasoningOpen?: boolean
  }>(),
  {
    reasoning: '',
    isError: false,
    streaming: false,
    showMarker: true,
    reasoningOpen: false,
  },
)

const emit = defineEmits<{
  (e: 'toggle-reasoning'): void
}>()

// 与桌面端 CardUtilsIcons.h kAiThinkingData 逐字一致的火花/思考图标路径。
const SPARK_PATH =
  'M480 179.2 C492.8 185.6 505.6 192 512 211.2 L518.4 256 C531.2 320 563.2 377.6 608 422.4 ' +
  'C652.8 467.2 710.4 499.2 774.4 512 L819.2 524.8 C825.6 524.8 832 531.2 838.4 537.6 ' +
  'C844.8 544 844.8 550.4 844.8 563.2 C844.8 569.6 844.8 582.4 838.4 588.8 C832 595.2 ' +
  '825.6 601.6 819.2 601.6 L774.4 614.4 C710.4 627.2 652.8 659.2 608 704 C563.2 748.8 ' +
  '531.2 806.4 518.4 870.4 L512 915.2 C512 921.6 505.6 928 499.2 934.4 C492.8 940.8 ' +
  '486.4 940.8 473.6 940.8 C467.2 940.8 454.4 940.8 448 934.4 C441.6 928 435.2 921.6 ' +
  '435.2 915.2 L422.4 870.4 C409.6 806.4 377.6 748.8 332.8 704 C287.35 658.4 229.49 627.22 ' +
  '166.4 614.4 L115.2 601.6 C108.8 601.6 102.4 595.2 96 588.8 C89.6 582.4 89.6 569.6 ' +
  '89.6 563.2 C89.6 556.8 89.6 544 96 537.6 C102.4 531.2 108.8 524.8 115.2 524.8 ' +
  'L166.4 512 C230.4 499.2 288 467.2 332.8 422.4 C377.6 377.6 409.6 320 422.4 256 ' +
  'L435.2 211.2 C435.2 198.4 441.6 192 454.4 185.6 C460.8 179.2 473.6 179.2 480 179.2 Z ' +
  'M473.6 364.8 C428.8 454.4 358.4 518.4 275.2 563.2 C358.4 601.6 428.8 672 467.2 755.2 ' +
  'C505.6 672 576 601.6 659.2 563.2 C582.4 518.4 512 454.4 473.6 364.8 Z ' +
  'M780.8 76.8 C806.4 76.8 793.6 134.4 832 179.2 C870.4 217.6 934.4 204.8 934.4 230.4 ' +
  'C934.4 256 870.4 256 838.4 288 C806.4 326.4 812.8 377.6 787.2 377.6 C761.6 377.6 ' +
  '774.4 320 729.6 281.6 C684.8 243.2 633.6 256 633.6 224 C633.6 198.4 691.2 211.2 ' +
  '729.6 172.8 C768 140.8 755.2 76.8 780.8 76.8 Z'

// 渲染结果只在内容变化时重算:流式期间每帧新增几十字符也只走一次
// escape + 正则,长对话不会因为重渲染 markdown 而掉帧。
const html = computed(() => renderMarkdown(props.content))
const showReasoning = computed(() => props.role === 'assistant' && !!props.reasoning)

const reasoningLabel = computed(() => {
  const n = props.reasoning?.length ?? 0
  return `深度思考过程(${n} 字 · 点击${props.reasoningOpen ? '收起' : '展开'})`
})
const markerTitle = computed(() => (props.role === 'user' ? '你' : 'AI 助手'))

function toggleReasoning() {
  emit('toggle-reasoning')
}

// 复制反馈:按钮文字本身就是反馈(点了必须看得见变化)。
// 统一走 copyTextToClipboard(三级回退),按真实结果显示文案 ——
// 明文 HTTP 下 navigator.clipboard 是 undefined,不能无条件写死「已复制」。
const copyLabel = ref('复制全文')
const copyTitle = ref('复制这条消息的完整原文')
let copyTimer: number | undefined

function flashCopyLabel(text: string, title: string) {
  copyLabel.value = text
  copyTitle.value = title
  if (copyTimer !== undefined) window.clearTimeout(copyTimer)
  copyTimer = window.setTimeout(() => {
    copyLabel.value = '复制全文'
    copyTitle.value = '复制这条消息的完整原文'
  }, 1600)
}

async function copyFull() {
  const r = await copyTextToClipboard(props.content)
  if (r.ok) flashCopyLabel('已复制', '已复制这条消息的完整原文')
  else flashCopyLabel('复制失败,请手动复制', r.message)
}

async function onMdClick(e: MouseEvent) {
  const target = e.target as HTMLElement | null
  const btn = target?.closest('[data-md-copy]') as HTMLButtonElement | null
  if (!btn) return
  const holder = btn.closest('.md-codeblock')
  const code = holder?.querySelector('code')?.textContent ?? ''
  const r = await copyTextToClipboard(code)
  const prev = btn.dataset.copyLabel ?? '复制'
  btn.textContent = r.ok ? '已复制' : '复制失败'
  if (!r.ok) btn.title = r.message
  window.setTimeout(() => {
    btn.textContent = prev
  }, r.ok ? 1200 : 2400)
}
</script>

<style scoped>
.msg-row {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  max-width: 600px;
}
.msg-row.user {
  align-self: flex-end;
  flex-direction: row-reverse;
}
.msg-row.assistant {
  align-self: flex-start;
}
.msg-marker {
  flex: 0 0 auto;
  width: 16px;
  height: 24px;
  display: flex;
  align-items: center;
  justify-content: center;
  margin-top: 5px;
}
.msg-marker .glyph {
  font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', 'CCGSL Icons';
  font-size: 15px;
  line-height: 1;
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
}
.msg-row.assistant .msg-marker svg {
  fill: var(--fill-color-accent-default, #005fb8);
}
.msg-col {
  min-width: 0;
  display: flex;
  flex-direction: column;
}

.bubble {
  position: relative;
  padding: 8px 12px;
  border-radius: 8px;
  box-sizing: border-box;
  min-width: 0;
}
.bubble.user {
  background: var(--fill-color-accent-default, #005fb8);
  color: var(--accent-text, #fff);
}
.bubble.assistant {
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.bubble.assistant.is-error {
  color: var(--system-fill-color-critical, #c42b1c);
}

.bubble-actions {
  display: flex;
  justify-content: flex-end;
  margin-top: 4px;
}
.copy-link {
  margin: 0;
  padding: 1px 4px;
  border: none;
  background: none;
  cursor: pointer;
  font: inherit;
  font-size: 11px;
  opacity: 0.6;
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
}
.copy-link:hover {
  opacity: 1;
  text-decoration: underline;
}

.think {
  margin-bottom: 6px;
}
.think-toggle {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 2px 0;
  margin: 0;
  background: none;
  border: none;
  cursor: pointer;
  font: inherit;
  font-size: 12px;
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
  text-align: left;
}
.think-toggle .icon14 {
  fill: currentColor;
  display: block;
  flex: 0 0 auto;
}
.think-toggle:hover {
  color: var(--text-primary, rgba(0, 0, 0, 0.89));
}
.think-body {
  margin: 4px 0 0;
  padding: 8px 10px;
  border-radius: 6px;
  max-height: 220px;
  overflow: auto;
  background: var(--layer-fill-color-default, rgba(255, 255, 255, 0.5));
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  font-size: 12px;
  line-height: 1.5;
  white-space: pre-wrap;
  word-break: break-word;
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
}

.stream-caret {
  position: absolute;
  right: 6px;
  bottom: 5px;
  width: 2px;
  height: 12px;
  background: currentColor;
  opacity: 0.75;
  animation: ai-caret 1s steps(2, start) infinite;
}
@keyframes ai-caret {
  0%,
  50% {
    opacity: 1;
  }
  50.01%,
  100% {
    opacity: 0.15;
  }
}
@media (prefers-reduced-motion: reduce) {
  .stream-caret {
    animation: none;
    opacity: 0.7;
  }
}
.stream-hint {
  min-height: 16px;
}

.md {
  font-size: 13px;
  line-height: 1.55;
  word-break: break-word;
  overflow-wrap: anywhere;
}
.md :deep(.md-p) {
  margin: 6px 0 0;
}
.md :deep(.md-h) {
  margin: 8px 0 0;
  font-size: 13.5px;
  font-weight: 600;
  line-height: 1.4;
}
.md :deep(.md-p:first-child),
.md :deep(.md-h:first-child),
.md :deep(.md-codeblock:first-child),
.md :deep(.md-table-frame:first-child),
.md :deep(.md-ul:first-child),
.md :deep(.md-ol:first-child),
.md :deep(.md-quote:first-child) {
  margin-top: 0;
}
.md :deep(.md-ul),
.md :deep(.md-ol) {
  margin: 6px 0 0;
  padding-left: 20px;
}
.md :deep(li) {
  margin: 2px 0;
}
.md :deep(.md-quote) {
  margin: 6px 0 0;
  padding: 2px 0 2px 8px;
  border-left: 3px solid var(--ctrl-border, rgba(0, 0, 0, 0.2));
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
}
.md :deep(.md-code-inline) {
  font-family: Consolas, 'Cascadia Mono', 'DejaVu Sans Mono', monospace;
  font-size: 12.5px;
  padding: 1px 5px;
  border-radius: 4px;
  background: var(--layer-fill-color-default, rgba(255, 255, 255, 0.5));
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
}
.md :deep(.md-codeblock) {
  position: relative;
  margin: 6px 0 0;
  border-radius: 6px;
  background: var(--layer-fill-color-default, rgba(255, 255, 255, 0.5));
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.md :deep(.md-codeblock-head) {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 2px 6px 0 10px;
  font-size: 11px;
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
}
.md :deep(.md-codeblock-lang) {
  font-family: Consolas, 'Cascadia Mono', 'DejaVu Sans Mono', monospace;
  opacity: 0.75;
}
.md :deep(.md-copy) {
  border: none;
  background: none;
  cursor: pointer;
  font: inherit;
  font-size: 11px;
  opacity: 0.6;
  color: inherit;
  padding: 1px 2px;
}
.md :deep(.md-copy:hover) {
  opacity: 1;
  text-decoration: underline;
}
.md :deep(.md-pre) {
  margin: 0;
  padding: 6px 10px 8px;
  overflow-x: auto;
}
.md :deep(.md-pre code) {
  font-family: Consolas, 'Cascadia Mono', 'DejaVu Sans Mono', monospace;
  font-size: 12.5px;
  line-height: 1.5;
  white-space: pre-wrap;
  word-break: break-word;
}
.md :deep(.md-table-frame) {
  margin: 6px 0 0;
  border-radius: 6px;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  overflow: hidden;
}
.md :deep(.md-table) {
  width: 100%;
  border-collapse: collapse;
  font-size: 12.5px;
}
.md :deep(.md-th),
.md :deep(.md-td) {
  padding: 5px 8px;
  text-align: left;
  border-right: 1px solid var(--stroke-color-card-default, #e6e6e6);
  border-bottom: 1px solid var(--stroke-color-card-default, #e6e6e6);
  vertical-align: top;
}
.md :deep(.md-th:last-child),
.md :deep(.md-td:last-child) {
  border-right: none;
}
.md :deep(.md-table tr:last-child .md-td) {
  border-bottom: none;
}
.md :deep(.md-th) {
  font-weight: 600;
  background: var(--layer-fill-color-default, rgba(255, 255, 255, 0.5));
}
.md :deep(.md-link) {
  color: var(--fill-color-accent-default, #005fb8);
}

.bubble.user .md :deep(.md-code-inline) {
  background: rgba(255, 255, 255, 0.18);
  border-color: rgba(255, 255, 255, 0.28);
  color: inherit;
}
.bubble.user .md :deep(.md-codeblock) {
  background: rgba(255, 255, 255, 0.14);
  border-color: rgba(255, 255, 255, 0.28);
}
.bubble.user .md :deep(.md-table-frame),
.bubble.user .md :deep(.md-th),
.bubble.user .md :deep(.md-td) {
  border-color: rgba(255, 255, 255, 0.28);
}
.bubble.user .md :deep(.md-th) {
  background: rgba(255, 255, 255, 0.14);
}
.bubble.user .md :deep(.md-link) {
  color: inherit;
  text-decoration: underline;
}
.bubble.user .md :deep(.md-quote) {
  border-left-color: rgba(255, 255, 255, 0.5);
  color: inherit;
  opacity: 0.9;
}
.bubble.assistant.is-error .md :deep(.md-link) {
  color: var(--system-fill-color-critical, #c42b1c);
}
</style>
