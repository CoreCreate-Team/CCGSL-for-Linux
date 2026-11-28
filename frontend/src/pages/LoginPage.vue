<template>
  <div class="login-shell">
    <div class="login-card" :class="{ wide: showDataDirGuide }">
      <!-- 登录页/初始化向导的品牌头:产品 logo(与标题栏左上角、标签页 favicon 同一份
           frontend/src/assets/CCGSL.png)+ 产品名 + 当前所处步骤的说明。
           logo 是项目自有素材,非第三方商标位图;PNG 自带透明通道,浅色/深色主题下都能放。 -->
      <div class="login-head">
        <img class="login-logo" src="../assets/CCGSL.png" alt="CCGSL for Linux"
             data-login-logo="1" />
        <div>
          <WinTextBlock Text="CCGSL for Linux" FontSize="24" IsSemiBold />
          <WinTextBlock
            :Text="headline"
            FontSize="12" Opacity="0.7" Margin="0,4,0,0" />
        </div>
      </div>

      <!-- 会话被拒时的可读提示(换访问地址 / 已过期 / 令牌失效)——
           需求要求这里不能是空页面,必须告诉用户发生了什么、该怎么办。 -->
      <div v-if="authState.notice" class="notice" data-auth-notice="true">
        <WinTextBlock :Text="authState.notice" FontSize="12" TextWrapping="Wrap" />
      </div>

      <!-- 首次使用第 1 步:选择数据目录。
           只在「还没有管理员账户」且「从未设置过数据目录」时出现(见 /api/system/datadir 的
           guide_needed)。选完需要重启服务才生效,所以这里必须把命令给出来。 -->
      <div v-if="showDataDirGuide" class="guide">
        <div class="step-head">
          <WinTextBlock Text="第 1 步 / 共 2 步:选择数据目录" FontSize="15" IsSemiBold />
        </div>
        <WinTextBlock
          Text="数据目录用来存放配置、服务器文件、下载与账户数据。它由服务端进程启动时决定,所以这里保存后需要重启服务才会生效;当前进程仍在使用旧目录。"
          FontSize="12" Opacity="0.75" TextWrapping="Wrap" />
        <WinTextBlock :Text="'当前生效的数据目录:' + (dataDir.current || '—') + '（' + sourceText + '）'"
                      FontSize="12" Opacity="0.75" TextWrapping="Wrap" IsTextSelectionEnabled />

        <div class="guide-row">
          <WinTextBox v-model:Text="draft" Header="数据目录(服务器上的绝对路径)"
                      PlaceholderText="/srv/ccgsl-data" MinWidth="330" />
          <WinButton Content="浏览服务器…" FontSize="12" @click="pickerOpen = true" />
        </div>
        <WinTextBlock v-if="datadirMessage" :Text="datadirMessage" FontSize="12" TextWrapping="Wrap"
                      :Foreground="datadirOk ? '#0F7B0F' : '#C42B1C'" data-datadir-message="true" />
        <WinTextBlock v-if="restartHint" :Text="restartHint" FontSize="12" TextWrapping="Wrap"
                      Foreground="var(--SystemFillColorCautionBrush, #9A5B00)" data-datadir-hint="true" />
        <div v-if="restartCommand" class="guide-row">
          <WinButton Content="复制命令" FontSize="12" data-datadir-copy="1" @click="copyRestartCommand" />
          <WinTextBlock :Text="restartCommand" FontSize="12" IsTextSelectionEnabled TextWrapping="Wrap"
                        data-datadir-cmd="1" />
        </div>
        <!-- 后端没能给出可复制命令时(旧二进制/异常分支)不要渲染一个空按钮,
             而要明确告诉用户命令写在下面的提示里。 -->
        <WinTextBlock v-else-if="restartHint" data-datadir-nocmd="1"
                      Text="没有拿到可复制的重启命令:请按上面的提示操作(完整命令已写在提示文本里,可手动选中复制)。"
                      FontSize="12" Opacity="0.8" TextWrapping="Wrap" />

        <div class="guide-actions">
          <WinButton :Content="busy ? '正在保存…' : '保存并重启后生效'" :IsEnabled="!busy" @click="saveDataDir" />
          <WinButton Content="继续使用当前目录" :IsEnabled="!busy" @click="keepCurrentDir" />
          <WinButton v-if="pendingRestart" Content="我已重启,重新检测" :IsEnabled="!busy" @click="reloadView" />
        </div>

        <ServerPathPicker :IsOpen="pickerOpen" Mode="dir" :StartPath="draft || dataDir.current"
                          @Close="pickerOpen = false" @Picked="onPicked" />
      </div>

      <div v-else class="login-form">
        <!-- 初始化第 2 步(仅「还没有管理员账户」时出现):与第 1 步同款步骤标题行,
             两步一路看下来是同一个产品在引导,且不改变任何登录/建号逻辑。 -->
        <div v-if="!authState.initialized" class="step-head" data-step-head="2">
          <WinTextBlock Text="第 2 步 / 共 2 步:创建管理员账户" FontSize="15" IsSemiBold />
        </div>
        <WinTextBox
          v-model:Text="username"
          PlaceholderText="用户名"
          Header="用户名"
          @keyup.enter="submit" />
        <WinPasswordBox
          v-model:Password="password"
          PlaceholderText="口令(至少 8 位)"
          Header="口令"
          @keyup.enter="submit" />
        <WinPasswordBox
          v-if="!authState.initialized"
          v-model:Password="confirm"
          PlaceholderText="再次输入口令"
          Header="确认口令"
          @keyup.enter="submit" />

        <WinTextBlock v-if="message" :Text="message" Foreground="#c42b1c" FontSize="12" />

        <div class="login-actions">
          <WinButton
            class="login-btn"
            :Content="authState.initialized ? '登录' : '创建账户并登录'"
            :IsEnabled="!busy"
            @click="submit" />
        </div>
      </div>

      <WinTextBlock
        v-if="!showDataDirGuide"
        Text="账户数据仅保存在本机数据目录(users.json / sessions.json),口令以 PBKDF2-HMAC-SHA256 加盐存储。"
        FontSize="11" Opacity="0.6" Margin="0,14,0,0" TextWrapping="Wrap" />
      <WinTextBlock
        v-else-if="dataDir.bootstrap_path"
        :Text="'选择的记录保存在引导文件:' + dataDir.bootstrap_path"
        FontSize="11" Opacity="0.6" Margin="0,14,0,0" TextWrapping="Wrap" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinPasswordBox from '../wui/WinPasswordBox.vue'
