<template>
  <div class="sw-page">
    <WinNavigationView
      class="sw-nav"
      :SelectedItem="tab"
      :MenuItems="tabs"
      :FooterMenuItems="[]"
      :IsSettingsVisible="false"
      PaneDisplayMode="Left"
      OpenPaneLength="170"
      @SelectionChanged="onTab">
      <div class="sw-content">
        <!-- 标题栏:20×20 服务器图标 + 服务器详情 + 服务器名(与 Windows 标题栏一致) -->
        <div class="sw-head">
          <span class="sw-logo" :title="rec?.server_type || ''">{{ serverLogoGlyph }}</span>
          <WinTextBlock Text="服务器详情" FontSize="24" IsSemiBold />
          <WinTextBlock :Text="rec?.name ?? name" FontSize="20" IsSemiBold Opacity="0.85" />
          <WinTextBlock :Text="(rec?.server_type || '') + (rec?.mc_version ? ' ' + rec.mc_version : '')" FontSize="12" Opacity="0.7" />
          <WinTextBlock :Text="runtimeText" FontSize="12" :Foreground="runtimeColor" />
          <!-- 崩溃后自动重启的退避等待期:状态是「启动失败」,但不是终点 -->
          <span v-if="restartBadge" class="sw-badge-restart" :title="restartTitle">{{ restartBadge }}</span>
          <WinButton class="back" @click="goBack">← 返回管理</WinButton>
        </div>

        <!-- 页面加载失败兜底(Windows makeErrorPage 的「页面加载失败」)。
             P1:必须给「重试」—— 同源连接被长连接占满时 fetch 会一直排队,不能让用户
             只看到一句错误却没得点。 -->
        <div v-if="loadError" class="load-error" data-sw-loaderror="1">
          <WinTextBlock Text="页面加载失败" FontSize="14" IsSemiBold Foreground="#C42B1C" />
          <WinTextBlock :Text="loadError" FontSize="12" TextWrapping="Wrap" Opacity="0.85" />
          <WinButton class="accent" data-sw-retry="1" @click="retryLoad">重试</WinButton>
        </div>

        <!-- 六个页签各自的子组件(外壳只保留标题栏/侧边导航/页签切换与共享数据编排)。
             KeepAlive:拆分前六页签的 JS 状态都挂在同一个页面实例上 —— 切走再切回来时
             DOM 会重建但状态(控制台行、已打开的文件、目录树展开、任务表单)保留。
             用 KeepAlive 保住同一语义,否则「切页回来后编辑器空了」就是可见行为变化。 -->
        <KeepAlive>
          <ServerOverviewTab v-if="tab === 'overview'" />
          <ServerConsoleTab v-else-if="tab === 'command'" />
          <ServerFilesTab v-else-if="tab === 'files'" />
          <ServerScheduleTab v-else-if="tab === 'scheduler'" />
          <ServerAiTab v-else-if="tab === 'ai'" />
          <ServerSettingsTab v-else-if="tab === 'settings'" />
        </KeepAlive>
      </div>

      <WinContentDialog
        v-if="dlgOpError"
        :IsOpen="!!dlgOpError"
        :Title="dlgOpError.title"
        CloseButtonText="知道了"
        @CloseButtonClick="dlgOpError = null"
        @Closed="dlgOpError = null">
        <WinTextBlock :Text="dlgOpError.message" FontSize="13" Foreground="#C42B1C" TextWrapping="Wrap" />
      </WinContentDialog>
    </WinNavigationView>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, nextTick, onBeforeUnmount, onMounted, provide, reactive, ref, watch, type Ref } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinButton from '../wui/WinButton.vue'
import WinNavigationView from '../wui/WinNavigationView.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import { apiGet, apiPost, type ServerRecord } from '../api'
import { withDeadline, errText, withRetryHint } from '../components/netGuard'
import { sharedEvents } from '../sharedEvents'
import { POLL_MS } from '../pollIntervals'
import ServerOverviewTab from '../components/server/ServerOverviewTab.vue'
import ServerConsoleTab from '../components/server/ServerConsoleTab.vue'
import ServerFilesTab from '../components/server/ServerFilesTab.vue'
import ServerScheduleTab from '../components/server/ServerScheduleTab.vue'
import ServerAiTab from '../components/server/ServerAiTab.vue'
import ServerSettingsTab from '../components/server/ServerSettingsTab.vue'
import { ENCODINGS, INPUT_ENCODINGS, SW_STORE, type AddonRow, type EggVarRow, type JavaEntry, type ServerRecordEx, type SteamGame, type SwFilesBridge, type SwStore, type TaskView } from '../components/server/swStore'
import type { ConfigMeta } from '../components/server/configLabels'
import { createConsoleStream } from '../components/server/serverConsoleStream'
import { createServerMonitor } from '../components/server/serverMonitor'
import { avatarUrl, normalizeAddons, portsFromArgs } from '../components/server/serverData'
import { scriptLaunchedServer } from '../components/server/runScriptGate'
import { fetchEggConfig, resolveEggArgs as resolveEggArgsOf } from '../components/server/serverEgg'

