<template>
  <WinToolTipService />
  <LoginPage v-if="!authState.authenticated" />
  <!-- #/server/<name>[/<tab>]:这个标签页等价于 Windows 版的服务器详情独立窗口。
       它只渲染 ServerWindowPage(页面自带标题栏「服务器详情 + 服务器名」与六页签导航),
       不再渲染主窗口的 WinTitleBar / 账户入口 / 全局 WinNavigationView 与左侧导航。 -->
  <div v-else-if="isServerWindow" class="ccgsl-server-window">
    <ServerWindowPage />
  </div>
  <div v-else class="ccgsl-shell">
    <!-- 自定义标题栏:与 Windows MainWindow.xaml(AppTitleBar)一致 —— 左侧软件 Logo
         (CoreLogos/CCGSL.png,20×20)+ 标题 + 主题色「Beta」胶囊徽标;
         账户入口(账户系统为 Web 版必需)放在标题栏右侧。

         左侧留白必须与桌面端一致才对齐:桌面端 AppTitleBar 的 Padding 左值是 16px
         (MainWindow.xaml 第 25 行 Padding="16,0,160,0"),其唯一的子元素 StackPanel
         没有额外 Margin,所以桌面端 Logo 左沿 = 窗口左沿 + 16px。
         WinTitleBar 把 --TitleBarLeftPaddingWidth 默认成 2px(WinUI 官方 TitleBar 的
         主题资源值),该默认值声明在标题栏根元素自身上,祖先元素覆盖不了它 —— 所以只能
         用行内自定义属性(优先级高于组件内的类规则)按上面的 token 覆盖。
         被覆盖的只是标题栏首个网格列的宽度,不改任何尺寸/颜色/圆角。 -->
    <WinTitleBar :Title="t('app.title')"
                 :style="{ '--TitleBarLeftPaddingWidth': 'var(--ccgsl-titlebar-left-padding)' }"
                 PreferredHeightOption="Tall"
                 :IsBackButtonVisible="false" :IsPaneToggleButtonVisible="false"
                 TitleBarContentHorizontalAlignment="Left">
      <template #LeftHeader>
        <img class="ccgsl-logo" src="./assets/CCGSL.png" alt="CCGSL" />
      </template>
      <span class="ccgsl-beta">Beta</span>
      <template #RightHeader>
        <div class="ccgsl-userbar">
          <span class="ccgsl-user-icon">&#xE77B;</span>
          <WinTextBlock :Text="authState.user?.username ?? ''" FontSize="12" />
          <WinButton Content="修改口令" FontSize="12" @click="openPwd" />
          <WinButton Content="退出登录" FontSize="12" @click="doLogout" />
        </div>
      </template>
    </WinTitleBar>
    <div class="ccgsl-body">
      <!-- 权限不足的可见出口:普通用户的写控件已经按 canWrite 隐藏,所以这条只会在
           **角色在登录后被改掉**时出现(后端 403 «需要管理员权限»)。没有它,各调用点
           末尾的 `.catch(() => {})` 会让「没做成」看起来像「做成了」。 -->
      <div v-if="forbiddenText" class="ccgsl-forbidden" data-forbidden-bar="true" role="alert">
        <WinTextBlock :Text="forbiddenText" FontSize="12" TextWrapping="Wrap" />
      </div>
      <div class="ccgsl-shell-row">
      <WinNavigationView
        class="ccgsl-nav"
        :SelectedItem="current"
        :MenuItems="menuItems"
        :FooterMenuItems="[]"
        :OpenPaneLength="170"
        IsSettingsVisible
        IsBackButtonVisible="Collapsed"
        PaneDisplayMode="Left"
        @SelectionChanged="onNav">
        <template #PaneFooter>
          <a class="win-nav-item ccgsl-nav-external"
             href="https://www.coreyun.net/"
             target="_blank"
             rel="noopener noreferrer"
             :aria-label="t('nav.coreyun')"
             v-bind="{ 'tooltipservice.tooltip': t('nav.coreyun') }">
            <img class="icon" src="./assets/coreyun-logo.png" width="16" height="16" alt="" />
            <WinTextBlock class="label" :Text="t('nav.coreyun')" />
          </a>
        </template>
        <div class="ccgsl-content">
          <component :is="pages[current] ?? pages.home" />
        </div>
      </WinNavigationView>
      </div>
    </div>

    <WinContentDialog
      :IsOpen="pwdDialogOpen"
      Title="修改口令"
      PrimaryButtonText="保存"
      CloseButtonText="取消"
      @PrimaryButtonClick="savePassword"
      @CloseButtonClick="closePwd">
      <div class="pwd-form">
        <WinPasswordBox v-model:Password="pwdCurrent" Header="当前口令" PlaceholderText="当前口令" />
        <WinPasswordBox v-model:Password="pwdNext" Header="新口令" PlaceholderText="至少 8 位" />
        <WinPasswordBox v-model:Password="pwdConfirm" Header="确认新口令" PlaceholderText="再次输入新口令" />
        <WinTextBlock v-if="pwdMessage" :Text="pwdMessage" Foreground="#c42b1c" FontSize="12"
                      data-pwd-message="error" TextWrapping="Wrap" />
      </div>
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, provide, ref, watch } from 'vue'
import { useI18n } from './wui/i18n/index'
import WinTitleBar from './wui/WinTitleBar.vue'
import WinNavigationView from './wui/WinNavigationView.vue'
import WinToolTipService from './wui/WinToolTipService.vue'
import WinTextBlock from './wui/WinTextBlock.vue'
import WinButton from './wui/WinButton.vue'
import WinPasswordBox from './wui/WinPasswordBox.vue'
import WinContentDialog from './wui/WinContentDialog.vue'
import LoginPage from './pages/LoginPage.vue'
import { POLL_MS } from './pollIntervals'
import { PENDING_AI_ANALYZE_KEY, takePendingAiAnalyze } from './pageKeys'
import { hashFor, routeFor } from './hashRoute'
import { pendingAiAnalyze } from './aiPending'
// 订阅助手都带别名:本文件里 onNav 已经是导航视图的选中处理器(见下),不能重名占用。
import {
  onForbidden as subscribeForbidden,
  onNav as subscribeNav,
  onPasswordRequest as subscribePasswordRequest,
  onUnauthorized as subscribeUnauthorized,
} from './windowEvents'
import HomePage from './pages/HomePage.vue'
import AiPage from './pages/AiPage.vue'
import ConfigurePage from './pages/ConfigurePage.vue'
import ServersPage from './pages/ServersPage.vue'
import DownloadPage from './pages/DownloadPage.vue'
import ModsPage from './pages/ModsPage.vue'
import JavaPage from './pages/JavaPage.vue'
import SteamPage from './pages/SteamPage.vue'
import MonitorPage from './pages/MonitorPage.vue'
import TasksPage from './pages/TasksPage.vue'
import CloudSavePage from './pages/CloudSavePage.vue'
import SettingsPage from './pages/SettingsPage.vue'
import ServerWindowPage from './pages/ServerWindowPage.vue'
import { apiGet } from './api'
import { authState, canWrite, changePassword, logout, refreshAuth } from './auth'
import { loadSettings } from './settings'

