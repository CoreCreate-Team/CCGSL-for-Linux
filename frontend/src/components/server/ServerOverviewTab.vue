<template>
  <div class="sw-body">
    <div class="ov-left">
      <WinTextBlock Text="服务器资源监控（最近 10 分钟）" FontSize="14" IsSemiBold Margin="0,0,0,8" />
      <div class="mon-card">
        <div v-for="r in monRows" :key="r.key" class="mon-row">
          <div class="mon-info">
            <div class="mon-head">
              <span class="mon-icon">{{ r.icon }}</span>
              <WinTextBlock :Text="r.label" FontSize="13" />
              <WinTextBlock :Text="r.sub" FontSize="12" Opacity="0.7" />
            </div>
            <WinTextBlock :Text="r.value" FontSize="20" IsSemiBold />
          </div>
          <div class="mon-chart" @mousemove="(e) => onChartHover(e, r.key)" @mouseleave="hover = null">
            <svg class="chart" :viewBox="`0 0 ${CHART_W} ${CHART_H}`" preserveAspectRatio="none">
              <polygon v-if="r.area" :points="r.area" :fill="accentColor" opacity="0.19" />
              <polyline v-if="r.points" :points="r.points" fill="none" :stroke="accentColor"
                        stroke-width="1.6" stroke-linejoin="round" />
            </svg>
            <div v-if="hover && hover.key === r.key" class="tip" :style="{ left: hover.px + 'px' }">{{ hover.text }}</div>
          </div>
        </div>
      </div>

      <div v-if="!store.simpleType" class="info-panel">
        <div class="info-col">
          <WinTextBlock Text="在线玩家" FontSize="13" IsSemiBold />
          <div v-if="store.players.length" class="player-list">
            <div v-for="p in store.players" :key="p" class="player-row">
              <img v-if="!store.avatarFailed.includes(p)" class="avatar-img" :src="store.avatarUrl(p)" :alt="p"
                   @error="store.onAvatarError(p)" />
              <span v-else class="avatar">&#xE77B;</span>
              <WinTextBlock :Text="p" FontSize="12" />
            </div>
          </div>
          <WinTextBlock v-else Text="暂无在线玩家" FontSize="12" Opacity="0.6" />
        </div>
        <div class="info-col">
          <WinTextBlock Text="模组/插件" FontSize="13" IsSemiBold />
          <div v-if="store.addons.length" class="mod-list">
            <div v-for="a in store.addons" :key="a.path" class="mod-row" :class="{ 'is-disabled': a.disabled }">
              <span class="avatar">{{ store.pluginServer ? '\uE915' : '\uE7B8' }}</span>
              <WinTextBlock class="mod-name" :Text="a.name" FontSize="12"
                            :title="a.disabled ? a.file + '（已禁用，加载器不会读取）' : a.file" />
              <WinTextBlock class="mod-ver" :Text="a.version || '—'" FontSize="12" Opacity="0.75" />
              <WinTextBlock v-if="a.disabled" class="mod-badge" Text="已禁用" FontSize="11" />
              <WinButton v-if="canWrite" class="mod-toggle" :IsEnabled="store.addonBusy !== a.path" @click="store.toggleAddon(a)">
                {{ a.disabled ? '启用' : '禁用' }}
              </WinButton>
            </div>
          </div>
          <WinTextBlock v-else Text="未安装模组/插件" FontSize="12" Opacity="0.6" />
        </div>
        <!-- 配置概览:server.properties 分组展示。键名中文化、布尔值与枚举值人性化
             (词条对齐桌面端 ServerOverviewPageDetail.h 的 configLabelZh)。 -->
        <div class="info-col config-col">
          <div class="config-head">
            <WinTextBlock Text="配置概览" FontSize="13" IsSemiBold />
            <div class="config-actions">
              <WinComboBox class="config-sort" :ItemsSource="configSortItems" :SelectedIndex="configSort"
                           @update:SelectedIndex="onConfigSortChange" />
              <WinButton v-if="canWrite" @click="store.saveProps">保存</WinButton>
            </div>
          </div>
          <div class="config-grid">
            <template v-for="sec in configSections" :key="sec.name">
              <div class="config-group">
                <span>{{ sec.name }}</span>
                <span v-if="sec.modifiedCount" class="config-mod">{{ sec.modifiedCount }} 项已修改</span>
              </div>
              <div v-for="row in sec.rows" :key="row.key" class="config-row"
                   :class="{ 'is-modified': isModified(row) }">
                <WinTextBlock class="config-label" :Text="row.label" FontSize="12" :title="row.title" />
                <!-- win-switch 只是 div,读屏/键盘都不可达。这里在**页面层**补 role="switch" +
                     aria-checked + tabindex,并接上 Space/Enter(wui 公共组件不动)。 -->
                <WinTextBlock v-if="row.kind === 'bool' && !canWrite" class="config-value"
                              :Text="store.props[row.key] === 'true' ? '开' : '关'" FontSize="12" Opacity="0.85" />
                <WinTextBlock v-else-if="row.enumValues && !canWrite" class="config-value"
                              :Text="enumIndexOf(row) >= 0 ? row.enumLabels[enumIndexOf(row)] : (store.props[row.key] ?? '')"
                              FontSize="12" Opacity="0.85" />
                <WinTextBlock v-else-if="!canWrite" class="config-value"
                              :Text="store.props[row.key] ?? ''" FontSize="12" Opacity="0.85"
                              IsTextSelectionEnabled TextWrapping="Wrap" />
                <WinToggleSwitch v-else-if="row.kind === 'bool'" class="config-value" :IsOn="store.props[row.key] === 'true'"
                                 OnContent="开" OffContent="关"
                                 role="switch" tabindex="0"
                                 :aria-checked="store.props[row.key] === 'true' ? 'true' : 'false'"
                                 :aria-label="row.label + '(开关,空格键切换)'"
                                 :data-config-key="row.key"
                                 @keydown.space.prevent="toggleConfigBool(row)"
                                 @keydown.enter.prevent="toggleConfigBool(row)"
                                 @Toggled="(e: { IsOn: boolean }) => store.setProp(row.key, e.IsOn ? 'true' : 'false')" />
                <WinComboBox v-else-if="row.enumValues && enumIndexOf(row) >= 0" class="config-value config-select"
                             :ItemsSource="row.enumLabels" :SelectedIndex="enumIndexOf(row)"
                             @update:SelectedIndex="(i: number) => store.setProp(row.key, row.enumValues![i])" />
                <WinTextBox v-else class="config-value" v-model:Text="store.props[row.key]" FontSize="12" MinWidth="150" />
              </div>
            </template>
            <WinTextBlock v-if="!configRows.length" Text="未找到 server.properties（启动服务器后自动生成）" FontSize="12" Opacity="0.6" />
          </div>
        </div>
      </div>
    </div>

    <div class="ov-ops">
      <WinButton Width="160" Height="32" @click="openDir">打开服务器目录</WinButton>
      <WinButton v-if="canWrite && !store.simpleType" Width="160" Height="32" @click="backupSaves">备份存档</WinButton>
      <WinButton v-if="canWrite && !store.simpleType" Width="160" Height="32" @click="backupServer">备份服务器</WinButton>
      <WinButton v-if="canWrite && !store.simpleType" Width="160" Height="32" @click="genRunScript">生成启动脚本</WinButton>
      <WinButton v-if="canWrite" Width="160" Height="32" Style="AccentButtonStyle" :IsEnabled="!(store.busyOp)" @click="store.toggleRun">{{ store.rec?.running ? '关闭服务器' : '启动服务器' }}</WinButton>
      <WinButton v-if="canWrite && store.rec?.running" Width="160" Height="32" :IsEnabled="!(store.busyOp)" @click="dlgKill = true">强制关闭服务器</WinButton>
      <!-- Steam 服务器:端口信息卡(连接端口 + RCON 端口) -->
      <div v-if="store.isSteam" class="steam-ports">
        <WinTextBlock Text="端口信息" FontSize="13" IsSemiBold />
        <WinTextBlock v-if="store.steamPorts" :Text="'连接端口: ' + store.steamPorts" FontSize="12" Opacity="0.85" TextWrapping="Wrap" />
        <WinTextBlock v-if="store.steamRcon" :Text="'RCON 端口: ' + store.steamRcon" FontSize="12" Opacity="0.85" TextWrapping="Wrap" />
      </div>
      <WinTextBlock :Text="store.status" FontSize="12" Opacity="0.7" TextWrapping="Wrap" MaxWidth="160" />
      <WinTextBlock v-if="store.runtimeErrorText" :Text="store.runtimeErrorText" FontSize="12"
                    Foreground="#C42B1C" TextWrapping="Wrap" MaxWidth="200" />
      <WinTextBlock v-if="coreMissing() && !store.rec?.running" class="core-missing-hint"
                    :Text="coreMissingMessage()" FontSize="11"
                    Foreground="#9D5D00" TextWrapping="Wrap" MaxWidth="200" />
      <WinTextBlock v-if="store.dirPath" :Text="'目录: ' + store.dirPath" FontSize="11" Opacity="0.6" TextWrapping="Wrap" MaxWidth="160" />
    </div>

    <!-- 强制终止进程确认(概览,Windows ForceStopButton_Click) -->
    <WinContentDialog
      v-if="canWrite && dlgKill"
      :IsOpen="dlgKill"
      Title="强制关闭服务器"
      PrimaryButtonText="强制关闭"
      CloseButtonText="取消"
      DefaultButton="Close"
      @PrimaryButtonClick="killServer"
      @CloseButtonClick="dlgKill = false"
      @Closed="dlgKill = false">
      <WinTextBlock Text="强制关闭会立刻结束服务器,不等待保存,未保存的数据可能丢失。建议优先使用「关闭服务器」正常关闭。"
                    FontSize="14" TextWrapping="Wrap" />
    </WinContentDialog>

    <!-- 生成启动脚本:默认只预览(不落盘),「保存到服务器」才写 start.sh/start.bat。
         与 Windows 版 GenRunScript 一致 —— 桌面版只在只读框里显示脚本,不覆盖用户的文件。
         「复制」是对话框内的动作,复制完对话框必须继续开着等「保存到服务器」。 -->
    <WinContentDialog
      v-if="canWrite && dlgRunScript"
      :IsOpen="dlgRunScript"
      Title="生成启动脚本"
      PrimaryButtonText="保存到服务器"
      SecondaryButtonText="复制"
      CloseButtonText="关闭"
      DefaultButton="Primary"
      :CloseOnSecondary="false"
      @PrimaryButtonClick="saveRunScript"
      @SecondaryButtonClick="copyRunScript"
      @CloseButtonClick="dlgRunScript = false"
      @Closed="dlgRunScript = false">
      <WinTextBlock
        :Text="runScriptSaved ? `已保存到服务器目录: ${runScriptPath}` : '预览模式:尚未写入服务器目录。点「保存到服务器」才会写入 start.sh / start.bat。'"
        FontSize="12" Opacity="0.75" TextWrapping="Wrap" />
      <WinTextBlock v-if="runScriptHint" :Text="runScriptHint" FontSize="12" Opacity="0.9" TextWrapping="Wrap" />
      <textarea class="script-box" readonly spellcheck="false" :value="runScriptText" />
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import WinTextBlock from '../../wui/WinTextBlock.vue'
import WinButton from '../../wui/WinButton.vue'
import WinTextBox from '../../wui/WinTextBox.vue'
import WinComboBox from '../../wui/WinComboBox.vue'
import WinToggleSwitch from '../../wui/WinToggleSwitch.vue'
import WinContentDialog from '../../wui/WinContentDialog.vue'
import { apiGet, apiPost } from '../../api'
import { canWrite } from '../../auth'
import { errText } from '../netGuard'
import { copyTextToClipboard } from '../../copyText'
import { useSwStore } from './swStore'
import { fmtBps, fmtMemMb, hhmmss } from './serverFormat'
import { CONFIG_GROUP_ORDER, buildConfigRow, enumIndex, isRowModified, type ConfigRow } from './configLabels'