const nameRef = inject<Ref<string>>('serverName', ref(''))
const name = ref(nameRef.value)
const serverTabRef = inject<Ref<string>>('serverTab', ref('overview'))

const serverType = computed(() => (rec.value?.server_type || '').trim().toLowerCase())
const isCustom = computed(() => serverType.value === 'custom' || serverType.value === 'external')
const isSteam = computed(() => serverType.value === 'steam')

// 旧记录没有 mc_server 字段时由后端补判并落盘(见 Go 侧 migrateMcServerFlags)。
const hasMcFeatures = computed(() => !isCustom.value || rec.value?.mc_server === true)
const simpleType = computed(() => isSteam.value || !hasMcFeatures.value)
const pluginServer = computed(() => ['paper', 'aspaper', 'leaf', 'leaves', 'purpur', 'folia', 'spigot', 'bukkit'].includes(serverType.value))
const serverLogoGlyph = computed(() => (isSteam.value ? '\uE7FC' : hasMcFeatures.value ? '\uE7B8' : '\uE756'))

const tabDefs = [
  { Tag: 'overview', Icon: '\uE890', Content: '服务器概览' },
  { Tag: 'command', Icon: '\uE724', Content: '快捷终端' },
  { Tag: 'files', Icon: '\uE8A5', Content: '编辑配置文件' },
  { Tag: 'scheduler', Icon: '\uE823', Content: '计划任务' },
  { Tag: 'ai', Icon: '\uE90A', Content: '错误分析' },
  { Tag: 'settings', Icon: '\uE713', Content: '服务器设置' },
]
const tabs = computed(() => (hasMcFeatures.value
  ? tabDefs
  : tabDefs.filter((t) => !['files', 'scheduler', 'ai', 'settings'].includes(t.Tag))))
const tab = ref(tabDefs.some((t) => t.Tag === serverTabRef.value) ? serverTabRef.value : 'overview')
function selectTab(tag: string) {
  if (!tabs.value.some((t) => t.Tag === tag) || tab.value === tag) return
  tab.value = tag
  status.value = ''
  // The first files tab instance registers its bridge in mounted(). Wait for
  // the switch to render before looking it up, and ignore a superseded switch.
  if (tag === 'files') void nextTick(() => {
    if (tab.value === 'files') filesBridge?.loadRoot()
  })
  if (tag === 'scheduler') loadTasks()
}
function syncTabRoute(tag: string, replace = false, serverName = name.value) {
  if (!serverName || !tabs.value.some((t) => t.Tag === tag)) return
  serverTabRef.value = tag
  const hash = '#/server/' + encodeURIComponent(serverName) + '/' + encodeURIComponent(tag)
  if (location.hash === hash) return
  if (replace) history.replaceState(history.state, '', hash)
  else history.pushState(history.state, '', hash)
}
function onTab(ev: { SelectedItem?: { Tag?: string } } | string) {
  const raw = typeof ev === 'string' ? ev : ev?.SelectedItem?.Tag
  const tag = typeof raw === 'string' ? raw : (raw as { Tag?: string })?.Tag
  if (!tag || !tabs.value.some((t) => t.Tag === tag)) return
  selectTab(tag)
  syncTabRoute(tag)
}
function goBack() {
  try { window.close() } catch { /* 忽略:浏览器可能拒绝关闭 */ }
  window.setTimeout(() => {
    if (!window.closed) location.href = location.pathname
  }, 200)
}

