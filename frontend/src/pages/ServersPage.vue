<template>
  <div class="page">
    <div class="toolbar">
      <WinTextBlock Text="服务器管理" FontSize="28" IsSemiBold />
      <WinButton class="accent" @click="goConfigure">新建服务器</WinButton>
      <WinButton @click="reload">刷新</WinButton>
      <WinTextBlock v-if="error" :Text="error" Foreground="#C42B1C" TextWrapping="Wrap" data-servers-error="1" />
      <WinTextBlock v-else-if="actionStatus" :Text="actionStatus" Foreground="#0F7B0F" TextWrapping="Wrap" />
      <!-- P1 兜底:同源连接被长连接占满时 fetch 会一直排队(不报错、不返回),
           以前这里就是"永久 4 张骨架卡、没有任何提示"。现在有请求死线 +
           可读错误 + 重试按钮,任何情况下用户都有下一步可点。 -->
      <WinButton v-if="loadFailed" class="accent" data-servers-retry="1" @click="reload">重试</WinButton>
    </div>

    <div v-if="loadFailed" class="load-fail" data-servers-failbar="1">
      <WinTextBlock Text="服务器列表暂时没加载出来(这不是「没有服务器」):如果同时开着多个页面,关掉多余的标签页后点「重试」。" FontSize="12" TextWrapping="Wrap" />
    </div>

    <div class="grid">
      <template v-if="loading && !servers.length && !loadFailed">
        <div v-for="i in 4" :key="'sk' + i" class="card skeleton">
          <div class="sk-line" style="width: 60%"></div>
          <div class="sk-line" style="width: 40%"></div>
          <div class="sk-line" style="width: 50%"></div>
        </div>
      </template>

      <div v-if="convertActive" class="card convert-card" @click="openConvert">
        <div class="card-head">
          <span class="convert-icon">&#xE895;</span>
          <WinTextBlock class="card-name" :Text="convertTitle" FontSize="16" IsSemiBold />
          <span class="badge badge-task">转换中</span>
        </div>
        <WinTextBlock class="card-line" :Text="convertStatusText" FontSize="12" Opacity="0.7" />
        <WinProgressBar class="convert-bar" :IsIndeterminate="true" MinHeight="4" />
        <WinTextBlock class="card-line" Text="正在后台转换,完成后自动加入管理列表;点击卡片查看实时进度。"
                      FontSize="11" Opacity="0.6" />
      </div>

      <div v-for="s in servers" :key="s.name" class="card" @click="openWindow(s.name)">
        <div class="card-head">
          <img v-if="coreIconOf(s)" class="card-img" :src="coreIconOf(s)" :alt="s.name" @error="onIconError(s)" />
          <span v-else class="card-icon-letter">{{ initialOf(s.name) }}</span>
          <WinTextBlock class="card-name" :Text="s.name" FontSize="16" IsSemiBold />
          <span v-if="typeBadge(s)" class="badge" :class="typeBadgeClass(s)">{{ typeBadge(s) }}</span>
          <span class="badge" :class="statusClass(s)">{{ statusText(s) }}</span>
          <!-- 崩溃后自动重启:退避等待期间后端状态是 failed(Running=false),
               只靠「启动失败」徽标会让用户以为服务器彻底挂了。 -->
          <span v-if="restartBadge(s.name)" class="badge badge-restart"
                :title="restartTitle(s.name)">{{ restartBadge(s.name) }}</span>
          <span v-if="taskBadge(s.name)" class="badge badge-task badge-clickable" title="点击查看实时状态"
                aria-label="点击查看实时状态" @click.stop="openTaskStatus(s.name)">{{ taskBadge(s.name) }}</span>
          <span v-if="needsCore(s)" class="badge badge-nocore" :title="NO_CORE_HINT">缺少核心</span>
        </div>
        <WinTextBlock class="card-line" :Text="coreLine(s)" FontSize="12" Opacity="0.7" />
        <WinTextBlock class="card-line" :Text="memLine(s)" FontSize="12" Opacity="0.7" />
        <!-- 启动失败原因:后端返回的原文,红色常驻显示(直到下次启动成功) -->
        <WinTextBlock v-if="runError(s)" class="card-line" :Text="runError(s)" FontSize="12"
                      Foreground="#C42B1C" TextWrapping="Wrap" />
        <div class="card-actions">
          <button v-if="canWrite" class="act" :class="{ 'act-busy': isBusy(s.name) }"
                  :disabled="isBusy(s.name)"
                  :title="s.running ? '停止' : '启动'" :aria-label="s.running ? '停止' : '启动'"
                  @click.stop="s.running ? stop(s.name) : start(s.name)">
            {{ isBusy(s.name) ? '\uE895' : (s.running ? '\uE71A' : '\uE768') }}
          </button>
          <button v-if="canWrite && s.running" class="act act-danger" title="强制关闭服务器" aria-label="强制关闭服务器"
                  @click.stop="askKill(s.name)">&#xE711;</button>
          <button class="act" title="编辑" aria-label="编辑" @click.stop="openWindow(s.name)">&#xE70F;</button>
          <button class="act" title="编辑配置" aria-label="编辑配置" @click.stop="openWindow(s.name, 'files')">&#xE713;</button>
          <button v-if="canWrite" class="act" title="备份" aria-label="备份" @click.stop="backup(s.name)">&#xE8C8;</button>
          <button v-if="canWrite && serverKind(s) !== 'steam'" class="act" title="备份存档" aria-label="备份存档"
                  @click.stop="backupSaves(s.name)">&#xE74E;</button>
          <button class="act" title="文件夹" aria-label="文件夹" @click.stop="showDir(s.name)">&#xE8B7;</button>
          <button v-if="canWrite" class="act" title="删除" aria-label="删除" @click.stop="askDelete(s.name)">&#xE74D;</button>
        </div>
      </div>

      <WinTextBlock v-if="!servers.length && !loading" class="empty"
                    Text="还没有服务器,点击右上角「新建服务器」开始吧!" Opacity="0.6" />
    </div>

    <!-- 删除第 1 步:不可逆提示(Windows ConfirmDelete step 1) -->
    <WinContentDialog
      v-if="canWrite && deleteStep === 1"
      :IsOpen="deleteStep === 1"
      Title="删除服务器"
      PrimaryButtonText="继续"
      CloseButtonText="取消"
      DefaultButton="Primary"
      @PrimaryButtonClick="deleteStep = 2"
      @CloseButtonClick="resetDelete"
      @Closed="onDeleteStep1Closed">
      <WinTextBlock :Text="'确定要删除服务器「' + deleteTarget + '」吗?\n此操作是不可逆的!'"
                    FontSize="13" TextWrapping="Wrap" />
    </WinContentDialog>

    <!-- 删除第 2 步:输入服务器名确认(名称完全一致才能删除) -->
    <WinContentDialog
      v-if="canWrite && deleteStep === 2"
      :IsOpen="deleteStep === 2"
      Title="确认删除"
      PrimaryButtonText="删除"
      CloseButtonText="取消"
      DefaultButton="Primary"
      :IsPrimaryButtonEnabled="deleteMatch"
      @PrimaryButtonClick="confirmDelete"
      @CloseButtonClick="resetDelete"
      @Closed="resetDelete">
      <div class="dlg">
        <WinTextBlock :Text="'即将删除服务器「' + deleteTarget + '」及其全部文件,此操作不可撤销。请输入服务器名称以继续:'"
                      FontSize="13" TextWrapping="Wrap" />
        <WinTextBox v-model:Text="deleteInput" PlaceholderText="请输入服务器名称" MinWidth="300" />
      </div>
    </WinContentDialog>

    <!-- 强制终止确认:默认按钮为取消(danger 保护) -->
    <WinContentDialog
      v-if="canWrite && killTarget"
      :IsOpen="!!killTarget"
      Title="强制关闭服务器"
      PrimaryButtonText="强制关闭"
      CloseButtonText="取消"
      DefaultButton="Close"
      @PrimaryButtonClick="confirmKill"
      @CloseButtonClick="killTarget = ''"
      @Closed="killTarget = ''">
      <WinTextBlock
        :Text="'确定要强制关闭「' + killTarget + '」吗?\n\n强制关闭会立刻结束服务器,不等待保存,未保存的数据可能丢失。建议优先使用「关闭服务器」正常关闭。'"
        FontSize="13" TextWrapping="Wrap" />
    </WinContentDialog>

    <!-- 启停失败:直接展示后端返回的原因(核心缺失 / Java 不可用 / 已在运行 …) -->
    <WinContentDialog
      v-if="actionDialog"
      :IsOpen="!!actionDialog"
      :Title="actionDialog.title"
      CloseButtonText="知道了"
      @CloseButtonClick="actionDialog = null"
      @Closed="actionDialog = null">
      <WinTextBlock :Text="actionDialog.message" FontSize="13" Foreground="#C42B1C" TextWrapping="Wrap" />
    </WinContentDialog>

    <!-- 服务器目录(Web 版展示绝对路径并支持复制) -->
    <WinContentDialog
      v-if="dirInfo"
      :IsOpen="!!dirInfo"
      Title="服务器目录"
      PrimaryButtonText="复制路径"
      CloseButtonText="关闭"
      @PrimaryButtonClick="copyDirPath"
      @CloseButtonClick="dirInfo = ''"
      @Closed="dirInfo = ''">
      <div class="dlg">
        <WinTextBlock :Text="dirInfo" FontSize="13" TextWrapping="Wrap" IsTextSelectionEnabled />
        <WinTextBlock Text="Web 版无法直接打开系统文件管理器,可用该路径在终端中访问。" FontSize="11" Opacity="0.7" Margin="0,8,0,0" />
      </div>
    </WinContentDialog>

    <!-- 部署实时状态:部署中点击卡片徽标打开 -->
    <WinContentDialog
      v-if="deployOpen"
      :IsOpen="deployOpen"
      :Title="'部署中 - ' + deployName"
      CloseButtonText="知道了"
      @CloseButtonClick="deployOpen = false"
      @Closed="deployOpen = false">
      <div class="progress">
        <WinProgressBar :IsIndeterminate="true" MinHeight="4" />
        <WinTextBlock :Text="deployStatusText" FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
        <div class="log"><pre>{{ deployLog }}</pre></div>
      </div>
    </WinContentDialog>

    <!-- 整合包转换实时进度:点击转换卡片打开,500ms 刷新日志 -->
    <WinContentDialog
      v-if="convertOpen"
      :IsOpen="convertOpen"
      Title="整合包转服务端 - 转换中"
      CloseButtonText="后台运行"
      @CloseButtonClick="convertOpen = false"
      @Closed="convertOpen = false">
      <div class="progress">
        <WinProgressBar :IsIndeterminate="true" MinHeight="4" />
        <WinTextBlock :Text="convertStatusText" FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
        <div class="log"><pre>{{ convertLog }}</pre></div>
      </div>
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinButton from '../wui/WinButton.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import WinProgressBar from '../wui/WinProgressBar.vue'
import { withDeadline, errText, withRetryHint } from '../components/netGuard'
import { apiGet, apiPost, apiDelete, type Core, type ServerRecord } from '../api'
import { canWrite } from '../auth'
import { taskBadgeAction, backupStartMessage } from './serversPageTasks'
import { copyTextToClipboard } from '../copyText'
import { POLL_MS } from '../pollIntervals'
import { requestNav } from '../windowEvents'