const store = useSwStore()

// 概览:资源监控(后端中心历史,最近 10 分钟) + 玩家 + 模组 + 配置
const CHART_W = 600
const CHART_H = 64
const accentColor = '#005fb8'
const hover = ref<{ key: string; text: string; px: number } | null>(null)

const memMax = computed(() => Math.max(128, ...store.procHist.map((p) => p.mem_mb)))
const netMax = computed(() => Math.max(1024, ...store.netHist.map((p) => p.down)))

// 折线坐标(与 Windows UpdateCharts 一致:1px 内缩 + 上下 2px 留白)。
function chartPoints(values: number[], max: number) {
  const n = values.length
  if (!n) return ''
  const denom = n > 1 ? n - 1 : 1
  return values.map((v, i) => {
    const x = 1 + ((CHART_W - 2) * i) / denom
    const y = CHART_H - 2 - (CHART_H - 4) * Math.min(1, Math.max(0, v / (max || 1)))
    return `${x.toFixed(1)},${y.toFixed(1)}`
  }).join(' ')
}
function chartArea(values: number[], max: number) {
  const line = chartPoints(values, max)
  if (!line) return ''
  return `1,${CHART_H - 2} ${line} ${CHART_W - 1},${CHART_H - 2}`
}

const monRows = computed(() => {
  const alive = store.procAlive
  const cpu = store.procHist.map((p) => p.cpu)
  const mem = store.procHist.map((p) => p.mem_mb)
  const net = store.netHist.map((p) => p.down)
  return [
    {
      key: 'cpu', icon: '\uE950', label: 'CPU', sub: '进程占用',
      value: alive ? Math.round(store.live.cpu) + '%' : '-',
      points: alive ? chartPoints(cpu, 100) : '', area: alive ? chartArea(cpu, 100) : '',
    },
    {
      key: 'mem', icon: '\uEDA2', label: '内存',
      sub: alive ? '进程占用 ' + Math.round(store.live.memPct) + '%' : '进程占用',
      value: alive ? fmtMemMb(store.live.memMb) : '-',
      points: alive ? chartPoints(mem, memMax.value) : '', area: alive ? chartArea(mem, memMax.value) : '',
    },
    {
      key: 'net', icon: '\uE968', label: '网络',
      sub: alive ? '上传 ' + fmtBps(store.live.netUp) : '系统收发',
      value: alive ? fmtBps(store.live.netDown) : '-',
      points: alive ? chartPoints(net, netMax.value) : '', area: alive ? chartArea(net, netMax.value) : '',
    },
  ]
})

