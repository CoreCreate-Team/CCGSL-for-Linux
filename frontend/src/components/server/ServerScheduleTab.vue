<template>
  <div class="sw-body">
    <div class="sched-list-col">
      <div class="files-bar">
        <WinButton v-if="canWrite" Content="新建任务" Style="AccentButtonStyle" @click="newTask" />
        <WinButton v-if="canWrite" Content="导入配置" @click="importTasks" />
        <WinButton Content="导出配置" @click="exportTasks" />
        <WinButton Content="刷新" @click="store.loadTasks" />
      </div>
      <div class="file-list task-list">
        <div v-for="t in store.tasks" :key="t.id" class="file-row task-row">
          <div class="task-info">
            <WinTextBlock :Text="t.name" FontSize="13" IsSemiBold />
            <WinTextBlock :Text="taskDesc(t)" FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
            <WinTextBlock v-if="t.extra_data?.executed" Text="已执行" FontSize="11" Foreground="#9D5D00" />
          </div>
          <div v-if="canWrite" class="file-actions">
            <WinToggleSwitch :IsOn="t.enabled" OnContent="启用" OffContent="禁用"
                             @Toggled="(e: { IsOn: boolean }) => toggleTask(t, e.IsOn)" />
            <WinButton Content="编辑" @click="editTask(t)" />
            <WinButton Content="删除" @click="delTask(t.id)" />
          </div>
        </div>
        <WinTextBlock v-if="!store.tasks.length" Text="暂无计划任务" FontSize="12" Opacity="0.6" />
      </div>
    </div>

    <div v-if="canWrite" class="sched-form">
      <WinTextBlock Text="任务编辑器" FontSize="14" IsSemiBold />
      <WinTextBlock Text="任务名称" FontSize="12" Opacity="0.7" Margin="0,8,0,0" />
      <WinTextBox v-model:Text="taskName" PlaceholderText="例如: 每日备份" MinWidth="220" />
      <WinTextBlock Text="触发方式" FontSize="12" Opacity="0.7" Margin="0,8,0,0" />
      <WinComboBox :ItemsSource="triggerItems" :SelectedIndex="taskTypeIndex" MinWidth="200"
                   @update:SelectedIndex="(i: number) => onTriggerChange(i)" />
      <template v-if="taskType === 'cron'">
        <WinTextBlock Text="快速设置(自动生成定时规则)" FontSize="12" Opacity="0.7" Margin="0,8,0,0" />
        <WinComboBox :ItemsSource="cronPresetItems" :SelectedIndex="cronPresetIndex" MinWidth="200"
                     @update:SelectedIndex="(i: number) => (cronPresetIndex = i)" />
        <div v-if="cronShowsTime" class="mem-row" style="margin-top: 6px">
          <WinNumberBox v-model:Value="cronHour" :Header="'时 (0-23)'" :Minimum="0" :Maximum="23"
                        :SmallChange="1" SpinButtonPlacementMode="Compact" MinWidth="96" />
          <WinNumberBox v-model:Value="cronMinute" :Header="'分 (0-59)'" :Minimum="0" :Maximum="59"
                        :SmallChange="1" SpinButtonPlacementMode="Compact" MinWidth="96" />
        </div>
        <WinComboBox v-if="cronShowsDow" Header="星期" :ItemsSource="cronDowItems"
                     :SelectedIndex="cronDowIndex" MinWidth="140"
                     @update:SelectedIndex="(i: number) => (cronDowIndex = i)" />
      </template>
      <template v-else-if="taskType === 'interval'">
        <WinTextBlock Text="间隔执行:每" FontSize="12" Opacity="0.7" Margin="0,8,0,0" />
        <div class="mem-row">
          <WinNumberBox v-model:Value="taskIntervalValue" :Minimum="1" :Maximum="8760" :SmallChange="1"
                        SpinButtonPlacementMode="Compact" MinWidth="100" />
          <WinComboBox :ItemsSource="intervalUnitItems" :SelectedIndex="taskIntervalUnitIndex" MinWidth="100"
                       @update:SelectedIndex="(i: number) => (taskIntervalUnitIndex = i)" />
          <WinTextBlock Text="执行一次" FontSize="12" VerticalAlignment="Center" />
        </div>
        <WinTextBlock :Text="intervalPreview" FontSize="12" Opacity="0.7" TextWrapping="Wrap" Margin="0,4,0,0" />
      </template>
      <template v-else-if="taskType === 'once'">
        <WinTextBlock Text="延时单次:保存后" FontSize="12" Opacity="0.7" Margin="0,8,0,0" />
        <div class="mem-row">
          <WinNumberBox v-model:Value="taskOnceDay" :Minimum="0" :Maximum="365" :SmallChange="1"
                        SpinButtonPlacementMode="Compact" MinWidth="72" />
          <WinTextBlock Text="天" FontSize="12" VerticalAlignment="Center" />
          <WinNumberBox v-model:Value="taskOnceHour" :Minimum="0" :Maximum="23" :SmallChange="1"
                        SpinButtonPlacementMode="Compact" MinWidth="72" />
          <WinTextBlock Text="小时" FontSize="12" VerticalAlignment="Center" />
          <WinNumberBox v-model:Value="taskOnceSec" :Minimum="0" :Maximum="59" :SmallChange="1"
                        SpinButtonPlacementMode="Compact" MinWidth="72" />
          <WinTextBlock Text="秒 后执行一次" FontSize="12" VerticalAlignment="Center" />
        </div>
        <WinTextBlock :Text="oncePreview" FontSize="12" Opacity="0.7" TextWrapping="Wrap" Margin="0,4,0,0" />
      </template>
      <WinTextBox v-if="triggerExprVisible" v-model:Text="triggerExpr" :IsReadOnly="triggerExprReadOnly"
                  Header="匹配规则(正则 / 定时规则)" PlaceholderText="例如: ^Done 或 */5 * * * *"
                  MinWidth="220" />
      <WinTextBlock Text="执行动作" FontSize="12" Opacity="0.7" Margin="0,8,0,0" />
      <WinComboBox :ItemsSource="actionItems" :SelectedIndex="taskActionIndex" MinWidth="200"
                   @update:SelectedIndex="(i: number) => onActionChange(i)" />
      <WinTextBox v-if="taskAction === 'command'" v-model:Text="taskCmd"
                  Header="指令内容 (仅发送指令)" PlaceholderText="例如: say 大家好" MinWidth="220" />
      <WinTextBlock v-if="nextRunText" :Text="nextRunText" FontSize="12" Opacity="0.7"
                    TextWrapping="Wrap" Margin="0,8,0,0" />
      <div class="sched-actions">
        <WinButton Content="保存任务" Style="AccentButtonStyle" @click="saveTask" />
        <WinButton Content="取消编辑" @click="cancelEditTask" />
      </div>
      <WinTextBlock v-if="store.status" :Text="store.status" FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import WinTextBlock from '../../wui/WinTextBlock.vue'
