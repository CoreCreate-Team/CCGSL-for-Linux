<template>
  <div class="page">
    <WinTextBlock Text="任务中心" FontSize="28" IsSemiBold />
    <WinTextBlock Text="后台任务与全部服务器的计划任务:查看已执行任务、待执行的下次任务,支持删除与修改。"
                  Opacity="0.7" TextWrapping="Wrap" Margin="0,6,0,16" />

    <WinTextBlock Text="运行中 / 等待" FontSize="16" IsSemiBold Margin="0,0,0,8" />
    <WinTextBlock v-if="active.length === 0" Text="当前没有运行中的后台任务。"
                  FontSize="13" Opacity="0.7" Margin="0,0,0,18" />
    <div v-for="t in active" :key="t.id" class="card">
      <WinTextBlock :Text="activeTitle(t)" FontSize="13" IsSemiBold />
      <WinProgressBar :Value="t.progress < 0 ? 0 : t.progress" :IsIndeterminate="t.progress < 0" />
      <WinTextBlock v-if="statusLine(t)" :Text="statusLine(t)" FontSize="11" Opacity="0.7"
                    TextTrimming="CharacterEllipsis" />
      <WinButton v-if="canWrite && t.cancel && cancelUrl(t)" Content="取消任务" FontSize="12" Width="110"
                 @click="cancel(t)" />
    </div>

    <WinTextBlock Text="已执行任务" FontSize="16" IsSemiBold Margin="0,2,0,8" />
    <WinTextBlock v-if="done.length === 0" Text="暂无已执行记录。"
                  FontSize="13" Opacity="0.7" Margin="0,0,0,18" />
    <div v-for="t in done" :key="t.id" class="card done-card">
      <div class="done-title">
        <WinTextBlock :Text="t.title" FontSize="13" TextWrapping="Wrap" />
        <WinTextBlock :Text="doneLine(t)" FontSize="11" Opacity="0.7" TextWrapping="Wrap" />
      </div>
      <WinButton v-if="canWrite && clearUrl(t)" Content="清除记录" FontSize="12" Width="110" @click="clearRecord(t)" />
    </div>

    <WinTextBlock Text="计划任务 · 待执行(全部服务器)" FontSize="16" IsSemiBold Margin="0,2,0,8" />
    <WinTextBlock v-if="scheduledList.length === 0" Text="所有服务器都没有计划任务。可在服务器详情 → 计划任务中创建。"
                  FontSize="13" Opacity="0.7" />
    <div v-for="t in scheduledList" :key="t.id" class="card">
      <div class="sched-row">
        <div class="sched-info">
          <WinTextBlock :Text="(t.name || '') + ' · ' + t.server_name" FontSize="13" IsSemiBold />
          <WinTextBlock :Text="schedSub(t)" FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
        </div>
        <div class="sched-actions">
          <WinButton v-if="!t.executed" Content="修改" FontSize="12" @click="editTask(t)" />
          <WinButton v-if="canWrite" Content="删除" FontSize="12" @click="removeTask(t)" />
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinButton from '../wui/WinButton.vue'
import WinProgressBar from '../wui/WinProgressBar.vue'
import { apiDelete, apiGet, apiPost } from '../api'
import { canWrite } from '../auth'
import { POLL_MS } from '../pollIntervals'

interface TaskView {
  id: string
  kind: string
  title: string
  server?: string
  progress: number
  status: string
  detail?: string
  cancel?: boolean
  created_at: number
  finished_at?: number
  cancel_url?: string
  clear_url?: string
}
interface ScheduledView {
  id: string
  name: string
  server_name: string
  type: string
  cron?: string
  pattern?: string
  action: string
  value?: string
  enabled: boolean
  trigger_text: string
  action_text: string
  next_run?: string
  executed?: boolean
}

const active = ref<TaskView[]>([])
const done = ref<TaskView[]>([])
const scheduled = ref<ScheduledView[]>([])
let timer: number | undefined

const STATUS_LABEL: Record<string, string> = {
  queued: '等待中',
  running: '进行中',
  done: '已完成',
  failed: '失败',
  cancelled: '已取消',
  paused: '已暂停',
}

function statusText(t: TaskView): string {
  return STATUS_LABEL[t.status] ?? t.status
}