import WinButton from '../wui/WinButton.vue'
import ServerPathPicker from '../components/ServerPathPicker.vue'
import { authState, login, setupAccount } from '../auth'
import { apiGet, apiPost } from '../api'
import { copyTextToClipboard } from '../copyText'

const username = ref('')
const password = ref('')
const confirm = ref('')
const busy = ref(false)
const message = ref('')

interface DataDirView {
  current: string
  source: string
  source_note?: string
  bootstrap_path: string
  saved?: string
  has_saved: boolean
  pending: boolean
  saved_active: boolean
  initialized: boolean
  can_change: boolean
  locked_reason?: string
  restart_command?: string
  restart_hint: string
  guide_needed: boolean
  message: string
}

const dataDir = ref<Partial<DataDirView>>({})
const draft = ref('')
const pickerOpen = ref(false)
const pendingMessage = ref('')
const pendingOk = ref(true)
const restartHint = ref('')
const restartCommand = ref('')

// guide_needed 与 guide 的显示条件:后端说「全新」,或者「已保存但还没重启生效」。
const pendingRestart = computed(() => !!dataDir.value.pending)
const showDataDirGuide = computed(() =>
  !authState.initialized && (!!dataDir.value.guide_needed || pendingRestart.value))

// source_note 只在数据目录的来源有异议时非空:引导文件坏掉(写成相对路径等)被退回默认目录,
// 或界面上的选择被启动参数 --data 顶掉。这时后端在 message 里给了一句可读原因,必须显示出来,
// 否则用户只会看到「默认值 ./data」而不知道自己的写法为什么没生效(DEF-13)。
const datadirMessage = computed(() => pendingMessage.value ||
  (dataDir.value.source_note ? (dataDir.value.message || '') : ''))