// 服务器记录的最小增量:老记录/后端可能不返回这些字段,统一按可选处理。
// runtime_state 由后端给出:stopped / starting / running / failed。
type ServerItem = ServerRecord & {
  min_memory?: number
  max_memory?: number
  memory_unit?: string
  runtime_state?: string
  runtime_reason?: string
  runtime_pid?: number
}

const servers = ref<ServerItem[]>([])
const error = ref('')
const loading = ref(true)
// loadFailed:列表加载失败(含超时)。为真时不再显示骨架屏,而是给错误 + 重试(P1)。
const loadFailed = ref(false)
const actionStatus = ref('')
const busyOps = ref<Set<string>>(new Set())
// 启停失败对话框(展示后端返回的明确原因)。
const actionDialog = ref<{ title: string; message: string } | null>(null)

function isBusy(name: string): boolean {
  return busyOps.value.has(name)
}
function setBusy(name: string, on: boolean) {
  const next = new Set(busyOps.value)
  if (on) next.add(name)
  else next.delete(name)
  busyOps.value = next
}

// 运行阶段:后端 runtime_state 优先,缺失时按 running 兜底(老数据/旧后端兼容)。
function runState(s: ServerItem): string {
  const st = String(s.runtime_state || '').toLowerCase()
  if (st) return st
  return s.running ? 'running' : 'stopped'
}
function statusText(s: ServerItem): string {
  switch (runState(s)) {
    case 'starting': return '启动中'
    case 'running': return '运行中'
    case 'failed': return '启动失败'
    default: return '已停止'
  }
}
function statusClass(s: ServerItem): string {
  switch (runState(s)) {
    case 'starting': return 'badge-starting'
    case 'running': return 'badge-run'
    case 'failed': return 'badge-fail'
    default: return 'badge-stop'
  }
}
// 启动失败原因只在失败状态下显示(后端在下次启动时清空)。
const localReasons = ref<Record<string, string>>({})
function runError(s: ServerItem): string {
  if (runState(s) === 'failed') return String(s.runtime_reason || '')
  return String(localReasons.value[s.name] || '')
}
function setLocalReason(name: string, msg: string) {
  const next = { ...localReasons.value }
  if (msg) next[name] = msg
  else delete next[name]
  localReasons.value = next
}

