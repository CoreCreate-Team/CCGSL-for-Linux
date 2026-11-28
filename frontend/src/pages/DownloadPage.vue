<template>
  <div class="page">
    <ReadOnlyNotice Text="当前账号为只读;下载与队列操作需要管理员。" />
    <WinTextBlock Text="下载" FontSize="28" IsSemiBold />

    <!-- 新手模式提示条:新建页「新手模式」跳转到本页后显示(对齐 Windows AppBus.pendingSimple) -->
    <div v-if="simpleMode" class="simple-bar">
      <WinTextBlock class="simple-glyph" Text="&#xE946;" FontSize="16" />
      <WinTextBlock class="simple-text" FontSize="13" TextWrapping="Wrap"
                    Text="新手模式:选择下面的核心卡片,下载完成后会自动进入简易开服(服务器名、Java、内存已自动填好)。" />
      <WinButton class="simple-exit" Content="退出新手模式" @click="exitSimpleMode" />
    </div>

    <!-- 简易模式下下载完成:明确反馈 + 「前往管理」(自动跳转前的兜底入口) -->
    <div v-if="simpleDone" class="simple-done">
      <WinTextBlock FontSize="15" IsSemiBold TextWrapping="Wrap"
                    :Text="'下载完成:' + simpleDone.file" />
      <WinTextBlock class="dim" FontSize="12" TextWrapping="Wrap"
                    :Text="'已自动创建服务器「' + simpleDone.server + '」,正在进入简易开服…'" />
      <div class="simple-done-actions">
        <WinButton Content="前往管理" @click="gotoSimple('manager')" />
        <WinButton Content="继续简易开服" @click="gotoSimple('configure')" />
      </div>
    </div>

    <!-- 工具栏:镜像源 / 核心分类 / 刷新 / 自定义下载 / 打开下载文件夹 / 打开下载记录 -->
    <div class="toolbar">
      <WinTextBlock class="dim" Text="镜像源" />
      <WinComboBox :ItemsSource="sourceItems" :SelectedIndex="sourceIndex" MinWidth="150"
                   @update:SelectedIndex="onSourceChange" />
      <WinTextBlock class="dim" Text="核心分类" />
      <WinComboBox :ItemsSource="categoryItems" :SelectedIndex="categoryIndex" MinWidth="130"
                   @update:SelectedIndex="onCategoryChange" />
      <WinButton Content="刷新" @click="reload" />
      <WinButton v-if="canWrite" Content="自定义下载" @click="customOpen = true" />
      <WinButton Content="复制下载目录路径" @click="openDownloadFolder" />
      <WinButton Content="打开下载记录" @click="openRecords" />
    </div>

    <!-- 下载目录(服务器上的):告诉用户文件到底下载到了服务器的哪个目录。
         下载落在 <数据目录>/Downloads(后端 internal/download 固定),这里如实显示。 -->
    <div class="dirbar">
      <WinTextBlock class="dim" Text="下载目录(服务器)" />
      <WinTextBlock class="dirpath" :Text="downloadDir || '读取中…'" FontSize="12"
                    IsTextSelectionEnabled TextWrapping="Wrap" />
    </div>

    <!-- 镜像源状态(SourceStatus):加载中… → 共 N 个核心,点击卡片选择版本下载 -->
    <WinTextBlock class="dim status" :Text="sourceStatus" TextWrapping="Wrap" />
    <WinTextBlock v-if="toast" class="toast" :Text="toast" FontSize="12" />
    <WinTextBlock v-if="error" class="err" :Text="error" FontSize="12" TextWrapping="Wrap" />

    <div class="body">
      <div class="main" ref="mainRef">
        <!-- 骨架式加载:API 请求期间显示占位卡片 -->
        <div v-if="loading" class="grid">
          <div v-for="i in 8" :key="'sk' + i" class="sk-card"></div>
        </div>
        <div v-else class="grid">
          <div v-for="c in filteredCores" :key="c.type" class="card" :title="c.name" @click="openCoreDialog(c)">
            <WinImage v-if="c.icon && !iconFailed.has(c.type)" :Source="c.icon" Width="48" Height="48"
                      Stretch="Uniform" HorizontalAlignment="Left" @ImageFailed="iconFailed.add(c.type)" />
            <div v-else class="logo-letter">{{ c.name.charAt(0) }}</div>
            <WinTextBlock :Text="c.name" FontSize="16" IsSemiBold />
            <WinTextBlock class="dim" :Text="descOf(c)" FontSize="11" TextWrapping="Wrap" MaxLines="3" />
          </div>
        </div>
        <!-- 空态必须能区分「真的没有」与「没加载出来」:
             加载失败时显示红色原因 + 重试,不再显示「没有匹配的核心。」 -->
        <div v-if="!loading && loadError" class="load-fail">
          <WinTextBlock class="err" Text="核心列表加载失败。" FontSize="13" TextWrapping="Wrap" />
          <WinTextBlock class="err" :Text="loadError" FontSize="12" TextWrapping="Wrap" />
          <WinButton Content="重试" @click="reload" />
        </div>
        <WinTextBlock v-else-if="!loading && !cores.length" class="dim" Text="镜像源没有返回任何核心。" FontSize="12" />
        <WinTextBlock v-else-if="!loading && !filteredCores.length" class="dim" Text="该分类下没有匹配的核心。" FontSize="12" />

        <!-- 已下载的核心:真正的浮层 —— 脱离文档流(position:fixed)、固定在内容区
             底部、直接盖在核心网格之上,不随列表滚走(展开时遮挡列表是预期行为)。
             展开态 = 原版的圆角大卡片(DownloadPage.xaml L130-189:圆角 12 / 内边距 12
             / 卡片区 150 / 标题 16 SemiBold + (N) + E70D 箭头),卡片上方保留原版
             列表底部那段 44px 透明→卡片底色渐隐过渡(L119-127)。
             收起态 = 右下角一个小条(图标 + 数量),不遮挡任何内容,点击再展开。 -->
        <div v-show="dlFloatReady" class="dl-float"
             :class="{ mini: !downloadedExpanded }" :style="dlFloatStyle">
          <div v-if="downloadedExpanded" class="dl-section">
            <div class="dl-head">
              <WinTextBlock Text="已下载的核心" FontSize="16" IsSemiBold />
              <WinTextBlock class="dim" :Text="'(' + downloaded.length + ')'" FontSize="12" />
              <WinButton class="glyph glyph-btn toggle-btn" Width="28" Height="28" Padding="0"
                         Background="Transparent" BorderThickness="0"
                         :title="'折叠已下载的核心'"
                         @click="downloadedExpanded = false">
                {{ '\uE70D' }}
              </WinButton>
            </div>
            <div class="dl-host">
              <div class="dl-grid">
                <div v-for="d in downloaded" :key="d.path" class="dl-card" :title="d.path" @click="canWrite && pickDownloaded(d)">
                  <WinImage v-if="dlIconOf(d)" :Source="dlIconOf(d)" Width="40" Height="40" Stretch="Uniform"
                            HorizontalAlignment="Left" @ImageFailed="dlIconFailed.add(d.file)" />
                  <div v-else class="logo-letter sm">{{ (d.core_name || d.file).charAt(0) }}</div>
                  <WinTextBlock :Text="d.file" FontSize="14" IsSemiBold TextTrimming="CharacterEllipsis" />
                  <WinTextBlock class="dim" :Text="downloadedLine(d)" FontSize="11" TextWrapping="Wrap" MaxLines="2" />
                </div>
                <WinTextBlock v-if="!downloaded.length" class="dim" Text="还没有下载过核心。" FontSize="12" />
              </div>
            </div>
          </div>
          <button v-else type="button" class="dl-mini" aria-expanded="false"
               :title="'展开已下载的核心'" :aria-label="'展开已下载的核心'"
               @click="downloadedExpanded = true">
            <span class="glyph dl-mini-icon" aria-hidden="true">{{ '\uE70E' }}</span>
            <span class="dl-mini-count">{{ downloaded.length }}</span>
          </button>
        </div>
      </div>

      <aside class="queue-panel" :class="{ collapsed: queueCollapsed }">
        <WinButton v-if="queueCollapsed" class="glyph glyph-btn expand-btn" Width="32" Height="32" Padding="0"
                   Background="Transparent" BorderThickness="0" title="展开下载列表"
                   @click="queueCollapsed = false">
          {{ '\uE76B' }}
        </WinButton>
        <div v-else class="queue-content">
          <div class="queue-head">
            <WinTextBlock Text="下载列表" IsSemiBold />
            <WinButton class="glyph glyph-btn" Width="32" Height="32" Padding="0" Background="Transparent"
                       BorderThickness="0" title="收起下载列表" @click="queueCollapsed = true">
              {{ '\uE76C' }}
            </WinButton>
          </div>
          <!-- 按钮可用性必须与「当前有没有对应目标」一致:
               原来写成 :IsEnabled="!(pauseTarget)" 之类的取反,导致下载进行中时
               「暂停 / 取消」反而是灰的(点了没反应),而队列空时它们又可点;
               「清除已完成」在确实有已完成任务时被禁用。这里全部改成
               「有目标才可点」。 -->
          <div v-if="canWrite" class="queue-actions">
            <div class="queue-row">
              <WinButton Content="暂停" :IsEnabled="!!pauseTarget" @click="pauseSelected" />
              <WinButton Content="继续" :IsEnabled="!!resumeTarget" @click="resumeSelected" />
              <WinButton Content="取消" :IsEnabled="!!cancelTarget" @click="cancelSelected" />
            </div>
            <div class="queue-row">
              <WinButton Content="清除已完成" :IsEnabled="hasFinished && !clearingFinished" @click="clearFinished" />
            </div>
          </div>
          <div class="queue-list">
            <div v-for="t in visibleQueue" :key="t.id" class="q-row" :class="{ sel: t.id === selectedId }"
                 @click="selectedId = t.id">
              <WinTextBlock class="q-file" :Text="t.file" FontSize="12" TextTrimming="CharacterEllipsis" />
              <WinProgressBar class="q-bar" Height="4" :Value="pctOf(t)" />
              <WinTextBlock class="dim" FontSize="11"
                            :Text="pctOf(t) + '% · ' + fmtSize(t.received) + ' / ' + fmtSize(t.size) + ' · ' + fmtSize(t.speed) + '/s'
                                   + (t.threads && t.threads > 1 ? ' · ' + t.threads + ' 分片' : '')" />
              <WinTextBlock class="dim" :Text="statusText(t)" FontSize="11" />
              <!-- 后端在「同名文件 = 询问」等场景会带 notice:必须让用户看到实际发生了什么
                   (Web 版没有「询问」弹窗,后端按覆盖继续下载)。颜色用 Foreground 属性给
                   (页面的 .q-notice 类会被组件自身的 .win-text-block 颜色盖掉)。 -->
              <WinTextBlock v-if="t.notice" class="q-notice" :Text="t.notice" FontSize="11"
                            Foreground="#9A5B00" TextWrapping="Wrap" />
            </div>
            <WinTextBlock v-if="!visibleQueue.length" class="dim" Text="暂无下载任务。" FontSize="11" />
          </div>
        </div>
      </aside>
    </div>

    <!-- 版本 / 构建选择:点击构建立即开始下载 -->
    <WinContentDialog v-if="coreDialogOpen && canWrite" :IsOpen="coreDialogOpen" Title="选择游戏版本"
                      CloseButtonText="关闭" @Closed="closeCoreDialog">
      <div class="ver-dialog">
        <div class="ver-head">
          <WinImage v-if="dialogCore?.icon && !iconFailed.has(dialogCore.type)" :Source="dialogCore.icon"
                    Width="32" Height="32" Stretch="Uniform" @ImageFailed="iconFailed.add(dialogCore.type)" />
          <div v-else class="logo-letter xs">{{ (dialogCore?.name || '').charAt(0) }}</div>
          <WinTextBlock :Text="dialogCore?.name || ''" FontSize="18" IsSemiBold />
        </div>
        <WinTextBlock Text="选择游戏版本" FontSize="14" IsSemiBold />
        <WinComboBox :ItemsSource="dialogVersions" :SelectedIndex="versionIndex" MinWidth="380"
                     @update:SelectedIndex="onVersionChange" />
        <WinTextBlock v-if="javaHint" class="java-hint" :Text="javaHint" FontSize="11" TextWrapping="Wrap" />
        <div class="dlg-status">
          <WinTextBlock v-if="dialogStatus" class="dim" :Text="dialogStatus" TextWrapping="Wrap" />
          <!-- 失败(超时/502/上游不可达)必须能就地重试,不能只在弹窗里留一行红字 -->
          <WinButton v-if="dialogFailed" Content="重试" @click="retryDialog" />
        </div>
        <WinTextBlock Text="构建版本" FontSize="14" IsSemiBold />
        <div class="build-scroll">
          <WinButton v-for="b in dialogBuilds" :key="b.build + '|' + b.file" class="build-btn"
                     HorizontalContentAlignment="Left" @click="startBuild(b)">
            {{ b.build + (b.size ? ' · ' + fmtSize(b.size) : '') }}
          </WinButton>
        </div>
      </div>
    </WinContentDialog>

    <!-- 自定义下载(单个链接输入框) -->
    <WinContentDialog v-if="customOpen && canWrite" :IsOpen="customOpen" Title="自定义下载" PrimaryButtonText="下载"
                      CloseButtonText="取消" DefaultButton="Primary"
                      :IsPrimaryButtonEnabled="customUrl.trim().length > 0 && !customBusy"
                      @PrimaryButtonClick="startCustom" @Closed="onCustomClosed">
      <div class="dlg">
        <WinTextBox v-model:Text="customUrl" PlaceholderText="输入下载链接" MinWidth="380" />
        <!-- 校验失败不关弹窗,错误就显示在输入框下面,不要写到弹窗之外的页面红字里。 -->
        <WinTextBlock v-if="customError" class="err" :Text="customError" FontSize="12" TextWrapping="Wrap" />
        <WinTextBlock v-if="customBusy" class="dim" Text="正在提交…" FontSize="12" />
      </div>
    </WinContentDialog>

    <!-- 下载记录 -->
    <WinContentDialog v-if="recordsOpen" :IsOpen="recordsOpen" Title="下载记录"
                      :PrimaryButtonText="canWrite ? '清空记录' : ''" CloseButtonText="关闭"
                      @PrimaryButtonClick="clearRecords" @Closed="recordsOpen = false">
      <div class="dlg records">
        <WinTextBlock v-if="!records.length" class="dim" Text="暂无下载记录。" FontSize="13" />
        <div v-for="(r, i) in records" :key="i" class="rec-row">
          <WinTextBlock :Text="r.file" FontSize="13" TextWrapping="Wrap" />
          <WinTextBlock class="dim" :Text="recordLine(r)" FontSize="11" />
        </div>
      </div>
    </WinContentDialog>

    <!-- 下载失败 -->
    <WinContentDialog v-if="failInfo" :IsOpen="!!failInfo" Title="下载失败" CloseButtonText="知道了"
                      @Closed="failInfo = null">
      <WinTextBlock class="fail-body" :Text="failInfo" FontSize="13" />
    </WinContentDialog>

    <!-- 下载提示(一次性):后端在任务上带的 notice,例如「同名文件=询问」时代替桌面端弹窗
         的可读说明。点掉后下载列表里仍会常驻显示同一句话。 -->
    <WinContentDialog v-if="noticeInfo" :IsOpen="!!noticeInfo" Title="下载提示" CloseButtonText="知道了"
                      @Closed="noticeInfo = null">
      <WinTextBlock class="fail-body" :Text="noticeInfo" FontSize="13" TextWrapping="Wrap" />
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import ReadOnlyNotice from '../components/ReadOnlyNotice.vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinButton from '../wui/WinButton.vue'
import WinComboBox from '../wui/WinComboBox.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinImage from '../wui/WinImage.vue'
import WinProgressBar from '../wui/WinProgressBar.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import { apiGet, apiPost, apiDelete, type Core, type Build } from '../api'
import { canWrite } from '../auth'
import { copyTextToClipboard } from '../copyText'
import { getStr, loadSettings, set as setSetting } from '../settings'
import { sharedEvents } from '../sharedEvents'
import { errText, withDeadline } from '../components/netGuard'
import { clearSimpleFlag, setPendingCore, simpleFlagSet } from '../pageKeys'
import { requestNav } from '../windowEvents'
import { POLL_MS } from '../pollIntervals'