// 保存动作的结果仍按成功/失败上色;后端给的异议一律按问题显示。
const datadirOk = computed(() => !!pendingMessage.value && pendingOk.value)

const headline = computed(() => {
  if (authState.initialized) return '请登录以继续(未登录无法查看或操作任何内容)'
  if (showDataDirGuide.value) return '首次使用:先选择数据目录,再创建管理员账户'
  return '首次使用:创建管理员账户'
})

const sourceText = computed(() => {
  switch (dataDir.value.source) {
    case 'flag': return '启动参数 --data'
    case 'bootstrap': return '引导文件里的选择'
    default: return '默认值 ./data'
  }
})

async function reloadView() {
  try {
    // silent401:这条路由只在首次使用(还没有账户)时有效,账户一旦存在就是 401。
    // 让它广播「会话失效」会把「退出登录」显示成「未登录或会话已过期」。
    const v = await apiGet<DataDirView>('/api/system/datadir', { silent401: true })
    dataDir.value = v
    if (!draft.value) draft.value = v.saved || v.current || ''
    restartHint.value = v.pending ? v.restart_hint : ''
    restartCommand.value = v.pending ? (v.restart_command ?? '').trim() : ''
    if (!v.pending && v.saved_active) {
      pendingOk.value = true
      pendingMessage.value = v.saved
        ? '已确认服务现在使用新数据目录:' + (v.current || v.saved) + ',请创建管理员账户。'
        : ''
      restartHint.value = ''
      restartCommand.value = ''
    }
  } catch {
    // 后端不可达时不挡住登录页:引导信息为空即可(登录时会给出真实错误)。
  }
}

function onPicked(p: string) {
  draft.value = p
  pickerOpen.value = false
}