const rec = ref<ServerRecordEx | null>(null)
const status = ref('')
const busyOp = ref(false)
const dirPath = ref('')
const loadError = ref('')
// 运行阶段(后端 /api/servers/{name}/runtime):stopped / starting / running / failed。
const runtimeState = ref('')
const runtimeReason = ref('')
// 崩溃后自动重启:退避等待期间状态仍是 failed,只显示「启动失败」会让人以为服务器
// 已经彻底挂了 —— 这里如实标出「正在自动重启(第 N 次)」(字段来自后端 RuntimeStatus)。
const restartPending = ref(false)
const autoRestartCount = ref(0)
// 启停操作失败原因(后端返回的原文)与失败对话框。
const lastOpError = ref('')
const dlgOpError = ref<{ title: string; message: string } | null>(null)
const runtimeText = computed(() => {
  switch (runtimeState.value) {
    case 'starting': return '启动中'
    case 'failed': return '启动失败'
    case 'running': return '运行中'
    default: return rec.value?.running ? '运行中' : '已停止'
  }
})
const runtimeColor = computed(() => {
  if (runtimeState.value === 'failed') return '#C42B1C'
  return runtimeText.value === '运行中' ? '#0F7B0F' : undefined
})
const restartBadge = computed(() => {
  if (!restartPending.value) return ''
  return autoRestartCount.value > 0 ? `正在自动重启(第 ${autoRestartCount.value} 次)` : '正在自动重启'
})
const restartTitle = computed(() => autoRestartCount.value > 0
  ? `服务器异常退出后已连续自动重启 ${autoRestartCount.value} 次,正在等待下一次重启(控制台里有倒计时)`
  : '服务器异常退出,正在等待自动重启')
const runtimeErrorText = computed(() => runtimeReason.value || lastOpError.value)
watch(tabs, (list) => {
  if (!list.some((t) => t.Tag === tab.value)) {
    selectTab('overview')
    syncTabRoute('overview', true)
  }
})

let pageDisposed = false

// 资源监控(后端中心历史,最近 10 分钟):采样在后台按固定节拍跑,曲线由概览页签消费。
const monitor = createServerMonitor(() => name.value, () => refreshRuntime())
const { procHist, netHist, procAlive, live } = monitor

const players = ref<string[]>([])
const avatarFailed = ref<string[]>([])
const addons = ref<AddonRow[]>([])
const addonBusy = ref('')
const props = ref<Record<string, string>>({})
const configMeta = ref<Record<string, ConfigMeta>>({})
const configOrder = ref<string[]>([])
// Steam 端口卡(连接端口 + RCON 端口,取游戏定义,参数兜底)。
const steamPorts = ref('')
const steamRcon = ref('')

function onAvatarError(p: string) {
  if (!avatarFailed.value.includes(p)) avatarFailed.value = [...avatarFailed.value, p]
}

// 终端:行缓冲 + SSE 订阅(见 components/server/serverConsoleStream.ts)。
// SSE 订阅与行缓冲留在外壳:切页签、页面不可见都要就地开关(连接预算),行缓冲是
// 跨页签的共享状态(切走再回来日志还在),所以不放进子组件。
const consoleStream = createConsoleStream(() => name.value)
const consoleLines = consoleStream.lines
const appendConsole = consoleStream.append
function openConsole() { consoleStream.open() }
function closeConsole() { consoleStream.close() }

const difficultyIndex = ref(-1)

// P1:同源事件流不可用时的可读提示(由 sharedEvents 广播,例如"已降级为每秒轮询")。
const streamNotice = ref('')
function retryLoad() {
  loadError.value = ''
  void loadRecord()
  if (tab.value === 'command') openConsole()
}

async function loadRecord() {
  try {
    const r = await withDeadline(apiGet<{ servers: ServerRecord[] }>('/api/servers'), '服务器详情加载')
    const found = r.servers.find((s) => s.name === activeName.value)
    if (found) {
      rec.value = found
      loadError.value = ''
      setName.value = found.name
      setMemUnit.value = recEx.value?.memory_unit === 'G' ? 'G' : 'M'
      {
        const f = setMemUnit.value === 'G' ? 1024 : 1
        setMinMem.value = Math.max(1, Math.round(((found.min_memory || 64) / f) * 10) / 10)
        setMaxMem.value = Math.max(1, Math.round(((found.max_memory || 1024) / f) * 10) / 10)
      }
      setJvmArgs.value = (found.args ?? []).join('\n')
      setStopCommands.value = (found.stop_commands ?? []).join('\n')
      setRestartOnCrash.value = !!found.restart_when_crashed
      corePathBox.value = found.core_file_name || ''
      newCorePath.value = ''
      deleteOldCore.value = false
      const outDefault = (isCustom.value || isSteam.value) ? 'ansi' : 'utf-8'
      const oi = ENCODINGS.indexOf(found.output_decoding || outDefault)
      setOutIndex.value = oi < 0 ? 0 : oi
      const ii = INPUT_ENCODINGS.indexOf(found.input_encoding || 'follow')
      setInIndex.value = ii < 0 ? 0 : ii
      if (isJava.value) {
        await loadJavaList()
        const ji = javaList.value.findIndex((j) => j.path === (found.java_path || ''))
        setJavaIndex.value = ji < 0 ? 0 : ji
      }
      await loadEggConfig()
    } else if (!rec.value) {
      loadError.value = '未找到服务器记录: ' + activeName.value
    }
  } catch (e) {
    // 首次加载失败:显示可见的错误框(Windows 的「页面加载失败」兜底)+ 重试按钮。
    if (!rec.value) loadError.value = withRetryHint(errText(e))
  }
}