interface DlTask {
  id: string; url: string; file: string; status: string
  size: number; received: number; speed: number; error?: string
  server?: string
  // notice:后端在「同名文件策略 = 询问」等场景下给的一次性说明(Web 版没有弹窗入口,
  // 后端按「继续下载并覆盖」处理并把原因写在这里);threads:本次实际使用的分片数
  // (1 = 单连接),用来判断「下载线程数」设置有没有生效。
  notice?: string
  threads?: number
}
interface DlRecord {
  file: string; url: string; size: number; status: string; error?: string; finished_at: number
}
interface DlCore {
  file: string; path: string; size: number; core_name: string; mc_version: string; build: string; mtime: number
}

const cores = ref<Core[]>([])
const loading = ref(true)
const error = ref('')
const loadError = ref('')
const sourceStatus = ref('')
const toast = ref('')
const iconFailed = ref(new Set<string>())

let coresGen = 0

// 带超时的等待:超时抛错,原请求继续在后台完成(其返回值被 gen 判为过期而丢弃)。
function withTimeout<T>(p: Promise<T>, ms: number, message: string): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const t = window.setTimeout(() => reject(new Error(message)), ms)
    p.then(
      (v) => { window.clearTimeout(t); resolve(v) },
      (e) => { window.clearTimeout(t); reject(e) },
    )
  })
}

