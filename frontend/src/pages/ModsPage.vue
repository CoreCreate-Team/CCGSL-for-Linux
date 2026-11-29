<template>
  <div class="page">
    <ReadOnlyNotice Text="当前账号为只读;把模组/插件安装到服务器需要管理员。" />
    <div class="page-heading">
      <WinTextBlock Text="模组 / 插件" FontSize="28" IsSemiBold />
      <WinButton v-if="canWrite" type="button" :aria-expanded="queueOpen"
                 aria-controls="addon-install-queue" @click="toggleQueue">
        <span>{{ t('addons.queue') }}</span>
        <span class="queue-count">{{ queueCount }}</span>
      </WinButton>
    </div>

    <div class="search-row">
      <WinTextBox v-model:Text="q" PlaceholderText="搜索模组 / 插件名称…" MinWidth="120"
                  @keyup.enter="doSearch(1)" />
      <WinButton Style="AccentButtonStyle" Content="搜索" Margin="12,0,0,0"
                 :IsEnabled="!(loading)" @click="doSearch(1)" />
    </div>

    <div class="filters">
      <WinComboBox v-if="!isMCMod" :ItemsSource="typeItems" :SelectedIndex="typeIndex" MinWidth="150"
                   @update:SelectedIndex="(i: number) => (typeIndex = i)" />
      <WinComboBox :ItemsSource="sourceItems" :SelectedIndex="sourceIndex" MinWidth="150"
                   @update:SelectedIndex="(i: number) => (sourceIndex = i)" />
      <WinComboBox v-if="!isMCMod" :ItemsSource="versionItems" :SelectedIndex="versionIndex" MinWidth="150"
                   @update:SelectedIndex="(i: number) => (versionIndex = i)" />
      <WinCheckBox v-if="!isMCMod" v-model:IsChecked="mcim" Content="模组简介翻译/加速" MinWidth="150" />
      <WinCheckBox v-if="!isMCMod" v-model:IsChecked="serverOnly" Content="过滤仅客户端模组" MinWidth="150" />
    </div>

    <section v-if="canWrite" v-show="queueOpen" id="addon-install-queue"
             class="queue-panel" :aria-label="t('addons.queue')">
      <p v-if="!addonQueue.length" class="queue-context">{{ t('addons.empty') }}</p>
      <template v-else>
        <div class="queue-controls">
          <WinComboBox :ItemsSource="queueTargets" :SelectedIndex="queueTargetIndex"
                       :PlaceholderText="t('addons.target')" :IsEnabled="!queueBusy && !queuePreparing && queueTargets.length > 0"
                       @update:SelectedIndex="selectQueueTarget" />
          <WinButton Style="AccentButtonStyle" :Content="t('addons.installQueue')"
                     :IsEnabled="queueCanStart" @click="startQueue" />
        </div>
        <p v-if="!queueTargets.length" class="queue-context">{{ t('addons.noTargets') }}</p>
        <p v-else-if="queueTarget" class="queue-context">
          {{ [queueTarget.mc_version, loaderLabelFor(queueTarget)].filter(Boolean).join(' · ') }}
        </p>
        <ul class="queue-list">
          <li v-for="entry in addonQueue" :key="addonKey(entry.addon)" class="queue-row">
            <div class="queue-item">
              <div class="queue-name">{{ entry.addon.title }}</div>
              <div class="queue-meta">{{ platformName(entry.addon.source) }}<template v-if="entry.server"> · {{ entry.server }}</template></div>
              <div v-if="entry.detail" class="queue-detail">{{ entry.detail }}</div>
              <div v-else-if="entry.status === 'unknown'" class="queue-detail">{{ t('addons.unknownHint') }}</div>
            </div>
            <span class="queue-status" :data-status="entry.status" role="status">
              {{ t('addons.status.' + entry.status) }}
            </span>
            <WinButton Style="SubtleButtonStyle" :Content="t('addons.remove')"
                       :aria-label="t('addons.removeNamed', { name: entry.addon.title })"
                       :IsEnabled="!queueBusy && !queuePreparing" @click="removeQueueEntry(entry.addon)" />
          </li>
        </ul>
      </template>
    </section>

    <WinTextBlock :Text="statusText" Opacity="0.7" Margin="0,0,0,12" TextWrapping="Wrap" />
    <WinTextBlock v-if="installProgress" :Text="installProgress" TextWrapping="Wrap" Margin="0,0,0,8" />
    <WinTextBlock v-if="okText" :Text="okText" Foreground="#0F7B0F" TextWrapping="Wrap" Margin="0,0,0,8" />
    <WinTextBlock v-if="warnText" :Text="warnText" Foreground="#9D5D00" TextWrapping="Wrap" Margin="0,0,0,8" />
    <WinTextBlock v-if="versionErr" :Text="versionErr" Foreground="#9D5D00" TextWrapping="Wrap" Margin="0,0,0,8" />

    <div v-if="state === 'error'" class="state-box">
      <WinTextBlock Text="列表加载失败。" Foreground="#C42B1C" TextWrapping="Wrap" />
      <WinTextBlock :Text="err" Foreground="#C42B1C" TextWrapping="Wrap" Margin="0,4,0,0" />
      <WinButton Content="重试" Margin="0,10,0,0" :IsEnabled="!loading" @click="retry()" />
    </div>

    <div v-else-if="state === 'loading'" class="grid">
      <div v-for="i in 8" :key="'sk' + i" class="card skeleton-card">
        <div class="skeleton-icon" />
      </div>
    </div>

    <div v-else-if="state === 'empty'" class="state-box">
      <WinTextBlock Text="没有找到匹配的资源。" TextWrapping="Wrap" />
      <WinTextBlock :Text="emptyHint" Opacity="0.7" TextWrapping="Wrap" Margin="0,6,0,0" />
      <WinButton Content="重试" Margin="0,10,0,0" :IsEnabled="!loading" @click="retry()" />
    </div>

    <div v-else class="grid">
      <div v-for="a in paged" :key="a.source + a.id" class="card"
           :class="{ expanded: expanded.has(a.source + a.id) }" @click="toggleExpand(a)">
        <div class="card-body">
          <div class="icon-area">
            <div v-if="iconState(a) === 'skeleton'" class="icon-fallback skeleton" />
            <div v-if="iconState(a) === 'letter'" class="icon-fallback">
              <span class="icon-letter">{{ firstLetter(a.title) }}</span>
            </div>
            <WinImage v-if="a.icon_url" :Source="a.icon_url" Width="48" Height="48" Stretch="Uniform"
                      :class="{ 'icon-hidden': iconState(a) === 'letter' }"
                      @ImageOpened="markIconLoaded(a)" @ImageFailed="markIconFailed(a)" />
          </div>
          <div class="texts">
            <div class="title" :title="a.title">{{ a.title }}</div>
            <div class="desc" :class="{ expanded: expanded.has(a.source + a.id) }">{{ a.description }}</div>
          </div>
        </div>
        <div class="card-actions">
          <a v-if="a.project_url" class="win-btn DefaultButtonStyle details-link"
             :href="a.project_url" :aria-label="t('addons.detailsNamed', { name: a.title })"
             target="_blank" rel="noopener noreferrer" @click.stop>{{ t('addons.details') }}</a>
          <template v-if="canWrite && a.source !== 'mcmod'">
            <WinButton Style="SubtleButtonStyle" Content="下载"
                       :IsEnabled="!queueBusy && !installBusy" @click.stop="openServerPicker(a)" />
            <WinButton :Style="isQueued(a) ? 'DefaultButtonStyle' : 'AccentButtonStyle'"
                       :Content="t(isQueued(a) ? 'addons.queued' : 'addons.add')"
                       :IsEnabled="!queueBusy && !queuePreparing && !isQueued(a)"
                       :aria-label="t(isQueued(a) ? 'addons.queuedNamed' : 'addons.addNamed', { name: a.title })"
                       @click.stop="addToQueue(a)" />
          </template>
        </div>
      </div>
    </div>

    <!-- 分页:底部居中;只有真正拿到结果时才显示,避免失败/空态下出现「共 0 条」 -->
    <div v-if="state === 'ok'" class="pager">
      <WinButton Content="上一页" :IsEnabled="!(page <= 1)" @click="goPage(page - 1)" />
      <WinTextBlock :Text="pageLabel" VerticalAlignment="Center" Opacity="0.8" />
      <WinButton Content="下一页" :IsEnabled="!(page >= pages)" @click="goPage(page + 1)" />
    </div>

    <!-- 目标服务器弹窗(对齐 Windows ModPageCards.cpp OpenServerPicker) -->
    <WinContentDialog v-if="canWrite" :IsOpen="pickerOpen" :Title="pickerTitle"
                      PrimaryButtonText="确认" CloseButtonText="取消" DefaultButton="Primary"
                      :IsPrimaryButtonEnabled="!pickerBedrock && serverChoices.length > 0"
                      @primary="onPickerConfirm" @close="pickerOpen = false">
      <div class="dlg">
        <div class="dlg-hint">将按该服务器的游戏版本与加载器类型自动选择文件,并下载到对应的模组 / 插件目录。</div>
        <WinComboBox :ItemsSource="serverChoices" :SelectedIndex="pickerIndex" MinWidth="440"
                     @update:SelectedIndex="onPickerIndex" />
        <div :class="pickHintClass">{{ pickHint }}</div>
      </div>
    </WinContentDialog>

    <!-- 安装选项弹窗(对齐 Windows ModPageInstall.cpp) -->
    <WinContentDialog v-if="canWrite" :IsOpen="installOpen" Title="安装选项"
                      PrimaryButtonText="开始安装" CloseButtonText="取消" DefaultButton="Primary"
                      :IsPrimaryButtonEnabled="!installBusy && !queueBusy && !queuePreparing && !(customMode && (!canStartCustom || releaseLoading))"
                      @primary="startInstall" @close="installOpen = false">
      <div class="dlg">
        <WinComboBox :ItemsSource="modeItems" :SelectedIndex="modeIndex" MinWidth="460"
                     @update:SelectedIndex="(i: number) => (modeIndex = i)" />
        <div class="smart-hint">
          <span>智能安装:游戏版本 </span>
          <span v-if="targetMc">{{ targetMc }}</span>
          <span v-else>未检测到(将取最新适配版)</span>
          <span>;加载器 </span>
          <span v-if="targetLoader">{{ targetLoader }}</span>
          <span v-else>未检测到</span>
        </div>
        <!-- 安装文件由后端按「游戏版本 + 加载器」在上游过滤(Modrinth 的 loaders
             facet / Hangar 的 platform / CurseForge 的 modLoaderType),
             所选加载器同时决定文件与目标目录(mods / plugins)。 -->
        <div class="dlg-hint dim">安装文件按游戏版本与加载器在上游筛选:选错加载器会得到「无可用文件」而不是装进一个不生效的文件。</div>

        <template v-if="customMode">
          <div class="dlg-label">游戏版本</div>
          <WinComboBox :ItemsSource="gameVersionItems" :SelectedIndex="gameVersionIndex" MinWidth="430"
                       @update:SelectedIndex="(i: number) => onGameVersionChange(i)" />
          <div v-if="!gameVersionItems.length" class="dlg-hint warn">
            没有取到这款游戏可用的版本列表。请先在「管理」页补上该服务器的游戏版本,或改用「智能安装」。
          </div>
          <div class="dlg-label">加载器</div>
          <WinComboBox :ItemsSource="loaderItems" :SelectedIndex="loaderIndex" MinWidth="430"
                       @update:SelectedIndex="(i: number) => onLoaderChange(i)" />
          <div class="dlg-label">模组发布版本</div>
          <!-- 发布版本来自 GET /api/addons/{source}/{id}/versions?mc=&loader=
               (可选):第一项是「自动选择最新适配版」,其余为该组合下的真实发布版本,
               选中后随安装请求以 version_key 回传。 -->
          <WinComboBox :ItemsSource="releaseItems" :SelectedIndex="releaseIndex" MinWidth="430"
                       :IsEnabled="!releaseLoading"
                       @update:SelectedIndex="(i: number) => (releaseIndex = i)" />
          <div class="dlg-hint dim">{{ releaseNote }}</div>
        </template>
      </div>
    </WinContentDialog>

    <!-- 不兼容弹窗(对齐 Windows ShowIncompatibleDialog) -->
    <WinContentDialog v-if="canWrite" :IsOpen="incompatOpen" Title="该资源不兼容"
                      PrimaryButtonText="改用自定义安装" CloseButtonText="知道了" DefaultButton="Close"
                      @primary="switchToCustom" @close="incompatOpen = false">
      <div class="dlg-hint pre">
        <div>该资源不兼容您所选择的服务器。</div>
        <div>&nbsp;</div>
        <div>资源:「{{ pending?.title }}」</div>
        <div>服务器:{{ installTarget?.name }}</div>
        <div v-if="installedMc">游戏版本:{{ installedMc }}(自动检测)</div>
        <div v-if="targetLoader">加载器:{{ targetLoader }}</div>
        <div>&nbsp;</div>
        <div>未找到同时适配该游戏版本与加载器的发布版本。可改用「自定义安装」手动选择其他版本组合,或更换服务器后重试。</div>
      </div>
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import ReadOnlyNotice from '../components/ReadOnlyNotice.vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinButton from '../wui/WinButton.vue'
import WinComboBox from '../wui/WinComboBox.vue'
import WinCheckBox from '../wui/WinCheckBox.vue'
import WinImage from '../wui/WinImage.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import { apiGet, type ServerRecord } from '../api'
import { authState, canWrite } from '../auth'
import { useI18n } from '../wui/i18n/index'
import {
  addonKey, addonQueue, enqueueAddon, installAddonAndWait,
  queueBusy, queuePending, queueServer, runAddonQueue,
} from '../addonInstallQueue'