import WinButton from '../../wui/WinButton.vue'
import WinTextBox from '../../wui/WinTextBox.vue'
import WinNumberBox from '../../wui/WinNumberBox.vue'
import WinComboBox from '../../wui/WinComboBox.vue'
import WinToggleSwitch from '../../wui/WinToggleSwitch.vue'
import { apiDelete, apiPost } from '../../api'
import { canWrite } from '../../auth'
import { errText } from '../netGuard'
import { useSwStore, type TaskView } from './swStore'
import { fmtDateTime, formatDuration } from './serverFormat'
import {
  CRON_PRESET_KEYS, actionLabels, cronDowLabels, cronDowValues, cronNextRun, cronPresetLabels,
  intervalUnitFor, intervalUnits, taskActions, triggerLabels, triggerTypes, validateCron,
} from './cron'

const store = useSwStore()

const triggerItems = triggerLabels.map((label) => ({ Content: label }))
const taskType = ref('pattern')
const taskTypeIndex = computed(() => triggerTypes.indexOf(taskType.value))
const actionItems = actionLabels.map((label) => ({ Content: label }))
const taskAction = ref('command')
const taskActionIndex = computed(() => taskActions.indexOf(taskAction.value))
const taskName = ref('')
const taskCron = ref('*/5 * * * *')
const taskPattern = ref('')
const taskCmd = ref('')
const editingTaskId = ref('')