// 下载源:只保留后端**真正实现**的两个。
//
// MCSL-Sync / 极星 PolarsAPI / 雨云 RainYun 曾经是占位项(选它其实等于创云镜像),
// 现在整段删掉 —— 界面不再提供选不到实现的下拉项。老配置里如果还存着这三个值,
// onMounted 的 indexOf + `i < 0 ? 0 : i` 会优雅回落到「创云镜像」,不会报错。
const sourceValues = ['CoreYun', 'FastMirror']
const sourceItems = [
  { Content: '创云镜像' },
  { Content: 'FastMirror' },
]
const sourceIndex = ref(0)

const CATEGORY_ORDER = ['插件', '模组', '混合', '其他']
const categoryItems = ref<string[]>(['全部'])
const categoryIndex = ref(0)

const filteredCores = computed(() => {
  const cat = categoryItems.value[categoryIndex.value] ?? '全部'
  if (cat === '全部') return cores.value
  return cores.value.filter((c) => c.category === cat)
})

// 中文简介(对齐 Windows coreDescriptionZh;未收录时回退镜像简介)。
const CORE_DESC_ZH: Record<string, string> = {
  paper: 'PaperMC 出品的高性能服务器核心，支持 Bukkit/Spigot 插件，性能远超原版，是目前使用最广泛的插件服核心。',
  purpur: '基于 Paper 的深度可配置核心，内置大量有趣的游戏机制开关（飞行、鞘翅等），可玩性与性能兼得。',
  pufferfish: 'Paper 的性能特化分支，针对实体与区块处理进一步优化，适合高负载生存服务器。',
  spigot: '经典插件服务器核心，Bukkit 的官方优化分支，插件兼容性最广，教程资料最多。',
  folia: 'Paper 的多线程区域化分支，把不同区块分散到多核并行处理，专为大型服务器设计。',
  leaves: '基于 Paper 修复原版特性的高性能核心，面向生电玩家做了大量原版向修复与优化。',
  canvas: 'Folia 的性能特化分支，在区域化多线程基础上进一步优化，追求极致性能。',
  vanilla: 'Minecraft 官方原版服务器，无插件、无模组，纯净原版体验。',
  forge: '历史最悠久的模组加载器，模组生态最丰富，覆盖 1.8 至今的全部版本。',
  neoforge: 'Forge 的社区主导分支，1.20.1 起的主力模组加载器，开发活跃、更新迅速。',
  fabric: '轻量级模组加载器，启动快、更新快，现代模组服的热门选择。',
  quilt: '基于 Fabric 的社区分支，完全兼容 Fabric 模组生态。',
  mohist: '混合核心：同时支持 Forge/NeoForge 模组与 Bukkit/Spigot 插件，适合模组+插件服。',
  arclight: '基于 Mixin 的混合核心，支持多种模组加载器与插件并存。',
  sponge: '面向模组服的 API 平台，数据驱动设计，跨版本兼容。',
  banner: '基于 Mohist 的高性能混合核心，同时支持模组与插件。',
  catserver: '国产混合核心，支持 Forge 模组与 Bukkit 插件，曾广泛使用。',
  bungeecord: '群组服代理核心，将多个子服务器连接成一个网络。',
  waterfall: 'BungeeCord 的性能优化分支，群组服代理核心。',
  velocity: '现代高性能群组服代理，支持更好的安全性与转发功能。',
}

function coreKeyOf(name: string) {
  return (name || '').toLowerCase().replace(/[^a-z0-9]/g, '')
}
function descOf(c: Core) {
  return CORE_DESC_ZH[coreKeyOf(c.type || c.name)] || c.description
    || '高性能 Minecraft 服务器核心，点击卡片选择版本并下载。'
}

const simpleMode = ref(false)
const simpleTarget = ref('')
const simpleDone = ref<{ file: string; server: string; path: string } | null>(null)
const simpleCoreName = ref('')
const simpleMcVersion = ref('')
const javaList = ref<{ path: string; version: string; major: number }[]>([])
let simpleNavTimer: number | undefined
let simpleFinishing = false

// ---- 版本 / 构建对话框 ----
const coreDialogOpen = ref(false)
const dialogCore = ref<Core | null>(null)
const dialogVersions = ref<string[]>([])
const versionIndex = ref(-1)
const dialogBuilds = ref<Build[]>([])
const dialogStatus = ref('')
// 弹窗里版本/构建列表**失败**(超时/502/上游不可达)时置真:界面除了可读原因,
// 还必须给一个「重试」入口 —— 只留一行红字用户就只能关弹窗重开。
const dialogFailed = ref(false)
const bestJavaMajor = ref(0)

// 基岩版 BDS 卡片:同一个版本会返回 Windows 版 / Linux 版两个安装包。
const isBedrockCore = computed(() => {
  const t = (dialogCore.value?.type || dialogCore.value?.name || '').toLowerCase()
  return t.includes('bedrock')
})

const javaHint = computed(() => {
  const v = dialogVersions.value[versionIndex.value]
  if (!v) return ''
  // 基岩版是官方 BDS 可执行包,不依赖 Java,不能按 MC 版本号硬算 Java 要求。
  if (isBedrockCore.value) return '基岩版 BDS 官方服务端包，不需要 Java。'
  const need = minJavaForVersion(v)
  const best = bestJavaMajor.value
  if (best > 0 && need <= best) return `该版本需要 Java ${need} 及以上，当前已检测到 Java ${best}。`
  if (best > 0) return `⚠ 该版本需要 Java ${need} 或更高，当前最高仅 Java ${best}，启动会失败。请到「Java 下载」页安装更高版本。`
  return `该版本需要 Java ${need} 及以上。`
})

const queue = ref<DlTask[]>([])
const selectedId = ref('')
const clearingFinished = ref(false)
const userCancelled = new Set<string>()
const handledTerminal = new Set<string>()
let queueUnsub: (() => void) | null = null
let timer: number | undefined
let toastTimer: number | undefined
let firstQueueLoad = true
let pageDisposed = false
let queueRequest = 0
let queueApplied = 0

