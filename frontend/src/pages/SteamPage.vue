<template>
  <div class="page">
    <!-- 顶部操作行:标题 + 刷新(Windows SteamPage.xaml 第 14-18 行) -->
    <ReadOnlyNotice Text="当前账号为只读;安装 SteamCMD 与部署游戏服务器需要管理员。" />
    <div class="toolbar">
      <WinTextBlock Text="Steam 游戏" FontSize="28" IsSemiBold />
      <WinButton Content="刷新" :IsEnabled="!(loading)" @click="refreshAll" />
    </div>

    <!-- SteamCMD 环境卡片 -->
    <div class="card cmd-card">
      <WinTextBlock Text="SteamCMD 环境" IsSemiBold />
      <WinTextBlock :Text="cmdStatusText" Opacity="0.8" TextWrapping="Wrap" />
      <div class="toolbar-row">
        <WinButton v-if="canWrite" :Content="installed ? '重新安装' : '安装 SteamCMD'" :IsEnabled="!(installing)" @click="install" />
        <WinButton Content="打开目录" @click="openSteamDir" />
      </div>
      <WinProgressBar v-if="installing" Height="6" :IsIndeterminate="installPercent < 0"
                      :Value="Math.max(0, installPercent)" />
      <WinTextBlock v-if="installStatus" :Text="installStatus" FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
    </div>

   <!-- 自定义 AppID 部署卡片 -->
    <div class="card">
      <WinTextBlock Text="自定义 AppID 部署" IsSemiBold />
      <div class="toolbar-row">
        <!-- WinNumberBox 只在失焦/回车时才提交 Value(且失焦提交还延迟 120ms),
             键盘输入后直接点右侧按钮会读到旧值:这里额外监听 update:Text 即时同步。 -->
        <WinNumberBox v-model:Value="customAppID" :Minimum="1" @update:Text="onAppIDText"
                      SpinButtonPlacementMode="Compact" MinWidth="140" />
        <WinButton Content="查询名称" :IsEnabled="!(lookingUp)" @click="lookup" />
        <WinButton v-if="canWrite" Style="AccentButtonStyle" Content="部署" :IsEnabled="!(deploying)" @click="deployCustom" />
      </div>
      <WinTextBlock :Text="appIdNameText" FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
    </div>

    <div class="list-head">
      <WinTextBlock Text="可用游戏" FontSize="18" IsSemiBold />
      <WinTextBox v-model:Text="query" PlaceholderText="搜索游戏…" Width="260" MinWidth="260" />
    </div>

    <div class="manifest-line">
      <WinTextBlock :Text="manifestText" FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
      <WinButton v-if="eggStatus?.error && !eggStatus?.syncing" Content="重新获取列表" @click="retryManifest" />
    </div>
    <WinTextBlock v-if="manifestWarning" :Text="manifestWarning" FontSize="12"
                  Foreground="#C42B1C" TextWrapping="Wrap" />

    <WinTextBlock v-if="loading && !games.length" Text="正在加载游戏列表…" FontSize="12" Opacity="0.7" />
    <div v-if="loading && !games.length" class="grid game-grid">
      <div v-for="i in 8" :key="'sk' + i" class="game-card skeleton-card">
        <div class="card-media"></div>
        <div class="sk-line" style="width: 65%"></div>
        <div class="sk-line" style="width: 45%; min-height: 32px"></div>
      </div>
    </div>
    <div v-else class="grid game-grid">
      <div v-for="g in games" :key="g.key || g.appid" class="game-card" @click="openDetail(g)">
        <div class="card-media">
          <img v-if="iconUrlOf(g) && !iconFailed.has(cardKey(g))" class="media-img"
               :src="iconUrlOf(g)" :alt="gameTitle(g)"
               loading="lazy" decoding="async"
               @error="onIconError(g)" @load="onIconLoad(g)" />
          <div v-else-if="loading && !games.length" class="media-ph"></div>
          <div v-else class="media-ph media-ph-fallback">
            <span class="ph-initial">{{ initialOf(g) }}</span>
            <span class="ph-name">{{ gameTitle(g) }}</span>
          </div>
        </div>
        <div class="card-head">
          <WinTextBlock class="card-name" :Text="gameTitle(g)" FontSize="16" IsSemiBold
                        TextTrimming="CharacterEllipsis" />
          <span class="badge badge-appid">{{ g.appid }}</span>
        </div>
        <WinTextBlock class="card-desc" :Text="descOf(g)" FontSize="12" Opacity="0.75"
                      TextWrapping="Wrap" MaxLines="2" TextTrimming="CharacterEllipsis" />
        <div v-if="canWrite" class="card-actions">
          <WinButton Style="AccentButtonStyle" Content="部署" :IsEnabled="!(deploying)"
                     @click.stop="openVars(g)" />
        </div>
      </div>
    </div>

    <div v-if="pages > 1" class="pager">
      <WinButton Content="上一页" :IsEnabled="!(page <= 1)" @click="gotoPage(page - 1)" />
      <WinTextBlock :Text="pageInfoText" FontSize="12" Opacity="0.7" />
      <WinButton Content="下一页" :IsEnabled="!(page >= pages)" @click="gotoPage(page + 1)" />
    </div>

    <WinTextBlock Text="已部署服务器" FontSize="18" IsSemiBold />
    <WinTextBlock v-if="!deployed.length" Text="还没有部署 Steam 服务器。" Opacity="0.6" />
    <div class="grid dep-grid">
      <div v-for="s in deployed" :key="s.name" class="dep-card" @click="openServerWindow(s.name)">
        <div class="card-media dep-media">
          <img v-if="serverIcon(s) && !iconFailed.has('dep:' + s.name)" class="media-img"
               :src="serverIcon(s)" :alt="s.name" loading="lazy" decoding="async"
               @error="onServerIconError(s)" />
          <div v-else class="media-ph media-ph-fallback">
            <span class="ph-initial">{{ (s.name || '?').slice(0, 1).toUpperCase() }}</span>
            <span class="ph-name">{{ s.name }}</span>
          </div>
        </div>
        <div class="card-head">
          <WinTextBlock class="card-name" :Text="s.name" FontSize="16" IsSemiBold
                        TextTrimming="CharacterEllipsis" />
          <span class="badge badge-appid">{{ s.appid || '—' }}</span>
          <span class="badge" :class="s.running ? 'badge-run' : 'badge-stop'">{{ s.running ? '运行中' : '已停止' }}</span>
        </div>
        <WinTextBlock class="card-desc" :Text="'AppID: ' + (s.appid || '—')" FontSize="12" Opacity="0.75" />
        <div class="card-actions">
          <button v-if="canWrite" class="act" :disabled="deploying" @click.stop="toggleRun(s)">{{ s.running ? '停止' : '启动' }}</button>
          <button class="act" @click.stop="openServerWindow(s.name, 'settings')">编辑</button>
          <button class="act" @click.stop="openServerFolder(s.name)">打开目录</button>
          <button v-if="canWrite" class="act act-danger" @click.stop="askDelete(s.name)">删除</button>
        </div>
      </div>
    </div>

    <WinContentDialog
      v-if="detail"
      :IsOpen="!!detail"
      :Title="gameTitle(detail)"
      :PrimaryButtonText="canWrite ? '部署' : ''"
      CloseButtonText="关闭"
      DefaultButton="Close"
      @PrimaryButtonClick="deployFromDetail"
      @CloseButtonClick="detail = null"
      @Closed="detail = null">
      <div class="detail">
        <div v-for="r in detailRows" :key="r.label" class="detail-row">
          <WinTextBlock class="detail-label" :Text="r.label" IsSemiBold MinWidth="70" />
          <WinTextBlock :Text="r.value" TextWrapping="Wrap" />
        </div>
        <WinTextBlock :Text="detailDesc" TextWrapping="Wrap" Opacity="0.85" />
      </div>
    </WinContentDialog>

    <WinContentDialog
      v-if="varGame && canWrite"
      :IsOpen="!!varGame"
      :Title="'部署「' + varNameTitle + '」'"
      PrimaryButtonText="开始部署"
      CloseButtonText="取消"
      DefaultButton="Primary"
      @PrimaryButtonClick="confirmDeploy"
      @CloseButtonClick="varGame = null"
      @Closed="varGame = null">
      <div class="vars">
        <template v-if="viewableVars.length">
          <WinTextBlock Text="启动变量(留空使用默认值)" FontSize="12" Opacity="0.75" />
          <div v-for="v in viewableVars" :key="v.env_variable" class="var-row">
            <WinTextBlock :Text="varLabel(v)" FontSize="12" MinWidth="220" />
            <!-- user_editable=false 的项按 egg 声明**只读**(只展示默认值,不允许改):
                 例如 RCON_PORT/TV_PORT/PUBLIC_IP 这类由面板或部署环境决定的变量。 -->
            <WinTextBox v-model:Text="varValues[v.env_variable]" :PlaceholderText="v.default_value"
                        :IsReadOnly="!v.user_editable" MinWidth="180" />
          </div>
        </template>
        <WinTextBlock v-else Text="该游戏没有可配置的变量,将使用默认值部署。" FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
      </div>
    </WinContentDialog>

    <WinContentDialog
      v-if="progressOpen"
      :IsOpen="progressOpen"
      Title="部署进度"
      :PrimaryButtonText="canWrite ? '取消部署' : ''"
      CloseButtonText="后台运行"
      @PrimaryButtonClick="cancelDeploy"
      @CloseButtonClick="progressOpen = false"
      @Closed="progressOpen = false">
      <div class="progress">
        <WinProgressBar Height="6" :IsIndeterminate="deployPercent < 0" :Value="Math.max(0, deployPercent)" />
        <WinTextBlock :Text="deployStatusText" FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
        <div class="log"><pre>{{ deploy.log_tail || '(暂无日志)' }}</pre></div>
      </div>
    </WinContentDialog>

    <WinContentDialog
      v-if="deleteTarget && canWrite"
      :IsOpen="!!deleteTarget"
      Title="删除 Steam 服务器"
      PrimaryButtonText="删除"
      CloseButtonText="取消"
      DefaultButton="Close"
      @PrimaryButtonClick="confirmDelete"
      @CloseButtonClick="deleteTarget = ''"
      @Closed="deleteTarget = ''">
      <WinTextBlock class="prewrap"
                    :Text="'确定要删除服务器「' + deleteTarget + '」吗?\n将移除服务器配置,但保留游戏文件。'"
                    TextWrapping="Wrap" />
    </WinContentDialog>

    <WinContentDialog
      v-if="dlg.open"
      :IsOpen="dlg.open"
      :Title="dlg.title"
      :PrimaryButtonText="dlg.primary"
      :CloseButtonText="dlg.close"
      @PrimaryButtonClick="runDialogAction"
      @CloseButtonClick="closeDialog"
      @Closed="closeDialog">
      <WinTextBlock class="prewrap" :Text="dlg.message" TextWrapping="Wrap" />
    </WinContentDialog>

    <WinContentDialog
      v-if="dirInfo"
      :IsOpen="!!dirInfo"
      Title="服务器目录"
      PrimaryButtonText="复制路径"
      CloseButtonText="关闭"
      @PrimaryButtonClick="copyDirPath"
      @CloseButtonClick="dirInfo = ''"
      @Closed="dirInfo = ''">
      <WinTextBlock :Text="dirInfo" FontSize="13" TextWrapping="Wrap" IsTextSelectionEnabled />
    </WinContentDialog>

    <WinTextBlock v-if="error" :Text="error" FontSize="12" Foreground="#C42B1C" TextWrapping="Wrap" />
    <WinTextBlock v-if="toast" :Text="toast" FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import ReadOnlyNotice from '../components/ReadOnlyNotice.vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinButton from '../wui/WinButton.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinNumberBox from '../wui/WinNumberBox.vue'