// 地址栏换到另一个服务器时整体重挂本页的数据:先清掉上一个记录的内容(否则新服务器
// 加载完成前看到的是别人的数据),再按挂载时的同一顺序重新加载,最后按当前页签恢复
// 该页签自己的副作用(控制台 SSE / 文件根目录)。
async function reloadAll() {
  rec.value = null
  loadError.value = ''
  status.value = ''
  props.value = {}
  configMeta.value = {}
  configOrder.value = []
  players.value = []
  addons.value = []
  tasks.value = []
  steamPorts.value = ''
  steamRcon.value = ''
  dirPath.value = ''
  closeConsole()
  await loadPageData()
  if (pageDisposed) return
  if (tab.value === 'command') openConsole()
  if (tab.value === 'files') filesBridge?.loadRoot()
}

async function loadPageData() {
  for (const load of [loadRecord, loadOverview, loadSteamPorts, loadTasks]) {
    if (pageDisposed) return
    await load()
  }
}

const javaList = ref<JavaEntry[]>([])
async function loadJavaList() {
  try {
    const r = await apiGet<{ available: JavaEntry[] }>('/api/java')
    javaList.value = r.available ?? []
    if (setJavaIndex.value >= javaList.value.length) setJavaIndex.value = 0
  } catch {
    javaList.value = []
  }
}

async function loadOverview() {
  // props 先落地:配置概览的元数据接口不可用时要退回 props 的键序兜底。
  await loadProps()
  await Promise.all([loadConfigMeta(), loadAddons(), loadPlayers()])
}
async function loadProps() {
  try {
    const r = await apiGet<{ properties: Record<string, string> }>(`/api/servers/${encodeURIComponent(name.value)}/properties`)
    props.value = r.properties ?? {}
  } catch {  }
}
async function loadAddons() {
  try {
    const r = await apiGet<{ addons: unknown[] }>(`/api/servers/${encodeURIComponent(activeName.value)}/addons/installed`)
    addons.value = normalizeAddons(r.addons ?? [])
  } catch {
    try {
      const r = await apiGet<{ addons: unknown[] }>(`/api/servers/${encodeURIComponent(activeName.value)}/addons`)
      addons.value = normalizeAddons(r.addons ?? [])
    } catch {  }
  }
}
async function toggleAddon(a: AddonRow) {
  const want = !a.disabled
  addonBusy.value = a.path
  try {
    const r = await apiPost<{ addons?: unknown[]; already?: boolean; message?: string }>(
      `/api/servers/${encodeURIComponent(activeName.value)}/addons/disabled`, { path: a.path, disabled: want })
    if (r.addons) addons.value = normalizeAddons(r.addons)
    if (r.already) {
      status.value = r.message || `该资源已是${want ? '禁用' : '启用'}状态`
    } else {
      const suffix = rec.value?.running ? '（服务器正在运行，重启后生效）' : ''
      status.value = (want ? `已禁用: ${a.name}` : `已启用: ${a.name}`) + suffix
    }
  } catch (e) {
    // 后端已把占用/权限/只读文件系统等原因翻译成中文,这里直接展示。
    status.value = errText(e)
  } finally {
    addonBusy.value = ''
  }
}
// Steam 端口卡:连接端口取游戏定义,RCON 端口取游戏变量;失败时回退启动参数。
async function loadSteamPorts() {
  if (!isSteam.value) { steamPorts.value = ''; steamRcon.value = ''; return }
  const appid = rec.value?.mc_version || ''
  try {
    const r = await apiGet<{
      game: { ports?: number[]; variables?: { env_variable?: string; default_value?: string }[] }
    }>(`/api/steam/game?appid=${encodeURIComponent(appid)}`)
    const g = r.game ?? {}
    const ports = (g.ports ?? []).map((p) => String(p))
    if (!ports.length) ports.push(...portsFromArgs(rec.value?.args ?? []))
    steamPorts.value = ports.length ? ports.join(', ') : '未设置'
    const rconVar = (g.variables ?? []).find((v) =>
      /rcon/i.test(v?.env_variable ?? '') && /port/i.test(v?.env_variable ?? ''))
    steamRcon.value = rconVar ? (String(rconVar.default_value ?? '') || '启动后自动开启') : ''
  } catch {
    const ports = portsFromArgs(rec.value?.args ?? [])
    steamPorts.value = ports.length ? ports.join(', ') : '未设置'
    steamRcon.value = ''
  }
}
async function loadPlayers() {
  try {
    const r = await apiGet<{ log_tail: string }>(`/api/servers/${encodeURIComponent(name.value)}/log`)
    const lines = r.log_tail.split('\n')
    const out: string[] = []
    for (let i = 0; i < lines.length; i++) {
      if (lines[i].includes('players online')) {
        for (let j = i + 1; j < lines.length && j < i + 30; j++) {
          const t = lines[j].trim()
          if (!t) break
          if (t.startsWith('[') || t.startsWith('There are') || t.startsWith('*###')) break
          out.push(t.replace(/^-\s*/, ''))
        }
      }
    }
    players.value = out.slice(-20)
  } catch {  }
}

