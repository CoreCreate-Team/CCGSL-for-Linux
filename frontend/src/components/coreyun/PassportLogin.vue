<template>
  <!-- CCGSL 通行证登录入口(可复用):「AI 开服」页的第一段闸门与「云存档」页的账号区
       用的是**同一个通行证**,所以这里只实现一次。
       后端契约:backend/internal/api/coreyun_routes.go:46-56 / :108-205
         POST /api/coreyun/login/start    → { ok, login_url, port, browser_opened, timeout_sec, paste_enabled, paste_code_ttl_sec }
         GET  /api/coreyun/login/status   → { ok, login:{phase,error,login_url,browser_opened,paste_*}, phase, logged_in }
         POST /api/coreyun/login/complete → { ok, outcome, phase, logged_in, login, error? }  (粘贴回调地址/授权码)
         POST /api/coreyun/login/cancel   → { ok, cancelled } -->
  <div class="passport" :data-passport="phase || 'idle'">
    <div class="pp-texts">
      <WinTextBlock class="pp-title" :Text="Title" FontSize="13" IsSemiBold TextWrapping="Wrap" />
      <WinTextBlock v-if="!canWrite" class="pp-readonly" data-passport-readonly="1"
                    Text="当前账号为只读;登录 CCGSL 通行证需要管理员。"
                    FontSize="12" Opacity="0.85" TextWrapping="Wrap" />
      <WinTextBlock v-if="Detail" class="pp-detail" :Text="Detail" FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
      <WinTextBlock v-if="phaseText" class="pp-phase" :Text="phaseText" FontSize="12"
                    :Foreground="phaseFailed ? 'var(--SystemFillColorCriticalBrush, #C42B1C)' : ''"
                    TextWrapping="Wrap" data-passport-phase="1" />
      <!-- 后端打不开系统浏览器时(browser_opened=false),登录照旧继续等待:
           必须把链接交给用户手工复制,否则他没有别的办法完成登录。 -->
      <div v-if="canWrite && manualUrl" class="pp-url" data-passport-manual-url="1">
        <WinTextBox class="pp-url-box" :Text="loginUrl" IsReadOnly :MinWidth="280" />
        <WinButton Content="复制登录链接" @click="copyUrl" />
      </div>
      <WinTextBlock v-if="copyHint" class="pp-copy" :Text="copyHint" FontSize="11" Opacity="0.75" TextWrapping="Wrap" />

      <!-- 方案 C:浏览器不在这台机器上时,把回调地址(或授权码)粘回来完成登录。
           回调物理上到不了面板(redirect_uri 写死 127.0.0.1),但地址栏里就有 code。 -->
      <div v-if="canWrite && pasteVisible" class="pp-paste" data-passport-paste="1">
        <WinTextBlock class="pp-paste-hint" :Text="PASTE_INSTRUCTION" FontSize="11" Opacity="0.85" TextWrapping="Wrap" />
        <WinTextBox class="pp-paste-box" v-model:Text="pasteText" AcceptsReturn
                    :PlaceholderText="PASTE_PLACEHOLDER" :IsEnabled="!pasteBusy"
                    data-passport-paste-input="1" />
        <div class="pp-paste-actions">
          <WinButton Style="AccentButtonStyle" :Content="PASTE_SUBMIT_LABEL"
                     :IsEnabled="canSubmitPaste" data-passport-paste-submit="1" @click="submitPaste" />
          <div v-if="pasteCountdownVisible" class="pp-paste-count" data-passport-paste-countdown="1">
            <WinTextBlock :Text="PASTE_DEADLINE_LABEL" FontSize="11" Opacity="0.75" />
            <WinTextBlock :Text="String(pasteRemainingSec)" FontSize="11" Opacity="0.75" />
            <WinTextBlock :Text="PASTE_DEADLINE_UNIT" FontSize="11" Opacity="0.75" />
          </div>
        </div>
        <!-- 授权码有效期那句:秒数来自后端(paste_code_ttl_sec),数字单独一个节点,
             这样两段文字都能整串进 zh→en 词典。 -->
        <div class="pp-paste-ttl">
          <WinTextBlock :Text="PASTE_TTL_PREFIX" FontSize="11" Opacity="0.85" />
          <WinTextBlock :Text="String(pasteCodeTtlDisplay)" FontSize="11" Opacity="0.85" />
          <WinTextBlock :Text="PASTE_TTL_SUFFIX" FontSize="11" Opacity="0.85" />
        </div>
        <WinTextBlock class="pp-paste-note" :Text="PASTE_COPY_HINT" FontSize="11" Opacity="0.7" TextWrapping="Wrap" />
        <WinTextBlock v-if="pasteFailure" class="pp-paste-error" :Text="pasteFailure" FontSize="11"
                      Foreground="var(--SystemFillColorCriticalBrush, #C42B1C)" TextWrapping="Wrap"
                      data-passport-paste-error="1" />
      </div>
      <WinTextBlock v-if="pasteExpiredHint" class="pp-paste-expired" :Text="PASTE_EXPIRED_HINT"
                    FontSize="11" Opacity="0.8" TextWrapping="Wrap" data-passport-paste-expired="1" />
    </div>
    <div v-if="canWrite" class="pp-actions">
      <WinButton v-if="!loggedIn" Style="AccentButtonStyle" Content="登录 / 注册"
                 :IsEnabled="!(busy)" data-passport-start="1" @click="start" />
      <WinButton v-else Content="重新登录" :IsEnabled="!(busy)" data-passport-restart="1" @click="start" />
      <WinButton v-if="loginLive" Content="取消登录" data-passport-cancel="1" @click="cancel" />
    </div>
  </div>