interface Addon {
  id: string; slug: string; title: string; description: string
  author: string; icon_url: string; downloads: number; source: string
  file_name?: string; file_url?: string
  server_side?: string; project_type?: string
  project_url?: string
}

// 项目发布版本(GET /api/addons/{source}/{id}/versions 的一项)。
interface AddonVersion {
  key: string; name: string; version_number?: string
  game_versions?: string[]; loaders?: string[]; channel?: string
  file_name?: string; file_url?: string; published_at?: string; downloads?: number
}

const { t } = useI18n()
const q = ref('')
const sources = [
  { value: 'modrinth', Content: 'Modrinth', hosts: ['modrinth.com', 'www.modrinth.com'] },
  { value: 'curseforge', Content: 'CurseForge', hosts: ['curseforge.com', 'www.curseforge.com', 'dev.bukkit.org'] },
  { value: 'hangar', Content: 'Hangar', hosts: ['hangar.papermc.io'] },
  { value: 'mcmod', Content: 'MCMod', hosts: ['mcmod.cn', 'www.mcmod.cn'] },
]
const sourceItems = sources.map(({ Content }) => ({ Content }))
const sourceIndex = ref(0)
const source = computed(() => sources[sourceIndex.value]?.value ?? 'modrinth')
const isMCMod = computed(() => source.value === 'mcmod')