async function toggleRun() {
  if (!rec.value || busyOp.value) return
  busyOp.value = true
  status.value = ''
  lastOpError.value = ''
  if (rec.value.running) {
    status.value = '正在关闭服务器…'
    // 优雅关闭后端最多等 30 秒才强杀:不阻塞等待 HTTP 响应,改由运行状态轮询驱动界面。
    let failed = false
    const req = apiPost(`/api/servers/${encodeURIComponent(name.value)}/stop`).then(
      () => true,
      (e: unknown) => {
        failed = true
        const msg = errText(e)
        status.value = msg
        lastOpError.value = msg
        dlgOpError.value = { title: '关闭服务器失败', message: msg }
        return false
      },
    )
    await waitRuntime('stopped', 90, 1000, () => failed)
    busyOp.value = false
    await req
    await loadRecord()
    void refreshRuntime()
    return
  }
  status.value = '正在启动服务器…'
  try {
    await apiPost(`/api/servers/${encodeURIComponent(name.value)}/start`)
    status.value = '启动命令已发送,正在等待服务器就绪…'
    await loadRecord()
    await waitRuntime('running')
  } catch (e) {
    const msg = errText(e)
    status.value = msg
    lastOpError.value = msg
    runtimeState.value = 'failed'
    dlgOpError.value = { title: '启动服务器失败', message: msg }
  } finally {
    busyOp.value = false
    await loadRecord()
  }
}

// 轮询运行阶段:启动等到 running / failed(失败即弹框),关闭等到 stopped。
async function waitRuntime(want: 'running' | 'stopped', tries = 8, delay = 600, aborted?: () => boolean) {
  for (let i = 0; i < tries; i++) {
    await new Promise((r) => setTimeout(r, delay))
    if (aborted?.()) return
    try {
      const st = await apiGet<{ state?: string; reason?: string; running?: boolean; restart_pending?: boolean; auto_restart_count?: number }>(
        `/api/servers/${encodeURIComponent(name.value)}/runtime`)
      runtimeState.value = String(st.state || '')
      runtimeReason.value = String(st.reason || '')
      restartPending.value = !!st.restart_pending
      autoRestartCount.value = Number(st.auto_restart_count || 0)
      if (st.state === want) {
        status.value = want === 'running' ? '服务器已启动' : '服务器已停止'
        if (want === 'running') lastOpError.value = ''
        return
      }
      if (st.state === 'failed') {
        const msg = String(st.reason || '服务器启动后立即退出')
        status.value = msg
        lastOpError.value = msg
        dlgOpError.value = { title: '启动失败', message: msg }
        return
      }
    } catch {
    }
  }
}

async function refreshRuntime() {
  try {
    const st = await apiGet<{ state?: string; reason?: string; restart_pending?: boolean; auto_restart_count?: number }>(
      `/api/servers/${encodeURIComponent(name.value)}/runtime`)
    runtimeState.value = String(st.state || '')
    runtimeReason.value = String(st.reason || '')
    restartPending.value = !!st.restart_pending
    autoRestartCount.value = Number(st.auto_restart_count || 0)
    if (st.state === 'running') lastOpError.value = ''
  } catch {  }
}
async function stopFromConsole(title: string, force: boolean) {
  busyOp.value = true
  status.value = '正在关闭服务器…'
  lastOpError.value = ''
  // 关闭/强制关闭后端可能等待数十秒:请求后台进行,界面按运行状态轮询推进。
  let failed = false
  const req = apiPost(`/api/servers/${encodeURIComponent(name.value)}/${force ? 'kill' : 'stop'}`).then(
    () => true,
    (e: unknown) => {
      failed = true
      const msg = errText(e)
      status.value = msg
      lastOpError.value = msg
      dlgOpError.value = { title, message: msg }
      return false
    },
  )
  await waitRuntime('stopped', 90, 1000, () => failed)
  if (force) status.value = '已强制关闭服务器'
  busyOp.value = false
  await req
  await loadRecord()
  void refreshRuntime()
}