</template>

<script setup lang="ts">
// 登录流程(与 coreyun/service.go 的 Phase* 一致):
//   start → 后端起回环监听 + 尝试打开浏览器,立刻返回(不阻塞);
//   本组件按 POLL_MS.passportLogin 轮询 status,直到 success / failed / cancelled / timeout / paste_expired;
//   回环等待**超时**不再等于结束:后端把会话转成 paste_available(verifier 还留在内存里),
//   用户在下面的输入框里粘回浏览器地址栏那条地址即可完成登录;
//   成功后**不在这里读秘密** —— 只通知父组件去重读它自己的非秘密状态。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import WinTextBlock from '../../wui/WinTextBlock.vue'
import WinTextBox from '../../wui/WinTextBox.vue'
import WinButton from '../../wui/WinButton.vue'
import { apiGet, apiPost } from '../../api'
import { canWrite } from '../../auth'
import { errText } from '../netGuard'
import { POLL_MS } from '../../pollIntervals'
import { copyTextToClipboard } from '../../copyText'
import {
  isLiveLoginPhase, isPastePhase, isSettledPhase, loginPhaseText, needsManualUrl,
  PASTE_COPY_HINT, PASTE_DEADLINE_LABEL, PASTE_DEADLINE_UNIT, PASTE_EXPIRED_HINT,
  PASTE_EXPIRED_PHASE, PASTE_INSTRUCTION, PASTE_PLACEHOLDER, PASTE_SUBMIT_LABEL,
  PASTE_TTL_PREFIX, PASTE_TTL_SUFFIX, pasteCodeTTLSeconds, pasteDeadlineSeconds,
  pasteFailureText, pasteInputVisible, pasteSubmitEnabled,
} from './passportLogin'

const props = withDefaults(defineProps<{
  Title?: string
  Detail?: string
  LoggedIn?: boolean
}>(), {
  Title: '登录 / 注册 CCGSL 通行证',
  Detail: '一次登录,AI 开服与云存档共用同一个账号。',
  LoggedIn: false,
})

const emit = defineEmits<{ (e: 'changed'): void }>()

interface LoginView {
  phase?: string
  error?: string
  login_url?: string
  browser_opened?: boolean
  paste_enabled?: boolean
  paste_code_ttl_sec?: number
  deadline_remaining_sec?: number
}
interface StatusResp { login?: LoginView; phase?: string; logged_in?: boolean }