const cronPresetItems = cronPresetLabels.map((label) => ({ Content: label }))
const cronPresetIndex = ref(5)
const cronHour = ref(0)
const cronMinute = ref(0)
const cronDowIndex = ref(0)
const cronDowItems = cronDowLabels.map((label) => ({ Content: label }))
const cronPresetKey = computed(() => CRON_PRESET_KEYS[cronPresetIndex.value] ?? 'custom')
const cronShowsTime = computed(() => cronPresetKey.value === 'daily' || cronPresetKey.value === 'weekly')
const cronShowsDow = computed(() => cronPresetKey.value === 'weekly')
// 单框双语义:pattern 用正则,Cron 用五段表达式(Windows PatternBox)。
const triggerExpr = computed({
  get: () => (taskType.value === 'cron' ? taskCron.value : taskPattern.value),
  set: (v: string) => { if (taskType.value === 'cron') taskCron.value = v; else taskPattern.value = v },
})
const triggerExprVisible = computed(() => taskType.value === 'cron' || taskType.value === 'pattern')
// 「自定义表达式」以外的预设锁定输入框(Windows PatternBox().IsReadOnly)。
const triggerExprReadOnly = computed(() => taskType.value === 'cron' && cronPresetKey.value !== 'custom')

const intervalUnitItems = intervalUnits.map((u) => ({ Content: u.label }))
const taskIntervalValue = ref(5)
const taskIntervalUnitIndex = ref(1)
const intervalSeconds = computed(() => Math.round(taskIntervalValue.value || 0) * (intervalUnits[taskIntervalUnitIndex.value]?.tag ?? 1))
const taskOnceDay = ref(0)
const taskOnceHour = ref(0)
const taskOnceSec = ref(0)
const onceDelaySeconds = computed(() => Math.round(taskOnceDay.value || 0) * 86400
  + Math.round(taskOnceHour.value || 0) * 3600 + Math.round(taskOnceSec.value || 0))

const intervalPreview = computed(() => taskType.value === 'interval'
  ? `即每 ${formatDuration(intervalSeconds.value)} 自动执行一次(首轮一个间隔后)。`
  : '')
const oncePreview = computed(() => taskType.value === 'once'
  ? (onceDelaySeconds.value > 0
    ? `即 ${formatDuration(onceDelaySeconds.value)} 后执行一次,执行后自动标记为已执行。`
    : '请设置大于 0 的延时。')
  : '')

function syncCronExpr() {
  const key = cronPresetKey.value
  let expr = ''
  if (key === 'every_minute') expr = '* * * * *'
  else if (key === 'every_5min') expr = '*/5 * * * *'
  else if (key === 'every_10min') expr = '*/10 * * * *'
  else if (key === 'every_30min') expr = '*/30 * * * *'
  else if (key === 'every_hour') expr = '0 * * * *'
  else if (key === 'daily' || key === 'weekly') {
    const hh = Math.round(cronHour.value || 0)
    const mm = Math.round(cronMinute.value || 0)
    const base = `${mm} ${hh} * *`
    expr = key === 'weekly' ? base + ' ' + (cronDowValues[cronDowIndex.value] ?? '0') : base + ' *'
  }
  if (expr) taskCron.value = expr
}
// 下次执行预览(Windows NextRunText)。
const nextRunText = computed(() => {
  if (taskType.value === 'cron') {
    const expr = taskCron.value.trim()
    const err = validateCron(expr)
    if (err) return '表达式无效: ' + err
    const next = cronNextRun(expr)
    return next ? '下次执行: ' + fmtDateTime(next / 1000) : ''
  }
  if (taskType.value === 'interval') return '间隔执行:保存后每到一个间隔自动执行(首轮一个间隔后)。'
  if (taskType.value === 'once') return '延时单次:保存后开始计时,到时执行一次并标记已执行。'
  return ''
})
// 任务卡片描述:触发方式 → 动作 | 下次执行(Windows RenderTasks)。
function taskDesc(t: TaskView) {
  const trig = t.trigger_text || ''
  const act = t.action === 'command' ? '指令 ' + (t.value || '') : (t.action_text || t.action || '')
  let out = trig + '  →  ' + act
  if (t.next_run) out += '  |  下次执行: ' + fmtDateTime(Number(t.next_run))
  return out
}