// 悬停气泡:显示该点精确值与时间戳(Windows attachChartHover)。
function onChartHover(e: MouseEvent, key: string) {
  if (!store.procAlive) { hover.value = null; return }
  const rect = (e.currentTarget as HTMLElement).getBoundingClientRect()
  const ratio = Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width))
  const px = Math.min(Math.max(ratio * rect.width - 60, 0), Math.max(0, rect.width - 150))
  if (key === 'net') {
    const list = store.netHist
    if (!list.length) return
    const idx = Math.min(list.length - 1, Math.round(ratio * (list.length - 1)))
    hover.value = { key, text: `下载 ${fmtBps(list[idx].down)} @ ${hhmmss(list[idx].t)}`, px }
    return
  }
  const list = store.procHist
  if (!list.length) return
  const idx = Math.min(list.length - 1, Math.round(ratio * (list.length - 1)))
  const p = list[idx]
  hover.value = {
    key,
    text: key === 'cpu'
      ? `CPU ${Math.round(p.cpu)}% @ ${hhmmss(p.t)}`
      : `内存 ${fmtMemMb(p.mem_mb)} @ ${hhmmss(p.t)}`,
    px,
  }
}

const configSort = ref(0)
const configSortItems = ['文件顺序（桌面版）', '已修改优先']
function onConfigSortChange(i: number) { configSort.value = i < 0 ? 0 : i }
const configRows = computed<ConfigRow[]>(() => {
  const rows = store.configOrder.map((key) => buildConfigRow(key, store.configMeta, store.props))
  if (configSort.value === 1) {
    return [...rows].sort((a, b) => Number(b.modified) - Number(a.modified))
  }
  return rows
})
const configSections = computed(() => {
  const byGroup = new Map<string, ConfigRow[]>()
  for (const row of configRows.value) {
    const list = byGroup.get(row.group) ?? []
    list.push(row)
    byGroup.set(row.group, list)
  }
  const names = [...CONFIG_GROUP_ORDER.filter((g) => byGroup.has(g))]
  return names.map((name) => {
    const rows = byGroup.get(name) ?? []
    return { name, rows, modifiedCount: rows.filter((r) => isModified(r)).length }
  })
})
function isModified(row: ConfigRow): boolean {
  return isRowModified(row, store.configMeta, store.props)
}
// 当前值在枚举表里的下标(-1 = 不认识,该行改用文本框,别丢值)。
function enumIndexOf(row: ConfigRow) {
  return enumIndex(row, store.props)
}
function toggleConfigBool(row: { key: string }) {
  store.setProp(row.key, store.props[row.key] === 'true' ? 'false' : 'true')
}