import WinProgressBar from '../wui/WinProgressBar.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import { apiGet, apiPost, apiDelete } from '../api'
import { canWrite } from '../auth'
import { copyTextToClipboard } from '../copyText'
import { eggCoverageText, eggDegradedText, eggElapsedText } from '../eggStatusText'

interface EggVar {
  name: string; description: string; env_variable: string
  default_value: string; user_viewable: boolean; user_editable: boolean
  rules?: string
}
interface SteamGame {
  key: string; name_cn: string; name_en: string; appid: string
  client_appid?: string
  direct_install?: boolean
  ports: number[]; tip: string; author?: string; version?: string
  description?: string; icon?: string; image?: string
  variables?: EggVar[]
}
interface DeployState {
  server_name: string; game: string; appid: string
  status: string; log_tail: string; error?: string; progress?: number
}
interface GameResp {
  games: SteamGame[]; total: number; page: number; size: number
  steamcmd_installed?: boolean; steamcmd_dir?: string
  // source=repo(本次从仓库拉到)/cache(上次成功结果)/embedded(内嵌兜底)。
  egg_platform?: string; egg_source?: string; egg_updated_at?: string; egg_synced_at?: string
  egg_stale?: boolean; egg_syncing?: boolean; egg_note?: string; egg_error?: string
  egg_rev?: number; egg_manifest?: boolean
  // 可观测性(与 EggStatus 一一对应,前缀 egg_)。
  egg_coverage_got?: number; egg_coverage_want?: number; egg_reused?: number
  egg_elapsed_ms?: number; egg_path?: string; egg_degraded?: string
}
interface EggStatus {
  platform: string; source: string; updated_at: string; synced_at: string
  stale: boolean; syncing: boolean; count: number; games: number
  manifest: boolean; note: string; error: string; rev: number; sha: string
  // 可观测性(后端新增):覆盖率 87/89、沿用缓存数、本轮耗时、抓取路径与降级原因。
  coverage_got?: number; coverage_want?: number; reused?: number
  elapsed_ms?: number; path?: string; degraded?: string
}
interface DeployedServer {
  name: string; game: string; appid: string; running: boolean; program?: string
}