// ---- 崩溃后自动重启的可见状态(restart_pending / auto_restart_count) ----
// 这两个字段只在 /api/servers/{name}/runtime 上(RuntimeStatus,omitempty),
// /api/servers 列表里没有,所以只对「启动失败」的服务器补一次运行时查询 ——
// 退避等待期间状态就是 failed,正是需要提示「它马上会自己起来」的时刻。
const restartInfo = ref<Record<string, { count: number }>>({})
function restartBadge(name: string): string {
  const r = restartInfo.value[name]
  if (!r) return ''
  return r.count > 0 ? `正在自动重启(第 ${r.count} 次)` : '正在自动重启'
}
function restartTitle(name: string): string {
  const r = restartInfo.value[name]
  const cnt = r ? r.count : 0
  return cnt > 0
    ? `崩溃后自动重启已连续重启 ${cnt} 次,正在等待下一次重启(可在服务器窗口控制台看到倒计时)`
    : '崩溃后自动重启正在等待自动重启'
}
async function refreshRestartInfo() {
  const next: Record<string, { count: number }> = {}
  const targets = servers.value.filter((s) => runState(s) === 'failed')
  await Promise.all(targets.map(async (s) => {
    try {
      const st = await apiGet<{ restart_pending?: boolean; auto_restart_count?: number }>(
        `/api/servers/${encodeURIComponent(s.name)}/runtime`)
      if (st?.restart_pending) next[s.name] = { count: Number(st.auto_restart_count || 0) }
    } catch {
    }
  }))
  restartInfo.value = next
}