async function openDir() {
  store.status = ''
  try {
    const r = await apiGet<{ dir: string }>(`/api/servers/${encodeURIComponent(store.name)}/dir`)
    store.dirPath = r.dir
    const copied = await copyTextToClipboard(r.dir, { label: '服务器目录路径' })
    store.status = copied.ok
      ? '服务器目录(Web 版无法打开资源管理器,已复制该路径): ' + r.dir
      : copied.message + '\n服务器目录: ' + r.dir
  } catch (e) {
    store.status = errText(e)
  }
}
async function backupServer() {
  store.status = ''
  try {
    const r = await apiPost<{ backup: string }>(`/api/servers/${encodeURIComponent(store.name)}/backup`, {})
    store.status = `已备份: ${r.backup}`
  } catch (e) { store.status = errText(e) }
}
async function backupSaves() {
  store.status = ''
  try {
    const r = await apiPost<{ backup: string }>(`/api/servers/${encodeURIComponent(store.name)}/backup`, { saves: true })
    store.status = `已备份存档: ${r.backup}`
  } catch (e) { store.status = errText(e) }
}

// 生成启动脚本:默认**只预览**(dry_run=true,后端不写文件),要真写盘必须再点
// 「保存到服务器」(saveRunScript → dry_run=false)。核心文件名为空时先给出可行动的中文提示,
// 不让后端生成 `-jar  nogui` 这种不可用脚本再在 UI 上提示「已保存」。
const dlgKill = ref(false)
const dlgRunScript = ref(false)
const runScriptText = ref('')
const runScriptHint = ref('')
const runScriptSaved = ref(false)
const runScriptPath = ref('')
function coreMissingMessage(): string {
  const t = store.serverType
  if (t === 'steam') {
    return '该服务器还没有部署完成(缺少启动程序),请先到「Steam 游戏服」页部署服务端,再生成启动脚本'
  }
  if (t === 'custom' || t === 'external') {
    return '未设置启动程序/脚本,请到「服务器设置」里指定启动命令'
  }
  return '该服务器还没有核心文件,请先在「核心下载」安装或指定核心'
}
function coreMissing(): boolean {
  // 基岩版例外:后端对 BDS 有缺省可执行名 bedrock_server,不会生成不可用脚本。
  if ((store.rec?.server_type || '').toLowerCase() === 'bedrock') return false
  return !(store.rec?.core_file_name || '').trim()
}
async function genRunScript() {
  store.status = ''
  if (store.scriptLaunched) {
    store.dlgOpError = {
      title: '无法生成启动脚本',
      message: `该服务器使用自带的启动脚本「${store.rec?.core_file_name || 'start.sh'}」启动,`
        + '生成脚本会覆盖这个文件并导致服务器无法启动。\n'
        + '请改用「编辑配置文件」直接修改启动脚本,或使用「快捷终端」手动执行。',
    }
    return
  }
  if (coreMissing()) {
    store.dlgOpError = { title: '无法生成启动脚本', message: coreMissingMessage() }
    store.status = '无法生成启动脚本:' + coreMissingMessage()
    return
  }
  try {
    const r = await apiPost<{ sh?: string; 'start.sh'?: string }>(
      `/api/servers/${encodeURIComponent(store.name)}/runscript`, { dry_run: true })
    runScriptPath.value = r['start.sh'] ?? ''
    // 后端两种模式都返回脚本正文;老后端(无 sh 字段)回退到回读服务器文件。
    runScriptText.value = r.sh ?? (await readRunScript())
    runScriptSaved.value = false
    runScriptHint.value = ''
    store.status = '已生成启动脚本预览(未写入服务器目录)'
    dlgRunScript.value = true
  } catch (e) { store.status = errText(e) }
}
async function saveRunScript() {
  if (store.scriptLaunched) { genRunScript(); return } 
  if (coreMissing()) {
    store.dlgOpError = { title: '保存启动脚本失败', message: coreMissingMessage() }
    store.status = '无法保存启动脚本:' + coreMissingMessage()
    return
  }
  try {
    const r = await apiPost<{ sh?: string; 'start.sh'?: string }>(
      `/api/servers/${encodeURIComponent(store.name)}/runscript`, { dry_run: false })
    runScriptPath.value = r['start.sh'] ?? runScriptPath.value
    if (r.sh) runScriptText.value = r.sh
    runScriptSaved.value = true
    store.status = `已保存启动脚本: ${runScriptPath.value}`
  } catch (e) {
    store.status = errText(e)
    store.dlgOpError = { title: '保存启动脚本失败', message: errText(e) }
  }
}
async function readRunScript() {
  for (const p of ['start.sh', 'start.bat']) {
    try {
      const r = await apiGet<{ content: string }>(`/api/servers/${encodeURIComponent(store.name)}/file?path=${encodeURIComponent(p)}`)
      if (r.content) return r.content
    } catch {  }
  }
  return ''
}
async function copyRunScript() {
  const r = await copyTextToClipboard(runScriptText.value, { label: '启动脚本' })
  runScriptHint.value = r.message
  store.status = r.ok ? '已复制启动脚本' : r.message
}
async function killServer() {
  dlgKill.value = false
  store.busyOp = true
  store.status = ''
  store.lastOpError = ''
  try {
    await apiPost(`/api/servers/${encodeURIComponent(store.name)}/kill`)
    store.status = '已强制关闭服务器'
    await store.waitRuntime('stopped')
  } catch (e) {
    const msg = errText(e)
    store.status = msg
    store.lastOpError = msg
    store.dlgOpError = { title: '强制关闭失败', message: msg }
  } finally {
    store.busyOp = false
    await store.loadRecord()
    void store.refreshRuntime()
  }
}
</script>