function platformName(value: string) {
  return sources.find((entry) => entry.value === value)?.Content ?? value
}

function verifiedProjectURL(addon: Addon) {
  if (!addon.project_url) return undefined
  try {
    const url = new URL(addon.project_url)
    const hosts = sources.find((entry) => entry.value === addon.source)?.hosts
    if (url.protocol === 'https:' && !url.username && !url.password && !url.port && hosts?.includes(url.hostname)) {
      return url.href
    }
  } catch {
    // An invalid provider URL has no external navigation.
  }
  return undefined
}

const typeValues = ['all', 'mod', 'plugin']
const typeItems = [{ Content: '全部' }, { Content: '模组' }, { Content: '插件' }]
const typeIndex = ref(0)

const ALL_VERSIONS = '全部版本'
const versionIndex = ref(0)
const rawVersions = ref<string[]>([])
const versionItems = computed(() => [{ Content: ALL_VERSIONS }, ...rawVersions.value.map((v) => ({ Content: v }))])
const selectedVersion = computed(() => (versionIndex.value > 0 ? rawVersions.value[versionIndex.value - 1] ?? '' : ''))

const mcim = ref(true)
const serverOnly = ref(true)

const servers = ref<ServerRecord[]>([])
const modTargetServers = computed(() => servers.value.filter((s) => !isSteamServer(s)))
const serverChoices = computed(() => modTargetServers.value.map((s) => ({
  Content: `${s.name}(${serverTypeLabel(s)})`,
})))
function isSteamServer(s: ServerRecord) { return (s.server_type || '').toLowerCase() === 'steam' }
const queueOpen = ref(addonQueue.value.length > 0)
const queueCount = computed(() => addonQueue.value.filter((entry) => entry.status !== 'done').length)
const queueServers = computed(() => modTargetServers.value.filter((s) => !isBedrock(s) && !!loaderValueFor(s)))
const queueTargets = computed(() => queueServers.value.map((s) => ({ Content: `${s.name} (${serverTypeLabel(s)})` })))
const queueTargetIndex = computed(() => queueServers.value.findIndex((s) => s.name === queueServer.value))
const queueTarget = computed(() => queueServers.value[queueTargetIndex.value])
const queueCanStart = computed(() => !!queueTarget.value && queuePending.value.length > 0
  && !queueBusy.value && !queuePreparing.value && !installBusy.value)
const queuePreparing = ref(false)

function toggleQueue() {
  queueOpen.value = !queueOpen.value
  if (queueOpen.value && !queueBusy.value) void loadServers()
}