interface ActiveTask { kind: string; server_name?: string; status?: string; detail?: string; progress?: number }
const activeTasks = ref<ActiveTask[]>([])

function taskBadge(name: string): string {
  const t = activeTasks.value.find((x) => x.server_name === name)
  if (!t) return ''
  if (t.kind === 'deploy') return '部署中'
  if (t.kind === 'convert') return '转换中'
  return '安装中'
}

function taskOf(name: string, kind?: string): ActiveTask | undefined {
  return activeTasks.value.find((x) => x.server_name === name && (!kind || x.kind === kind))
}

const settingsRoot = ref<Record<string, Record<string, unknown>>>({})
const settingsUnit = computed(() => {
  const g = settingsRoot.value?.Memory as Record<string, unknown> | undefined
  return String(g?.memory_unit ?? settingsRoot.value?.memory_unit ?? '').toUpperCase()
})
function unitOf(s: ServerItem): string {
  const u = String(s.memory_unit ?? settingsUnit.value).toUpperCase()
  return u === 'G' ? 'G' : 'M'
}

const cores = ref<Core[]>([])
const iconFailed = ref<Set<string>>(new Set())

const CORE_TYPE_RULES: [RegExp, string][] = [
  [/paper/i, 'paper'],
  [/purpur/i, 'purpur'],
  [/spigot/i, 'spigot'],
  [/bukkit/i, 'bukkit'],
  [/vanilla|^minecraft|mojang/i, 'vanilla'],
  [/fabric/i, 'fabric'],
  [/forge/i, 'forge'],
  [/neoforge/i, 'neoforge'],
  [/quilt/i, 'quilt'],
  [/velocity/i, 'velocity'],
  [/bungee/i, 'bungeecord'],
  [/waterfall/i, 'waterfall'],
  [/bedrock/i, 'bedrock'],
  [/steam/i, 'steam'],
  [/external/i, 'external'],
]