<style scoped>
.sw-body { flex: 1; min-height: 0; overflow: auto; display: flex; gap: 16px; }
.ov-left { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 12px; }
.mon-card {
  display: flex; flex-direction: column; gap: 12px; padding: 16px; border-radius: 8px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.mon-row { display: flex; align-items: center; gap: 16px; }
.mon-info { min-width: 160px; flex: 0 0 auto; display: flex; flex-direction: column; gap: 2px; }
.mon-head { display: flex; align-items: center; gap: 8px; }
.mon-icon { font-size: 16px; font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif; }
.mon-chart { position: relative; flex: 1; min-width: 0; }
.chart { width: 100%; height: 64px; display: block; }
.tip {
  position: absolute; top: -6px; transform: translateY(-100%);
  background: #202020; color: #fff; font-size: 12px; border-radius: 4px;
  padding: 4px 8px; white-space: nowrap; pointer-events: none;
}
.info-panel {
  display: grid; gap: 16px; padding: 12px 16px; border-radius: 8px;
  grid-template-columns: minmax(150px, 1fr) minmax(190px, 1fr) minmax(420px, 1.7fr);
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.info-col { min-width: 0; }
.player-list, .mod-list { max-height: 260px; overflow: auto; display: flex; flex-direction: column; gap: 4px; margin-top: 6px; }
.player-row, .mod-row { display: flex; align-items: center; gap: 6px; }
/* 已禁用(.lock)的资源:整行降透明度 + 删除线 + 「已禁用」徽标
   (桌面端 ServerOverviewPageStats.cpp 的同一处理)。 */
.mod-row.is-disabled { opacity: 0.62; }
.avatar { font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif; font-size: 15px; opacity: 0.75; }
.avatar-img { width: 30px; height: 30px; border-radius: 4px; display: block; background: var(--ctrl-fill-secondary, #f0f0f0); }
.config-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
.config-actions { display: flex; align-items: center; gap: 8px; }
.config-grid { max-height: 260px; overflow: auto; display: flex; flex-direction: column; gap: 4px; margin-top: 6px; }
.config-group {
  display: flex; align-items: center; justify-content: space-between; gap: 8px;
  margin-top: 8px; padding-bottom: 2px; font-size: 12px; font-weight: 600; opacity: 0.85;
  /* 分组分隔线:原来复用了卡片描边令牌并另给 #ededed 兜底(同一条规则里两个值,
     浅色下实际渲染 #EDEDED)。改用分隔线令牌:浅色 rgba(0,0,0,0.06) 叠在浅色卡片上
     ≈ #EDEDED(不变),深色 rgba(255,255,255,0.08)。 */
  border-bottom: 1px solid var(--divider-stroke-color-default, #ededed);
}
.config-group:first-child { margin-top: 0; }
.config-mod { font-size: 11px; font-weight: 400; color: #9D5D00; }
.config-row { display: flex; align-items: center; gap: 10px; }
.config-row.is-modified .config-label { color: #9D5D00; }
.ov-ops { width: 190px; flex: 0 0 auto; display: flex; flex-direction: column; gap: 8px; padding-top: 26px; }
.steam-ports {
  display: flex; flex-direction: column; gap: 4px; padding: 12px; border-radius: 8px; width: 160px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.script-box {
  width: 100%; height: 320px; padding: 8px; border-radius: 6px; resize: vertical;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  font-family: Consolas, monospace; font-size: 12px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  color: var(--text-primary, #1b1b1b);
}
</style>