const PAGE_SIZE = 24

const games = ref<SteamGame[]>([])
const installed = ref(false)
const installing = ref(false)
const installPercent = ref(-1)
const installStatus = ref('')
const loading = ref(false)
const error = ref('')
const toast = ref('')
const deploying = ref(false)
const deploy = ref<DeployState>({ server_name: '', game: '', appid: '', status: 'idle', log_tail: '' })
const progressOpen = ref(false)
// 用户点过「取消部署」:后端把进程收尾后状态会变成 failed/已取消,
// 这属于用户主动取消,不能再弹「部署失败」吓人。
const cancelRequested = ref(false)
const deployed = ref<DeployedServer[]>([])
const dirInfo = ref('')
const iconFailed = ref<Set<string>>(new Set())
const serverIcons = ref<Record<string, string>>({})
const steamCmdDir = ref('')

const query = ref('')
const page = ref(1)
const total = ref(0)
const pages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))
const pageInfoText = computed(() =>
  `第 ${page.value} / ${pages.value} 页 · 共 ${total.value} 个游戏`)

const eggStatus = ref<EggStatus | null>(null)
const manifestWarning = ref('')
const manifestRev = ref(-1)
let manifestTimer: ReturnType<typeof setInterval> | null = null
let manifestPolls = 0
const MANIFEST_POLL_MS = 1000
// 抓取超时上限(25s 后端超时 + 余量):避免网络卡死时无限轮询。
const MANIFEST_MAX_POLLS = 40

function fmtLocal(iso: string): string {
  if (!iso) return '未知时间'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '未知时间'
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}
// manifestText:游戏列表数据来源一行(在线(刚刚更新)/上次更新(时间)/软件内置)+ 平台 + 收录情况。
const manifestText = computed(() => {
  const st = eggStatus.value
  if (!st) return ''
  const plat = st.platform ? `平台 ${st.platform}` : ''
  const n = st.games ? `${st.games} 款` : ''
  const tail = [plat, n, eggCoverageText(st), eggElapsedText(st), eggDegradedText(st)]
    .filter(Boolean).join(' · ')
  if (st.syncing) {
    return `游戏列表:正在更新…${tail ? ' · ' + tail : ''}`
  }
  if (st.source === 'repo') return `游戏列表:在线更新(刚刚同步)${tail ? ' · ' + tail : ''}`
  if (st.source === 'cache') return `游戏列表:上次更新的数据(${fmtLocal(st.updated_at)})${tail ? ' · ' + tail : ''}`
  return `游戏列表:软件内置(暂时无法在线更新)${tail ? ' · ' + tail : ''}`
})

function applyEggStatus(st: EggStatus | null) {
  if (!st) return
  eggStatus.value = st
  // 失败提示:后端已给出可读整句(含「当前显示的是上次更新的数据(时间)」),
  // 兜底也拼一句,避免只显示一个 error 码。
  manifestWarning.value = st.error
    ? (st.note || `游戏列表更新失败:${st.error};当前显示的是上次更新的数据(${fmtLocal(st.updated_at)})`)
    : ''
  if (manifestRev.value < 0) {
    manifestRev.value = st.rev
    return
  }
  // rev 变化 = 后端接受了新清单:重新拉列表(第一页,保留当前搜索词)。
  if (st.rev !== manifestRev.value) {
    manifestRev.value = st.rev
    void loadGames(false)
  }
}

async function loadEggStatus(): Promise<EggStatus | null> {
  try {
    const st = await apiGet<EggStatus>('/api/steam/eggs/status')
    applyEggStatus(st)
    return st
  } catch {
    return null 
  }
}

function stopManifestPoll() {
  if (manifestTimer) {
    clearInterval(manifestTimer)
    manifestTimer = null
  }
}