// 识别失败返回空字符串(此时不显示类型徽标,与 Windows 一致)。
function detectCoreTypeByName(fileName: string): string {
  const f = (fileName || '').trim().toLowerCase()
  if (!f) return ''
  for (const [re, type] of CORE_TYPE_RULES) {
    if (re.test(f)) return type
  }
  return ''
}

// server_type 为空时按核心文件名兜底识别。
function serverKind(s: ServerItem): string {
  const t = (s.server_type || '').trim().toLowerCase()
  if (t) return t
  return detectCoreTypeByName(s.core_file_name || '') || detectCoreTypeByName(s.name || '')
}

function findCore(s: ServerItem): Core | undefined {
  const key = serverKind(s)
  const file = (s.core_file_name || '').toLowerCase()
  return cores.value.find((c) => key !== '' && c.type.toLowerCase() === key)
    ?? cores.value.find((c) => (c.name || '').toLowerCase() === key)
    ?? cores.value.find((c) => file !== '' && file.startsWith(c.type.toLowerCase()))
}

// Java 服务器显示核心自带图标;Steam/基岩版/未识别核心用首字母方块兜底。
function coreIconOf(s: ServerItem): string {
  const kind = serverKind(s)
  if (kind === 'steam' || kind === 'bedrock' || !kind) return ''
  const icon = findCore(s)?.icon || ''
  if (!icon || iconFailed.value.has(icon)) return ''
  return icon
}
function onIconError(s: ServerItem) {
  const icon = findCore(s)?.icon
  if (icon) {
    const next = new Set(iconFailed.value)
    next.add(icon)
    iconFailed.value = next
  }
}
function initialOf(name: string): string {
  return ((name || '?').trim()[0] ?? '?').toUpperCase()
}

function typeBadge(s: ServerItem): string {
  const kind = serverKind(s)
  if (!kind) return ''
  if (kind === 'steam') return 'Steam'
  if (kind === 'bedrock') return '基岩版'
  return kind
}
function typeBadgeClass(s: ServerItem): string {
  return serverKind(s) === 'bedrock' ? 'badge-bedrock' : 'badge-type'
}
function coreLine(s: ServerItem) {
  if (serverKind(s) === 'bedrock') {
    return s.mc_version ? 'Bedrock ' + s.mc_version : 'Bedrock Dedicated Server'
  }
  return s.core_file_name || '未选择核心'
}

// 缺少核心提示的文案(与后端 manager.preflight 的启动期报错同义,便于用户对上号)。
const NO_CORE_HINT = '该服务器还没有核心文件:到「核心下载」安装核心,或在「服务器设置 → 核心文件」里填写服务器目录内的核心 jar 文件名。'
  + '(先把服务器建好、稍后再装核心是正常的,不装完不能启动。)'

function needsCore(s: ServerItem): boolean {
  const t = (s.server_type || '').trim().toLowerCase()
  if (t === 'bedrock' || t === 'steam' || t === 'external') return false
  return !(s.core_file_name || '').trim()
}
function memLine(s: ServerItem) {
  const min = s.min_memory || 0
  const max = s.max_memory || 0
  if (min <= 0 && max <= 0) return '内存: 由服务端自动管理'
  const u = unitOf(s)
  return `内存: ${min}${u} - ${max}${u}`
}

interface ConvertState { server_name?: string; status?: string; info?: { name?: string }; log_tail?: string; error?: string }
const convert = ref<ConvertState>({})
const convertActive = computed(() => {
  const st = (convert.value.status || '').toLowerCase()
  return st !== '' && st !== 'idle' && st !== 'done' && st !== 'failed'
})
const convertTitle = computed(() => {
  const name = convert.value.server_name || convert.value.info?.name || ''
  return '整合包转服务端' + (name ? ' → ' + name : '')
})
const convertStatusText = computed(() => convert.value.error || convert.value.status || '等待中')
const convertLog = computed(() => convert.value.log_tail || '(暂无日志)')

const deleteTarget = ref('')
const deleteInput = ref('')
const deleteStep = ref(0)          
const killTarget = ref('')
const dirInfo = ref('')
const deployOpen = ref(false)
const deployName = ref('')
const deployLog = ref('')
const convertOpen = ref(false)
const deleteMatch = computed(() => deleteTarget.value !== '' && deleteInput.value === deleteTarget.value)

const deployStatusText = computed(() => {
  const t = taskOf(deployName.value, 'deploy')
  if (!t) return '状态: idle'
  const parts = ['状态: ' + (t.status || 'running')]
  if (typeof t.progress === 'number' && t.progress >= 0) parts.push(t.progress.toFixed(1) + '%')
  if (t.detail) parts.push(t.detail)
  return parts.join(' · ')
})