const { t } = useI18n()

// 左侧导航结构与 Windows 版 MainWindow.xaml 一致:
// 图标字形同样取自 Windows 的 SymbolIcon:Home/Add/AllApps/Download/Library/Repair/Remote/Calendar。
const menuItems = computed(() => {
  const taskBadge = taskCount.value > 0 ? { Value: taskCount.value } : null
  return [
    { Tag: 'home', Icon: '\uE80F', Content: t('nav.home') },
    { Tag: 'ai', Icon: '\uE99A', Content: t('nav.ai'), InfoBadge: aiBusy.value ? { Value: -1 } : null },
    { Tag: 'configure', Icon: '\uE710', Content: t('nav.configure') },
    { Tag: 'manager', Icon: '\uE71D', Content: t('nav.manager'), InfoBadge: taskBadge },
    {
      Tag: 'downloadGroup', Icon: '\uE896', Content: t('nav.downloadGroup'), SelectsOnInvoked: false,
      MenuItems: [
        { Tag: 'java', Icon: '\uE8F1', Content: t('nav.java') },
        { Tag: 'download', Icon: '\uE896', Content: t('nav.core') },
        { Tag: 'mods', Icon: '\uE90F', Content: t('nav.mods') },
      ],
    },
    { Tag: 'steam', Icon: '\uE7FC', Content: t('nav.steam') },
    { Tag: 'console', Icon: '\uE8AF', Content: t('nav.console') },
    { Tag: 'tasks', Icon: '\uE787', Content: t('nav.tasks'), InfoBadge: taskBadge },
    // 云存档:与 AI 开服共用同一个 CCGSL 通行证(见 coreyun 路由)。
    { Tag: 'cloudsave', Icon: '\uE753', Content: t('nav.cloudsave') },
  ]
})