function pollManifest() {
  stopManifestPoll()
  manifestPolls = 0
  manifestTimer = setInterval(() => {
    manifestPolls += 1
    void loadEggStatus().then((st) => {
      if (!st) return
      if (!st.syncing && !st.stale) {
        stopManifestPoll() 
        return
      }
      if (manifestPolls >= MANIFEST_MAX_POLLS) stopManifestPoll() 
    })
  }, MANIFEST_POLL_MS)
}

async function syncEggManifest() {
  await loadEggStatus()
  if (eggStatus.value?.syncing) {
    pollManifest()
    return
  }
  // 去抖窗口内(后端 3 分钟内不重复同步)也算「已是最新」,不再轮询。
  if (eggStatus.value && !eggStatus.value.stale) return
  pollManifest()
}

function retryManifest() {
  manifestWarning.value = ''
  void syncEggManifest()
}

const customAppID = ref(1)
const lookState = ref<'idle' | 'loading' | 'found' | 'missing'>('idle')
const lookedUpAppID = ref('')
const lookedUpName = ref('')
const lookingUp = ref(false)

function onAppIDText(text: string) {
  const n = Number(String(text).trim())
  if (Number.isFinite(n) && n >= 1) customAppID.value = Math.trunc(n)
}
const appIdNameText = computed(() => {
  if (lookState.value === 'loading') return '查询中…'
  if (lookState.value === 'found') return `名称: ${lookedUpName.value}  (AppID ${lookedUpAppID.value})`
  if (lookState.value === 'missing') return `未找到 AppID ${lookedUpAppID.value} 的名称`
  return ''
})

const varGame = ref<SteamGame | null>(null)
const varValues = ref<Record<string, string>>({})
const varName = ref('')
const detail = ref<SteamGame | null>(null)
const deleteTarget = ref('')
const dlg = ref<{ open: boolean; title: string; message: string; close: string; primary: string; action: (() => void) | null }>(
  { open: false, title: '', message: '', close: '', primary: '', action: null })

const viewableVars = computed(() => (varGame.value?.variables ?? []).filter((v) => v.user_viewable))
function varLabel(v: EggVar): string {
  const rules = String(v.rules ?? '').split('|').map((r) => r.trim().toLowerCase())
  const star = rules.includes('required') ? ' *' : ''
  const ro = v.user_editable ? '' : '  只读'
  return `${v.name}(${v.env_variable})${star}${ro}`
}
const installFailed = ref(false)
const cmdStatusText = computed(() => {
  if (installFailed.value) {
    return steamCmdDir.value
      ? ('安装未完成:文件已解包到 ' + steamCmdDir.value + ',但 SteamCMD 自身未能就绪(可点「重新安装」重试)。')
      : '安装未完成(可点「安装 SteamCMD」重试)。'
  }
  if (installing.value) return '正在安装 SteamCMD…'
  return installed.value ? ('已安装: ' + steamCmdDir.value) : '未安装 SteamCMD,请先安装。'
})

// 接口错误统一去掉 fetch 包装加的 "Error: " 前缀(ServersPage 同款处理)。
function errText(e: unknown) {
  return String(e).replace(/^Error:\s*/, '')
}
function gameTitle(g: { name_cn?: string; name_en?: string; key?: string }): string {
  return (g.name_cn || '').trim() || (g.name_en || '').trim() || (g.key || '').trim()
}
function descOf(g: SteamGame): string {
  return (g.tip || g.description || '').trim()
}
// cardKey:卡片去重键(与 v-for 的 :key 一致)。
function cardKey(g: SteamGame): string {
  return String(g.key || g.appid || '')
}
// iconUrlOf:卡片图走后端同源代理。
// 直接渲染后端给的 g.icon(Steam CDN 头图)有两个问题:
//   2. 浏览器直连 cdn.cloudflare.steamstatic.com 会被网络抖动/防盗链影响。
function iconUrlOf(g: SteamGame): string {
  const appid = (g.appid || '').trim()
  const client = (g.client_appid || '').trim()
  const key = (g.key || '').trim()
  if (!appid && !client && !key) return ''
  const q = new URLSearchParams()
  if (appid) q.set('appid', appid)
  if (client) q.set('client', client)
  if (key) q.set('key', key)
  return '/api/steam/icon?' + q.toString()
}
function initialOf(g: SteamGame): string {
  const t = gameTitle(g).trim()
  if (!t) return '?'
  return t.slice(0, 1).toUpperCase()
}
// serverIcon:已部署服务器卡片的图标 URL(拿不到就返回空,走占位)。
function serverIcon(s: DeployedServer): string {
  return serverIcons.value[s.appid || ''] || ''
}
function onServerIconError(s: DeployedServer) {
  const next = new Set(iconFailed.value)
  next.add('dep:' + s.name)
  iconFailed.value = next
}
async function loadServerIcons() {
  const ids = Array.from(new Set(deployed.value.map((s) => (s.appid || '').trim()).filter(Boolean)))
  await Promise.all(ids.map(async (appid) => {
    if (serverIcons.value[appid] !== undefined) return
    try {
      const r = await apiGet<{ game: SteamGame }>(`/api/steam/game?appid=${encodeURIComponent(appid)}`)
      const g = r.game
      if (g) serverIcons.value = { ...serverIcons.value, [appid]: iconUrlOf(g) }
    } catch {
    }
  }))
}

function onIconError(g: SteamGame) {
  const key = cardKey(g)
  const next = new Set(iconFailed.value)
  next.add(key)
  iconFailed.value = next
}
function onIconLoad(g: SteamGame) {
  const key = cardKey(g)
  if (!iconFailed.value.has(key)) return
  const next = new Set(iconFailed.value)
  next.delete(key)
  iconFailed.value = next
}