function isQueued(addon: Addon) {
  return addonQueue.value.some((entry) => addonKey(entry.addon) === addonKey(addon) && entry.status !== 'done')
}

function addToQueue(addon: Addon) {
  if (queuePreparing.value) return
  // Modrinth search can report "mod" for a project with plugin releases.
  // Use the requested kind when explicit and let the loader filter handle mixed projects.
  const isPlugin = addon.source === 'hangar' || addon.project_type === 'plugin'
    || (addon.source === 'modrinth' && typeValues[typeIndex.value] === 'plugin')
  const kind = isPlugin ? 'plugin' : addon.source === 'curseforge' ? 'mod' : undefined
  enqueueAddon(addon, mcim.value, kind)
}

function removeQueueEntry(addon: Pick<Addon, 'source' | 'id'>) {
  if (queueBusy.value) return
  addonQueue.value = addonQueue.value.filter((entry) => addonKey(entry.addon) !== addonKey(addon))
}

function selectQueueTarget(index: number) {
  queueServer.value = queueServers.value[index]?.name ?? ''
}

async function startQueue() {
  if (!queueCanStart.value) return
  queuePreparing.value = true
  warnText.value = ''
  try {
    const targetName = queueServer.value
    if (!await loadServers()) {
      warnText.value = t('addons.serversUnavailable')
      return
    }
    const target = queueServers.value.find((s) => s.name === targetName)
    if (!target) {
      warnText.value = t('addons.noLongerAvailable')
      return
    }
    if (queueServer.value !== targetName || installBusy.value) return
    const loader = loaderValueFor(target)
    const pluginServer = PLUGIN_DIR_TYPES.includes(loader)
    const hybrid = HYBRID_SERVER_TYPES.includes(target.server_type.toLowerCase())
    await runAddonQueue({
      name: target.name, mc: target.mc_version || '', loader,
      modLoader: pluginServer ? '' : loader,
      pluginLoader: pluginServer ? loader : hybrid ? 'spigot' : '',
    })
  } finally {
    queuePreparing.value = false
  }
}

const addons = ref<Addon[]>([])
const loading = ref(false)
const err = ref('')          
const searched = ref(false)  
const via = ref('')          
const versionErr = ref('')   
const page = ref(1)
const searchSize = 24
const pageSize = ref(searchSize)
const expanded = ref<Set<string>>(new Set())
const failedIcons = ref<Set<string>>(new Set())
const loadingIcons = ref<Set<string>>(new Set())

const filtered = computed(() => {
  let list = addons.value
  // 「过滤仅客户端模组」开关(默认开):后端已按 server_side facet 过滤,
  // 这里仅在字段可用时做一次兜底剔除。
  if (serverOnly.value) list = list.filter((a) => a.server_side !== 'client')
  return list
})
const total = ref(0)
const pages = computed(() => Math.max(1, Math.ceil(total.value / pageSize.value)))
const paged = computed(() => filtered.value)
const pageLabel = computed(() => `第 ${page.value} / ${pages.value} 页,共 ${total.value} 条`)

const state = computed<'loading' | 'error' | 'empty' | 'ok' | 'idle'>(() => {
  if (loading.value) return 'loading'
  if (err.value) return 'error'
  if (!searched.value) return 'idle'
  return filtered.value.length ? 'ok' : 'empty'
})

const statusText = computed(() => {
  if (isMCMod.value && !q.value.trim() && !loading.value && !err.value) return ''
  if (loading.value) return '正在加载资源列表…'
  if (err.value) return '资源列表加载失败,原因见下方,可点击「重试」。'
  if (!searched.value) return ''
  if (!filtered.value.length) return '没有找到匹配的资源。'
  const scope = q.value.trim() ? `关键词「${q.value.trim()}」` : '未输入关键词(按热度显示)'
  const from = via.value === 'mirror' ? '(已开启简介翻译/加速)' : ''
  return `${scope}${from}:共 ${total.value} 个资源(本页显示 ${filtered.value.length} 个)`
})

const emptyHint = computed(() => {
  if (isMCMod.value) return t('addons.mcmodSearchHint')
  const tips = ['换个关键词,或清空关键词浏览热门资源']
  if (selectedVersion.value) tips.push('把版本筛选改回「全部版本」')
  if (typeValues[typeIndex.value] !== 'all') tips.push('把资源类型改回「全部」')
  if (serverOnly.value) tips.push('关闭「过滤仅客户端模组」')
  return `可尝试:${tips.join(' / ')}。`
})

function goPage(n: number) {
  if (n < 1 || n > pages.value) return
  page.value = n
  expanded.value = new Set()
  void doSearch(n)
}

function retry() {
  void doSearch(page.value)
}

function errorText(e: unknown) {
  const s = e instanceof Error ? e.message : String(e)
  return s.replace(/^Error:\s*/, '')
}

// ---------- 资源类型前置校验:CurseForge 无 Key / Hangar 无模组 ----------
function preflightMessage(): string {
  // CurseForge 无 API Key 的消息由后端原样返回,这里不预判,交给请求结果。
  if (source.value === 'hangar' && typeIndex.value === 1) {
    return 'Hangar 平台仅有插件资源,请切换资源类型。'
  }
  return ''
}

let versionsGen = 0
let searchGen = 0 
async function loadVersions() {
  const gen = ++versionsGen
  const src = source.value
  rawVersions.value = []
  versionIndex.value = 0
  versionErr.value = ''
  if (src === 'mcmod') return
  try {
    const r = await apiGet<{ versions: string[] }>(
      `/api/addons/versions?source=${src}&mcim=${mcim.value ? 1 : 0}`)
    if (gen !== versionsGen) return 
    rawVersions.value = r.versions ?? []
  } catch (e) {
    if (gen !== versionsGen) return
    rawVersions.value = []
    versionErr.value = `版本列表不可用:${errorText(e)}`
  }
}