const visibleQueue = queue
const selTask = computed(() => visibleQueue.value.find((t) => t.id === selectedId.value) ?? null)
const pauseTarget = computed(() => {
  const sel = selTask.value
  if (sel && (sel.status === 'downloading' || sel.status === 'queued')) return sel
  return visibleQueue.value.find((t) => t.status === 'downloading' || t.status === 'queued') ?? null
})
const resumeTarget = computed(() => {
  const sel = selTask.value
  if (sel && sel.status === 'paused') return sel
  return visibleQueue.value.find((t) => t.status === 'paused') ?? null
})
const cancelTarget = computed(() => {
  const sel = selTask.value
  if (sel && !isTerminal(sel)) return sel
  return visibleQueue.value.find((t) => !isTerminal(t)) ?? null
})
const hasFinished = computed(() => visibleQueue.value.some((t) => isTerminal(t)))

const downloaded = ref<DlCore[]>([])
const dlIconFailed = ref(new Set<string>())
const downloadedExpanded = ref(true)
const downloadDir = ref('')

watch(() => downloaded.value.length, (n, prev) => {
  if (n === 0) downloadedExpanded.value = false
  else if (prev === 0) downloadedExpanded.value = true
}, { immediate: true })

// 「已下载的核心」是 position:fixed 的真浮层:横向位置/宽度跟随核心列表那一列
// (.main),纵向固定在内容区底部。用 ResizeObserver 跟进左导航展开/收起、
// 右侧下载列表收起、窗口尺寸变化,保证任何时刻都贴在列表正上方、不越界。
const mainRef = ref<HTMLElement | null>(null)
const dlFloatStyle = ref<Record<string, string>>({})
const dlFloatReady = ref(false)
let dlRo: ResizeObserver | undefined
function syncDlFloat() {
  const el = mainRef.value
  if (!el) return
  const r = el.getBoundingClientRect()
  dlFloatStyle.value = { left: Math.round(r.left) + 'px', width: Math.round(r.width) + 'px' }
  dlFloatReady.value = true
}

const customOpen = ref(false)
const customUrl = ref('')
const customError = ref('')
const customBusy = ref(false)
// 主按钮点击后 WinContentDialog 会立即关闭自己并触发 Closed;
let keepCustomOpen = false
function onCustomClosed() {
  customOpen.value = keepCustomOpen
  keepCustomOpen = false
  if (!customOpen.value) customError.value = ''
}
const recordsOpen = ref(false)
const records = ref<DlRecord[]>([])
const failInfo = ref<string | null>(null)
const noticeInfo = ref<string | null>(null)
const handledNotice = new Set<string>()

const queueCollapsed = ref(false)

function isTerminal(t: DlTask) {
  return t.status === 'done' || t.status === 'failed' || t.status === 'cancelled'
}
function pctOf(t: DlTask) {
  if (!t.size) return 0
  return Math.min(100, Math.round((t.received / t.size) * 100))
}
function statusText(t: DlTask) {
  switch (t.status) {
    case 'downloading': return t.size > 0 ? `下载中 ${pctOf(t)}%` : '下载中'
    case 'queued': return '等待中'
    case 'paused': return '已暂停'
    case 'done': return '已完成'
    case 'cancelled': return '已取消'
    case 'failed': return '错误: ' + (t.error || '')
    default: return t.status
  }
}
function fmtSize(n: number) {
  if (!n) return '0 B'
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MB'
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(0) + ' KB'
  return n + ' B'
}
function recordLine(r: DlRecord) {
  const state = r.status === 'done' ? '完成' : r.status === 'failed' ? '错误: ' + (r.error || '') : '已取消'
  const time = r.finished_at ? new Date(r.finished_at * 1000).toLocaleString() : ''
  return [state, fmtSize(r.size), time].filter(Boolean).join(' · ')
}
function downloadedLine(d: DlCore) {
  return `游戏版本: ${d.mc_version || '—'} · 构建版本: ${d.build || '—'} · ${fmtSize(d.size)}`
}
function dlIconOf(d: DlCore) {
  if (dlIconFailed.value.has(d.file) || !d.core_name) return ''
  const key = d.core_name.toLowerCase()
  const c = cores.value.find((x) => x.type.toLowerCase() === key || x.name.toLowerCase() === key)
  return c?.icon ?? ''
}
function fileNameFromUrl(url: string) {
  const path = url.split('?')[0].split('#')[0]
  const name = path.split('/').pop() ?? ''
  return name.includes('.') ? name : 'download.jar'
}
const VERSION_SPECIALS: Record<string, [number, number, number, number]> = {
  horn: [1, 19, 2, 0], greathorn: [1, 19, 3, 0], executions: [1, 19, 4, 0],
  trials: [1, 20, 1, 0], net: [1, 20, 2, 0], whisper: [1, 20, 4, 0],
}
function safeToInt(s: string) {
  if (!/^\d+$/.test(s)) return 0
  const v = Number(s)
  return v > 1000000000 ? 1000000000 : v
}
function versionKey(raw: string): number[] {
  const v = (raw || '').trim()
  if (!v) return [0, 0, 0, 0]
  const low = v.toLowerCase()
  if (!low.includes('.') && !low.includes('-') && !low.includes('_')) {
    return VERSION_SPECIALS[low] ?? [0, 0, 0, 0]
  }
  // 快照 24w31a → (24, 31, 1, 0)
  const snap = /^(\d+)w(\d+)([a-z])$/i.exec(v)
  if (snap) return [Number(snap[1]), Number(snap[2]), snap[3].toLowerCase().charCodeAt(0) - 96, 0]
  let v2 = low.startsWith('v') ? low.slice(1) : low
  v2 = v2.replace(/[-_]/g, '.')
  // rc 简写成 c 段(pre/beta 保留为独立段,不能删 'r' 否则 pre 会被破坏成 pe)
  v2 = v2.replace(/rc/gi, 'c')
  v2 = v2.replace(/\s*pre[- ]?release\s*/gi, '.pre')
  v2 = v2.replace(/\spre[- ]?release\s*/gi, '.pre')
  v2 = v2.replace(/snapshot/g, '0')
  const parts = v2.split('.')
  const nums = [0, 0, 0, 0]
  for (let i = 0, seg = 0; seg < 4 && i < parts.length; ++i, ++seg) {
    const p = parts[i]
    if (p === 'c' || (p.length > 1 && p.charAt(0) === 'c')) {
      const n = i + 1 < parts.length ? safeToInt(parts[i + 1]) : 0
      nums[seg] = -1000 + (n > 0 ? n : safeToInt(p.slice(1)))
      if (n > 0) ++i // 跳过独立数字段
      continue
    }
    if (p.startsWith('pre') || p.startsWith('beta')) {
      const n = i + 1 < parts.length ? safeToInt(parts[i + 1]) : 0
      const tail = p.slice(p.startsWith('pre') ? 3 : 4)
      nums[seg] = -2000 + (n > 0 ? n : safeToInt(tail))
      if (n > 0) ++i
      continue
    }
    nums[seg] = safeToInt(p)
  }
  return nums
}
// a > b → 1,a < b → -1,相等 → 0
function compareVersion(a: string, b: string) {
  const ta = versionKey(a)
  const tb = versionKey(b)
  for (let i = 0; i < 4; i++) {
    if (ta[i] !== tb[i]) return ta[i] > tb[i] ? 1 : -1
  }
  return 0
}
// MC 版本 → 最低 Java 大版本(对齐 CCGSLJavaDetector::minJavaMajorForMcVersion)。
function minJavaForVersion(v: string) {
  const m = /^(\d+)\.(\d+)(?:\.(\d+))?/.exec(v || '')
  if (!m) return 8
  const major = Number(m[1])
  const minor = Number(m[2])
  const patch = Number(m[3] ?? 0)
  if (major >= 2) return major >= 26 ? 25 : 21
  if (major === 1) {
    if (minor >= 21) return 21
    if (minor === 20 && patch >= 5) return 21
    if (minor >= 18) return 17
    if (minor === 17) return 16
  }
  return 8
}
function javaMajorOf(ver: string) {
  const first = Number.parseInt(String(ver || '').split('.')[0], 10)
  if (!Number.isFinite(first)) return 0
  return first === 1 ? 8 : first
}
function showToast(text: string) {
  if (pageDisposed) return
  toast.value = text
  if (toastTimer !== undefined) window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => { toast.value = '' }, 3000)
}