function onTriggerChange(i: number) {
  if (i >= 0 && i < triggerTypes.length) taskType.value = triggerTypes[i]
}
function onActionChange(i: number) {
  if (i >= 0 && i < taskActions.length) taskAction.value = taskActions[i]
}
watch([cronPresetIndex, cronHour, cronMinute, cronDowIndex], () => { syncCronExpr() })

function taskPayload() {
  const p: Record<string, unknown> = {
    server_name: store.activeName,
    name: taskName.value.trim(),
    type: taskType.value,
    action: taskAction.value,
    value: taskCmd.value.trim(),
  }
  if (taskType.value === 'cron') p.cron = taskCron.value.trim()
  if (taskType.value === 'pattern') p.pattern = taskPattern.value.trim()
  if (taskType.value === 'interval') {
    p.extra_data = { interval_seconds: intervalSeconds.value, next_due: 0 }
  }
  if (taskType.value === 'once') {
    p.extra_data = { run_at: Math.floor(Date.now() / 1000) + onceDelaySeconds.value }
  }
  return p
}

async function saveTask() {
  store.status = ''
  // 客户端校验(与 Windows Save() 一致)。
  if (taskType.value === 'interval' && intervalSeconds.value <= 0) { store.status = '间隔必须大于 0'; return }
  if (taskType.value === 'once' && onceDelaySeconds.value <= 0) { store.status = '延时必须大于 0 秒'; return }
  if (taskType.value === 'cron') {
    const err = validateCron(taskCron.value.trim())
    if (err) { store.status = '表达式无效: ' + err; return }
  }
  if (taskType.value === 'pattern') {
    const pat = taskPattern.value.trim()
    if (!pat) { store.status = '输出匹配需要填写正则'; return }
    try { new RegExp(pat) } catch (e) { store.status = '正则无效: ' + String(e); return }
  }
  try {
    const payload = taskPayload()
    if (editingTaskId.value) {
      await apiPost(`/api/scheduler/${encodeURIComponent(editingTaskId.value)}`, payload)
    } else {
      await apiPost('/api/scheduler', payload)
    }
    store.status = '已保存'
    editingTaskId.value = ''
    await store.loadTasks()
  } catch (e) { store.status = errText(e) }
}

// 新建任务:清空表单为「Cron 定时 + 发送指令」的空白任务(Windows NewTaskButton_Click)。
function newTask() {
  editingTaskId.value = ''
  taskName.value = ''
  taskCmd.value = ''
  taskPattern.value = ''
  taskCron.value = ''
  taskType.value = 'cron'
  taskAction.value = 'command'
  cronPresetIndex.value = 5 
  taskIntervalValue.value = 5
  taskIntervalUnitIndex.value = 1
  taskOnceDay.value = 0
  taskOnceHour.value = 0
  taskOnceSec.value = 0
  store.status = ''
  syncCronExpr()
}

function editTask(t: TaskView) {
  editingTaskId.value = t.id
  taskName.value = t.name || ''
  taskType.value = triggerTypes.includes(t.type) ? t.type : 'cron'
  taskAction.value = taskActions.includes(t.action) ? t.action : 'command'
  taskCmd.value = t.value || ''
  taskPattern.value = t.pattern || ''
  const extra = t.extra_data ?? {}
  if (taskType.value === 'cron') {
    taskCron.value = t.cron || ''
    cronPresetIndex.value = taskCron.value ? 7 : 5
    if (cronPresetIndex.value === 5) syncCronExpr()
  } else if (taskType.value === 'interval') {
    const seconds = Math.round(extra.interval_seconds ?? t.interval_seconds ?? 0)
    const unit = intervalUnitFor(seconds)
    taskIntervalValue.value = seconds > 0 ? Math.round(seconds / unit) : 5
    const idx = intervalUnits.findIndex((u) => u.tag === unit)
    taskIntervalUnitIndex.value = idx < 0 ? 0 : idx
  } else if (taskType.value === 'once') {
    const remain = Math.max(0, Math.round(extra.run_at ?? t.run_at ?? 0) - Math.floor(Date.now() / 1000))
    taskOnceDay.value = Math.floor(remain / 86400)
    taskOnceHour.value = Math.floor((remain % 86400) / 3600)
    taskOnceSec.value = remain % 60
  }
  store.status = ''
}