async function doSearch(targetPage = 1) {
  const gen = ++searchGen
  err.value = ''
  warnText.value = ''
  const block = preflightMessage()
  if (block) {
    addons.value = []
    total.value = 0
    via.value = ''
    searched.value = true
    loading.value = false
    page.value = 1
    err.value = block
    return
  }
  loading.value = true
  searched.value = true
  page.value = targetPage
  expanded.value = new Set()
  try {
    const kind = typeValues[typeIndex.value]
    // 服务端分页:后端返回 total,前端只渲染当页(与 Windows 版一致)。
    const r = await apiGet<{ addons: Addon[]; total: number; via?: string; size?: number }>(
      `/api/addons/search?q=${encodeURIComponent(q.value.trim())}`
      + `&mc=${encodeURIComponent(selectedVersion.value)}`
      + `&source=${source.value}&kind=${kind}`
      + `&page=${targetPage}&size=${searchSize}`
      + `&server_only=${serverOnly.value ? 1 : 0}`
      + `&mcim=${mcim.value ? 1 : 0}`)
    // 过期响应必须丢弃:来源/筛选/翻页连续操作时会有多个请求在途,
    // 慢的旧响应后到就会把新结果盖掉(下拉显示 Modrinth、列表却是 Hangar 的结果)。
    if (gen !== searchGen) return
    addons.value = (r.addons ?? []).map((a) => ({ ...a, project_url: verifiedProjectURL(a) }))
    via.value = r.via ?? ''
    total.value = typeof r.total === 'number' && r.total > 0 ? r.total : addons.value.length
    pageSize.value = r.size && r.size > 0 ? r.size : searchSize
  } catch (e) {
    if (gen !== searchGen) return
    addons.value = []
    total.value = 0
    via.value = ''
    err.value = errorText(e) // 后端的中文原因(需要 API Key / 上游不可达 / 超时)原样呈现
  } finally {
    if (gen === searchGen) loading.value = false
  }
}

// 来源切换 → 重载版本下拉并重新检索;版本/类型/开关变化 → 回到第一页重新检索
watch(sourceIndex, () => { void loadVersions(); void doSearch(1) })
// MCIM 开关也会改变 /api/addons/versions 的取数偏好(镜像 or 官方),版本下拉要跟着重拉,
// 否则关掉 MCIM 后下拉里还是镜像那边拉来的版本列表。
watch(mcim, () => { void loadVersions() })
watch([versionIndex, typeIndex, mcim, serverOnly], () => { if (!isMCMod.value) void doSearch(1) })

watch(paged, (list) => {
  const next = new Set(loadingIcons.value)
  for (const a of list) if (a.icon_url) next.add(a.source + a.id)
  loadingIcons.value = next
}, { immediate: true })