const aiText = ref('')
const aiBusy = ref(false)
const aiOp = ref<{ id: string; title: string; summary: string } | null>(null)
let aiUnsub: (() => void) | null = null
function openAiEvents() {
  if (aiUnsub || document.hidden) return
  aiUnsub = sharedEvents.subscribeAi((f) => {
    const e = f.payload as {
      kind?: string
      data?: { history?: { role: string; content: string }[]; busy?: boolean; op?: string | null } & { role: string; content: string }[]
      text?: string
    }
    if (!e || typeof e !== 'object') return
    if (e.kind === 'snapshot') {
      const d = e.data as { history?: { role: string; content: string }[]; busy?: boolean; op?: string | null }
      const last = (d.history || []).slice(-3)
      aiText.value = last.map((m) => `[${m.role}]\n${m.content}`).join('\n\n')
      aiBusy.value = !!d.busy
      aiOp.value = d.op ?? null
    } else if (e.kind === 'history') {
      const last = (e.data as { role: string; content: string }[]).slice(-3)
      aiText.value = last.map((m: { role: string; content: string }) => `[${m.role}]\n${m.content}`).join('\n\n')
    } else if (e.kind === 'busy') {
      aiBusy.value = e.text === 'true'
    } else if (e.kind === 'op') {
      aiOp.value = e.data
    } else if (e.kind === 'reply') {
      aiOp.value = null
    }
  })
}
function closeAiEvents() {
  if (aiUnsub) { aiUnsub(); aiUnsub = null }
}
// 浏览器对同一主机只有 6 条 HTTP/1.1 连接,常驻 SSE 会占满连接池。
watch(tab, (t) => {
  if (t === 'command') { openConsole() } else { closeConsole() }
  if (t === 'ai') openAiEvents(); else closeAiEvents()
})

// #/server/<名字>[/<页签>] 是活地址:窗口里就地改 hash(或后退/前进)时,注入的
// serverName/serverTab 会变,这里必须跟着换记录与页签 —— 否则窗口继续渲染旧服务器。
watch(() => nameRef.value, (n) => {
  if (!n || n === name.value) return
  name.value = n
  activeName.value = n
  // 目标已经换了:必须在任何 await 之前清掉「编辑配置文件」页签里属于上一台服的内容。
  // 列表留在屏幕上而写入目标已经是新服务器 = 点一行读的是新服的同名文件、保存也写进新服,
  // 两台服的文件名又高度重合(server.properties / bukkit.yml …),这就是一次静默的错目标写入。
  // reloadAll() 末尾的 loadRoot() 随后会把新服务器的根目录读回来(见 swStore 的 SwFilesBridge)。
  filesBridge?.reset()
  void reloadAll()
})
watch(() => serverTabRef.value, (t) => {
  if (t && tabDefs.some((x) => x.Tag === t) && tabs.value.some((x) => x.Tag === t)) selectTab(t)
  else {
    selectTab('overview')
    syncTabRoute('overview', true)
  }
})

// 页面不可见(后台标签页/最小化)时断开本窗口自己开的 SSE,回到前台再恢复:
// 每个详情窗口最多占 1 条连接。恢复不丢日志(控制台重开会拿到后端重发的整段历史缓冲)。
function onVisibilityChange() {
  if (document.hidden) {
    closeConsole()
    closeAiEvents()
    return
  }
  if (tab.value === 'command') openConsole()
  if (tab.value === 'ai') openAiEvents()
}

async function loadTasks() {
  try {
    const r = await apiGet<{ tasks: TaskView[] }>(`/api/scheduler?server=${encodeURIComponent(activeName.value)}`)
    tasks.value = r.tasks ?? []
  } catch {  }
}

const setName = ref('')
const setJavaIndex = ref(0)
const setMinMem = ref(64)
const setMaxMem = ref(1024)
const setMemUnit = ref<'M' | 'G'>('M')
const setJvmArgs = ref('')
const setStopCommands = ref('')
const setRestartOnCrash = ref(false)
const setOutIndex = ref(0)
const setInIndex = ref(0)
const recEx = computed(() => rec.value as ServerRecordEx | null)
const isJava = computed(() => {
  const t = (rec.value?.server_type || '').toLowerCase()
  return t !== 'bedrock' && t !== 'steam' && t !== 'custom' && t !== 'external'
})