function openWindow(name: string, tab?: string) {
  const url = location.pathname + '#/server/' + encodeURIComponent(name) + (tab ? '/' + tab : '')
  window.open(url, '_blank')
}
function goConfigure() {
  requestNav('configure')
}

async function openTaskStatus(name: string) {
  if (taskBadgeAction(taskOf(name)?.kind) === 'tasks') { requestNav('tasks'); return }
  deployName.value = name
  deployLog.value = '(加载中…)'
  deployOpen.value = true
  await refreshDeployLog()
}

async function refreshDeployLog() {
  try {
    const r = await apiGet<{ deploy?: { server_name?: string; status?: string; log_tail?: string } }>('/api/steam/status')
    const dep = r.deploy
    if (dep && (!dep.server_name || dep.server_name === deployName.value)) {
      deployLog.value = dep.log_tail || '(暂无日志)'
    }
  } catch {
    // 忽略
  }
}

function openConvert() {
  convertOpen.value = true
}

async function reload() {
  error.value = ''
  try {
    // withDeadline:浏览器同源连接额度被占满时 fetch 会无限排队(P1),这里兜底成
    // 可读错误,绝不让页面停在骨架屏上没有任何提示。
    const r = await withDeadline(apiGet<{ servers: ServerRecord[] }>('/api/servers'), '服务器列表加载')
    servers.value = r.servers ?? []
    loadFailed.value = false
  } catch (e) {
    error.value = withRetryHint(errText(e))
    loadFailed.value = true
  } finally {
    loading.value = false
  }
  void reloadTasks()
  void refreshRestartInfo()
}

async function reloadTasks() {
  try {
    const r = await apiGet<{ active: ActiveTask[] }>('/api/tasks')
    activeTasks.value = r.active ?? []
  } catch {
  }
}

async function reloadConvert() {
  try {
    const r = await apiGet<{ convert?: ConvertState }>('/api/modpack/status')
    convert.value = r.convert ?? {}
  } catch {
  }
  if (deployOpen.value) void refreshDeployLog()
}

async function loadSettings() {
  try {
    settingsRoot.value = await apiGet<Record<string, Record<string, unknown>>>('/api/settings') ?? {}
  } catch {
  }
}

async function loadCores() {
  try {
    const r = await apiGet<{ cores: Core[] }>('/api/cores')
    cores.value = r.cores ?? []
  } catch {
  }
}

async function start(name: string) {
  if (isBusy(name)) return
  error.value = ''
  actionStatus.value = `正在启动「${name}」…`
  setBusy(name, true)
  try {
    await apiPost(`/api/servers/${encodeURIComponent(name)}/start`)
    setLocalReason(name, '')
    await reload()
    actionStatus.value = `已发送启动命令,正在等待「${name}」就绪…`
    await waitRuntime(name, 'running')
  } catch (e) {
    const msg = errText(e)
    error.value = msg
    actionStatus.value = ''
    setLocalReason(name, msg)
    actionDialog.value = { title: '启动服务器失败', message: msg }
    await reload()
  } finally {
    setBusy(name, false)
    await reload()
  }
}

async function stop(name: string) {
  if (isBusy(name)) return
  error.value = ''
  actionStatus.value = `正在关闭「${name}」…`
  setBusy(name, true)
  let failed = false
  const req = apiPost(`/api/servers/${encodeURIComponent(name)}/stop`).then(
    () => true,
    (e: unknown) => {
      failed = true
      const msg = errText(e)
      error.value = msg
      actionStatus.value = ''
      setLocalReason(name, msg)
      actionDialog.value = { title: '关闭服务器失败', message: msg }
      return false
    },
  )
  await waitRuntime(name, 'stopped', 90, 1000, () => failed)
  setBusy(name, false)
  await req
  await reload()
}

