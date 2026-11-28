<template>
  <div class="sw-body cmd-body">
    <div class="cmd-main">
      <!-- 实时流不可用时(连接额度被占满/后端旧版本)这里会说明已改成每秒轮询,
           而不是让用户对着一个"不刷新、也没提示"的控制台。 -->
      <div v-if="store.streamNotice" class="stream-notice" data-sw-streamnotice="1">{{ store.streamNotice }}</div>
      <div class="console-out" ref="consoleEl">
        <div v-for="(line, i) in store.consoleLines" :key="i" class="console-line"
             :class="lineClass(line)">{{ displayLine(line) }}</div>
      </div>
      <div v-if="canWrite" class="console-cmd">
        <WinTextBox ref="cmdInput" v-model:Text="cmd"
                    PlaceholderText="输入指令，回车发送 (↑↓ 浏览历史)" MinWidth="360"
                    @keydown="onCmdKeydown" />
        <WinComboBox :ItemsSource="sendModes" :SelectedIndex="sendMode" MinWidth="76"
                     @update:SelectedIndex="(i: number) => (sendMode = i)" />
        <WinButton MinWidth="72" @click="sendCmd">发送</WinButton>
      </div>
    </div>
    <div v-if="!store.isSteam && canWrite" class="quick-menu">
      <WinTextBlock Text="快捷菜单:" FontSize="13" IsSemiBold Margin="0,0,0,4" />
      <WinCheckBox class="qm-check" v-model:IsChecked="colorize" Content="CCGSL 着色翻译" />
      <WinComboBox :ItemsSource="difficultyItems" :SelectedIndex="store.difficultyIndex"
                   PlaceholderText="游戏难度" @update:SelectedIndex="onDifficultyChanged" />
      <WinButton class="qm-btn" Height="30" @click="openQuick('gamemode')">游戏模式</WinButton>
      <WinButton class="qm-btn" Height="30" @click="openQuick('whitelist')">白名单</WinButton>
      <WinButton class="qm-btn" Height="30" @click="openQuick('op')">管理员</WinButton>
      <WinButton class="qm-btn" Height="30" @click="openQuick('kick')">踢人</WinButton>
      <WinButton class="qm-btn" Height="30" @click="openQuick('ban')">封禁</WinButton>
      <WinButton class="qm-btn" Height="30" @click="quickSave">保存存档</WinButton>
      <WinButton class="qm-btn" Height="30" @click="openStop">关闭服务器</WinButton>
      <WinButton class="qm-btn" Height="30" @click="openForceStop">强制关闭</WinButton>
      <WinButton class="qm-btn" Height="30" @click="quickAnalyze">错误分析</WinButton>
    </div>

    <WinContentDialog
      v-if="dlgNotRunning"
      :IsOpen="dlgNotRunning"
      Title="提示"
      CloseButtonText="确定"
      @CloseButtonClick="dlgNotRunning = false"
      @Closed="dlgNotRunning = false">
      <WinTextBlock Text="服务器并未开启" FontSize="14" />
    </WinContentDialog>

    <WinContentDialog
      v-if="canWrite && dlgStop"
      :IsOpen="dlgStop"
      Title="关闭服务器"
      PrimaryButtonText="确定"
      CloseButtonText="取消"
      DefaultButton="Primary"
      @PrimaryButtonClick="stopServerCmd"
      @CloseButtonClick="dlgStop = false"
      @Closed="dlgStop = false">
      <WinTextBlock Text="确定要关闭服务器吗？" FontSize="14" />
    </WinContentDialog>

    <WinContentDialog
      v-if="canWrite && dlgForceStop"
      :IsOpen="dlgForceStop"
      Title="强制关闭"
      PrimaryButtonText="确定"
      CloseButtonText="取消"
      DefaultButton="Primary"
      @PrimaryButtonClick="forceStopCmd"
      @CloseButtonClick="dlgForceStop = false"
      @Closed="dlgForceStop = false">
      <WinTextBlock Text="确定要强制关闭服务器吗？此操作不会保存存档。" FontSize="14" TextWrapping="Wrap" />
    </WinContentDialog>

    <WinContentDialog
      v-if="canWrite && dlgCmd"
      :IsOpen="!!dlgCmd"
      :Title="dlgCmd.title"
      PrimaryButtonText="确定"
      CloseButtonText="取消"
      DefaultButton="Primary"
      @PrimaryButtonClick="confirmQuickCmd"
      @CloseButtonClick="dlgCmd = null"
      @Closed="dlgCmd = null">
      <div class="quick-dlg">
        <WinComboBox v-if="dlgCmd.kind === 'gamemode'" :ItemsSource="modeItems" :SelectedIndex="dlgMode"
                     MinWidth="280" @update:SelectedIndex="(i: number) => (dlgMode = i)" />
        <WinComboBox v-if="dlgActionItems.length" :ItemsSource="dlgActionItems" :SelectedIndex="dlgAction"
                     MinWidth="280" @update:SelectedIndex="(i: number) => (dlgAction = i)" />
        <WinTextBox v-model:Text="dlgPlayer" PlaceholderText="玩家名" MinWidth="280" />
      </div>
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import WinTextBlock from '../../wui/WinTextBlock.vue'
import WinButton from '../../wui/WinButton.vue'
import WinTextBox from '../../wui/WinTextBox.vue'
import WinComboBox from '../../wui/WinComboBox.vue'
import WinCheckBox from '../../wui/WinCheckBox.vue'
import WinContentDialog from '../../wui/WinContentDialog.vue'
import { apiPost } from '../../api'
import { canWrite } from '../../auth'
import { errText } from '../netGuard'
import { requestAnalyzeOnTab } from '../../aiAnalyzeNav'
import { useSwStore } from './swStore'