const phase = ref('idle')
const loginError = ref('')
const loginUrl = ref('')
const browserOpened = ref(false)
const busy = ref(false)
const copyHint = ref('')
// 粘贴路径的状态(方案 C)。
const pasteEnabled = ref(false)
const pasteCodeTtlSec = ref(60)
const pasteRemainingSec = ref(0)
const pasteText = ref('')
const pasteBusy = ref(false)
const pasteRequestError = ref('')
let timer: number | undefined

const loginLive = computed(() => isLiveLoginPhase(phase.value))
const phaseFailed = computed(() => phase.value === 'failed' || phase.value === 'timeout' || phase.value === PASTE_EXPIRED_PHASE)
const phaseText = computed(() => loginPhaseText(phase.value, loginError.value))
const manualUrl = computed(() => needsManualUrl(browserOpened.value, loginUrl.value))

const pasteVisible = computed(() => pasteInputVisible(phase.value, pasteEnabled.value))
const pasteCodeTtlDisplay = computed(() => pasteCodeTTLSeconds(pasteCodeTtlSec.value))
const pasteCountdownVisible = computed(() => isPastePhase(phase.value) && pasteDeadlineSeconds(pasteRemainingSec.value) > 0)
const pasteFailure = computed(() => pasteFailureText(pasteRequestError.value, loginError.value))
const pasteExpiredHint = computed(() => phase.value === PASTE_EXPIRED_PHASE)
const canSubmitPaste = computed(() => pasteSubmitEnabled(pasteText.value, pasteBusy.value))

function stopPoll() {
  if (timer !== undefined) {
    window.clearInterval(timer)
    timer = undefined
  }
}

function applyLogin(v: LoginView | undefined) {
  if (!v) return
  phase.value = v.phase ?? 'idle'
  loginError.value = v.error ?? ''
  if (v.login_url) loginUrl.value = v.login_url
  if (typeof v.browser_opened === 'boolean') browserOpened.value = v.browser_opened
  if (typeof v.paste_enabled === 'boolean') pasteEnabled.value = v.paste_enabled
  if (typeof v.paste_code_ttl_sec === 'number') pasteCodeTtlSec.value = v.paste_code_ttl_sec
  if (typeof v.deadline_remaining_sec === 'number') pasteRemainingSec.value = v.deadline_remaining_sec
}

// 轮询在一次登录进行中才有意义:结束后立刻停(绝不留下常驻轮询)。
function startPoll() {
  if (timer !== undefined) return
  timer = window.setInterval(() => {
    void poll()
  }, POLL_MS.passportLogin)
}

async function poll() {
  try {
    const r = await apiGet<StatusResp>('/api/coreyun/login/status')
    applyLogin(r.login)
    if (r.login?.phase === undefined) phase.value = r.phase ?? phase.value
    if (isSettledPhase(phase.value)) {
      stopPoll()
      if (phase.value === 'success') emit('changed')
    }
  } catch (e) {
    // 读状态失败不改判定(后端不可达时也不该谎报"登录失败"),只把原因显示出来。
    loginError.value = errText(e)
  }
}

async function start() {
  if (busy.value) return
  busy.value = true
  copyHint.value = ''
  loginError.value = ''
  pasteRequestError.value = ''
  pasteText.value = ''
  try {
    const r = await apiPost<{ login_url?: string; browser_opened?: boolean; paste_enabled?: boolean; paste_code_ttl_sec?: number }>(
      '/api/coreyun/login/start', {})
    loginUrl.value = r.login_url ?? ''
    browserOpened.value = r.browser_opened === true
    if (typeof r.paste_enabled === 'boolean') pasteEnabled.value = r.paste_enabled
    if (typeof r.paste_code_ttl_sec === 'number') pasteCodeTtlSec.value = r.paste_code_ttl_sec
    phase.value = 'waiting'
    startPoll()
  } catch (e) {
    // 409 = 已经有一次登录在跑:先同步一次真实状态,不要显示成"启动失败"。
    loginError.value = errText(e)
    await poll()
    if (loginLive.value) startPoll()
  } finally {
    busy.value = false
  }
}