// 轮询运行状态:启动时等到 running / failed(启动失败即弹框),停止时等到 stopped。
async function waitRuntime(
  name: string, want: 'running' | 'stopped', tries = 8, delay = 600, aborted?: () => boolean,
) {
  for (let i = 0; i < tries; i++) {
    await new Promise((r) => setTimeout(r, delay))
    if (aborted?.()) return
    try {
      const st = await apiGet<{ state?: string; reason?: string; running?: boolean }>(
        `/api/servers/${encodeURIComponent(name)}/runtime`)
      const state = String(st.state || '')
      const item = servers.value.find((s) => s.name === name)
      if (item) {
        item.runtime_state = state
        item.runtime_reason = String(st.reason || '')
        item.running = !!st.running
      }
      if (state === want) {
        if (want === 'running') {
          actionStatus.value = `「${name}」已启动`
          setLocalReason(name, '')
        } else {
          actionStatus.value = `「${name}」已停止`
        }
        return
      }
      if (state === 'failed') {
        const msg = String(st.reason || '服务器启动后立即退出')
        error.value = msg
        actionStatus.value = ''
        setLocalReason(name, msg)
        actionDialog.value = { title: '启动失败', message: msg }
        return
      }
    } catch {
    }
  }
}

async function backup(name: string) {
  error.value = ''
  try {
    const r = await apiPost<{ backup: string }>(`/api/servers/${encodeURIComponent(name)}/backup`, {})
    actionStatus.value = backupStartMessage('all', r.backup)
  } catch (e) { error.value = errText(e) }
}
async function backupSaves(name: string) {
  error.value = ''
  try {
    const r = await apiPost<{ backup: string }>(`/api/servers/${encodeURIComponent(name)}/backup`, { saves: true })
    actionStatus.value = backupStartMessage('saves', r.backup)
  } catch (e) { error.value = errText(e) }
}

async function showDir(name: string) {
  try {
    const r = await apiGet<{ dir: string }>(`/api/servers/${encodeURIComponent(name)}/dir`)
    dirInfo.value = r.dir
  } catch (e) {
    error.value = errText(e)
  }
}
async function copyDirPath() {
  const r = await copyTextToClipboard(dirInfo.value, { label: '服务器目录路径' })
  actionStatus.value = r.ok ? '路径已复制' : r.message
  dirInfo.value = ''
}

function askDelete(name: string) {
  deleteTarget.value = name
  deleteInput.value = ''
  deleteStep.value = 1
}
function resetDelete() {
  deleteStep.value = 0
  deleteTarget.value = ''
  deleteInput.value = ''
}
// 第 1 步对话框关闭时会触发 Closed;若已进入第 2 步则不能清空状态,
// 否则第二步对话框会被立刻关掉(点「继续」后看不到输入框)。
function onDeleteStep1Closed() {
  if (deleteStep.value !== 2) resetDelete()
}
async function confirmDelete() {
  const name = deleteTarget.value
  if (!name || !deleteMatch.value) return
  resetDelete()
  error.value = ''
  try { await apiDelete(`/api/servers/${encodeURIComponent(name)}`); await reload() } catch (e) { error.value = errText(e) }
}

function askKill(name: string) {
  killTarget.value = name
}
async function confirmKill() {
  const name = killTarget.value
  killTarget.value = ''
  if (!name) return
  error.value = ''
  setBusy(name, true)
  try {
    await apiPost(`/api/servers/${encodeURIComponent(name)}/kill`)
    actionStatus.value = `已强制关闭「${name}」`
  } catch (e) {
    const msg = errText(e)
    error.value = msg
    actionStatus.value = ''
    actionDialog.value = { title: '强制关闭失败', message: msg }
  } finally {
    setBusy(name, false)
    await reload()
  }
}

let timer: number | undefined
let convertTimer: number | undefined
onMounted(() => {
  void loadSettings()
  void loadCores()
  void reloadConvert()
  void reload()
  // 运行状态与任务徽标 3 秒轮询(对齐 Windows 的状态变更刷新)。
  timer = window.setInterval(() => { void reload() }, POLL_MS.serverList)
  // 转换任务卡片实时进度:500ms(与 Windows m_convertTimer 一致)。
  convertTimer = window.setInterval(() => { void reloadConvert() }, POLL_MS.progress)
})
onBeforeUnmount(() => {
  if (timer !== undefined) window.clearInterval(timer)
  if (convertTimer !== undefined) window.clearInterval(convertTimer)
})
</script>