function statusLine(t: TaskView): string {
  const label = statusText(t)
  let text = t.detail ? label + ' · ' + t.detail : label
  if (t.created_at) text += ' · 开始于 ' + formatTime(t.created_at)
  return text
}

function doneLine(t: TaskView): string {
  let text = statusText(t)
  if (t.detail) text += ' · ' + t.detail
  if (t.finished_at) text += ' · ' + formatTime(t.finished_at)
  return text
}

function formatTime(sec: number): string {
  const d = new Date(sec * 1000)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

// 与 Windows 一致:标题 + (服务器名)。
function activeTitle(t: TaskView): string {
  return t.title + (t.server ? '(' + t.server + ')' : '')
}

// 取消入口:优先用后端在任务视图里给的 cancel_url(Java 安装 / 自更新 / 基岩版下载 /
// 备份 / 恢复 / 模组安装 / SteamCMD 安装都带这个字段,后端不再需要前端维护映射表);
// 老的后端或老 kind 回退到按 ID 映射的接口,保证老 kind 依然能渲染出取消按钮。
function cancelUrl(t: TaskView): string {
  if (t.cancel_url) return t.cancel_url
  switch (t.id) {
    case 'steam-deploy': return '/api/steam/cancel'
    case 'modpack-convert': return '/api/modpack/cancel'
    case 'java-install': return '/api/java/install/cancel'
    default: break
  }
  if (t.kind === 'download') return `/api/downloads/${encodeURIComponent(t.id)}`
  return ''
}

function clearUrl(t: TaskView): string {
  if (t.clear_url) return t.clear_url
  if (t.id === 'steam-deploy' || t.id === 'modpack-convert') return cancelUrl(t)
  if (t.kind === 'download') return `/api/downloads/${encodeURIComponent(t.id)}`
  return ''
}

function isDeleteEndpoint(url: string): boolean {
  return url.startsWith('/api/downloads/')
}

const scheduledList = computed<ScheduledView[]>(() =>
  scheduled.value
    .filter((t) => t.enabled || t.executed)
    .slice()
    .sort((a, b) => (a.server_name || '').localeCompare(b.server_name || '')),
)

function schedSub(t: ScheduledView): string {
  let text = t.trigger_text + '  →  ' + t.action_text
  if (t.executed) {
    text += '  |  执行于 ' + (t.next_run || '')
  } else if (t.next_run) {
    text += '  |  下次执行: ' + t.next_run
  }
  return text
}

async function clearRecord(t: TaskView) {
  const endpoint = clearUrl(t)
  if (!endpoint) return
  try {
    if (isDeleteEndpoint(endpoint)) await apiDelete(endpoint)
    else await apiPost(endpoint)
  } catch {
  }
  await load()
}

async function cancel(t: TaskView) {
  const endpoint = cancelUrl(t)
  if (!endpoint) return
  try {
    if (isDeleteEndpoint(endpoint)) await apiDelete(endpoint)
    else await apiPost(endpoint)
  } catch {
  }
  await load()
}

async function removeTask(t: ScheduledView) {
  try {
    await apiDelete(`/api/scheduler/${encodeURIComponent(t.id)}`)
  } catch {
  }
  await load()
}

function editTask(t: ScheduledView) {
  const url = `${location.origin}${location.pathname}#/server/${encodeURIComponent(t.server_name)}/scheduler`
  window.open(url, '_blank')
}

async function load() {
  try {
    const r = await apiGet<{ active: TaskView[]; done: TaskView[]; scheduled: ScheduledView[] }>('/api/tasks')
    active.value = r.active ?? []
    done.value = r.done ?? []
    scheduled.value = r.scheduled ?? []
  } catch {
  }
}

onMounted(() => {
  load()
  // 与 Windows 一致:1s 刷新一次。
  timer = window.setInterval(load, POLL_MS.taskCenter)
})
onBeforeUnmount(() => {
  if (timer) window.clearInterval(timer)
})
</script>

<style scoped>
.card {
  padding: 10px 14px; border-radius: 8px; margin-bottom: 10px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  display: flex; flex-direction: column; gap: 4px;
}
.done-card { flex-direction: row; align-items: center; gap: 12px; }
.done-title { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.sched-row { display: flex; align-items: center; gap: 12px; }
.sched-info { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.sched-actions { display: flex; gap: 6px; flex-shrink: 0; }
</style>