const pages: Record<string, unknown> = {
  home: HomePage,
  ai: AiPage,
  configure: ConfigurePage,
  manager: ServersPage,
  download: DownloadPage,
  mods: ModsPage,
  java: JavaPage,
  steam: SteamPage,
  console: MonitorPage,
  tasks: TasksPage,
  cloudsave: CloudSavePage,
  settings: SettingsPage,
  // 'server' 不在本表里:服务器详情是独立窗口(见模板 v-else-if),不套主壳层,
  // 因此也不能被 ccgsl-nav 事件切进来(那样会缺少 serverName)。
}

const current = ref('home')
// #/server/... 路由下整个标签页就是服务器详情窗口(Windows 版独立窗口),不套主壳层。
const isServerWindow = computed(() => current.value === 'server')
const serverName = ref('')
const serverTab = ref('overview')
provide('serverName', serverName)
provide('serverTab', serverTab)

// 导航红点数据源(对应 Windows AppBus.taskCount / aiTaskRunning)。
const taskCount = ref(0)
const aiBusy = ref(false)
let badgeTimer: number | undefined

async function refreshBadges() {
  if (!authState.authenticated) {
    taskCount.value = 0
    aiBusy.value = false
    return
  }
  try {
    const t = await apiGet<{ active: unknown[] }>('/api/tasks')
    taskCount.value = (t.active ?? []).length
  } catch {
  }
  try {
    const s = await apiGet<{ busy: boolean }>('/api/ai/state')
    aiBusy.value = !!s.busy
  } catch {
  }
}

// showPwd 保留给模板里的「修改口令」按钮与设置页的 ccgsl-password 事件;
const showPwd = ref(false)
const pwdDialogOpen = ref(false)
const pwdCurrent = ref('')
const pwdNext = ref('')
const pwdConfirm = ref('')
const pwdMessage = ref('')

function closePwd() {
  pwdDialogOpen.value = false
  showPwd.value = false
  pwdMessage.value = ''
  pwdCurrent.value = ''
  pwdNext.value = ''
  pwdConfirm.value = ''
}

// 必须等 WinContentDialog 自己的关闭流程跑完(它在 await nextTick() 之后才把 localIsOpen
// 置 false),若只等一个 tick 就置回 true,会被它的 setOpen(false) 覆盖掉。
async function reopenPwd() {
  pwdDialogOpen.value = false
  await nextTick()
  await new Promise((r) => requestAnimationFrame(() => r(null)))
  await nextTick()
  pwdDialogOpen.value = true
}

async function savePassword() {
  showPwd.value = false
  const next = pwdNext.value
  const confirm = pwdConfirm.value
  const current = pwdCurrent.value
  if (next !== confirm) {
    pwdMessage.value = '两次输入的新口令不一致'
    await reopenPwd()
    return
  }
  if (next.length < 8) {
    pwdMessage.value = '口令至少 8 个字符'
    await reopenPwd()
    return
  }
  const err = await changePassword(current, next)
  if (err) {
    pwdMessage.value = err
    await reopenPwd()
    return
  }
  closePwd()
}

async function doLogout() {
  await logout()
  current.value = 'home'
}

// WinNavigationView SelectionChanged 载荷:
function onNav(ev: { SelectedItem?: { Tag?: string } } | string) {
  const raw = typeof ev === 'string' ? ev : ev?.SelectedItem?.Tag
  const tag = typeof raw === 'string' ? raw : (raw as { Tag?: string })?.Tag
  if (!tag) return
  const page = tag === 'settings' ? 'settings' : tag
  current.value = page
  syncHash(page)
}

let offNav: (() => void) | undefined
let offUnauthorized: (() => void) | undefined
let offForbidden: (() => void) | undefined
let offPassword: (() => void) | undefined
let forbiddenTimer: number | undefined

// 权限不足提示:文案直接用后端的原因原文(«需要管理员权限»),显示一次就够 ——
// 它是"这次点击没被允许",不是需要用户处理的状态。自动收起,不打断任何操作。
const forbiddenText = ref('')
function onForbiddenEvent(message: string) {
  forbiddenText.value = (message ?? '').trim() || '需要管理员权限'
  if (forbiddenTimer !== undefined) window.clearTimeout(forbiddenTimer)
  forbiddenTimer = window.setTimeout(() => {
    forbiddenText.value = ''
    forbiddenTimer = undefined
  }, POLL_MS.forbiddenNotice)
}