function rebuildCategories() {
  const seen = new Set<string>()
  for (const c of cores.value) if (c.category) seen.add(c.category)
  const items = ['全部']
  for (const k of CATEGORY_ORDER) if (seen.has(k)) items.push(k)
  for (const k of Array.from(seen).sort()) if (!items.includes(k)) items.push(k)
  const prev = categoryItems.value[categoryIndex.value] ?? '全部'
  categoryItems.value = items
  const idx = items.indexOf(prev)
  categoryIndex.value = idx < 0 ? 0 : idx
}
function updateStatus() {
  sourceStatus.value = `共 ${filteredCores.value.length} 个核心，点击卡片选择版本下载`
}
function otherSourceIndex(cur: string): number {
  const alt = sourceValues.find((x) => x !== cur) ?? ''
  return alt ? sourceValues.indexOf(alt) : -1
}

async function reload() {
  const gen = ++coresGen
  loading.value = true
  error.value = ''
  loadError.value = ''
  sourceStatus.value = '加载中…'
  const cur = sourceValues[sourceIndex.value]
  try {
    // 上游镜像不可达时后端最长要等 30s(HTTP 客户端超时),界面不能一直
    // 停在「加载中…」:20s 就先给出可操作失败态,后台请求返回后由 gen 丢弃。
    const r = await withTimeout(
      apiGet<{ cores: Core[] }>('/api/cores?source=' + cur), 20000,
      '镜像源响应超时(20 秒),可点「重试」或换一个镜像源。')
    if (gen !== coresGen) return 
    cores.value = r.cores ?? []
    rebuildCategories()
    updateStatus()
  } catch (e) {
    if (gen !== coresGen) return
    const altIndex = otherSourceIndex(cur)
    if (altIndex >= 0) {
      try {
        // 备选源的这一发**必须也带死线**:第一发超时后如果它挂住(浏览器连接排队 /
        // 后端卡死),reload() 的 finally 永远不执行 —— 界面就永久停在骨架屏、
        // 既不显示错误也没有重试。
        const r2 = await withDeadline(
          apiGet<{ cores: Core[] }>('/api/cores?source=' + sourceValues[altIndex]),
          '备选镜像源核心列表', 20000)
        if (gen !== coresGen) return
        if ((r2.cores ?? []).length) {
          const alt = sourceValues[altIndex]
          sourceIndex.value = altIndex
          setSetting('Download', 'downloadSource', alt)
          cores.value = r2.cores ?? []
          rebuildCategories()
          updateStatus()
          sourceStatus.value = `「${cur}」镜像暂时不可用,已自动切换到「${alt}」。`
          loadError.value = ''
          return
        }
      } catch {  }
      if (gen !== coresGen) return
    }
    cores.value = []
    loadError.value = errText(e)
    sourceStatus.value = `加载失败: ${loadError.value}。(两个可用镜像都试过了,可稍后重试)`
  } finally {
    if (gen === coresGen) loading.value = false
  }
}
function onSourceChange(i: number) {
  sourceIndex.value = i
  setSetting('Download', 'downloadSource', sourceValues[i])
  categoryIndex.value = 0
  void reload()
}
function onCategoryChange(i: number) {
  categoryIndex.value = i
  updateStatus()
}

async function loadJava() {
  try {
    const r = await apiGet<{ available: { path: string; version: string; major: number }[] }>('/api/java')
    const list = r.available ?? []
    javaList.value = list
    let best = 0
    for (const j of list) best = Math.max(best, j.major > 0 ? j.major : javaMajorOf(j.version))
    bestJavaMajor.value = best
  } catch {
    bestJavaMajor.value = 0
  }
}

async function nextServerName() {
  const used = new Set<string>()
  try {
    const r = await apiGet<{ servers: { name?: string }[] }>('/api/servers')
    for (const s of r.servers ?? []) if (s?.name) used.add(s.name)
  } catch { /* 取名失败:按 server1 兜底 */ }
  for (let i = 1; i < 999; i++) {
    const n = 'server' + i
    if (!used.has(n)) return n
  }
  return 'server' + Date.now()
}
// 简易模式自动填 Java:取 /api/java 里可用的第一项 path。
function firstJavaPath() {
  return javaList.value[0]?.path ?? ''
}
function exitSimpleMode() {
  clearSimpleFlag()
  simpleMode.value = false
  showToast('已退出新手模式')
}
// 简易模式下载完成:写待处理核心 + 清理标记 + 自动跳回新建页(Windows setPendingCore/requestNav)。
async function finishSimpleDownload(t: Pick<DlTask, 'file'>) {
  if (pageDisposed || simpleFinishing || simpleDone.value) return
  simpleFinishing = true
  try {
    const name = simpleTarget.value
    let dir = ''
    if (name) {
      try {
        dir = (await apiGet<{ dir?: string }>(`/api/servers/${encodeURIComponent(name)}/dir`)).dir ?? ''
      } catch {  }
    }
    if (pageDisposed) return
    let pending: { file: string; path: string; core_name: string; mc_version: string } | null = null
    if (!dir) {
      try {
        const r = await apiGet<{ items: DlCore[] }>('/api/cores/downloaded')
        const hit = (r.items ?? []).find((x) => x.file === t.file)
        if (hit) pending = { file: hit.file, path: hit.path, core_name: hit.core_name, mc_version: hit.mc_version }
      } catch {  }
    }
    if (pageDisposed) return
    if (!pending) {
      const base = t.file.replace(/\.(jar|zip)$/i, '')
      const m = /\d+\.\d+(?:\.\d+)?/.exec(base)
      const root = dir.replace(/\/+$/, '')
      pending = {
        file: t.file,
        path: root ? root + '/' + t.file : t.file,
        core_name: simpleCoreName.value || base.split('-')[0],
        mc_version: simpleMcVersion.value || (m ? m[0] : ''),
      }
    }
    setPendingCore(pending)
    clearSimpleFlag()
    simpleMode.value = false
    simpleDone.value = { file: t.file, server: name, path: pending.path }
    void reloadDownloaded()
    showToast('下载完成,正在进入简易开服…')
    simpleNavTimer = window.setTimeout(() => { gotoSimple('configure') }, 1200)
  } finally {
    simpleFinishing = false
  }
}
function gotoSimple(tag: string) {
  if (simpleNavTimer !== undefined) {
    window.clearTimeout(simpleNavTimer)
    simpleNavTimer = undefined
  }
  requestNav(tag)
}
function onTaskDone(t: DlTask) {
  if (simpleTarget.value && t.server === simpleTarget.value) void finishSimpleDownload(t)
  else void reloadDownloaded()
}
// 版本弹窗请求代号:快速连点不同核心时,先发的慢响应不能覆盖后开的弹窗内容。
let dialogGen = 0
function openCoreDialog(c: Core) {
  dialogGen++
  dialogCore.value = c
  coreDialogOpen.value = true
  dialogVersions.value = []
  versionIndex.value = -1
  dialogBuilds.value = []
  dialogStatus.value = '加载中…'
  void loadVersions(c)
}
function closeCoreDialog() {
  dialogGen++
  coreDialogOpen.value = false
  dialogCore.value = null
  dialogVersions.value = []
  versionIndex.value = -1
  dialogBuilds.value = []
  dialogStatus.value = ''
  dialogFailed.value = false
}
function retryDialog() {
  const c = dialogCore.value
  if (!c) return
  dialogGen++ // 丢弃在途的旧响应
  dialogVersions.value = []
  versionIndex.value = -1
  dialogBuilds.value = []
  dialogStatus.value = '加载中…'
  void loadVersions(c)
}
async function loadVersions(c: Core) {
  const gen = dialogGen
  const req = encodeURIComponent(c.type)
  const src = '?source=' + sourceValues[sourceIndex.value]
  dialogFailed.value = false
  try {
    // 死线:上游不可达时后端最长要等 15s(版本列表只有一次上游请求),界面不能
    // 无限期停在「加载中…」—— 超时后给出可读原因,弹窗里可以点「重试」。
    const r = await withDeadline(
      apiGet<{ versions: string[] }>(`/api/cores/${req}/versions${src}`),
      '版本列表', 20000)
    if (gen !== dialogGen) return 
    const vs = [...(r.versions ?? [])].sort((a, b) => compareVersion(b, a))
    dialogVersions.value = vs
    if (!vs.length) {
      dialogStatus.value = '该核心暂无可用版本。'
      return
    }
    versionIndex.value = 0
    await loadBuilds()
  } catch (e) {
    if (gen !== dialogGen) return
    dialogFailed.value = true
    dialogStatus.value = '加载失败: ' + errText(e)
  }
}
async function fetchBuilds(type: string, ver: string, srcValue: string): Promise<Build[]> {
  // 构建列表走两次串行上游请求(核心显示名 + 分页),死线相应放宽,但必须有上限:
  // 没有死线时请求一旦不返回,构建区就永远停在「正在加载构建…」。
  const r = await withDeadline(
    apiGet<{ builds: Build[] }>(
      `/api/cores/${encodeURIComponent(type)}/versions/${encodeURIComponent(ver)}/builds?source=${srcValue}`),
    '构建列表', 35000)
  return r.builds ?? []
}