const detailRows = computed(() => {
  const g = detail.value
  if (!g) return [] as { label: string; value: string }[]
  const rows: { label: string; value: string }[] = []
  if (g.appid) rows.push({ label: 'AppID', value: g.appid })
  if ((g.author || '').trim()) rows.push({ label: '作者', value: (g.author || '').trim() })
  if ((g.version || '').trim()) rows.push({ label: '版本', value: (g.version || '').trim() })
  return rows
})
const detailDesc = computed(() => descOf(detail.value ?? ({} as SteamGame)) || '(暂无介绍)')
const varNameTitle = computed(() => {
  const g = varGame.value
  if (!g) return ''
  // 服务器名不能包含 \ / : * ? " < > |(后端校验);默认名取自游戏标题,
  // 「饥荒:联机版」「方舟:生存进化」这类标题带冒号,不净化会直接部署失败。
  return (varName.value || gameTitle(g) || g.appid).replace(/[\\/:*?"<>|]/g, '-')
})

// 部署状态文案与进度:后端给出 progress 时用确定进度,否则从日志里解析百分比。
const deployStatusText = computed(() => {
  const d = deploy.value
  if (!d || !d.status) return '正在启动部署…'
  // 取消时后端把 error 也写成「已取消」,不能再走下面的「部署失败: …」分支。
  if (d.status === 'cancelled') return '部署已取消'
  if (d.error) return `部署失败: ${d.error}`
  const parts: string[] = []
  if (d.server_name) {
    parts.push(d.appid ? `${d.server_name} / AppID ${d.appid}` : d.server_name)
  }
  if (d.status === 'installing') parts.push('正在安装')
  else if (d.status === 'deploying') parts.push('正在下载游戏服务端')
  else if (d.status === 'done') parts.push('部署完成')
  else if (d.status === 'failed') parts.push('部署失败')
  else parts.push(d.status)
  const pct = deployPercent.value
  if (pct >= 0) parts.push(pct.toFixed(1) + '%')
  return parts.join(' · ')
})
const deployPercent = computed(() => {
  const d = deploy.value
  if (!d) return -1
  if (typeof d.progress === 'number' && Number.isFinite(d.progress) && d.progress >= 0) {
    return Math.min(100, Math.max(0, d.progress))
  }
  const tail = d.log_tail || ''
  const re = /progress:\s*([\d.]+)(?:\s*\(\s*([\d.]+)\s*\/\s*([\d.]+)\s*\))?/g
  let m: RegExpExecArray | null
  let pct = -1
  while ((m = re.exec(tail)) !== null) {
    const recv = Number(m[2])
    const total = Number(m[3])
    if (Number.isFinite(recv) && Number.isFinite(total) && total > 0) pct = (recv / total) * 100
    else if (Number.isFinite(Number(m[1]))) pct = Number(m[1])
  }
  if (pct >= 0) return Math.min(100, Math.max(0, pct))
  const matches = tail.match(/([\d.]+)\s*%/g)
  if (!matches || !matches.length) return -1
  const last = matches[matches.length - 1].replace('%', '').trim()
  const n = Number(last)
  return Number.isFinite(n) ? Math.min(100, Math.max(0, n)) : -1
})

let searchTimer: ReturnType<typeof setTimeout> | null = null
let statusTimer: ReturnType<typeof setInterval> | null = null

async function loadGames(withRefresh = false) {
  loading.value = true
  try {
    const url = `/api/steam/games?q=${encodeURIComponent(query.value)}` +
      `&page=${page.value}&size=${PAGE_SIZE}` + (withRefresh ? '&refresh=1' : '')
    const r = await apiGet<GameResp>(url)
    games.value = r.games ?? []
    total.value = r.total ?? games.value.length
    if (typeof r.steamcmd_installed === 'boolean') installed.value = r.steamcmd_installed
    if (r.steamcmd_dir) steamCmdDir.value = r.steamcmd_dir
    applyEggStatus({
      platform: r.egg_platform ?? '', source: r.egg_source ?? '',
      updated_at: r.egg_updated_at ?? '', synced_at: r.egg_synced_at ?? '',
      stale: !!r.egg_stale, syncing: !!r.egg_syncing,
      count: eggStatus.value?.count ?? 0, games: eggStatus.value?.games ?? 0,
      manifest: !!r.egg_manifest, note: r.egg_note ?? '', error: r.egg_error ?? '',
      rev: typeof r.egg_rev === 'number' ? r.egg_rev : -1, sha: eggStatus.value?.sha ?? '',
      coverage_got: r.egg_coverage_got, coverage_want: r.egg_coverage_want,
      reused: r.egg_reused, elapsed_ms: r.egg_elapsed_ms,
      path: r.egg_path, degraded: r.egg_degraded,
    })
    error.value = ''
  } catch (e) {
    error.value = errText(e)
  } finally {
    loading.value = false
  }
}

async function loadDeployed() {
  try {
    const r = await apiGet<{ servers: DeployedServer[] }>('/api/steam/servers')
    deployed.value = r.servers ?? []
    void loadServerIcons()
  } catch {
  }
}

async function refreshStatus() {
  try {
    const r = await apiGet<{ steamcmd_installed: boolean; steamcmd_dir?: string; deploy: DeployState }>('/api/steam/status')
    installed.value = r.steamcmd_installed
    if (r.steamcmd_dir) steamCmdDir.value = r.steamcmd_dir
    const before = deploy.value.status
    if (r.deploy) deploy.value = r.deploy
    const st = r.deploy?.status ?? ''
    // 终态:done / failed / cancelled(后端取消后立刻置 cancelled,不再等到进程退出)。
    if ((before === 'deploying' || before === 'installing') &&
        (st === 'done' || st === 'failed' || st === 'cancelled')) {
      progressOpen.value = false
      await loadDeployed()
      if (cancelRequested.value) {
        cancelRequested.value = false
      } else if (st === 'done') {
        showDialog('部署完成', '游戏服务端部署完成,可在「已部署服务器」中启动。', '知道了')
      } else if (st === 'cancelled') {
        showDialog('已取消部署', '部署已取消,未完成的服务端文件可能不完整。', '知道了')
      } else {
        showDialog('部署失败', '部署失败: ' + (r.deploy?.error || r.deploy?.log_tail || '未知错误'), '知道了')
      }
    }
  } catch {
  }
}

watch(query, () => {
  if (searchTimer) clearTimeout(searchTimer)
  searchTimer = setTimeout(() => { void gotoPage(1) }, 200)
})

function gotoPage(p: number) {
  page.value = Math.min(Math.max(1, p), pages.value)
  void loadGames()
}

function refreshAll() {
  toast.value = ''
  // 用户点「刷新」:照样去仓库抓一次(后端有 3 分钟去抖,不会打限流)。
  void loadGames(true)
  void syncEggManifest()
  void refreshStatus()
  void loadDeployed()
}

function showDialog(title: string, message: string, close: string, primary = '', action: (() => void) | null = null) {
  dlg.value = { open: true, title, message, close, primary, action }
}
function closeDialog() {
  dlg.value = { ...dlg.value, open: false }
}
function runDialogAction() {
  const act = dlg.value.action
  closeDialog()
  if (act) act()
}

// SteamCMD 安装走**后台任务**(POST /api/steam/install 只返回「已启动」,
// 见 backend/internal/api/addon_task.go:任务 id = steam-install,字节进度经
// /api/tasks 暴露)。后台路径下响应里的 steamcmd_installed 恒为 false —— 它只表示
// 「还没装完」,不是安装结果。所以这里按任务中心的同一条记录(id=steam-install)显示真实
// 字节进度,终态(完成/失败/取消)再给正确提示。
const STEAM_INSTALL_TASK_ID = 'steam-install'
let installMisses = 0

interface InstallTask {
  id: string; status: string; progress: number; detail?: string; finished_at?: number
}

const INSTALL_REPORTED_KEY = 'ccgsl.steamInstallReported'
function installReported(finishedAt: number): boolean {
  if (!finishedAt) return false
  try { return Number(sessionStorage.getItem(INSTALL_REPORTED_KEY) || 0) === finishedAt } catch { return false }
}
function markInstallReported(finishedAt: number) {
  if (!finishedAt) return
  try { sessionStorage.setItem(INSTALL_REPORTED_KEY, String(finishedAt)) } catch {  }
}

function installErrText(why: string): string {
  const s = (why || '').trim()
  if (!s) return '未知错误'
  if (/^HTTP \d+/.test(s)) return `下载源返回 ${s},请检查网络或代理设置`
  if (/no such host|dial tcp|connection reset|connection refused|timeout|EOF/.test(s)) {
    return `无法连接下载源(${s}),请检查网络或代理设置`
  }
  if (/not a directory|permission denied|read-only file system|no space left on device/.test(s)) {
    return `写入 SteamCMD 目录失败(${s}),请检查数据目录权限与磁盘空间`
  }
  return s
}

async function installTaskOf(): Promise<InstallTask | null> {
  const r = await apiGet<{ active?: InstallTask[]; done?: InstallTask[] }>('/api/tasks')
  const all = [...(r.active ?? []), ...(r.done ?? [])]
  return all.find((t) => t.id === STEAM_INSTALL_TASK_ID) ?? null
}

// 安装期间每秒调用一次(挂在 onMounted 的 statusTimer 上)。
async function pollInstallTask() {
  if (!installing.value) return
  let t: InstallTask | null = null
  try {
    t = await installTaskOf()
  } catch {
    return // 轮询失败不打扰用户,下一轮再试
  }
  if (!t) {
    // 记录被清除/淘汰:不能用「没找到」谎报成功,退回 /api/steam/status 的 installed 兜底。
    installMisses++
    if (installed.value) {
      installing.value = false
      installPercent.value = -1
      installStatus.value = 'SteamCMD 安装完成'
      return
    }
    if (installMisses >= 15) {
      installing.value = false
      installPercent.value = -1
      installStatus.value = '安装任务记录已丢失,请点「刷新」查看 SteamCMD 状态。'
    }
    return
  }
  installMisses = 0
  if (t.status === 'done' || t.status === 'failed' || t.status === 'cancelled') {
    installing.value = false
    installPercent.value = -1
    markInstallReported(Number(t.finished_at || 0))
    await refreshStatus() 
    if (t.status === 'cancelled') {
      const why = (t.detail || '').replace(/^已取消[:：]?\s*/, '').trim()
      installStatus.value = '安装已取消' + (why ? ':' + why : '')
      return
    }
    if (t.status === 'done' && installed.value) {
      // 后端 detail 本身就是「SteamCMD 安装完成: <目录>」,直接用它,避免重复拼接。
      installFailed.value = false
      installStatus.value = (t.detail || '').trim() || 'SteamCMD 安装完成'
      toast.value = 'SteamCMD 安装完成'
      return
    }
    if (t.status === 'done') {
      installStatus.value = '安装任务已结束,但未检测到 steamcmd.sh,请点「刷新」重试。'
      return
    }
    const why = installErrText((t.detail || '').replace(/^失败[:：]\s*/, ''))
    installFailed.value = true
    installStatus.value = why
    showDialog('SteamCMD 安装失败', 'SteamCMD 安装失败: ' + why, '知道了')
    return
  }
  const pct = (typeof t.progress === 'number' && t.progress >= 0) ? t.progress : -1
  installPercent.value = pct
  installStatus.value = '正在安装 SteamCMD…(后台任务)'
    + (t.detail ? ' ' + t.detail : '')
    + (pct >= 0 ? ' · ' + pct.toFixed(1) + '%' : '')
}

async function attachRunningInstall() {
  if (installing.value) return
  try {
    const t = await installTaskOf()
    if (!t) return
    if (t.status !== 'running') {
      if (installReported(Number(t.finished_at || 0))) return
      installing.value = true
      await pollInstallTask()
      return
    }
    installing.value = true
    const pct = (typeof t.progress === 'number' && t.progress >= 0) ? t.progress : -1
    installPercent.value = pct
    installStatus.value = '正在安装 SteamCMD…(后台任务)'
      + (t.detail ? ' ' + t.detail : '')
      + (pct >= 0 ? ' · ' + pct.toFixed(1) + '%' : '')
  } catch {
  }
}

async function install() {
  if (installing.value) return
  installing.value = true
  installPercent.value = -1
  installStatus.value = '正在启动安装任务…'
  installFailed.value = false 
  error.value = ''
  installMisses = 0
  try {
    const r = await apiPost<{ steamcmd_installed?: boolean; started?: boolean; async?: boolean }>('/api/steam/install')
    if (r.steamcmd_installed) {
      installed.value = true
      installFailed.value = false
      installStatus.value = 'SteamCMD 安装完成'
      installing.value = false
      return
    }
    installStatus.value = '正在安装 SteamCMD…(后台任务)'
    void pollInstallTask()
  } catch (e) {
    installing.value = false
    const msg = installErrText(errText(e))
    installFailed.value = true
    installStatus.value = msg
    showDialog('SteamCMD 安装失败', 'SteamCMD 安装失败: ' + msg, '知道了')
  } finally {
    void refreshStatus()
  }
}

async function openSteamDir() {
  toast.value = ''
  const dir = steamCmdDir.value || 'SteamCMD'
  dirInfo.value = dir
}

// 点击卡片 → 详情弹窗(Windows SteamPageGames.cpp:434)。
function openDetail(g: SteamGame) {
  detail.value = g
}
function deployFromDetail() {
  const g = detail.value
  detail.value = null
  if (g) openVars(g)
}

function openVars(g: SteamGame) {
  varName.value = ''
  varGame.value = g
  const vals: Record<string, string> = {}
  for (const v of g.variables ?? []) vals[v.env_variable] = ''
  varValues.value = vals
}

async function confirmDeploy() {
  const g = varGame.value
  const name = varNameTitle.value
  varGame.value = null
  if (!g) return
  await doDeploy(g.key, '', name, collectVariables(g), !!g.direct_install)
}

//   - 只收 user_viewable 的项(用户看不到的项不该由前端决定);
function collectVariables(g: SteamGame): Record<string, string> {
  const out: Record<string, string> = {}
  for (const v of g.variables ?? []) {
    if (!v.user_viewable) continue
    const typed = (varValues.value[v.env_variable] ?? '').trim()
    out[v.env_variable] = typed !== '' ? typed : (v.default_value ?? '')
  }
  return out
}

async function deployCustom() {
  const id = Math.trunc(Number(customAppID.value))
  if (!Number.isFinite(id) || id < 1) {
    showDialog('无法部署', '请输入有效的 AppID(最小 1)。', '知道了')
    return
  }
  const appid = String(id)
  // 名称优先用查询结果,查询失败时回退 SteamApp<appid>(Windows SteamPage.xaml.cpp:437)。
  const name = (lookedUpAppID.value === appid && lookedUpName.value) ? lookedUpName.value : ('SteamApp' + appid)
  await doDeploy('', appid, name, undefined, appid === '1281930')
}

async function doDeploy(game: string, appid: string, name: string, variables?: Record<string, string>, directInstall = false) {
  error.value = ''
  if (!directInstall && !installed.value) {
    showDialog('尚未安装 SteamCMD',
      '部署 Steam 游戏前需要先安装 SteamCMD。\n请点击上方「安装 SteamCMD」按钮完成安装后重试。',
      '知道了', '安装 SteamCMD', () => { void install() })
    return
  }
  if (deploying.value) {
    showDialog('部署中', '已有部署任务正在进行，请等待完成或取消后再试。', '知道了')
    return
  }
  deploying.value = true
  cancelRequested.value = false
  try {
    const body: Record<string, unknown> = { game, appid, name }
    if (variables && Object.keys(variables).length) body.variables = variables
    await apiPost('/api/steam/deploy', body)
    progressOpen.value = true
    await refreshStatus()
  } catch (e) {
    const msg = String(e)
    if (/SteamCMD/.test(msg)) {
      showDialog('尚未安装 SteamCMD',
        '部署 Steam 游戏前需要先安装 SteamCMD。\n请点击上方「安装 SteamCMD」按钮完成安装后重试。',
        '知道了', '安装 SteamCMD', () => { void install() })
    } else if (/进行中/.test(msg)) {
      showDialog('部署中', '已有部署任务正在进行，请等待完成或取消后再试。', '知道了')
    } else if (/未知游戏/.test(msg)) {
      showDialog('无法部署', '无法解析该 AppID 对应的游戏配置。\n请检查 AppID 是否正确后重试。', '知道了')
    } else {
      showDialog('部署失败', '部署失败: ' + msg, '知道了')
    }
  } finally {
    deploying.value = false
  }
}

async function cancelDeploy() {
  cancelRequested.value = true
  try {
    await apiPost('/api/steam/cancel')
  } catch (e) {
    cancelRequested.value = false
    showDialog('取消未完成', String(e), '知道了')
    return
  }
  progressOpen.value = false
  showDialog('已取消部署', '已取消部署。可重新部署未完成的服务器。', '知道了')
  void refreshStatus()
  void loadDeployed()
}

async function lookup() {
  const id = Math.trunc(Number(customAppID.value))
  if (!Number.isFinite(id) || id < 1) return
  const appid = String(id)
  lookingUp.value = true
  lookState.value = 'loading'
  lookedUpAppID.value = appid
  lookedUpName.value = ''
  try {
    const r = await apiGet<{ name: string }>(`/api/steam/lookup-appid?appid=${encodeURIComponent(appid)}`)
    const name = (r.name || '').trim()
    if (name) {
      lookedUpName.value = name
      lookState.value = 'found'
    } else {
      lookState.value = 'missing'
    }
  } catch {
    lookState.value = 'missing'
  } finally {
    lookingUp.value = false
  }
}

async function toggleRun(s: DeployedServer) {
  error.value = ''
  try {
    const path = `/api/servers/${encodeURIComponent(s.name)}/${s.running ? 'stop' : 'start'}`
    await apiPost(path)
    await loadDeployed()
  } catch (e) {
    error.value = errText(e)
  }
}

function openServerWindow(name: string, tab?: string) {
  const url = location.pathname + '#/server/' + encodeURIComponent(name) + (tab ? '/' + tab : '')
  window.open(url, '_blank')
}

async function openServerFolder(name: string) {
  try {
    const r = await apiGet<{ dir: string }>(`/api/servers/${encodeURIComponent(name)}/dir`)
    dirInfo.value = r.dir
  } catch (e) {
    error.value = errText(e)
  }
}

async function copyDirPath() {
  const r = await copyTextToClipboard(dirInfo.value, { label: '路径' })
  toast.value = r.ok ? '路径已复制' : r.message
  dirInfo.value = ''
}

function askDelete(name: string) {
  deleteTarget.value = name
}
async function confirmDelete() {
  const name = deleteTarget.value
  deleteTarget.value = ''
  if (!name) return
  error.value = ''
  try {
    await apiDelete(`/api/servers/${encodeURIComponent(name)}`)
    await loadDeployed()
  } catch (e) {
    error.value = errText(e)
  }
}

onMounted(() => {
  void loadGames(true)
  void syncEggManifest()
  void refreshStatus()
  void loadDeployed()
  void attachRunningInstall()
  // 状态与部署日志每秒刷新(对齐 Windows 的日志 1 秒刷新);
  statusTimer = setInterval(() => {
    void refreshStatus()
    if (installing.value) void pollInstallTask()
    if (progressOpen.value) void loadDeployed()
  }, 1000)
})

onBeforeUnmount(() => {
  if (searchTimer) clearTimeout(searchTimer)
  if (statusTimer) clearInterval(statusTimer)
  stopManifestPoll()
})
</script>

<style scoped>
.page { display: flex; flex-direction: column; gap: 12px; }
.toolbar { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
.toolbar-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.card {
  padding: 16px; border-radius: 8px; max-width: 900px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  display: flex; flex-direction: column; gap: 10px;
}
.cmd-card { padding: 14px 16px; }
.list-head { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; margin-top: 4px; }
.manifest-line { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-top: -6px; }
.grid { display: flex; flex-wrap: wrap; gap: 12px; align-items: flex-start; }
.game-card, .dep-card {
  box-sizing: border-box; border-radius: 8px; cursor: pointer; padding: 12px 14px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  display: flex; flex-direction: column; gap: 6px;
}
.game-card { width: 320px; }
.dep-card { width: 352px; height: 272px; }
.card-media {
  height: 132px; border-radius: 6px; overflow: hidden; position: relative;
  background: #e6e8ea; display: flex; align-items: center; justify-content: center;
}
.dep-media { height: 110px; }
.media-img { width: 100%; height: 100%; object-fit: cover; display: block; }
.media-ph { font-size: 13px; opacity: 0.55; color: #4b4b4b; }
.media-ph-fallback {
  display: flex; flex-direction: column; align-items: center; justify-content: center;
  gap: 4px; opacity: 1; padding: 6px 10px; text-align: center;
  width: 100%; height: 100%; box-sizing: border-box;
  background: linear-gradient(135deg, #eef1f4 0%, #e2e7ec 100%);
}
.ph-initial {
  font-size: 34px; line-height: 1; font-weight: 600; color: #7d8a97; opacity: 0.9;
}
.ph-name {
  font-size: 12px; color: #55606b; opacity: 0.9; max-width: 100%;
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.card-head { display: flex; align-items: center; gap: 6px; }
.card-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.badge { font-size: 11px; padding: 2px 6px; border-radius: 4px; white-space: nowrap; }
.badge-appid { background: rgba(77, 159, 227, 0.13); color: #4D9FE3; }
.badge-run { background: rgba(46, 204, 113, 0.13); color: #2ECC71; }
.badge-stop { background: rgba(158, 158, 158, 0.15); color: #9E9E9E; }
.card-desc { min-height: 32px; overflow: hidden; }
.skeleton-card { cursor: default; }
.sk-line { height: 12px; border-radius: 6px; background: var(--fill-color-subtle-secondary, #ececec); }
.card-actions { display: flex; align-items: center; gap: 6px; margin-top: auto; }
.act {
  border: none; background: transparent; cursor: pointer; padding: 2px 6px; border-radius: 4px;
  /* 卡片内动作按钮的文字色:原来引用未定义的 --fill-color-text-primary,恒取 #1b1b1b——
     卡片底色深色下已转深,文字色必须一起跟随,否则深色下按钮文字看不见。 */
  font-size: 12px; color: var(--TextFillColorPrimaryBrush, #1b1b1b);
}
.act:hover { background: var(--fill-color-subtle-secondary, #e6e6e6); }
.act-danger { color: #C42B1C; }
.pager { display: flex; align-items: center; justify-content: center; gap: 12px; }
.detail { display: flex; flex-direction: column; gap: 10px; min-width: 480px; max-height: 440px; }
.detail-row { display: flex; align-items: flex-start; gap: 8px; }
.detail-label { flex: 0 0 auto; }
.detail > .win-text-block { white-space: pre-wrap; }
.vars { display: flex; flex-direction: column; gap: 10px; min-width: 460px; max-height: 420px; overflow: auto; }
.var-row { display: flex; align-items: center; gap: 10px; }
.progress { display: flex; flex-direction: column; gap: 10px; min-width: 420px; }
.log {
  min-height: 200px; max-height: 300px; overflow: auto; padding: 8px 10px; border-radius: 4px;
  /* 日志面板:原来引用未定义的 --fill-color-subtle-secondary,恒取 #f3f3f3 —— 深色下
     会是一块浅色面板。改用已分主题定义的 SystemFillColorSolidNeutralBackgroundBrush
     (浅色 #F3F3F3 不变、深色 #2E2E2E)。 */
  background: var(--SystemFillColorSolidNeutralBackgroundBrush, #f3f3f3);
}
.log pre { margin: 0; font-size: 11px; white-space: pre-wrap; word-break: break-all; }
.prewrap { white-space: pre-wrap; }
</style>