// 应用内导航要把地址栏一起推进历史,否则浏览器后退回到的是「同一个地址」
// (视图变了、URL 没变),后退一步就出现 URL 与页面各说各话。
function syncHash(tag: string) {
  if (isServerWindow.value) return
  if (!isKnownPage(tag)) return
  if (location.hash === hashFor(tag)) return
  history.pushState(null, '', hashFor(tag))
}

function isKnownPage(tag: string): boolean {
  return Object.prototype.hasOwnProperty.call(pages, tag)
}

function onGlobalNav(tag: string) {
  if (!tag || !isKnownPage(tag)) return
  current.value = tag
  syncHash(tag)
}

function applyHashRoute() {
  const route = routeFor(location.hash, isKnownPage)
  // 这是服务器窗口兜底跳转的落点(见 aiAnalyzeNav.ts 的 goToAiPage:没人接管时新开
  // location.pathname + '#/ai');没有这一条,新标签页会落回主页,跳转就等于白跳。
  if (route.page === 'server') {
    serverName.value = route.name
    serverTab.value = route.tab
  }
  current.value = route.page
}

// 分析本身在跳转**之前**就已经 POST 出去了,结果活在后端全局唯一的 AI 会话里,
// 所以这里不需要(也没有)任何分析上下文要搬。
function onPendingAiAnalyze(e: StorageEvent) {
  if (e.key !== PENDING_AI_ANALYZE_KEY) return
  // #/server/... 的标签页本身就是服务器详情窗口(不套主壳层):它不能接管这条交接 ——
  // 接管会把自己的详情页换成 AI 页,还会让真正的服务器详情窗口误以为"有人接管了",
  // 于是那次跳转就真的没人做。它跳过消费,写入方超时后走兜底(新开一个主窗口标签页)。
  if (isServerWindow.value) return
  const handoff = takePendingAiAnalyze()
  if (!handoff) return
  pendingAiAnalyze.value = handoff
  current.value = 'ai'
}

// 会话失效(后端 401)→ 回到登录页,并把后端给的可读原因带到登录页显示
// (如换了访问地址时后端回「检测到不同的访问地址,请重新登录」)。
function onUnauthorizedEvent(message: string) {
  const msg = (message ?? '').trim()
  authState.notice = msg || '登录已失效,请重新登录'
  authState.authenticated = false
  authState.user = null
}

function onPasswordRequestEvent() {
  openPwd()
}

function openPwd() {
  pwdMessage.value = ''
  pwdCurrent.value = ''
  pwdNext.value = ''
  pwdConfirm.value = ''
  showPwd.value = true
  pwdDialogOpen.value = true
}

watch(
  () => authState.authenticated,
  async (ok) => {
    // 配置读失败(后端不可达 / 该路由被拒)不能让外壳出现未处理的 rejection:
    // 权限类原因已由 api.ts 的 403 分支广播成可见提示,这里只需保证外壳继续渲染。
    if (ok) { try { await loadSettings() } catch { } }
  },
)

onMounted(async () => {
  offNav = subscribeNav(onGlobalNav)
  window.addEventListener('hashchange', applyHashRoute)
  window.addEventListener('storage', onPendingAiAnalyze)
  offUnauthorized = subscribeUnauthorized(onUnauthorizedEvent)
  offForbidden = subscribeForbidden(onForbiddenEvent)
  offPassword = subscribePasswordRequest(onPasswordRequestEvent)
  await refreshAuth()
  if (authState.authenticated) { try { await loadSettings() } catch { } }
  applyHashRoute()
  await refreshBadges()
  badgeTimer = window.setInterval(refreshBadges, POLL_MS.badges)
})
onBeforeUnmount(() => {
  if (badgeTimer !== undefined) window.clearInterval(badgeTimer)
  if (forbiddenTimer !== undefined) window.clearTimeout(forbiddenTimer)
  offNav?.()
  window.removeEventListener('hashchange', applyHashRoute)
  window.removeEventListener('storage', onPendingAiAnalyze)
  offUnauthorized?.()
  offForbidden?.()
  offPassword?.()
})
</script>

<style>
/* 高度链(每一环都不能断):
   html/body/#app(100%) → .ccgsl-shell(100%) → .ccgsl-body(flex:1 + min-height:0)
   → .ccgsl-nav(100%) → WinNavigationView 的 .win-nav-content-inner(纵向 flex)
   → .ccgsl-content(flex:1 1 0% + min-height:0 + overflow:auto)。
   .win-nav-content-inner 必须是纵向 flex 容器:块级盒子会把 auto 高度的子项按内容
   伸展、再裁掉超出部分,使 .ccgsl-content 的 scrollHeight === clientHeight 而完全
   不能滚动;min-height:0 是把高度真正传下去的关键。 */