const store = useSwStore()

// 终端:控制台按行渲染 + 200ms 合并刷新(Windows FlushPending 定时器)
// 行缓冲与 SSE 订阅归外壳(切页/可见性要就地开关),这里只负责渲染与输入。
const consoleEl = ref<HTMLElement | null>(null)
const cmdInput = ref<{ Focus?: () => void } | null>(null)
const cmd = ref('')
const colorize = ref(true)
const cmdHistory = ref<string[]>([])
const historyIndex = ref(-1)

// 日志中文翻译表(ServerCommandPageDetail.h:27-49,逐条替换全部出现处)。
const lineTranslations: [string, string][] = [
  ['Preparing spawn area', '准备生成点区域中'],
  ['Done (', '完成 ('],
  ['For help, type "help"', '输入 "help" 获取帮助'],
  ['Starting minecraft server version', '正在启动 Minecraft 服务器版本'],
  ['Stopping server', '正在关闭服务器'],
  ['Saving chunks for level', '正在保存区块'],
  ['EULA', '最终用户许可协议'],
  ['Starting Minecraft server on', '正在启动 Minecraft 服务器'],
  ['Preparing level', '正在准备世界'],
  ['Loading properties', '正在加载配置'],
]
function translateLine(line: string) {
  let out = line
  for (const [from, to] of lineTranslations) out = out.split(from).join(to)
  return out
}
function displayLine(line: string) {
  return colorize.value ? translateLine(line) : line
}
function lineClass(line: string) {
  if (!colorize.value) return ''
  const l = line.toLowerCase()
  if (l.includes('severe') || l.includes('error')) return 'ln-err'
  if (l.includes('warn')) return 'ln-warn'
  if (l.includes('info')) return 'ln-info'
  if (l.includes('debug')) return 'ln-debug'
  return ''
}