async function loadBuilds() {
  const c = dialogCore.value
  const v = dialogVersions.value[versionIndex.value]
  if (!c || !v) return
  const gen = dialogGen
  dialogBuilds.value = []
  dialogFailed.value = false
  dialogStatus.value = '正在加载构建…'
  const cur = sourceValues[sourceIndex.value]
  try {
    dialogBuilds.value = orderBuildsForPlatform(await fetchBuilds(c.type, v, cur))
    if (!dialogBuilds.value.length && sourceValues.includes(cur)) {
      const alt = sourceValues.find((x) => x !== cur) ?? ''
      if (alt) {
        const altBuilds = orderBuildsForPlatform(await fetchBuilds(c.type, v, alt))
        if (gen !== dialogGen) return // 弹窗已换核心/已关闭
        if (altBuilds.length) {
          const altIndex = sourceValues.indexOf(alt)
          sourceIndex.value = altIndex
          setSetting('Download', 'downloadSource', alt)
          dialogBuilds.value = altBuilds
          dialogStatus.value = `「${cur}」源该版本暂无构建,已自动切换到「${alt}」源(镜像源下拉已同步)。`
          void reload()
          return
        }
      }
      if (gen !== dialogGen) return
      dialogStatus.value = `该版本在「${cur}」源暂无构建,另一个源「${sourceValues.find((x) => x !== cur) ?? '—'}」也没有该版本的构建。`
      return
    }
    if (gen !== dialogGen) return
    if (!dialogBuilds.value.length) {
      dialogStatus.value = `该版本在「${cur}」源暂无构建,可切换上方镜像源后重试。`
    } else {
      dialogStatus.value = hasPlatformBuilds.value
        ? `该版本按平台提供了多个安装包,已把本机平台(${hostPlatform.value})的包排在最前。`
        : ''
    }
  } catch (e) {
    if (gen !== dialogGen) return
    // 当前源请求失败(超时/502/被墙)时自动换另一个源再拉一次。
    const altIndex = otherSourceIndex(cur)
    if (altIndex >= 0) {
      const alt = sourceValues[altIndex]
      try {
        const altBuilds = orderBuildsForPlatform(await fetchBuilds(c.type, v, alt))
        if (gen !== dialogGen) return
        if (altBuilds.length) {
          sourceIndex.value = altIndex
          setSetting('Download', 'downloadSource', alt)
          dialogBuilds.value = altBuilds
          dialogStatus.value = `「${cur}」源加载失败(${errText(e)}),已自动切换到「${alt}」源。`
          void reload()
          return
        }
      } catch {  }
      if (gen !== dialogGen) return
    }
    dialogFailed.value = true
    dialogStatus.value = `加载失败: ${errText(e)}(两个已实现的源都试过了)`
  }
}
// 本机平台取自后端 /api/health 的 os(见 hostPlatform),不写死 Linux。
const hasPlatformBuilds = computed(() => dialogBuilds.value.some((b) => /linux|windows/i.test(b.build || '')))
// hostOS 由 /api/health 的 os 归一化(goos),默认 linux(未知时按 Linux 排,不误报)。
const hostPlatform = ref('Linux')
const isHostLinux = computed(() => hostPlatform.value.toLowerCase().includes('linux'))
// loadHostPlatform 取后端真实平台(/api/health 的 os),用于文案与安装包排序。
async function loadHostPlatform() {
  try {
    const r = await apiGet<{ os?: string }>('/api/health')
    const os = (r.os || '').toLowerCase()
    if (os === 'linux') hostPlatform.value = 'Linux'
    else if (os === 'darwin') hostPlatform.value = 'macOS'
    else if (os === 'windows') hostPlatform.value = 'Windows'
    else if (os) hostPlatform.value = os
  } catch {  }
}
function orderBuildsForPlatform(list: Build[]) {
  if (!list.some((b) => /linux|windows/i.test(b.build || ''))) return list
  const wantLinux = isHostLinux.value
  const isMatch = (b: Build) => (/linux/i.test(b.build || '')) === wantLinux
  return [...list].sort((a, b) => Number(isMatch(b)) - Number(isMatch(a)))
}
function onVersionChange(i: number) {
  versionIndex.value = i
  void loadBuilds()
}
let startBuildPending = false
let pendingQuiltInstall = ''
async function startBuild(b: Build) {
  if (startBuildPending) return
  startBuildPending = true
  error.value = ''
  const body: Record<string, unknown> = { url: b.url, file: b.file, size: b.size }
  if (simpleMode.value) {
    if (!javaList.value.length) await loadJava()
    if (!simpleTarget.value) simpleTarget.value = await nextServerName()
    simpleCoreName.value = dialogCore.value?.type || dialogCore.value?.name || ''
    simpleMcVersion.value = dialogVersions.value[versionIndex.value] || ''
    body.server = simpleTarget.value
    body.server_type = simpleCoreName.value
    body.mc_version = simpleMcVersion.value
    if (simpleCoreName.value.toLowerCase() !== 'quilt') body.java_path = firstJavaPath()
    body.min_memory = 1024
    body.max_memory = 2048
    body.memory_unit = 'M'
    body.accept_eula = true
  }
  try {
    closeCoreDialog() 
    const r = await apiPost<{ task_id?: string; async?: boolean }>('/api/downloads', body)
    if (r?.async && r.task_id) pendingQuiltInstall = r.task_id
    await reloadQueue()
    if (r?.task_id && !r.async) selectedId.value = r.task_id
    if (simpleMode.value && simpleTarget.value) showToast(`已开始下载到服务器「${simpleTarget.value}」`)
    else showToast(`已开始下载「${b.file}」`)
  } catch (e) {
    error.value = errText(e)
    failInfo.value = `开始下载「${b.file}」失败:\n${errText(e)}`
  } finally {
    startBuildPending = false
  }
}