// 判据在 runScriptGate.ts(纯函数 + 单测):Forge/NeoForge 服的核心名恰好是安装器
// 顺手写的 run.sh,但那不是用户自带脚本,CCGSL 起它走 `java @unix_args.txt nogui` ——
// 这类服必须放行,否则按钮可见却不能用。
const scriptLaunched = computed(() => scriptLaunchedServer(rec.value))

const corePathBox = ref('')
const newCorePath = ref('')
const deleteOldCore = ref(false)

const eggGame = ref<SteamGame | null>(null)
const eggGameName = ref('')
const eggVars = ref<EggVarRow[]>([])
async function loadEggConfig() {
  eggGame.value = null
  eggGameName.value = ''
  eggVars.value = []
  if (!isSteam.value) return
  const appid = ((recEx.value?.appid || rec.value?.mc_version || '') + '').trim()
  if (!appid) return
  try {
    const cfg = await fetchEggConfig(appid, recEx.value)
    eggGame.value = cfg.game
    eggGameName.value = cfg.name
    eggVars.value = cfg.vars
  } catch (e) { status.value = errText(e) }
}
// 用编辑后的变量值替换 egg 启动参数里的 {{VAR}}(与后端 steam.ResolveArgs 一致)。
function resolveEggArgs(): string[] {
  return resolveEggArgsOf(eggGame.value, eggVars.value, recEx.value)
}

async function refreshSettings() {
  await loadRecord()
  if (isJava.value) await loadJavaList()
}

function setProp(key: string, value: string) {
  props.value[key] = value
}
async function saveProps() {
  try {
    await apiPost(`/api/servers/${encodeURIComponent(activeName.value)}/properties`, { properties: props.value })
    status.value = '配置已保存(重启服务器生效)'
  } catch (e) { status.value = errText(e) }
}

// 概览元数据(文件顺序 / 注释 / 默认值 / 是否已修改)。取不到就用 props 的键序兜底。
async function loadConfigMeta() {
  try {
    const r = await apiGet<{
      entries?: { key: string; value: string; comment?: string; default?: string; has_default?: boolean; modified?: boolean; kind?: string }[]
    }>(`/api/servers/${encodeURIComponent(activeName.value)}/properties/overview`)
    const meta: Record<string, ConfigMeta> = {}
    const order: string[] = []
    for (const e of r.entries ?? []) {
      if (!e?.key || order.includes(e.key)) continue
      order.push(e.key)
      meta[e.key] = {
        comment: e.comment ?? '',
        def: e.default ?? '',
        hasDefault: !!e.has_default,
        modified: !!e.modified,
        kind: e.kind ?? '',
      }
    }
    configMeta.value = meta
    configOrder.value = order
  } catch {
    configMeta.value = {}
    configOrder.value = []
  }
  if (!configOrder.value.length) configOrder.value = Object.keys(props.value)
}

const activeName = ref(name.value)
let filesBridge: SwFilesBridge | null = null
const tasks = ref<TaskView[]>([])


// ==== 共享状态与动作:六个页签子组件通过 provide/inject 读写同一份 ====
// (reactive 会把里面的 ref 解包,所以子组件里 store.status 就是值本身。)
const store = reactive({
  tab, tabs,
  name, activeName, rec, dirPath, loadError,
  status, busyOp, lastOpError, dlgOpError,
  runtimeState, runtimeReason, restartPending, autoRestartCount,
  runtimeText, runtimeColor, restartBadge, restartTitle, runtimeErrorText,
  serverType, isCustom, isSteam, isJava, hasMcFeatures, simpleType, pluginServer, scriptLaunched, serverLogoGlyph,
  props, configMeta, configOrder,
  procAlive, procHist, netHist, live,
  players, avatarFailed, addons, addonBusy, steamPorts, steamRcon,
  consoleLines, streamNotice,
  aiText, aiBusy, aiOp,
  setName, setJavaIndex, javaList, setMinMem, setMaxMem, setMemUnit, setJvmArgs, setStopCommands,
  setRestartOnCrash, setOutIndex, setInIndex, corePathBox, newCorePath, deleteOldCore,
  eggGame, eggGameName, eggVars,
  tasks, difficultyIndex,
  loadRecord, retryLoad, refreshSettings, refreshRuntime, waitRuntime, toggleRun, stopFromConsole,
  setProp, saveProps, loadAddons, toggleAddon, avatarUrl, onAvatarError, loadJavaList,
  loadEggConfig, resolveEggArgs, loadTasks, appendConsole,
  nameRefUpdate: (n: string) => {
    nameRef.value = n
    syncTabRoute(tab.value, true, n)
  },
  files: filesBridge,
  registerFiles: (b: SwFilesBridge) => { filesBridge = b },
  registerConsoleScroll: consoleStream.setScrollTarget,
}) as unknown as SwStore
provide(SW_STORE, store)