async function saveDataDir() {
  if (busy.value) return
  const path = draft.value.trim()
  if (!path) {
    pendingOk.value = false
    pendingMessage.value = '请填写数据目录(服务器上的绝对路径,例如 /srv/ccgsl-data)'
    return
  }
  busy.value = true
  pendingMessage.value = ''
  try {
    const r = await apiPost<{
      ok: boolean; path: string; saved_to: string; restart_required: boolean
      message: string; command?: string; hint: string; view: DataDirView
    }>('/api/system/datadir', { path })
    dataDir.value = r.view
    pendingOk.value = true
    pendingMessage.value = r.message
    restartHint.value = r.hint
    // 空串必须继续往后退:旧后端在非 systemd 形态下返回 command=""(P3-1),
    // `??` 只挡 null/undefined,会把空串当成有效值 → 按钮永远不渲染。
    restartCommand.value = (r.command || r.view?.restart_command || '').trim()
  } catch (e) {
    pendingOk.value = false
    pendingMessage.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function keepCurrentDir() {
  const cur = dataDir.value.current
  if (!cur) return
  draft.value = cur
  await saveDataDir()
  if (pendingOk.value) await reloadView()
}

async function copyRestartCommand() {
  if (!restartCommand.value) return
  const r = await copyTextToClipboard(restartCommand.value, { label: '命令' })
  pendingMessage.value = r.ok ? '已复制命令,请到服务器终端执行。' : r.message
}

watch(
  () => authState.error,
  (v) => {
    if (v) message.value = v
  },
)

// 已初始化(有账户)时这个页面只是登录墙:再去取数据目录只会拿到 401(见 reloadView),
// 所以挂载时先看状态;引导页(第 1 步)照旧,它本来就只在未初始化时出现。
onMounted(() => {
  if (!authState.initialized) void reloadView()
})

async function submit() {
  if (busy.value) return
  message.value = ''
  const name = username.value.trim()
  if (!name || !password.value) {
    message.value = '请输入用户名与口令'
    return
  }
  if (!authState.initialized) {
    if (password.value !== confirm.value) {
      message.value = '两次输入的口令不一致'
      return
    }
    if (password.value.length < 8) {
      message.value = '口令至少 8 个字符'
      return
    }
  }
  busy.value = true
  try {
    const ok = authState.initialized
      ? await login(name, password.value)
      : await setupAccount(name, password.value)
    if (!ok) message.value = authState.error || '登录失败'
  } finally {
    busy.value = false
  }
}
</script>

<style scoped>
/* 这几个颜色原先写的是 --fill-color-* / --stroke-color-*,本仓库的样式表里并没有这些令牌,
   于是全部回落到硬编码的浅色值:深色主题下登录卡片仍是白底而文字跟着主题变白
   (对比度 ≈1.03:1,等于看不见),登录页在两套主题下都得能读,所以换成 theme.css 里
   真实存在的令牌(--app-bg / --card-bg / --card-stroke / SystemFillColorCaution*),
   浅色主题下的观感与原来基本一致。 */
.login-shell {
  height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  background: var(--app-bg, #f3f3f3);
}
.login-card {
  width: 420px;
  padding: 28px 32px 24px;
  border-radius: 10px;
  background: var(--card-bg, rgba(255, 255, 255, 0.70));
  border: 1px solid var(--card-stroke, rgba(0, 0, 0, 0.06));
  box-shadow: 0 8px 28px rgba(128, 128, 128, 0.08);
  max-height: 92vh;
  overflow: auto;
}
.login-card.wide { width: 640px; }
.login-head { display: flex; align-items: center; gap: 14px; }
/* 产品 logo 位图:高度与 24px 的标题同量级(与 App.vue 标题栏里的 .ccgsl-logo 同源同语言,
   只是更大);width:auto 保持原始比例,PNG 自带透明通道,深/浅主题都不用底色。
   这是登录页/初始化向导里**唯一**的 logo 位图(卡片左上角),步骤标题行不再另放一个。 */
.login-logo { height: 46px; width: auto; display: block; flex: none; }
/* 初始化步骤头:步骤标题行。这一行原先在标题前还放了一个 22px 的小 logo,与上面
   .login-head 里的大 logo 是同一份素材、纯重复(用户反馈「第 1/2 步的 logo 和左上角大的
   重复了」),已删除;标题左边界因此回到卡片内容左边界,与其它控件对齐。
   仍保留 flex 行容器:步骤标题保持原来的行高/居中口径,后续要在这一行追加内容也不用重排。
   min-height 是这次删除的配套:原来这行的 22px 是被那个 logo 撑起来的,删掉后行高掉到文字块的
   21px,会让整张卡片矮 1px、下面的输入框跟着上移(实测 0.5~1px)。用户要求「不要动其它布局」,
   所以把行高钉在原来的 22px,让这次改动成为纯删除:除 logo 消失、标题左移 30px(=22px logo +
   8px flex gap)以外,卡片尺寸与其余元素 rect 逐像素不变。 */
.step-head { display: flex; align-items: center; gap: 8px; min-height: 22px; }
.login-form { display: flex; flex-direction: column; gap: 14px; margin-top: 22px; }
.login-actions { display: flex; justify-content: flex-end; margin-top: 4px; }
.login-btn { min-width: 132px; }

/* 会话被拒提示:警示色同样换成主题感知的 caution 令牌(#FFF4CE/#433519 底、
   #9D5D00/#FCE100 前景),深色主题下不再是"深棕字压深棕底"。 */
.notice {
  margin-top: 16px;
  padding: 10px 12px;
  border-radius: 6px;
  border: 1px solid var(--SystemFillColorCautionBrush, rgba(154, 91, 0, 0.45));
  background: var(--SystemFillColorCautionBackgroundBrush, rgba(255, 185, 0, 0.14));
  color: var(--SystemFillColorCautionBrush, #7a4a00);
}

.guide { display: flex; flex-direction: column; gap: 10px; margin-top: 22px; }
.guide-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.guide-actions { display: flex; gap: 10px; flex-wrap: wrap; margin-top: 6px; }
</style>