// 取消编辑:仅退出编辑态并清空状态文案(与 Windows CancelEditButton_Click 一致)。
function cancelEditTask() {
  editingTaskId.value = ''
  store.status = ''
}

async function delTask(id: string) {
  try { await apiDelete(`/api/scheduler/${encodeURIComponent(id)}`); await store.loadTasks() } catch (e) { store.status = errText(e) }
}

async function toggleTask(t: TaskView, on: boolean) {
  try {
    await apiPost(`/api/scheduler/${encodeURIComponent(t.id)}/enabled`, { enabled: on })
    await store.loadTasks()
  } catch (e) { store.status = errText(e) }
}

// 导出/导入计划任务(导出全部字段,文件名与 Windows 一致)。
function exportTasks() {
  const data = JSON.stringify(store.tasks.map((t) => ({
    id: t.id,
    name: t.name,
    server_name: t.server_name || store.activeName,
    type: t.type,
    cron: t.cron,
    pattern: t.pattern,
    action: t.action,
    value: t.value,
    enabled: t.enabled,
    last_run: t.last_run ?? 0,
    extra_data: {
      ...(t.extra_data ?? {}),
      ...(t.type === 'once' && !(t.extra_data?.run_at) && t.run_at ? { run_at: t.run_at } : {}),
    },
  })), null, 4)
  const blob = new Blob([data], { type: 'application/json' })
  const a = document.createElement('a')
  a.href = URL.createObjectURL(blob)
  a.download = 'scheduler_config.json'
  a.click()
  URL.revokeObjectURL(a.href)
  store.status = '已导出配置'
}

function importTasks() {
  const input = document.createElement('input')
  input.type = 'file'
  input.accept = '.json'
  input.onchange = async () => {
    const f = input.files?.[0]
    if (!f) return
    try {
      const list = JSON.parse(await f.text())
      const r = await apiPost<{ imported: number }>('/api/scheduler/import', {
        server_name: store.activeName, replace: false, tasks: Array.isArray(list) ? list : list.tasks,
      })
      store.status = `已导入 ${r.imported} 条任务`
      await store.loadTasks()
    } catch (e) { store.status = errText(e) }
  }
  input.click()
}
</script>

<style scoped>
.sw-body { flex: 1; min-height: 0; overflow: auto; display: flex; gap: 16px; }
.files-bar { display: flex; align-items: center; gap: 12px; margin-bottom: 8px; flex-wrap: wrap; }
.file-list { display: flex; flex-direction: column; gap: 4px; max-width: 860px; }
.file-row {
  display: flex; align-items: center; gap: 12px; padding: 6px 12px; border-radius: 8px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.file-actions { margin-left: auto; display: flex; gap: 8px; }
.sched-list-col { flex: 1; min-width: 0; display: flex; flex-direction: column; }
.task-list { flex: 1; min-height: 120px; max-width: none; overflow: auto; }
.task-row { align-items: flex-start; }
.task-info { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.sched-form {
  display: flex; flex-direction: column; gap: 6px; width: 380px; flex: 0 0 auto;
  max-height: 100%; overflow: auto; padding: 16px; border-radius: 8px;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--fill-color-card-background-default, #fcfcfc);
}
.sched-actions { display: flex; gap: 8px; margin-top: 10px; flex-wrap: wrap; }
.mem-row { display: flex; gap: 8px; align-items: flex-start; flex-wrap: wrap; }
</style>