<style scoped>
.load-fail {
  display: flex; align-items: center; gap: 8px;
  margin-bottom: 12px; padding: 10px 12px;
  border: 1px solid #E9C7C2; border-radius: 6px; background: #FDF3F2; color: #C42B1C;
}
.toolbar { display: flex; align-items: center; gap: 12px; margin-bottom: 16px; flex-wrap: wrap; }
/* 强调底上的文字:同 .ver-sel,深色下强调色是浅色,文字色必须跟着换。 */
.toolbar .accent { background: var(--fill-color-accent-default, #005fb8); color: var(--accent-text, #fff); }
.grid { display: flex; flex-wrap: wrap; gap: 16px; align-items: flex-start; }
.card {
  width: 430px; min-height: 166px; padding: 14px; border-radius: 8px; cursor: pointer;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  display: flex; flex-direction: column; gap: 8px;
  transition: transform 0.15s ease, box-shadow 0.15s ease;
}
.card:hover { transform: translateY(-2px); box-shadow: 0 6px 16px rgba(0, 0, 0, 0.10); }
.card.skeleton { cursor: default; justify-content: center; }
.sk-line { height: 12px; border-radius: 6px; background: var(--fill-color-subtle-secondary, #ececec); }
.card-head { display: flex; align-items: center; gap: 10px; }
.card-img {
  width: 30px; height: 30px; border-radius: 6px; object-fit: contain; flex: 0 0 auto;
}
.card-icon-letter {
  width: 30px; height: 30px; border-radius: 6px; flex: 0 0 auto;
  background: #19E8A2; color: #fff; font-weight: 600; font-size: 15px;
  display: flex; align-items: center; justify-content: center;
}
.convert-icon {
  width: 30px; height: 30px; border-radius: 6px; flex: 0 0 auto; font-size: 15px;
  background: #19E8A2; color: #fff;
  font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif;
  display: flex; align-items: center; justify-content: center;
}
.convert-bar { margin: 2px 0; }
.card-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.badge { font-size: 11px; padding: 2px 8px; border-radius: 4px; white-space: nowrap; }
.badge-type { background: rgba(77, 159, 227, 0.13); color: #4D9FE3; }
.badge-bedrock { background: rgba(227, 122, 77, 0.13); color: #E37A4D; }
.badge-run { background: rgba(46, 204, 113, 0.13); color: #2ECC71; }
.badge-stop { background: rgba(158, 158, 158, 0.15); color: #9E9E9E; }
.badge-starting { background: rgba(77, 159, 227, 0.13); color: #4D9FE3; }
.badge-fail { background: rgba(196, 43, 28, 0.13); color: #C42B1C; }
.badge-task { background: rgba(230, 138, 0, 0.13); color: #E68A00; }
.badge-restart { background: rgba(230, 138, 0, 0.18); color: #9A5B00; }
.badge-nocore { background: rgba(230, 138, 0, 0.13); color: #9D5D00; }
.badge-clickable { cursor: pointer; }
.card-line { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.card-actions { display: flex; gap: 4px; margin-top: auto; }
.act {
  border: none; background: transparent; cursor: pointer; padding: 4px 8px; border-radius: 4px;
  font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif; font-size: 15px;
  /* 卡片内图标按钮的颜色:原来引用未定义的 --fill-color-text-primary,恒取 #1b1b1b——
     卡片底色深色下已转深,前景色必须一起跟随,否则深色下图标按钮看不见。 */
  color: var(--TextFillColorPrimaryBrush, #1b1b1b);
}
.act:hover { background: var(--fill-color-subtle-secondary, #e6e6e6); }
.act-busy { opacity: 0.6; cursor: progress; }
.act:disabled { cursor: progress; }
.act-danger { color: #C42B1C; }
.dlg { display: flex; flex-direction: column; gap: 8px; min-width: 300px; }
.empty { flex: 1 0 100%; width: 100%; margin: 60px auto 0; text-align: center; }
.progress { display: flex; flex-direction: column; gap: 8px; min-width: 420px; }
.log {
  max-height: 300px; min-height: 200px; overflow: auto; padding: 8px; border-radius: 4px;
  /* 日志面板:原来引用未定义的 --fill-color-subtle-secondary,恒取 #f3f3f3 —— 深色下
     会是一块浅色面板。改用已分主题定义的 SystemFillColorSolidNeutralBackgroundBrush
     (浅色 #F3F3F3 不变、深色 #2E2E2E)。 */
  background: var(--SystemFillColorSolidNeutralBackgroundBrush, #f3f3f3);
}
.log pre { margin: 0; font-size: 11px; white-space: pre-wrap; word-break: break-all; }
</style>