// 快捷菜单(与 Windows 版 ServerCommandPage 一致)
// 传输方式下拉顺序与 Windows 一致(自动/RCON/传统);后端 POST /command 接收字符串模式。
const sendModes = [{ Content: '自动' }, { Content: 'RCON' }, { Content: '传统' }]
const sendModeValues = ['auto', 'rcon', 'traditional']
const sendMode = ref(0)
const sendModeValue = computed(() => sendModeValues[sendMode.value] ?? 'auto')
const difficultyValues = ['peaceful', 'easy', 'normal', 'hard']
const difficultyItems = ['和平', '简单', '普通', '困难'].map((label) => ({ Content: label }))
let difficultyInit = false
const modeItems = ['生存', '创造', '冒险', '旁观'].map((label) => ({ Content: label }))
const modeValues = ['survival', 'creative', 'adventure', 'spectator']
const dlgMode = ref(0)
const dlgPlayer = ref('')
const dlgAction = ref(0)
const dlgCmd = ref<{ kind: 'gamemode' | 'whitelist' | 'op' | 'kick' | 'ban'; title: string } | null>(null)
const dlgStop = ref(false)
const dlgForceStop = ref(false)
const dlgNotRunning = ref(false)
const dlgActionItems = computed(() => {
  const kind = dlgCmd.value?.kind
  if (kind === 'whitelist' || kind === 'op') return ['添加', '删除'].map((label) => ({ Content: label }))
  if (kind === 'ban') return ['封禁', '解禁'].map((label) => ({ Content: label }))
  return []
})

function openQuick(key: string) {
  const titles: Record<string, string> = {
    gamemode: '游戏模式', whitelist: '白名单', op: '管理员', kick: '踢人', ban: '封禁',
  }
  if (key === 'save' || key === 'stop' || key === 'kill' || key === 'analyze') return
  const title = titles[key]
  if (!title) return
  dlgPlayer.value = ''
  dlgAction.value = 0
  dlgMode.value = 0
  dlgCmd.value = { kind: key as 'gamemode' | 'whitelist' | 'op' | 'kick' | 'ban', title }
}
// 快捷菜单命令:每条分支都先确认服务器在运行(Windows EnsureRunning)。
function confirmQuickCmd() {
  const q = dlgCmd.value
  if (!q) return
  const player = dlgPlayer.value.trim()
  dlgCmd.value = null
  if (!player) return
  let line = ''
  switch (q.kind) {
    case 'gamemode': line = 'gamemode ' + modeValues[dlgMode.value < 0 ? 0 : dlgMode.value] + ' ' + player; break
    case 'whitelist': line = 'whitelist ' + (dlgAction.value === 0 ? 'add' : 'remove') + ' ' + player; break
    case 'op': line = (dlgAction.value === 0 ? 'op' : 'deop') + ' ' + player; break
    case 'kick': line = 'kick ' + player; break
    case 'ban': line = (dlgAction.value === 0 ? 'ban' : 'pardon') + ' ' + player; break
  }
  if (line) void sendCommand(line)
}
function onDifficultyChanged(i: number) {
  store.difficultyIndex = i
  if (difficultyInit || i < 0 || i >= difficultyValues.length) return
  void sendCommand('difficulty ' + difficultyValues[i])
}
function syncDifficulty() {
  const v = (store.props.difficulty || '').trim().toLowerCase()
  const idx = difficultyValues.indexOf(v)
  if (idx < 0) return
  difficultyInit = true
  store.difficultyIndex = idx
  void nextTick(() => { difficultyInit = false })
}
watch(() => store.props.difficulty, () => { syncDifficulty() }, { immediate: true })
function quickSave() {
  void sendCommand('save-all')
}
function quickAnalyze() {
  if (!store.tabs.some((t) => t.Tag === 'ai')) return
  // 切页签 + 登记"到了之后自动发起一次":发起、条款门、跨窗口跳转都只有 ServerAiTab 那一份,
  // 这里不复制一遍(否则条款门会被绕过)。
  requestAnalyzeOnTab()
  store.tab = 'ai'
}
// 关闭 / 强制关闭:先确认在运行,再二次确认(Windows StopButton_Click / KillButton_Click)。
async function openStop() {
  if (await ensureRunning()) dlgStop.value = true
}
async function openForceStop() {
  if (await ensureRunning()) dlgForceStop.value = true
}
function stopServerCmd() {
  dlgStop.value = false
  void store.stopFromConsole('关闭服务器失败', false)
}
function forceStopCmd() {
  dlgForceStop.value = false
  void store.stopFromConsole('强制关闭失败', true)
}
async function ensureRunning() {
  await store.loadRecord()
  if (store.rec?.running) return true
  store.appendConsole('[CCGSL | 提示]: 服务器未在运行。')
  dlgNotRunning.value = true
  return false
}
async function sendCommand(line: string) {
  if (!(await ensureRunning())) return false
  try {
    await apiPost(`/api/servers/${encodeURIComponent(store.name)}/command`, {
      command: line, mode: sendModeValue.value,
    })
    return true
  } catch (e) {
    store.status = errText(e)
    return false
  }
}
// 发送:仅在真正送出成功后写入历史(Windows Send)。
async function sendCmd() {
  const line = cmd.value.trim()
  if (!line) return
  const ok = await sendCommand(line)
  if (!ok) return
  cmdHistory.value.push(line)
  if (cmdHistory.value.length > 100) cmdHistory.value.shift()
  historyIndex.value = -1
  cmd.value = ''
}

