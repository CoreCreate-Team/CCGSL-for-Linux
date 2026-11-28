<template>
  <div class="page">
    <!-- Java 标记(自绘 SVG 咖啡杯 + 蒸汽)只在这里定义一次,下面三处 <use> 复用:
         页头 / 每个版本卡片 / 「已检测到的 Java」每一行。
         为什么自绘而不是引第三方位图:Oracle 的 Java 徽标是注册商标,随包分发有许可风险;
         而随包的 CCGSLIcons 图标字体里没有 coffee/Java 相关字形(103 个码位全是通用
         Fluent 图标,见 scripts/icon-map.json 与 assets/Fonts/README.md),所以用
         「语义化咖啡杯 + 旁边始终有 'Java' 文字」的做法,不搬运任何商标图形。 -->
    <svg class="java-sprite" aria-hidden="true" focusable="false" width="0" height="0">
      <symbol id="ccgsl-java-cup" viewBox="0 0 24 24">
        <g fill="none" stroke="currentColor" stroke-width="1.9"
           stroke-linecap="round" stroke-linejoin="round">
          <path d="M3.4 8.6h13.2v4.5a5.5 5.5 0 0 1-5.5 5.5h-2.2a5.5 5.5 0 0 1-5.5-5.5z" />
          <path d="M16.6 10.3h1.3a2.8 2.8 0 0 1 0 5.6h-1.3" />
          <path d="M2.9 21.1h17.2" />
        </g>
        <!-- 蒸汽用 Java 经典的橙(#E76F00,可用 --java-steam-color 改);杯身用
             currentColor —— 容器(.java-tile/.logo)给的是白色底 + Java 蓝 #5382BB,
             白底不随主题反转,所以浅色/深色主题下对比度都稳定(蓝:白 ≈ 4.0:1,
             橙:白 ≈ 3.2:1,都高于图形元素要求的 3:1)。 -->
        <g fill="none" stroke="var(--java-steam-color, #E76F00)" stroke-width="1.9"
           stroke-linecap="round" stroke-linejoin="round">
          <path d="M8.6 2.9c-1.3 1.5 1.3 2.5 0 4.1" />
          <path d="M12.6 2.9c-1.3 1.5 1.3 2.5 0 4.1" />
        </g>
      </symbol>
    </svg>

    <ReadOnlyNotice Text="当前账号为只读;安装 Java 需要管理员。" />
    <div class="page-head">
      <span class="java-tile java-tile-lg" aria-hidden="true">
        <svg class="java-cup" viewBox="0 0 24 24" data-java-icon="page"><use href="#ccgsl-java-cup" /></svg>
      </span>
      <WinTextBlock Text="Java 下载" FontSize="28" IsSemiBold />
    </div>
    <WinTextBlock Text="开服需要 Java 运行环境。选择软件来源,点击版本卡片即可自动识别系统、下载安装并配置 PATH。"
                  Opacity="0.7" Margin="0,6,0,16" TextWrapping="Wrap" />

    <div class="toolbar">
      <WinTextBlock Text="Java 软件来源" FontSize="12" Opacity="0.8" />
      <WinComboBox :ItemsSource="sources" :SelectedIndex="sourceIndex" MinWidth="220"
                   @update:SelectedIndex="onSourceChange" />
      <div class="arch">
        <span class="glyph arch-glyph" aria-hidden="true">{{ '\uE9D9' }}</span>
        <WinTextBlock :Text="'自动识别: ' + platform" FontSize="12" Opacity="0.8" />
      </div>
      <WinButton Content="Oracle 官网" @click="openOracle" />
      <WinButton Content="重新检测" :IsEnabled="!(installing)" @click="reload" />
    </div>
    <WinTextBlock class="dim status" :Text="statusText" TextWrapping="Wrap" />
    <WinTextBlock v-if="err" class="err" :Text="err" FontSize="12" TextWrapping="Wrap" />

    <!-- 后台运行提示行(问题1修复):点了「后台运行」后弹窗必须保持关闭,
         但用户仍要能看见任务在跑、进度多少,并能再次点开进度弹窗或直接取消。 -->
    <div v-if="installing && bgMode" class="bg-hint">
      <span class="glyph bg-glyph" aria-hidden="true">{{ '\uE896' }}</span>
      <div class="bg-main">
        <WinTextBlock class="bg-text" :Text="bgLine" FontSize="12" TextWrapping="Wrap" />
        <WinProgressBar class="bg-bar" :Value="progressValue" :IsIndeterminate="progressIndeterminate" />
      </div>
      <WinButton Content="查看进度" FontSize="12" @click="reopenProgress" />
      <WinButton v-if="canWrite" Content="取消下载" FontSize="12" :IsEnabled="installing && !cancelling" @click="cancelFromHint" />
    </div>

    <!-- 芯创云网盘:版本卡片一键下载(对应 Windows OpenlistPanel) -->
    <div v-if="source === 'openlist'" class="openlist-head">
      <WinTextBlock Text="芯创云 · 版本卡片(一键下载)" FontSize="14" IsSemiBold />
      <WinButton Content="打开网页" @click="openOpenlist" />
    </div>

    <!-- 版本卡片:52×52 图标 + 标题/描述 + 强调色「下载安装」按钮;点击卡片本体同样安装 -->
    <div class="cards">
      <div v-for="c in cards" :key="c.key" class="card" :title="c.buttonName" @click="canWrite && startInstall(c)">
        <div class="card-main">
          <div class="logo" aria-hidden="true">
            <svg class="java-cup logo-cup" viewBox="0 0 24 24" data-java-icon="card"><use href="#ccgsl-java-cup" /></svg>
          </div>
          <div class="texts">
            <WinTextBlock :Text="c.title" FontSize="16" IsSemiBold />
            <WinTextBlock class="dim" :Text="c.desc" FontSize="11" TextWrapping="Wrap" MaxLines="3" />
          </div>
        </div>
        <WinButton v-if="canWrite" class="card-btn" Style="AccentButtonStyle" Content="下载安装" MinWidth="88"
                   :IsEnabled="!(installing)" :title="c.buttonName" @click.stop="startInstall(c)" />
      </div>
    </div>
    <WinTextBlock v-if="source === 'openlist'" class="dim openlist-status"
                  :Text="openlistStatus" FontSize="12" TextWrapping="Wrap" />

    <!-- 已检测到的 Java(Linux 版附加面板,Windows 无此面板)。
         每一行左侧都带 Java 标记(同一枚咖啡杯),分组标题旁也有,便于一眼分组。 -->
    <div class="list-head">
      <span class="java-tile java-tile-sm" aria-hidden="true">
        <svg class="java-cup" viewBox="0 0 24 24" data-java-icon="group"><use href="#ccgsl-java-cup" /></svg>
      </span>
      <WinTextBlock Text="已检测到的 Java" FontSize="16" IsSemiBold />
    </div>
    <div class="list">
      <div v-for="d in dets" :key="d.path" class="row">
        <span class="java-tile java-tile-sm" aria-hidden="true">
          <svg class="java-cup" viewBox="0 0 24 24" data-java-icon="row"><use href="#ccgsl-java-cup" /></svg>
        </span>
        <WinTextBlock class="d-major" :Text="'JDK ' + d.major" FontSize="14" IsSemiBold />
        <WinTextBlock class="d-version dim" :Text="d.version" FontSize="12" />
        <WinTextBlock class="d-path" :Text="d.path" FontSize="11" />
      </div>
      <WinTextBlock v-if="!dets.length" Text="未检测到 Java" Opacity="0.7" />
    </div>

    <!-- 下载进度(Windows StartDownload 弹窗:标题「下载中 - 文件名」,关闭按钮「后台运行」)
         进度由后台任务轮询 /api/java/install/status 驱动,总量已知时为确定态。 -->
    <WinContentDialog v-if="progressOpen" :IsOpen="progressOpen" :Title="progressTitle"
                      CloseButtonText="后台运行"
                      @CloseButtonClick="backgroundize" @Closed="backgroundize">
      <div class="dlg">
        <WinProgressBar :Value="progressValue" :IsIndeterminate="progressIndeterminate" />
        <WinTextBlock class="dim" :Text="progressStatus" TextWrapping="Wrap" />
        <WinButton v-if="canWrite" class="cancel-btn" Content="取消下载" HorizontalAlignment="Left"
                   :IsEnabled="installing && !cancelling" @click="cancelDownload" />
      </div>
    </WinContentDialog>

    <!-- 安装结果(Windows ShowResult 弹窗:标题「提示」,关闭按钮「确定」) -->
    <WinContentDialog v-if="resultOpen" :IsOpen="resultOpen" Title="提示" CloseButtonText="确定"
                      @CloseButtonClick="closeResult" @Closed="closeResult">
      <WinTextBlock class="result-body" :Text="resultMessage" FontSize="13" TextWrapping="Wrap" />
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import ReadOnlyNotice from '../components/ReadOnlyNotice.vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinButton from '../wui/WinButton.vue'
import WinComboBox from '../wui/WinComboBox.vue'
import WinProgressBar from '../wui/WinProgressBar.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import { apiGet, apiPost } from '../api'
import { canWrite } from '../auth'
import { POLL_MS } from '../pollIntervals'

interface Det { path: string; version: string; major: number }
interface OpenlistVersion { dir: string; major: number; label: string }
interface JavaCard {
  key: string
  title: string
  desc: string
  buttonName: string
  major: number
  dir?: string
}
// 后端 Java 安装后台任务状态(GET /api/java/install/status)。
interface JavaInstallStatus {
  status?: string
  pct?: number
  received?: number
  total?: number
  speed?: number
  message?: string
  error?: string
  java?: string
  name?: string
  major?: number
  source?: string
}

const ORACLE_URL = 'https://www.oracle.com/java/technologies/downloads/'
const OPENLIST_URL = 'https://openlist.coreyun.net/openlist/JAVA-JDK'

// 来源与顺序对齐 Windows SourceBox(Adoptium / Microsoft / 芯创云);
const sources = [
  { Content: 'Adoptium Temurin', value: 'adoptium' },
  { Content: 'Microsoft OpenJDK', value: 'microsoft' },
  { Content: '芯创云', value: 'openlist' },
]
const sourceIndex = ref(2)
const source = computed(() => sources[sourceIndex.value]?.value ?? 'adoptium')

// 主版本卡片:Adoptium 提供 8/11/17/21/25;Microsoft 不提供 8(Windows BuildCards)。
const MAJORS: Record<string, string[]> = {
  adoptium: ['8', '11', '17', '21', '25'],
  microsoft: ['11', '17', '21', '25'],
}

const dets = ref<Det[]>([])
const arch = ref('x64')
// platformLabel 是后端进程实际运行平台的显示名(如 "Linux aarch64" / "macOS arm64" /
// "Windows x64"),由 /api/health 的 os/arch 生成,不写死 Linux。
const platformLabel = ref('')
const err = ref('')

// osLabel 把 runtime.GOOS 变成用户看得懂的短名(未知值原样返回,不硬编码 Linux)。
function osLabel(raw: string) {
  switch ((raw || '').toLowerCase()) {
    case 'linux': return 'Linux'
    case 'darwin': return 'macOS'
    case 'windows': return 'Windows'
    case 'freebsd': return 'FreeBSD'
    default: return raw || ''
  }
}
// platform 优先用"系统 + 架构";拿不到系统名时只用架构(不猜系统)。
const platform = computed(() => {
  const parts = [platformLabel.value, arch.value].filter((x) => !!x)
  return parts.length ? parts.join(' ') : arch.value
})

// 芯创云版本卡片(首次切到该来源时加载,与 Windows LoadOpenlistCards 一致)。
const openlistVersions = ref<OpenlistVersion[]>([])
const openlistStatus = ref('正在加载版本列表…')
const openlistLoading = ref(false)
const openlistLoaded = ref(false)

const installing = ref(false)
const cancelling = ref(false)
const bgMode = ref(false)

const progressOpen = ref(false)
const progressTitle = ref('下载中')
const progressStatus = ref('正在下载…')
const progressValue = ref(0)
const progressIndeterminate = ref(true)

const installLabel = ref('')
const lastInstallSource = ref('')
//   - adoptium/microsoft:后端按运行平台(runtime.GOOS/GOARCH)选包 → 与本机一致;
//   - openlist(芯创云):固定 Linux x64(见 backend/internal/java/openlist.go)。
function pkgPlatformOf(src: string): string {
  return src === 'openlist' ? OPENLIST_PKG_PLATFORM : platform.value
}
const bgLine = ref('')

const resultOpen = ref(false)
const resultMessage = ref('')

// 安装后台任务的轮询句柄(500ms 一次,与后端进度采样节奏匹配)。
let pollTimer: number | undefined

function archLabel(raw: string) {
  switch (raw) {
    case '': return 'x64'
    case 'amd64': return 'x64'
    case 'arm64': return 'aarch64'
    case '386': return 'x86'
    default: return raw
  }
}

const majorCards = computed((): JavaCard[] => {
  const src = source.value
  const tag = src === 'microsoft' ? 'Microsoft' : 'Temurin'
  return (MAJORS[src] ?? MAJORS.adoptium).map((m) => ({
    key: src + ':' + m,
    title: `Java ${m} (LTS)`,
    desc: `${tag} · 自动识别 ${platform.value} · 点击下载安装并配置 PATH`,
    buttonName: `下载安装 Java ${m}`,
    major: Number(m),
  }))
})

const OPENLIST_PKG_PLATFORM = 'Linux x64'
const openlistHostNote = computed(() =>
  platform.value && platform.value !== OPENLIST_PKG_PLATFORM
    ? `(本机 ${platform.value} 无法直接运行)`
    : '')
const openlistCards = computed((): JavaCard[] => openlistVersions.value.map((v) => ({
  key: 'openlist:' + v.dir,
  title: v.label || `Java ${v.major}`,
  desc: `芯创云 · 安装包平台:${OPENLIST_PKG_PLATFORM}${openlistHostNote.value} · 点击下载安装并配置 PATH`,
  buttonName: `下载安装 OpenList Java ${v.major}`,
  major: v.major,
  dir: v.dir,
})))

const cards = computed(() => (source.value === 'openlist' ? openlistCards.value : majorCards.value))

const statusText = computed(() => {
  if (installing.value) {
    return bgMode.value
      ? 'Java 正在后台下载安装,进度见下方提示(可点「查看进度」回到弹窗)。'
      : '已有 Java 正在下载安装,请稍候…'
  }
  if (source.value === 'openlist') {
    return `芯创云:版本卡片一键下载(安装包固定为 ${OPENLIST_PKG_PLATFORM}${openlistHostNote.value})。`
  }
  return `共 ${majorCards.value.length} 个版本(点击卡片自动下载安装)`
})

function openOracle() {
  window.open(ORACLE_URL, '_blank', 'noopener')
}

function openOpenlist() {
  window.open(OPENLIST_URL, '_blank', 'noopener')
}

async function reload() {
  try {
    const r = await apiGet<{ available: Det[]; arch: string }>('/api/java')
    dets.value = r.available ?? []
    arch.value = archLabel(r.arch ?? '')
    err.value = ''
  } catch (e) {
    err.value = String(e)
  }
  await loadPlatform()
}

// loadPlatform 取后端真实平台(/api/health 的 os/arch)。读不到就留空:
async function loadPlatform() {
  try {
    const r = await apiGet<{ os?: string; arch?: string }>('/api/health')
    platformLabel.value = osLabel(r.os ?? '')
    if (r.arch) arch.value = archLabel(r.arch)
  } catch {
    platformLabel.value = ''
  }
}

async function loadOpenlist() {
  if (openlistLoading.value) return
  openlistLoading.value = true
  if (!openlistLoaded.value) openlistStatus.value = '正在加载版本列表…'
  try {
    const r = await apiGet<{ versions: OpenlistVersion[] }>('/api/java/openlist')
    openlistVersions.value = r.versions ?? []
    openlistLoaded.value = true
    openlistStatus.value = `共 ${openlistVersions.value.length} 个版本(点击卡片一键下载安装)`
  } catch (e) {
    openlistStatus.value = '加载失败: ' + String(e)
  } finally {
    openlistLoading.value = false
  }
}

function onSourceChange(i: number) {
  sourceIndex.value = i
  if (source.value === 'openlist') void loadOpenlist()
}

// MC 版本 → 该版本真正需要的 Java 主版本(镜像 backend/java.MinMajorForMcVersion)。
function requiredJavaForMc(mc: string): number {
  const nums = mc.split('.').map((p) => Number(p))
  if (!nums.length || Number.isNaN(nums[0])) return 8
  const maj = nums[0]
  const minor = nums.length > 1 ? nums[1] : 0
  const patch = nums.length > 2 ? nums[2] : 0
  if (maj >= 2) return maj >= 26 ? 25 : 21 // 年号版本(26.x 起):26.x 需要 Java 25
  if (maj === 1) {
    if (minor >= 21) return 21
    if (minor === 20 && patch >= 5) return 21
    if (minor >= 18) return 17
    if (minor === 17) return 16
  }
  return 8
}

// 当后端复用的版本 ≠ 请求的版本时,提示实际选中/实际安装的版本 + 用当前来源安装的引导。
//
// ⚠ 现在后端只在**同 major** 时才复用(POST /api/java/install 用 java.PickExactMajor),
// 所以这个分支正常情况下不会再触发;留着是对老后端的兼容兜底。
function reuseMismatchNotice(real: number, requested: number): string {
  let msg = `\n注意:这台机器上没有检测到 Java ${requested},实际复用的是 Java ${real}。`
  if (real === 8) {
    msg += ` Java 8 适用于 MC 1.16.5 及更早(1.17 起需要更高的 Java)。`
  } else if (real === 16) {
    msg += ` Java 16 适用于 MC 1.17;1.18~1.20.4 需要 Java 17 及以上。`
  } else if (real === 17) {
    msg += ` Java 17 适用于 MC 1.18~1.20.4;1.20.5 起需要 Java 21 及以上。`
  } else if (real === 21) {
    msg += ` Java 21 适用于 MC 1.20.5 及以后;1.21.9 起需要 Java 25。`
  } else if (real === 25) {
    msg += ` Java 25 适用于 MC 26.x 等最新版本;更早的版本用更低版本更合适。`
  }
  // requested > real:用户请求的是更高的版本(通常对应较新的服务端) → 明确提示不够用。
  if (requested > real) {
    const higher = requested >= 21 ? 'MC 1.20.5 及以后' : requested >= 17 ? 'MC 1.18~1.20.4' : 'MC 1.17+'
    msg += ` 你请求的 Java ${requested} 通常对应用 ${higher} 的服务端,用 Java ${real} 会启动失败。`
  } else {
    msg += ` 你请求的 Java ${requested} 更低:MC 1.16.5 及更早的旧核心在 Java ${real} 上会`
      + ` 直接拒绝启动(实测 Paper 1.14.4:Unsupported Java detected),必须装 Java ${requested}。`
  }
  const want = requested < real ? requested : real
  msg += ` 请在当前来源「${sourceLabel.value}」里点击「下载安装 Java ${want}」完成安装后再开服。`
  return msg
}

// 安装引导用的来源名(与下拉框选项一致)。
const sourceLabel = computed(() => sources[sourceIndex.value]?.Content ?? 'Java 软件来源')


function startInstall(c: JavaCard) {
  if (installing.value) return 
  err.value = ''
  installing.value = true
  bgMode.value = false 
  installLabel.value = c.title
  lastInstallSource.value = source.value
  progressTitle.value = `下载中 - ${c.title}`
  progressStatus.value = '正在连接下载源…'
  progressValue.value = 0
  progressIndeterminate.value = true
  bgLine.value = `正在准备下载 ${c.title} · 正在连接下载源…`
  progressOpen.value = true
  if (source.value === 'openlist') void installFromOpenlist(c)
  else void installFromMajor(c)
}

// Adoptium / Microsoft:后端只启动后台任务并立即返回,进度靠轮询 /api/java/install/status。
async function installFromMajor(c: JavaCard) {
  try {
    const r = await apiPost<{
      started?: boolean; reused?: boolean; java?: string; file?: string
      major?: number; version?: number | string
    }>(
      '/api/java/install',
      { major: c.major, source: source.value },
    )
    if (r.reused) {
      finishInstall()
      // 文案写**实际**被复用的版本(后端返回的 major/路径),不能写请求的 major:
      const real = typeof r.major === 'number' && r.major > 0 ? r.major : c.major
      let msg = `已安装,直接复用:Java ${real} · ${r.java ?? ''}`
      if (real !== c.major) msg += reuseMismatchNotice(real, c.major)
      showResult(msg)
      await reload()
      return
    }
    if (!r.started) throw new Error('后端未启动安装任务')
    startPolling()
  } catch (e) {
    finishInstall()
    showResult('下载失败: ' + String(e))
  }
}

// 芯创云:后端同样启动后台任务(解析 raw_url → 下载 → 解压三段共用一套状态机)。
async function installFromOpenlist(c: JavaCard) {
  try {
    const r = await apiPost<{ started?: boolean; dir?: string }>('/api/java/openlist/install', { dir: c.dir })
    if (!r.started) throw new Error('后端未启动安装任务')
    startPolling()
  } catch (e) {
    finishInstall()
    showResult('下载失败: ' + String(e))
  }
}


function startPolling() {
  stopPolling()
  pollTimer = window.setInterval(() => { void pollOnce() }, POLL_MS.progress)
  void pollOnce()
}

function stopPolling() {
  if (pollTimer !== undefined) {
    window.clearInterval(pollTimer)
    pollTimer = undefined
  }
}

async function pollOnce() {
  let s: JavaInstallStatus
  try {
    s = await apiGet<JavaInstallStatus>('/api/java/install/status')
  } catch (e) {
    err.value = String(e)
    return
  }
  if (!installing.value) return 
  if (s.status === 'idle') {
    stopPolling()
    finishInstall()
    showResult('下载已中断(后端任务已不存在),请重新点击「下载安装」。')
    return
  }
  if (!installLabel.value) installLabel.value = labelFromStatus(s)
  if (!bgMode.value) progressOpen.value = true
  applyProgress(s)
  if (s.status === 'done') onInstallDone(s)
  else if (s.status === 'failed') onInstallFailed(s)
  else if (s.status === 'cancelled') onInstallCancelled()
}

// 后端状态里没有卡片标题,恢复时按 major / name 反推一个显示名。
function labelFromStatus(s: JavaInstallStatus) {
  if ((s.major ?? 0) > 0) return `Java ${s.major}`
  return s.name ? String(s.name) : 'Java'
}

// applyProgress 把后端快照同步到进度弹窗与后台提示行(两处共用一份数据)。
function applyProgress(s: JavaInstallStatus) {
  const received = s.received ?? 0
  const total = s.total ?? 0
  const pct = s.pct ?? 0
  const msg = s.message ?? ''
  const extracting = isExtractPhase(msg)
  if (total > 0 && !extracting) {
    progressIndeterminate.value = false
    progressValue.value = Math.min(100, Math.max(pct, (received / total) * 100))
  } else {
    progressIndeterminate.value = true
    progressValue.value = pct
  }
  // 阶段文案以后端 message 为准:下载阶段再补上「已下载 x / y MB · z MB/s」。
  progressStatus.value = extracting ? msg : downloadLine(received, total, s.speed ?? 0, msg)
  progressTitle.value = `下载中 - ${installLabel.value}`
  bgLine.value = backgroundLine(received, total, pct, msg)
}

function isExtractPhase(msg: string) {
  return msg.includes('解压') || msg.includes('校验') || msg.includes('安装完成')
}

// 「正在后台下载 Java 26 · 已下载 x / y MB · 进度 xx%」(解压/解析/取消阶段换对应文案)。
function backgroundLine(recv: number, total: number, pct: number, msg: string) {
  const label = installLabel.value || 'Java'
  const mb = (n: number) => (n / 1024 / 1024).toFixed(1)
  if (msg.includes('取消')) return `正在取消下载 ${label} · ${msg}`
  if (msg.includes('解析')) return `正在准备下载 ${label} · ${msg}`
  if (isExtractPhase(msg)) return `正在后台安装 ${label} · ${msg}`
  if (total > 0) {
    const p = Math.min(100, Math.max(pct, Math.round((recv / total) * 100)))
    return `正在后台下载 ${label} · 已下载 ${mb(recv)} / ${mb(total)} MB · 进度 ${p}%`
  }
  return `正在后台下载 ${label} · 已下载 ${mb(recv)} MB`
}

// Windows 状态文案:已下载 x / y MB · z MB/s(总长度未知时省略 y)。
function downloadLine(recv: number, total: number, speed: number, message: string) {
  const mb = (n: number) => (n / 1024 / 1024).toFixed(1)
  const mbs = speed / 1024 / 1024
  const speedText = mbs >= 0.05 ? ` · ${mbs.toFixed(2)} MB/s` : ''
  const head = ((message.split('…')[0] ?? '').trim() || '正在下载') + '…'
  return total > 0
    ? `${head} · 已下载 ${mb(recv)} / ${mb(total)} MB${speedText}`
    : `${head} · 已下载 ${mb(recv)} MB${speedText}`
}

async function onInstallDone(s: JavaInstallStatus) {
  stopPolling()
  finishInstall()
  progressValue.value = 100
  progressIndeterminate.value = false
  progressOpen.value = false
  const installed = s.java || ''
  // 后端 Detect() 要求 `java -version` **能执行成功**,平台不匹配的包(例如此处装的是
  // Linux x64 包、本机是 macOS aarch64)必然检测不到,这时不能宣称已注册到检测列表。
  await reload()
  const inList = dets.value.some((d) => installed && (d.path === installed || d.path.startsWith(installed)))
  if (inList) {
    showResult(`安装完成: ${installed}。已注册到「已检测到的 Java」列表,新建服务器时可直接选用。`)
    return
  }
  const path = installed || '(未知路径)'
  showResult(`安装完成: ${path}。\n`
    + '但它**没有**出现在「已检测到的 Java」列表里 —— 该列表只收录能在本机成功执行 java -version 的 JDK。\n'
    + `下载到的安装包平台:${pkgPlatformOf(lastInstallSource.value)};本机:${platform.value}。\n`
    + (pkgPlatformOf(lastInstallSource.value) === platform.value
      ? '若平台一致仍检测不到,可点「重新检测」;仍不行请查看后端日志。'
      : '平台不一致时本机无法直接运行该 JDK:请在内核一致的目标机上安装,或点「打开网页」手动下载本机可用版本。'))
}

function onInstallFailed(s: JavaInstallStatus) {
  stopPolling()
  finishInstall()
  showResult('下载失败: ' + (s.error || s.message || '未知错误'))
  void reload()
}

function onInstallCancelled() {
  stopPolling()
  finishInstall()
  showResult('已取消下载安装,未留下半成品文件。')
  void reload()
}

function backgroundize() {
  bgMode.value = true
  progressOpen.value = false
}

function reopenProgress() {
  bgMode.value = false
  progressOpen.value = true
}

function cancelFromHint() {
  backgroundize()
  void cancelDownload()
}

async function cancelDownload() {
  if (!installing.value || cancelling.value) return
  cancelling.value = true
  progressStatus.value = '正在取消…'
  bgLine.value = `正在取消下载 ${installLabel.value} · 正在取消…`
  try {
    await apiPost('/api/java/install/cancel')
  } catch (e) {
    cancelling.value = false 
    err.value = String(e)
  }
}

function finishInstall() {
  installing.value = false
  bgMode.value = false
  cancelling.value = false
  bgLine.value = ''
}

function showResult(message: string) {
  progressOpen.value = false
  resultMessage.value = message
  void nextTick(() => { resultOpen.value = true })
}

function closeResult() {
  resultOpen.value = false
}

// 后端任务仍在进行时恢复为后台提示行(不主动弹窗打断用户),并重新开始轮询。
async function restoreFromBackend() {
  let s: JavaInstallStatus
  try {
    s = await apiGet<JavaInstallStatus>('/api/java/install/status')
  } catch {
    return
  }
  if (s.status !== 'running') return
  installing.value = true
  bgMode.value = true
  installLabel.value = labelFromStatus(s)
  applyProgress(s)
  startPolling()
}

onMounted(() => {
  void reload()
  void loadOpenlist() 
  void restoreFromBackend() 
})

onBeforeUnmount(() => {
  stopPolling()
})
</script>

<style scoped>
.page {
  display: flex; flex-direction: column;
  /* Java 图标底衬(不是卡片):杯标是小尺寸圆角瓦片,按要求固定白底、不随主题反转。
     做成组件内的局部变量,一是让"这块白是有意的图标底衬"在源码里可 grep、可复核,
     二是避免以后再有一次"把卡片写成 #fff"的改动混进这两条规则里。 */
  --java-icon-backdrop: #FFFFFF;
}
/* 页头:Java 标记 + 标题。 */
.page-head { display: flex; align-items: center; gap: 10px; }
/* Java 语义标记的统一容器:白底圆角瓦片 + 组件库既有的描边令牌。
   底色取 --java-icon-backdrop(图标底衬,见上),不随主题反转;浅色主题下白底容易与
   页面/卡片糊在一起,所以用 --ctrl-border-accent(浅色 = 黑 16%、深色 = 白 9%)描一圈
   边界 —— 浅色下边界清楚,深色下白瓦片本身就已经很显眼,描边几乎不可见也不会刺眼。
   杯身取 currentColor(容器给 #5382BB,本页既有的 Java 蓝),蒸汽取 --java-steam-color 的 Java 橙。 */
.java-tile {
  flex: none; border-radius: 8px; box-sizing: border-box;
  background: var(--java-icon-backdrop); color: #5382BB;
  border: 1px solid var(--ctrl-border-accent, rgba(0, 0, 0, 0.16));
  display: flex; align-items: center; justify-content: center;
}
.java-tile-lg { width: 40px; height: 40px; }
/* 列表行/分组标题用的小瓦片:20px(不只是"小一号")—— 这是实测出来的尺寸:
   行高 = max(子元素) + 上下内边距 8+8 + 边框 1+1。改动前该行最高的是 17px 的
   「JDK N」文本(行高 35px);瓦片取 20px 时行高 38px(+3px),而 24px 会到 42px(+7px)。
   瓦片 17px 虽然能让行高精确保持 35px,但那时杯形只有 12px、细节开始发糊,
   所以取 20px:图标 14px 时杯身/把手/蒸汽仍可辨,行高只多 3px。 */
.java-tile-sm { width: 20px; height: 20px; border-radius: 5px; }
.java-sprite { position: absolute; width: 0; height: 0; overflow: hidden; }
.java-cup { display: block; width: 26px; height: 26px; }
.java-tile-sm .java-cup { width: 14px; height: 14px; }
.logo-cup { width: 28px; height: 28px; }
.list-head { display: flex; align-items: center; gap: 8px; margin: 16px 0 8px; }
.dim { opacity: 0.7; }
.err { color: #C42B1C; }

.toolbar { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
.arch { display: flex; align-items: center; gap: 8px; }
.glyph { font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif; line-height: 1; }
.arch-glyph { font-size: 14px; }
.status { margin-top: 8px; }

.openlist-head { display: flex; align-items: center; gap: 12px; margin: 12px 0 8px; }
.openlist-status { margin-top: 4px; }

/* 版本卡片:与 Windows AppendJavaCard 一致 —— 52×52 图标 + 文本 + 右侧强调色按钮;
   窄窗口下按钮换到下一行并右对齐。 */
.cards { display: flex; flex-wrap: wrap; gap: 14px; margin-top: 12px; }
.card {
  position: relative; flex: 1 1 290px; max-width: 330px; min-height: 120px;
  padding: 10px 12px; border-radius: 10px; cursor: pointer;
  display: flex; align-items: center; flex-wrap: wrap; gap: 10px;
  /* 主题感知的卡片令牌:原来写的 --fill-color-card-background-default /
     --stroke-color-card-default 在本仓库的样式表里并不存在,于是回落到硬编码的
     #fcfcfc/#e6e6e6 —— 深色主题下卡片变白、浅色文字糊在上面(本页原有的深色主题缺陷),
     白色 Java 图标瓦片也会白上加白看不见。改用 theme.css 里真实存在的 --card-bg /
     --card-stroke(浅色≈白 70%、深色≈白 5%),浅色下观感基本不变,深色下恢复可读。 */
  background: var(--card-bg, rgba(255, 255, 255, 0.70));
  border: 1px solid var(--card-stroke, rgba(0, 0, 0, 0.06));
  transition: transform 0.15s ease, box-shadow 0.15s ease;
}
.card:hover { transform: translateY(-2px); box-shadow: 0 6px 16px rgba(0, 0, 0, 0.12); }
.card::after {
  content: ''; position: absolute; left: 12px; right: 12px; bottom: 0; height: 2px;
  border-radius: 2px; background: var(--fill-color-accent-default, #005fb8);
  opacity: 0; transition: opacity 0.15s ease;
}
.card:hover::after { opacity: 1; }
.card-main { flex: 1 1 180px; min-width: 0; display: flex; align-items: flex-start; gap: 10px; }
.logo {
  width: 52px; height: 52px; flex: none; border-radius: 8px; box-sizing: border-box;
  /* 与 .java-tile 同款:白底(图标底衬 --java-icon-backdrop,见 .page 处说明)
     + 既有描边令牌;color 是自绘图标的杯身色(currentColor),不设就会继承正文的深色。 */
  background: var(--java-icon-backdrop); color: #5382BB;
  border: 1px solid var(--ctrl-border-accent, rgba(0, 0, 0, 0.16));
  display: flex; align-items: center; justify-content: center;
}
.texts { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.card-btn { margin-left: auto; }

.list { display: flex; flex-direction: column; gap: 8px; }
.row {
  display: flex; align-items: center; gap: 14px; padding: 8px 12px; border-radius: 6px;
  /* 主题感知的卡片令牌(见 .cards 上方说明)。 */
  background: var(--card-bg, rgba(255, 255, 255, 0.70));
  border: 1px solid var(--card-stroke, rgba(0, 0, 0, 0.06));
}
.d-major { min-width: 70px; }
.d-version { min-width: 120px; }
.d-path { opacity: 0.55; word-break: break-all; }

.dlg { display: flex; flex-direction: column; gap: 8px; min-width: 380px; }
.cancel-btn { align-self: flex-start; }
.result-body { white-space: pre-line; }

.bg-hint {
  display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
  margin-top: 10px; padding: 8px 12px; border-radius: 6px;
  /* 主题感知的卡片令牌(见 .cards 上方说明)。 */
  background: var(--card-bg, rgba(255, 255, 255, 0.70));
  border: 1px solid var(--card-stroke, rgba(0, 0, 0, 0.06));
}
.bg-glyph { font-size: 14px; color: var(--fill-color-accent-default, #005fb8); }
.bg-main { flex: 1 1 220px; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.bg-text { font-variant-numeric: tabular-nums; }
.bg-bar { width: 100%; }
</style>