function toggleExpand(a: Addon) {
  const key = a.source + a.id
  const next = new Set(expanded.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  expanded.value = next
}
function firstLetter(title: string) { return (title || '?').trim().charAt(0) || '?' }
function iconState(a: Addon): 'skeleton' | 'letter' | 'img' {
  const key = a.source + a.id
  if (!a.icon_url) return 'letter'
  if (failedIcons.value.has(key)) return 'letter'
  return loadingIcons.value.has(key) ? 'skeleton' : 'img'
}
function markIconLoaded(a: Addon) {
  const key = a.source + a.id
  if (!loadingIcons.value.has(key)) return
  const next = new Set(loadingIcons.value)
  next.delete(key)
  loadingIcons.value = next
}
function markIconFailed(a: Addon) {
  const key = a.source + a.id
  const next = new Set(failedIcons.value)
  next.add(key)
  failedIcons.value = next
  markIconLoaded(a)
}

// ---------- 目标服务器弹窗 ----------
const pickerOpen = ref(false)
const pickerIndex = ref(0)
const pending = ref<Addon | null>(null)
const pickerTitle = computed(() => `下载「${pending.value?.title ?? ''}」到服务器`)
const pickedServer = computed<ServerRecord | null>(() => modTargetServers.value[pickerIndex.value] ?? null)
const pickerBedrock = computed(() => isBedrock(pickedServer.value))
const pickHint = computed(() => {
  const s = pickedServer.value
  if (!s) return ''
  if (isBedrock(s)) {
    return `该服务器为基岩版,不支持安装 Java 模组/插件。请使用 .mcpack/.mcaddon 行为包或资源包(可经「文件」页上传,或使用 MCP 工具 ccgsl.install_addon category=bedrock_addon 自动分流)。`
  }
  // 目标目录是**服务器上**的目录:开服目录可以在设置里改,所以不能硬写 "Servers/<名>"。
  const abs = serverDirs.value[s.name]
  const rel = `Servers/${s.name}/${loaderDirFor(s)}`
  const dir = abs ? `${abs}/${loaderDirFor(s)}` : `${rel}(相对开服目录)`
  const mc = s.mc_version || ''
  const loader = loaderLabelFor(s)
  const parts = [`目标目录(服务器上): ${dir}`]
  if (mc) parts.push(`游戏版本: ${mc}`)
  else parts.push('游戏版本: 未知(将下载最新版本)')
  if (loader) parts.push(`加载器: ${loader}`)
  return parts.join(';')
})

const serverDirs = ref<Record<string, string>>({})

async function loadServerDir(name: string) {
  if (!name || serverDirs.value[name]) return
  try {
    const r = await apiGet<{ dir?: string }>(`/api/servers/${encodeURIComponent(name)}/dir`)
    if (r.dir) serverDirs.value = { ...serverDirs.value, [name]: r.dir }
  } catch {  }
}
const pickHintClass = computed(() => ({ 'dlg-hint': true, warn: pickerBedrock.value }))

function serverTypeLabel(s: ServerRecord) { return s.server_type || '未识别类型' }
function isBedrock(s: ServerRecord | null) {
  if (!s) return false
  const t = (s.server_type || '').toLowerCase()
  const core = (s.core_file_name || '').toLowerCase()
  return t === 'bedrock' || core.includes('bedrock')
}
const PLUGIN_DIR_TYPES = ['paper', 'purpur', 'folia', 'spigot', 'bukkit', 'velocity', 'waterfall', 'bungeecord']
const HYBRID_SERVER_TYPES = ['mohist', 'arclight', 'banner', 'magma']
function loaderDirFor(s: ServerRecord) {
  return PLUGIN_DIR_TYPES.includes(loaderValueFor(s)) ? 'plugins' : 'mods'
}

async function openServerPicker(a: Addon) {
  if (queueBusy.value || queuePreparing.value || installBusy.value) return
  warnText.value = ''
  okText.value = ''
  // 与 Windows 版一致:点「下载」的这一刻重新取一次服务器列表
  // (页面挂载时只取一次的话,之后新建的服务器在列表里看不到,点下载只会一直报「还没有服务器」)。
  if (!await loadServers()) {
    warnText.value = t('addons.serversUnavailable')
    return
  }
  if (queueBusy.value || queuePreparing.value || installBusy.value) return
  const targets = modTargetServers.value
  if (!targets.length) {
    warnText.value = servers.value.length
      ? '现有服务器都是 Steam 游戏服务器:Steam 专服没有 mods / plugins 目录,不能安装模组 / 插件。请先创建一台 Minecraft 服务器。'
      : '还没有服务器:请先到「新建」或「管理」页创建服务器,再回来下载模组 / 插件。'
    return
  }
  pending.value = a
  pickerIndex.value = 0
  pickerOpen.value = true
  if (targets[0]) void loadServerDir(targets[0].name)
}

function onPickerIndex(i: number) {
  pickerIndex.value = i
  const s = modTargetServers.value[i]
  if (s) void loadServerDir(s.name)
}

function onPickerConfirm() {
  pickerOpen.value = false
  const s = pickedServer.value
  if (!s || isBedrock(s) || !pending.value) return
  void openInstallOptions(pending.value, s, false)
}

const installOpen = ref(false)
const installTarget = ref<ServerRecord | null>(null)
const installAddonRef = ref<Addon | null>(null)
const modeItems = [{ Content: '智能安装(推荐)' }, { Content: '自定义安装' }]
const modeIndex = ref(0)
const customMode = computed(() => modeIndex.value === 1)
const installBusy = ref(false)

const gameVersionItems = ref<{ Content: string }[]>([])
const gameVersionIndex = ref(0)
const loaderOptions = ref<{ label: string; value: string }[]>([])
const loaderItems = computed(() => loaderOptions.value.map((o) => ({ Content: o.label })))
const loaderIndex = ref(0)
const releaseList = ref<AddonVersion[]>([])
const releaseIndex = ref(0)
const releaseLoading = ref(false)
let releaseGen = 0
const releaseItems = computed(() => [
  { Content: '自动选择该组合下最新发布版本' },
  ...releaseList.value.map((v) => ({ Content: releaseLabel(v) })),
])
// 选中的发布版本 key(空 = 自动),随安装请求以 version_key 回传后端。
const releaseKey = computed(() =>
  releaseIndex.value > 0 ? (releaseList.value[releaseIndex.value - 1]?.key ?? '') : '')
const releaseNote = ref('')
const canStartCustom = computed(() =>
  gameVersionIndex.value >= 0 && gameVersionItems.value.length > 0 && loaderIndex.value >= 0)

const customMc = computed(() => stripDetected(gameVersionItems.value[gameVersionIndex.value]?.Content ?? ''))
const targetMc = computed(() => installTarget.value?.mc_version || '')
const targetLoader = computed(() => loaderLabelFor(installTarget.value))
const installedMc = computed(() => installTarget.value?.mc_version || '')

function stripDetected(label: string) {
  const i = label.indexOf(' (检测到)')
  return i >= 0 ? label.slice(0, i) : label
}

function loaderLabelFor(s: ServerRecord | null) {
  const map: Record<string, string> = {
    paper: 'Paper', purpur: 'Purpur', folia: 'Folia', spigot: 'Spigot', bukkit: 'Bukkit',
    fabric: 'Fabric', quilt: 'Quilt', forge: 'Forge', neoforge: 'NeoForge',
    velocity: 'Velocity', waterfall: 'Waterfall', bungeecord: 'BungeeCord',
  }
  return map[loaderValueFor(s)] ?? ''
}

// 智能安装时把服务器真实加载器送给后端,避免再出现「Paper 服装了 Fabric 模组」。
const LOADER_BY_TYPE: Record<string, string> = {
  paper: 'paper', purpur: 'purpur', folia: 'folia', spigot: 'spigot', bukkit: 'bukkit',
  leaves: 'paper', leaf: 'paper', aspaper: 'paper', pufferfish: 'paper', canvas: 'folia',
  fabric: 'fabric', quilt: 'quilt', forge: 'forge', neoforge: 'neoforge',
  mohist: 'forge', arclight: 'forge', banner: 'forge', magma: 'forge',
  velocity: 'velocity', waterfall: 'waterfall', bungeecord: 'bungeecord',
}
function loaderValueFor(s: ServerRecord | null) {
  if (!s) return ''
  return LOADER_BY_TYPE[(s.server_type || '').toLowerCase()] ?? ''
}

function currentLoaderValue() {
  if (customMode.value) return loaderOptions.value[loaderIndex.value]?.value ?? ''
  return loaderValueFor(installTarget.value)
}

function loaderOptionsFor(source: string) {
  if (source === 'curseforge') {
    return [{ label: 'Forge', value: '1' }, { label: 'Fabric', value: '4' },
      { label: 'Quilt', value: '5' }, { label: 'NeoForge', value: '6' }]
  }
  if (source === 'hangar') {
    return [{ label: 'Paper', value: 'PAPER' }, { label: 'Waterfall', value: 'WATERFALL' },
      { label: 'Velocity', value: 'VELOCITY' }]
  }
  return [{ label: 'Fabric', value: 'fabric' }, { label: 'Quilt', value: 'quilt' },
    { label: 'Forge', value: 'forge' }, { label: 'NeoForge', value: 'neoforge' },
    { label: 'Paper', value: 'paper' }, { label: 'Spigot', value: 'spigot' },
    { label: 'Purpur', value: 'purpur' }, { label: 'Bukkit', value: 'bukkit' },
    { label: 'Folia', value: 'folia' }]
}

function releaseLabel(v: AddonVersion) {
  const ch = channelZh(v.channel)
  const name = v.name || v.version_number || v.key
  return ch ? `${name}(${ch})` : name
}
function channelZh(ch?: string) {
  switch ((ch || '').toLowerCase()) {
    case 'release': return '正式版'
    case 'beta': return '测试版'
    case 'alpha': return '内测版'
    case 'snapshot': return '快照'
    case 'dev': return '开发版'
    default: return ch || ''
  }
}

// 上游不可用时只影响这个下拉(降级为「自动选择」),不影响安装本身。
async function loadReleaseVersions() {
  const a = installAddonRef.value
  if (!a) return
  const gen = ++releaseGen
  releaseList.value = []
  releaseIndex.value = 0
  releaseLoading.value = true
  const mc = customMode.value ? customMc.value : (installTarget.value?.mc_version || '')
  const loader = currentLoaderValue()
  try {
    const r = await apiGet<{ versions: AddonVersion[] }>(
      `/api/addons/${encodeURIComponent(a.source)}/${encodeURIComponent(a.id)}/versions`
      + `?mc=${encodeURIComponent(mc)}&loader=${encodeURIComponent(loader)}`
      + `&mcim=${mcim.value ? 1 : 0}`)
    if (gen !== releaseGen) return 
    releaseList.value = r.versions ?? []
    releaseNote.value = releaseList.value.length
      ? `共 ${releaseList.value.length} 个可选发布版本;保持「自动选择」则取该组合下最新的一版。`
      : '该组合下没有可选发布版本(将自动选择最新适配版)。'
  } catch (e) {
    if (gen !== releaseGen) return
    releaseNote.value = `发布版本列表不可用:${errorText(e)}将自动选择最新适配版。`
  } finally {
    if (gen === releaseGen) releaseLoading.value = false
  }
}

async function openInstallOptions(a: Addon, s: ServerRecord, startCustom: boolean) {
  if (queueBusy.value || queuePreparing.value || installBusy.value) return
  installAddonRef.value = a
  installTarget.value = s
  pending.value = a
  modeIndex.value = startCustom ? 1 : 0
  installBusy.value = false
  loaderOptions.value = loaderOptionsFor(a.source)
  const detected = loaderLabelFor(s)
  const li = loaderOptions.value.findIndex((o) => o.label === detected
    || o.label.toLowerCase() === detected.toLowerCase() || o.value.toLowerCase() === detected.toLowerCase())
  loaderIndex.value = li >= 0 ? li : 0
  releaseIndex.value = 0
  releaseList.value = []
  releaseNote.value = startCustom ? '正在读取该组合下的发布版本…' : ''
  if (a.source === 'curseforge') {
    releaseNote.value = 'CurseForge 的发布版本需要「设置 → 整合包转换」里的 API Key;未配置时将自动选择最新适配版。'
  }

  const detectedMc = s.mc_version || ''
  if (!rawVersions.value.length) await loadVersions()
  const list: string[] = []
  if (detectedMc) list.push(`${detectedMc} (检测到)`)
  for (const v of rawVersions.value) if (v !== detectedMc) list.push(v)
  gameVersionItems.value = list.map((Content) => ({ Content }))
  gameVersionIndex.value = 0
  installOpen.value = true
  if (startCustom) void loadReleaseVersions()
}

function onGameVersionChange(i: number) {
  gameVersionIndex.value = i
  releaseNote.value = '正在按所选游戏版本与加载器读取发布版本…'
  void loadReleaseVersions()
}

function onLoaderChange(i: number) {
  loaderIndex.value = i
  releaseNote.value = '正在按所选游戏版本与加载器读取发布版本…'
  void loadReleaseVersions()
}

watch(modeIndex, (m) => {
  if (m === 1 && installOpen.value) void loadReleaseVersions()
})

const incompatOpen = ref(false)
const okText = ref('')
const warnText = ref('')
const installProgress = ref('')

async function startInstall() {
  if (installBusy.value || queueBusy.value || queuePreparing.value) return
  const a = installAddonRef.value
  const s = installTarget.value
  installOpen.value = false
  if (!a || !s) return
  const useCustom = customMode.value && canStartCustom.value
  const mc = useCustom ? customMc.value : (s.mc_version || '')
  // 加载器:自定义安装用下拉选中项,智能安装用服务器类型推断值 —— 后端据此
  // 在上游按 loaders 过滤文件,并决定落到 mods/ 还是 plugins/。
  const loader = useCustom ? (loaderOptions.value[loaderIndex.value]?.value ?? '') : loaderValueFor(s)
  const versionKey = useCustom ? releaseKey.value : ''
  const owner = authState.user?.id
  installBusy.value = true
  okText.value = ''
  warnText.value = ''
  installProgress.value = t('addons.status.installing')
  try {
    const result = await installAddonAndWait(
      {
        source: a.source, id: a.id, mc_version: mc, server_name: s.name, mcim: mcim.value,
        loader, version_key: versionKey,
      },
      () => canWrite.value && authState.user?.id === owner,
      (detail) => { if (detail) installProgress.value = detail },
    )
    const detail = result.detail || t(result.status === 'unknown' ? 'addons.unknownHint' : 'addons.status.' + result.status)
    if (result.status === 'done') okText.value = detail
    else warnText.value = detail
  } catch (e) {
    const msg = errorText(e)
    if (looksIncompatible(msg)) {
      incompatOpen.value = true
    } else {
      warnText.value = msg
    }
  } finally {
    installBusy.value = false
    installProgress.value = ''
  }
}

// API Key / 网络等原因必须原样显示,否则用户会把「需要 Key」当成「不兼容」。
function looksIncompatible(msg: string) {
  if (msg.includes('CurseForge') || msg.includes('API Key')) return false
  return msg.includes('无可用文件') || msg.includes('不兼容') || msg.includes('解析文件失败')
}

function switchToCustom() {
  incompatOpen.value = false
  const a = installAddonRef.value
  const s = installTarget.value
  if (a && s) void openInstallOptions(a, s, true)
}

async function loadServers() {
  try {
    const r = await apiGet<{ servers: ServerRecord[] }>('/api/servers')
    servers.value = r.servers ?? []
    return true
  } catch {
    return false
  }
}

onMounted(async () => {
  const initialSearch = searchGen
  await Promise.all([loadServers(), loadVersions()])
  if (searchGen === initialSearch) await doSearch(1)
})
</script>

<style scoped>
.page-heading { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 16px; }
.search-row { display: flex; align-items: center; margin-top: 12px; }
.filters { display: flex; align-items: center; flex-wrap: wrap; gap: 12px; margin: 12px 0; }

.grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(100%, 300px), 1fr));
  gap: 14px;
  align-items: start;
}