function applyQueue(tasks: DlTask[]) {
  queue.value = tasks
  if (firstQueueLoad) {
    for (const t of tasks) {
      if (isTerminal(t)) handledTerminal.add(t.id)
      if (t.notice) handledNotice.add(t.id)
    }
    firstQueueLoad = false
  }
  // notice 是后端对「同名文件=询问」等场景的可读替代行为,必须让用户看见一次。
  for (const t of tasks) {
    if (!t.notice || handledNotice.has(t.id)) continue
    handledNotice.add(t.id)
    noticeInfo.value = `「${t.file}」${t.notice}`
  }
  for (const t of tasks) {
    if (!isTerminal(t) || handledTerminal.has(t.id)) continue
    handledTerminal.add(t.id)
    if (t.status === 'done') {
      onTaskDone(t)
    } else if (!userCancelled.has(t.id)) {
      const why = t.error || (t.status === 'cancelled' ? '已取消' : '未知错误')
      failInfo.value = `「${t.file}」下载失败:\n${why}`
    }
  }
  if (selectedId.value && !queue.value.some((t) => t.id === selectedId.value)) selectedId.value = ''
  syncStream()
}
async function reloadQueue() {
  if (pageDisposed) return
  const request = ++queueRequest
  try {
    const r = await apiGet<{ tasks: DlTask[] }>('/api/downloads')
    if (pageDisposed) return
    if (request > queueApplied) {
      queueApplied = request
      applyQueue(r.tasks ?? [])
    }
  } catch {  }
  if (pageDisposed) return
  const id = pendingQuiltInstall
  if (!id) return
  try {
    const r = await apiGet<{ done: { id: string; status: string; detail?: string; server?: string }[] }>('/api/tasks')
    const task = r.done?.find((item) => item.id === id)
    if (pageDisposed || !task || pendingQuiltInstall !== id) return
    pendingQuiltInstall = ''
    if (task.status === 'done' && simpleMode.value && task.server === simpleTarget.value) {
      await finishSimpleDownload({ file: 'server.jar' })
    } else if (task.status === 'failed') {
      failInfo.value = task.detail || 'Quilt 服务器创建失败。'
    }
  } catch {  }
}
// 本页还有 1s 轮询兜底。
function queueStreamNeeded() {
  return !document.hidden && queue.value.some((t) => !isTerminal(t))
}
function closeQueueStream() {
  if (queueUnsub) { queueUnsub(); queueUnsub = null }
}
function openQueueStream() {
  if (pageDisposed || queueUnsub || document.hidden) return
  queueUnsub = sharedEvents.subscribeDownloads((f) => {
    if (!f.payload || typeof f.payload !== 'object') return
    const nt = f.payload as DlTask
    const i = queue.value.findIndex((x) => x.id === nt.id)
    if (i < 0) {
      return
    }
    queue.value[i] = nt
    if (isTerminal(nt) && !handledTerminal.has(nt.id)) {
      handledTerminal.add(nt.id)
      if (nt.status === 'done') onTaskDone(nt)
      else if (!userCancelled.has(nt.id)) {
        failInfo.value = `「${nt.file}」下载失败:\n${nt.error || (nt.status === 'cancelled' ? '已取消' : '未知错误')}`
      }
    }
  })
}
function syncStream() {
  if (queueStreamNeeded()) openQueueStream()
  else closeQueueStream()
}
async function onVisibilityChange() {
  if (document.hidden) {
    closeQueueStream()
    return
  }
  await reloadQueue()
  syncStream()
}
async function pauseSelected() {
  const t = pauseTarget.value
  if (!t) return
  try { await apiPost(`/api/downloads/${encodeURIComponent(t.id)}/pause`) } catch (e) { error.value = errText(e) }
  await reloadQueue()
}
async function resumeSelected() {
  const t = resumeTarget.value
  if (!t) return
  try { await apiPost(`/api/downloads/${encodeURIComponent(t.id)}/resume`) } catch (e) { error.value = errText(e) }
  await reloadQueue()
}
async function cancelSelected() {
  const t = cancelTarget.value
  if (!t) return
  userCancelled.add(t.id)
  try { await apiDelete(`/api/downloads/${encodeURIComponent(t.id)}`) } catch (e) { error.value = errText(e) }
  await reloadQueue()
}
async function clearFinished() {
  if (pageDisposed || clearingFinished.value) return
  const done = visibleQueue.value.filter((t) => isTerminal(t))
  if (!done.length) return
  clearingFinished.value = true
  error.value = ''
  toast.value = ''
  let removed = 0
  const failures: string[] = []
  try {
    for (const t of done) {
      try {
        await apiDelete(`/api/downloads/${encodeURIComponent(t.id)}`)
        if (pageDisposed) return
        // 早于 DELETE 完成发出的 GET 可能仍包含该任务。
        queueApplied = ++queueRequest
        queue.value = queue.value.filter((item) => item.id !== t.id)
        if (selectedId.value === t.id) selectedId.value = ''
        removed++
      } catch (e) {
        if (pageDisposed) return
        failures.push(`「${t.file}」${errText(e)}`)
      }
    }
    if (removed) showToast(`已清除 ${removed} 条已完成任务`)
    if (failures.length) error.value = `未能清除 ${failures.length} 条下载任务：${failures.join('；')}`
    await reloadQueue()
  } finally {
    clearingFinished.value = false
  }
}
async function openDownloadFolder() {
  let dir = downloadDir.value
  if (!dir) {
    try {
      const r = await apiGet<{ items: DlCore[]; dir?: string }>('/api/cores/downloaded')
      if (r.dir) {
        downloadDir.value = r.dir
        dir = r.dir
      }
    } catch { /* 取不到就走下面的兜底提示 */ }
  }
  if (!dir) {
    showToast('取不到服务器的下载目录,请稍后重试')
    return
  }
  const copied = await copyTextToClipboard(dir, { label: '服务器下载目录路径' })
  showToast(
    copied.ok
      ? 'Web 版无法打开服务器上的文件管理器,已复制服务器下载目录: ' + dir
      : copied.message + ' 服务器下载目录: ' + dir,
  )
}

// ---- 已下载的核心 / 记录 ----
async function reloadDownloaded() {
  try {
    const r = await apiGet<{ items: DlCore[]; dir?: string }>('/api/cores/downloaded')
    downloaded.value = r.items ?? []
    if (r.dir) downloadDir.value = r.dir
  } catch { /* 忽略 */ }
}
function pickDownloaded(d: DlCore) {
  setPendingCore({
    file: d.file, path: d.path, core_name: d.core_name, mc_version: d.mc_version,
  })
  requestNav('configure')
}
async function openRecords() {
  recordsOpen.value = true
  try {
    const r = await apiGet<{ records: DlRecord[] }>('/api/downloads/records')
    records.value = r.records ?? []
  } catch (e) {
    error.value = errText(e)
  }
}
async function clearRecords() {
  try {
    await apiDelete('/api/downloads/records')
    records.value = []
  } catch (e) {
    error.value = errText(e)
  }
}
async function startCustom() {
  const url = customUrl.value.trim()
  if (!url) {
    // 校验留在弹窗内:不关弹窗、不打页面级红字。
    customError.value = '请输入下载链接'
    keepCustomOpen = true
    return
  }
  if (customBusy.value) return // 提交在途:忽略重复点击(幂等,见 P3-4)
  customError.value = ''
  error.value = ''
  customBusy.value = true
  try {
    // 文件名由链接推导(Windows fileNameFromUrl);后端 /api/downloads 需要 file。
    await apiPost('/api/downloads', { url, file: fileNameFromUrl(url) })
    customUrl.value = ''
    await reloadQueue()
  } catch (e) {
    // 主按钮点击时 WinContentDialog 已经先关掉自己了,而失败发生在 await 之后,
    // 所以这里必须显式置回 true。
    customError.value = errText(e)
    error.value = ''
    customOpen.value = true
  } finally {
    customBusy.value = false
  }
}

onMounted(async () => {
  simpleMode.value = simpleFlagSet()
  // 浮层定位:挂载即量一次,随后靠 ResizeObserver + resize 跟随布局变化。
  syncDlFloat()
  window.addEventListener('resize', syncDlFloat)
  if (typeof ResizeObserver !== 'undefined' && mainRef.value) {
    dlRo = new ResizeObserver(() => syncDlFloat())
    dlRo.observe(mainRef.value)
  }
  try {
    await loadSettings()
  } catch {  }
  if (pageDisposed) return
  const i = sourceValues.indexOf(getStr('Download', 'downloadSource', 'CoreYun'))
  sourceIndex.value = i < 0 ? 0 : i
  void loadJava()
  void loadHostPlatform()
  await reload()
  if (pageDisposed) return
  await reloadQueue()
  if (pageDisposed) return
  await reloadDownloaded()
  if (pageDisposed) return
  syncDlFloat()
  timer = window.setInterval(() => { void reloadQueue() }, POLL_MS.downloadQueue)
  document.addEventListener('visibilitychange', onVisibilityChange)
})
onBeforeUnmount(() => {
  pageDisposed = true
  if (timer !== undefined) window.clearInterval(timer)
  if (toastTimer !== undefined) window.clearTimeout(toastTimer)
  if (simpleNavTimer !== undefined) window.clearTimeout(simpleNavTimer)
  window.removeEventListener('resize', syncDlFloat)
  document.removeEventListener('visibilitychange', onVisibilityChange)
  if (dlRo) { dlRo.disconnect(); dlRo = undefined }
  closeQueueStream()
})
</script>