function onCmdKeydown(e: KeyboardEvent) {
  if (e.key === 'Enter') {
    void sendCmd()
    return
  }
  if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return
  e.preventDefault()
  const h = cmdHistory.value
  if (!h.length) return
  if (e.key === 'ArrowUp') {
    historyIndex.value = historyIndex.value < 0 ? h.length - 1 : Math.max(0, historyIndex.value - 1)
  } else {
    if (historyIndex.value < 0) return
    historyIndex.value = Math.min(h.length - 1, historyIndex.value + 1)
  }
  cmd.value = historyIndex.value >= 0 ? h[historyIndex.value] : ''
}
// 打开标签页时自动聚焦指令输入框(Windows CommandInput().Focus())。
function focusCmdInput() {
  void nextTick(() => cmdInput.value?.Focus?.())
}
// 进入本页签时聚焦输入框(拆分前由外壳在 watch(tab) / onMounted 里调用)。
watch(() => store.tab, (t) => { if (t === 'command') focusCmdInput() }, { immediate: true })
// 行缓冲与 200ms 合并刷新留在外壳(SSE 生命周期),但「自动滚到底」必须打在真实元素上:
// 把回调登记给外壳,由它在原来那处 nextTick 里调用 —— 滚动时机与拆分前逐帧一致。
onMounted(() => { store.registerConsoleScroll(() => { const el = consoleEl.value; if (el) el.scrollTop = el.scrollHeight }) })
onBeforeUnmount(() => { store.registerConsoleScroll(null) })
</script>

<style scoped>
.stream-notice {
  padding: 6px 10px; margin-bottom: 6px;
  border: 1px solid #F0D8A8; border-radius: 6px;
  background: #FFF8ED; color: #9A5B00; font-size: 12px;
}
.sw-body { flex: 1; min-height: 0; overflow: auto; display: flex; gap: 16px; }
.console-out {
  flex: 1; min-height: 260px; overflow: auto; padding: 10px; border-radius: 8px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  color: var(--text-primary, #1b1b1b);
  font-family: Consolas, monospace; font-size: 13px;
  white-space: pre;
}
.console-line { white-space: pre; }
.console-cmd { display: flex; gap: 8px; margin-top: 8px; }
.cmd-body { display: flex; gap: 14px; }
.cmd-main { flex: 1; min-width: 0; display: flex; flex-direction: column; }
.quick-menu { width: 125px; flex: 0 0 auto; display: flex; flex-direction: column; gap: 4px; padding-top: 2px; }
.quick-menu .qm-btn { width: 100%; min-height: 30px; }
.quick-menu .qm-check { min-height: 30px; }
.quick-dlg { display: flex; flex-direction: column; gap: 8px; min-width: 300px; }
.ln-err { color: #D62715; }
.ln-warn { color: #C48B21; }
.ln-info { color: #34B960; }
.ln-debug { color: #167AE8; }
</style>