.card {
  width: 100%; min-height: 136px;
  box-sizing: border-box; margin: 0;
  padding: 10px 12px; border-radius: 10px;
  display: flex; flex-direction: column; gap: 6px;
  overflow: hidden;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid transparent;
  cursor: pointer;
}
.card:hover { border-color: var(--stroke-color-card-default, #e6e6e6); }
/* 例外:用户主动点击卡片展开简介时,只有那张卡长高(原有交互保留),
   同一行其他卡片不受影响(align-items:start),默认状态下全列表尺寸完全一致。 */
.card-body { display: flex; gap: 10px; align-items: flex-start; min-height: 0; }

.icon-area { position: relative; width: 48px; height: 48px; flex: 0 0 48px; }
.icon-fallback {
  position: absolute; inset: 0; border-radius: 8px; background: #19E8A2;
  display: flex; align-items: center; justify-content: center;
}
.icon-fallback.skeleton { background: var(--fill-color-card-background-secondary, #f0f0f0); }
.icon-letter { color: #fff; font-size: 20px; font-weight: 700; }
.icon-hidden { visibility: hidden; }
.card-body :deep(.win-image),
.card-body :deep(img) { border-radius: 8px; }

.texts { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.title {
  font-size: 15px; font-weight: 600; line-height: 20px; height: 20px;
  white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
}
/* 简介固定 3 行(45px):超长用省略号截断,绝不用文字把卡片撑高 */
.desc {
  font-size: 11px; opacity: 0.7; line-height: 15px; height: 45px;
  display: -webkit-box; -webkit-box-orient: vertical; -webkit-line-clamp: 3;
  overflow: hidden; text-overflow: ellipsis;
}
/* 用户点开时才放开行数(卡片同时由 .card.expanded 改成 auto 高) */
.desc.expanded { display: block; height: auto; -webkit-line-clamp: unset; overflow: visible; }

/* 按钮永远落在卡片底部同一条水平线上 */
.card-actions { display: flex; flex-wrap: wrap; gap: 6px; justify-content: flex-end; margin-top: auto; }
.details-link { text-decoration: none; }

.queue-count { color: var(--text-secondary); font-variant-numeric: tabular-nums; }
.queue-panel {
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  border-radius: 10px;
  margin: 12px 0;
  padding: 12px 16px;
  background: var(--fill-color-card-background-default, #fcfcfc);
}
.queue-controls { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.queue-context { margin: 8px 0 0; color: var(--text-secondary); font-size: 13px; }
.queue-context:first-child { margin-top: 0; }
.queue-list { list-style: none; margin: 10px 0 0; padding: 0; }
.queue-row {
  display: flex; flex-wrap: wrap; gap: 4px 12px; align-items: center;
  border-top: 1px solid var(--stroke-color-card-default, #e6e6e6);
  padding: 8px 0;
}
.queue-row:last-child { padding-bottom: 0; }
.queue-item { flex: 1 1 180px; min-width: 0; overflow-wrap: anywhere; }
.queue-name { font-size: 14px; font-weight: 600; }
.queue-meta, .queue-detail, .queue-status { color: var(--text-secondary); font-size: 12px; }
.queue-detail { margin-top: 3px; }
.queue-status[data-status="done"] { color: var(--SystemFillColorSuccessBrush, light-dark(#0f7b0f, #6ccb5f)); }
.queue-status[data-status="failed"] { color: var(--SystemFillColorCriticalBrush, light-dark(#c42b1c, #ff99a4)); }

/* 骨架卡:同尺寸灰块 */
.skeleton-card { min-height: 110px; justify-content: flex-start; cursor: default; }
.skeleton-card:hover { border-color: transparent; }
.skeleton-icon {
  width: 48px; height: 48px; border-radius: 8px;
  background: var(--fill-color-card-background-secondary, #f0f0f0);
}

.pager { display: flex; align-items: center; justify-content: center; gap: 12px; margin-top: 16px; }

/* 加载失败 / 空态提示框:两种状态在视觉上也能区分(红框 vs 灰框) */
.state-box {
  display: flex; flex-direction: column; align-items: flex-start;
  padding: 14px 16px; margin: 8px 0; border-radius: 10px;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--fill-color-card-background-default, #fcfcfc);
}

.dlg { display: flex; flex-direction: column; gap: 10px; }
.dlg-hint { opacity: 0.75; font-size: 13px; line-height: 18px; white-space: pre-line; }
.smart-hint { opacity: 0.75; font-size: 13px; line-height: 18px; }
.dlg-hint.dim { opacity: 0.6; }
.dlg-hint.warn { color: #C42B1C; }
.dlg-label { opacity: 0.7; font-size: 12px; margin-top: 2px; }
.dlg-hint.pre { white-space: pre-wrap; }
</style>