<style scoped>
.page { display: flex; flex-direction: column; }
.dim { opacity: 0.7; }
.err { color: #C42B1C; }
.dirbar { display: flex; align-items: baseline; gap: 8px; flex-wrap: wrap; margin: 4px 0 2px; }
.dirpath { word-break: break-all; opacity: 0.85; }
.toast { color: var(--fill-color-accent-default, #005fb8); }

.toolbar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin: 10px 0 8px; }

.simple-bar {
  display: flex; align-items: center; gap: 10px; margin: 10px 0 0; padding: 10px 14px;
  border-radius: 10px; border: 1px solid var(--fill-color-accent-default, #005fb8);
  background: rgba(0, 95, 184, 0.08);
}
.simple-glyph {
  font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif;
  color: var(--fill-color-accent-default, #005fb8); flex: none;
}
.simple-text { flex: 1; min-width: 0; }
.simple-exit { flex: none; }
.simple-done {
  display: flex; flex-direction: column; gap: 6px; margin: 10px 0 0; padding: 12px 14px;
  border-radius: 10px; border: 1px solid var(--fill-color-accent-default, #005fb8);
  background: var(--fill-color-card-background-default, #fcfcfc);
}
.simple-done-actions { display: flex; flex-wrap: wrap; gap: 8px; margin-top: 2px; }

.status { display: block; }
.load-fail {
  display: flex; flex-direction: column; align-items: flex-start; gap: 6px;
  padding: 12px 14px; border-radius: 10px;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--fill-color-card-background-default, #fcfcfc);
}
.body { display: flex; align-items: flex-start; gap: 8px; margin-top: 12px; }
.main { flex: 1; min-width: 0; }

.grid { display: flex; flex-wrap: wrap; gap: 16px; }
.card {
  width: 230px; min-height: 170px; padding: 14px; border-radius: 10px; cursor: pointer;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  display: flex; flex-direction: column; gap: 8px;
  transition: transform 0.15s ease, box-shadow 0.15s ease;
}
.card:hover { transform: translateY(-2px); box-shadow: 0 6px 16px rgba(0, 0, 0, 0.12); }
.sk-card {
  width: 240px; height: 170px; border-radius: 10px;
  background: var(--fill-color-subtle-secondary, #e2e2e2);
}
.logo-letter {
  width: 48px; height: 48px; border-radius: 8px; flex: none;
  display: flex; align-items: center; justify-content: center;
  background: var(--fill-color-accent-default, #005fb8);
  /* 强调底上的字母:同 .ver-sel,深色下强调色是浅色,文字色必须跟着换。 */
  color: var(--accent-text, #fff); font-size: 24px; font-weight: 700;
}
.logo-letter.sm { width: 40px; height: 40px; font-size: 20px; border-radius: 6px; }
.logo-letter.xs { width: 32px; height: 32px; font-size: 16px; border-radius: 6px; }

.dl-float {
  position: fixed; bottom: 20px; z-index: 40;
}
.dl-float.mini { display: flex; justify-content: flex-end; pointer-events: none; }
.dl-section {
  position: relative;
  padding: 12px; border-radius: 12px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.22), 0 2px 8px rgba(0, 0, 0, 0.12);
}
/* 原版镜像源列表底部 44px 透明→卡片底色渐变,浮层上方同样铺一层,
   滚过的卡片渐隐进浮层而不是被硬边切断;pointer-events:none 保证不挡点击。 */
.dl-section::before {
  content: ''; position: absolute; left: 0; right: 0; bottom: 100%;
  height: 44px; pointer-events: none;
  background: linear-gradient(to bottom, rgba(0, 0, 0, 0),
              var(--fill-color-card-background-default, #fcfcfc));
}
.dl-head { display: flex; align-items: center; gap: 8px; }
.toggle-btn { margin-left: auto; }
.dl-host { height: 150px; margin-top: 6px; overflow-y: auto; }
.dl-grid { display: flex; flex-wrap: wrap; gap: 12px; }
.dl-card {
  width: 230px; min-height: 120px; padding: 10px 12px; border-radius: 10px; cursor: pointer;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  display: flex; flex-direction: column; gap: 6px;
  transition: transform 0.15s ease, box-shadow 0.15s ease;
}
.dl-card:hover { transform: translateY(-2px); box-shadow: 0 6px 16px rgba(0, 0, 0, 0.12); }

.dl-mini {
  pointer-events: auto;
  display: flex; align-items: center; gap: 6px;
  height: 40px; padding: 0 12px; border-radius: 20px; cursor: pointer;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  box-shadow: 0 8px 20px rgba(0, 0, 0, 0.18), 0 1px 3px rgba(0, 0, 0, 0.10);
  /* 悬浮胶囊的文字色:原来引用未定义的 --text-fill-color-primary,恒取 #1b1b1b。
     它的底色是卡片令牌(深色下已转深),文字色必须一起跟随,否则深色下深字压深底。 */
  color: var(--TextFillColorPrimaryBrush, #1b1b1b);
}
.dl-mini:hover { background: var(--fill-color-subtle-secondary, #f0f0f0); }
.dl-mini-icon { font-size: 12px; }
.dl-mini-count { font-size: 12px; opacity: 0.85; }

.queue-panel {
  width: 250px; flex: 0 0 250px; align-self: flex-start; position: sticky; top: 0;
  max-height: calc(100vh - 120px); border-radius: 8px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  display: flex; flex-direction: column;
  transition: width 0.2s ease, flex-basis 0.2s ease;
}
.queue-panel.collapsed { width: 44px; flex-basis: 44px; }
.expand-btn { margin: 10px auto 0; }
.queue-content { flex: 1; min-height: 0; display: flex; flex-direction: column; gap: 8px; padding: 12px; }
.queue-head { display: flex; align-items: center; justify-content: space-between; }
.queue-actions { display: flex; flex-direction: column; gap: 8px; }
.queue-row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.queue-list { flex: 1; min-height: 60px; overflow-y: auto; display: flex; flex-direction: column; gap: 8px; }
.q-row {
  display: flex; flex-direction: column; gap: 3px; padding: 6px 8px;
  border-radius: 6px; border: 1px solid transparent; cursor: pointer;
}
.q-row:hover { background: var(--fill-color-subtle-secondary, #f0f0f0); }
.q-row.sel {
  border-color: var(--fill-color-accent-default, #005fb8);
  background: rgba(0, 95, 184, 0.06);
}
.q-file { display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.q-bar { width: 100%; }
/* 任务上的 notice(如「同名文件=询问 → 已按覆盖继续下载」)常驻在任务行里,颜色由
   WinTextBlock 的 Foreground 属性给出(见模板);.q-notice 保留作定位锚点。 */

.glyph { font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif; font-size: 12px; }
.glyph-btn { min-height: 28px; }

.dlg { display: flex; flex-direction: column; gap: 8px; min-width: 380px; }
.records { max-height: 400px; overflow-y: auto; }
.rec-row { display: flex; flex-direction: column; gap: 2px; padding: 4px 0; }
.fail-body { white-space: pre-line; }
.ver-dialog { display: flex; flex-direction: column; gap: 10px; min-width: 420px; min-height: 300px; }
.ver-head { display: flex; align-items: center; gap: 10px; }
.java-hint { opacity: 0.75; }
.dlg-status { display: flex; flex-direction: row; align-items: center; gap: 8px; }
.dlg-status > :first-child { flex: 1; }
.build-scroll { max-height: 260px; overflow-y: auto; display: flex; flex-direction: column; }
.build-btn { width: 100%; justify-content: flex-start; text-align: left; margin-bottom: 4px; }
</style>
