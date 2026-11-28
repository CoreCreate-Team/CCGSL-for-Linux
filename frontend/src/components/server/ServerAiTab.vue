<template>
  <div class="sw-body ai-body">
    <div class="ai-panel">
      <WinTextBlock Text="错误分析" FontSize="20" IsSemiBold />
      <WinTextBlock Text="日志分析在「AI 开服」页进行:点击下方按钮,助手会自动读取本服务器的日志,定位报错原因并给出解决方案,无需手动粘贴日志。"
                    FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
      <WinButton v-if="canWrite" Style="AccentButtonStyle" MinWidth="280" :IsEnabled="!(store.aiBusy)"
                 data-ai-analyze-btn="1" @click="onAiAnalyzeClick">让 AI 服务器助手分析本服务器日志</WinButton>
      <!-- 手动入口**只是兜底**:自动跳转是默认路径(点上面的按钮就跟着走),这个按钮只在
           "分析请求根本没送出去"(未配置 AI 的 409 / 服务器不存在的 404)时才出现 ——
           那时用户多半想去 AI 开服页看那边的可行动引导(未配置时那页有「前往设置填 API Key」)。 -->
      <WinButton v-if="showManualOpen" MinWidth="160" data-ai-open-page="1"
                 @click="openAiPageClick">打开 AI 开服页</WinButton>
      <WinTextBlock data-ai-analyze-status="1" :Text="store.status" FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
      <WinProgressRing v-if="store.aiBusy" />
    </div>

    <!-- 《CCGSL AI服务条款》:未接受时不调用 /api/ai/analyze(与改动前一致) -->
    <WinContentDialog
      v-if="canWrite && showAiTerms"
      :IsOpen="showAiTerms"
      Title="CCGSL AI服务条款"
      PrimaryButtonText="接受并继续"
      CloseButtonText="拒绝"
      DefaultButton="Close"
      @PrimaryButtonClick="acceptAiTermsAndAnalyze"
      @CloseButtonClick="rejectAiTerms"
      @Closed="showAiTerms = false">
      <div class="terms-box">
        <WinTextBlock :Text="AI_TERMS_TEXT" FontSize="12" TextWrapping="Wrap" IsTextSelectionEnabled class="terms-text" />
      </div>
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { onActivated, onMounted, ref } from 'vue'
import WinTextBlock from '../../wui/WinTextBlock.vue'
import WinButton from '../../wui/WinButton.vue'
import WinProgressRing from '../../wui/WinProgressRing.vue'
import WinContentDialog from '../../wui/WinContentDialog.vue'
import { apiGet, apiPost } from '../../api'
import { canWrite } from '../../auth'
import { errText } from '../netGuard'
// 跨窗口跳转(写交接键 → 等主窗口接管 → 没接管就兜底自己打开 AI 开服页)。
import { AI_NAV_SELF_HASH, goToAiPage, takeAnalyzeOnTab } from '../../aiAnalyzeNav'
import { realAiNavEnv } from '../../aiAnalyzeNavEnv'
import { settings as launcherSettings, set as setLauncherSetting } from '../../settings'
// 《CCGSL AI服务条款》全文常量(与设置页「AI 服务器助手」共用同一份,保证两处内容一致)。
import { AI_TERMS_TEXT } from '../../strings/aiTerms'
import { useSwStore } from './swStore'

const store = useSwStore()

// ==== 错误分析(ServerAiPage:条款门 + 转到「AI 开服」页)====
const showAiTerms = ref(false)
// 兜底入口的可见性:只有分析请求没能送出去(409/404)时才显示,见模板里的说明。
const showManualOpen = ref(false)
// 条款全文由共享常量提供(与设置页完全一致):用户在本页也能读到完整条款,再决定是否接受。
function aiTermsAccepted(): boolean {
  const g = launcherSettings.root.AiDirect as Record<string, unknown> | undefined
  return g?.officialTermsAccepted === true
}
// 设置尚未加载时按需读取一次(与 AiPage.vue 的 ensureSettings 一致)。
async function ensureAiSettings() {
  if (launcherSettings.loaded) return
  try {
    const root = await apiGet<Record<string, Record<string, unknown>>>('/api/settings')
    launcherSettings.root = root ?? {}
    launcherSettings.loaded = true
  } catch {  }
}
// KeepAlive 首挂会先后触发 mounted 与 activated,登记是"取走即清"的,只会发起一次。
function autoStartIfRequested() {
  if (takeAnalyzeOnTab()) onAiAnalyzeClick()
}
onMounted(autoStartIfRequested)
onActivated(autoStartIfRequested)

function onAiAnalyzeClick() {
  void (async () => {
    store.status = ''
    // 上一次失败留下的兜底按钮先收起来:这次成功就会自动跳走,它不该在旁边碍事。
    showManualOpen.value = false
    await ensureAiSettings()
    if (!aiTermsAccepted()) { showAiTerms.value = true; return }
    await runAiAnalyze()
  })()
}
function acceptAiTermsAndAnalyze() {
  showAiTerms.value = false
  setLauncherSetting('AiDirect', 'officialTermsAccepted', true)
  void runAiAnalyze()
}
function rejectAiTerms() {
  showAiTerms.value = false
  store.status = '未接受《CCGSL AI服务条款》,无法使用官方 AI 服务。'
}
// 发起分析:分析结果不落在本页 —— 它活在后端全局唯一的 AI 会话里,
// 所以跳转不需要携带任何分析上下文,只把服务器名带过去显示一句提示。
async function runAiAnalyze() {
  const target = store.activeName
  try {
    await apiPost('/api/ai/analyze', { server_name: target })
  } catch (e) {
    // 未配置 AI(409)/ 服务器不存在(404):留在本页把原因说清楚,并给出兜底入口。
    store.status = errText(e)
    showManualOpen.value = true
    return
  }
  showManualOpen.value = false
  await navToAiPage(target)
}
function openAiPageClick() {
  void navToAiPage('')
}
async function navToAiPage(server: string) {
  store.status = '已发送,正在 AI 开服页分析…'
  const how = await goToAiPage(server, realAiNavEnv())
  if (how === AI_NAV_SELF_HASH) store.status = '已发送,本标签页已切到 AI 开服页…'
}
</script>

<style scoped>
.sw-body { flex: 1; min-height: 0; overflow: auto; display: flex; gap: 16px; }
.ai-body { justify-content: flex-start; }
.ai-panel { display: flex; flex-direction: column; gap: 12px; max-width: 640px; align-items: flex-start; }
.terms-box { display: flex; flex-direction: column; gap: 8px; max-height: 420px; overflow: auto; min-width: 420px; }
.terms-text { font-size: 12px; white-space: pre-wrap; }
</style>