html, body, #app { height: 100%; margin: 0; }
.ccgsl-shell {
  height: 100%; display: flex; flex-direction: column;
  /* 主窗口标题栏的左侧留白 = 桌面端 AppTitleBar 的 Padding 左值,取自
     MainWindow.xaml 第 25 行 Padding="16,0,160,0"(Logo 左沿距窗口左沿 16px)。
     右侧的 160px 不给:那是桌面端留给系统窗口按钮的,浏览器形态下没有这段。 */
  --ccgsl-titlebar-left-padding: 16px;
  /* WinTitleBar 与 Windows 版 MainWindow.xaml 第 0 行(48px AppTitleBar)对应,
     是 position:fixed 的覆盖层、不参与 flex 流;这里为它让出顶部空间,
     使 .ccgsl-body 正好占满窗口剩余高度(窗口高 - 标题栏高)。 */
  padding-top: var(--ccgsl-titlebar-height, 48px);
  /* 外壳底色:WinTitleBar 自身背景是 transparent,标题栏那条 48px 透出的就是这一层,
     所以它必须跟着主题走。原来写的是桌面端令牌名 --fill-color-solid-background-secondary
     (本移植版没有定义过),于是恒取兜底值 #f3f3f3 —— 深色下整条标题栏仍是浅灰,白字糊在上面。
     --SolidBackgroundFillColorBaseBrush 的浅色值就是 #F3F3F3(浅色观感零变化),
     深色值为 #202020。 */
  background: var(--SolidBackgroundFillColorBaseBrush, #f3f3f3);
}
.ccgsl-body { flex: 1; display: flex; flex-direction: column; min-height: 0; }
/* 权限不足条只占内容高度,剩下的高度仍然完整交给导航视图(高度链不断)。 */
.ccgsl-shell-row { flex: 1; display: flex; min-height: 0; }
.ccgsl-forbidden {
  flex: 0 0 auto; margin: 8px 12px 0; padding: 8px 12px; border-radius: 6px;
  border: 1px solid var(--SystemFillColorCautionBrush, #9D5D00);
  background: var(--SystemFillColorCautionBackgroundBrush, rgba(255, 185, 0, 0.14));
  color: var(--TextFillColorPrimaryBrush, #1b1b1b);
}
.ccgsl-nav { flex: 1; display: flex; min-height: 0; }
.ccgsl-nav .win-nav-content-inner { display: flex; flex-direction: column; }
.ccgsl-nav-external { color: inherit; text-decoration: none; }
.ccgsl-nav-external:focus-visible { outline: 2px solid currentColor; outline-offset: -2px; }
.ccgsl-content { flex: 1 1 0%; min-height: 0; min-width: 0; overflow: auto; padding: 20px 28px; }

/* 服务器详情独立窗口:ServerWindowPage 的 .sw-page 以 100% 高度铺满整个标签页,
   并同样补全内部 flex + min-height:0 链,让 .sw-body(概览/终端/文件…)能撑开与滚动。 */
.ccgsl-server-window { height: 100%; min-height: 0; display: flex; flex-direction: column; }
.ccgsl-server-window .win-nav-content-inner { display: flex; flex-direction: column; }
.ccgsl-server-window .win-nav-content-inner > * { flex: 1 1 0%; min-height: 0; }
.ccgsl-userbar {
  display: flex; align-items: center; gap: 8px; justify-content: flex-end;
  /* 用户名的图标色:原来引用未定义的 --text-fill-color-primary,恒取 #1b1b1b(浅色主题的正文色)。
     标题栏底色改成跟随后(见 .ccgsl-shell),这里必须一起跟随,否则深色下是深图标压深底看不见。
     --TextFillColorPrimaryBrush 浅色 = 黑 89%(在浅底上就是 #1B1B1B)、深色 = #FFFFFF。 */
  padding: 0 8px; color: var(--TextFillColorPrimaryBrush, #1b1b1b);
}
.ccgsl-logo { width: 20px; height: 20px; display: block; }
.ccgsl-beta {
  border-radius: 4px; padding: 2px 6px; font-size: 10px; font-weight: 600;
  background: var(--accent-fill-tertiary, rgba(0, 103, 192, 0.16));
  color: var(--accent-text-fill-color-primary, #005fb8);
  white-space: nowrap;
}
.ccgsl-user-icon { font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets'; font-size: 14px; opacity: 0.8; }
.pwd-form { display: flex; flex-direction: column; gap: 12px; min-width: 320px; }
</style>