async function cancel() {
  try {
    await apiPost('/api/coreyun/login/cancel', {})
  } catch (e) {
    loginError.value = errText(e)
  }
  // 取消就停轮询 ⇒ 不会再有下一次 status 把 paste_enabled 说成 false:必须在这里自己清,
  // 否则上一轮记着的 true 会让"粘贴回调地址"那块留在界面上。
  pasteEnabled.value = false
  stopPoll()
  phase.value = 'cancelled'
}

/**
 * submitPaste:把用户粘回来的内容交给后端完成登录。
 *
 * 契约:后端**不会**在失败时把会话丢掉(除非窗口到点),所以失败之后要按 status 的真实
 * 阶段收敛 —— 还能粘就继续轮询(输入框里留着内容,方便改一处再提交)、已收尾就停。
 * 成功时立刻清空输入框:那是一次性授权码,没有理由继续留在界面上。
 */
async function submitPaste() {
  if (!canSubmitPaste.value) return
  const text = pasteText.value.trim()
  pasteBusy.value = true
  pasteRequestError.value = ''
  try {
    const r = await apiPost<StatusResp>('/api/coreyun/login/complete', { url: text })
    applyLogin(r.login)
    if (r.phase) phase.value = r.phase
    if (r.logged_in === true || phase.value === 'success') {
      pasteText.value = ''
      stopPoll()
      phase.value = 'success'
      emit('changed')
      return
    }
    await poll()
    if (loginLive.value) startPoll()
  } catch (e) {
    // 失败原因原样显示后端那句话(缺 code / state 不匹配 / 授权码失效 / 网络失败 …)。
    pasteRequestError.value = errText(e)
    await poll()
    if (loginLive.value) startPoll()
  } finally {
    pasteBusy.value = false
  }
}

async function copyUrl() {
  const r = await copyTextToClipboard(loginUrl.value, { label: '登录链接' })
  copyHint.value = r.message
}

// 已登录(例如用户在本页刷新)时清掉上一轮的提示,不让过期的"正在等待登录…"留着。
watch(() => props.LoggedIn, (ok) => {
  if (ok) {
    stopPoll()
    if (loginLive.value) phase.value = 'idle'
    loginError.value = ''
    pasteRequestError.value = ''
    pasteText.value = ''
  }
})

onMounted(() => {
  if (!canWrite.value) return
  void (async () => {
    await poll()
    // 刷新/切页时如果后端仍有一次登录在跑(等浏览器回调 **或** 等粘贴),继续轮询;
    // 粘贴窗口里也要把链接与倒计时给出来。
    if (loginLive.value) startPoll()
  })()
})

onBeforeUnmount(stopPoll)
</script>

<style scoped>
/* 卡片底色/描边一律走主题令牌(--fill-color-card-background-default /
   --stroke-color-card-default),不写死白色 —— 深色主题下必须一起跟随。 */
.passport {
  display: flex; align-items: flex-start; gap: 12px; flex-wrap: wrap;
  padding: 12px 14px; border-radius: 8px; box-sizing: border-box;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.pp-texts { flex: 1 1 320px; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.pp-title { color: var(--text-primary, rgba(0, 0, 0, 0.89)); }
.pp-detail, .pp-phase, .pp-copy { white-space: pre-wrap; word-break: break-word; }
.pp-url { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-top: 2px; }
.pp-url-box { flex: 1 1 240px; min-width: 0; }
.pp-actions { flex: 0 0 auto; display: flex; gap: 8px; align-items: center; }
/* 粘贴块:整块左侧一条细线,让人一眼看出"这是另一条路",而不是当前步骤的必填项。 */
.pp-paste {
  display: flex; flex-direction: column; gap: 6px; margin-top: 6px;
  padding: 8px 10px; border-radius: 6px;
  border-left: 3px solid var(--accent-fill-color-default, #19e8a2);
  background: var(--fill-color-card-background-secondary, rgba(0, 0, 0, 0.02));
}
.pp-paste-hint, .pp-paste-note, .pp-paste-error, .pp-paste-expired { white-space: pre-wrap; word-break: break-word; }
.pp-paste-box { min-height: 54px; }
.pp-paste-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.pp-paste-ttl, .pp-paste-count { display: flex; align-items: center; gap: 2px; flex-wrap: wrap; }
</style>