// P1:订阅"事件流降级"提示(轮询兜底时告诉用户刷新间隔),关闭时退订。
let streamNoticeUnsub: (() => void) | null = null

onMounted(async () => {
  syncTabRoute(tab.value, true)
  streamNoticeUnsub = sharedEvents.onNotice((text) => { streamNotice.value = text })
  await loadPageData()
  if (pageDisposed) return
  if (tab.value === 'command') openConsole()
  if (tab.value === 'ai') openAiEvents()
  // 页面可见性变化 → 断开/恢复自己的 SSE(见 onVisibilityChange)。
  document.addEventListener('visibilitychange', onVisibilityChange)
  // 直接用 #/server/<名字>/files 打开时 onTab 不会被触发(例如管理页卡片的
  // 「编辑配置」就是开这个链接),必须在这里补一次目录加载。
  if (tab.value === 'files') filesBridge?.loadRoot()
  consoleStream.startTimer()
  void monitor.tick()
  monitor.start(POLL_MS.monitor)
})
onBeforeUnmount(() => {
  pageDisposed = true
  if (streamNoticeUnsub) { streamNoticeUnsub(); streamNoticeUnsub = null }
  document.removeEventListener('visibilitychange', onVisibilityChange)
  closeConsole()
  closeAiEvents()
  monitor.stop()
  consoleStream.stopTimer()
})
</script>

<style scoped>
.sw-page { height: 100%; display: flex; }
.sw-nav { flex: 1; display: flex; }
.sw-content { flex: 1; min-width: 0; padding: 14px 20px; display: flex; flex-direction: column; }
.sw-head { display: flex; align-items: center; gap: 12px; margin-bottom: 12px; }
.sw-badge-restart {
  font-size: 11px; padding: 2px 8px; border-radius: 4px; white-space: nowrap;
  background: rgba(230, 138, 0, 0.18); color: #9A5B00;
}
.back { margin-left: auto; }
.sw-logo {
  width: 20px; height: 20px; border-radius: 4px; display: inline-flex;
  align-items: center; justify-content: center; font-size: 14px; opacity: 0.85;
  font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif;
}
.load-error {
  margin-bottom: 12px; padding: 12px 16px; border-radius: 8px;
  border: 1px solid #C42B1C; background: rgba(196, 43, 28, 0.08);
  display: flex; flex-direction: column; gap: 4px;
}
</style>

<!-- 非 scoped:语法着色的 token 配色。着色内容由 v-html 注入,scoped 会把选择器
     编译成 `.tk-key[data-v-xxx]`,而注入的 span 上没有该属性 —— 写在 scoped 块里
     等于永远不生效(这就是"编辑文件看不到任何着色"的根因)。配色值 = 桌面端
     ui/Pages/ServerFilesPageHighlight.h 的 paletteForTheme(浅/深两套)。
     编辑器的 markup 在 components/server/ServerFilesTab.vue,这里的规则是全局的,
     所以拆分后依然命中(选择器靠 .hl / .sw-page 限定,不依赖组件的 data-v)。 -->
<style>
.hl .tk-key, .hl .tk-tag { color: var(--tk-key); }
.hl .tk-str { color: var(--tk-str); }
.hl .tk-num { color: var(--tk-num); }
.hl .tk-kw { color: var(--tk-kw); }
.hl .tk-var { color: var(--tk-var); }
.hl .tk-comment { color: var(--tk-comment); }
.hl .tk-ts { color: var(--tk-ts); }
.hl .tk-info { color: var(--tk-info); }
.hl .tk-warn { color: var(--tk-warn); }
.hl .tk-err { color: var(--tk-err); }
.hl .tk-dbg { color: var(--tk-dbg); }

.sw-page .config-label {
  flex: 0 0 auto; width: 132px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
}
.sw-page .config-value { flex: 1 1 auto; min-width: 0; }
.sw-page .config-sort { min-width: 148px; }
.sw-page .mod-name { flex: 1 1 auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.sw-page .mod-ver { flex: 0 0 auto; }
.sw-page .mod-row.is-disabled .mod-name { text-decoration: line-through; }
.sw-page .mod-badge {
  flex: 0 0 auto; padding: 0 6px; border-radius: 8px;
  background: rgba(157, 93, 0, 0.14); color: #9D5D00;
}
.sw-page .mod-toggle { flex: 0 0 auto; min-height: 22px; padding: 0 8px; font-size: 11px; }
.sw-page .editor-syntax { margin-left: auto; }
</style>
