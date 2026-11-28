<template>
  <!-- 布局对齐 Windows AiServerPage.xaml:Padding 16,标题 / 聊天区(*) / 卡片 / 输入行。
       头部右侧的「清空对话」按钮取自 macOS 参考实现(App/main.swift AiChatPage)。 -->
  <div class="page ai-page">
    <div class="head">
      <div class="head-texts">
        <WinTextBlock Text="AI 开服" FontSize="20" IsSemiBold />
        <WinTextBlock :Text="strings.subtitle" Opacity="0.7" TextWrapping="Wrap" FontSize="12" />
      </div>
      <div class="head-actions">
        <WinButton
          v-if="canWrite"
          Content="清空对话"
          :IsEnabled="!busyLike && messages.length > 0"
          :Title="strings.clearChatTip"
          @click="clear" />
      </div>
    </div>

    <!-- 服务器详情窗口「错误分析」交接来的一句提示:只说明"在分析哪台服务器",不是必需的上文。
         分析请求在跳转**之前**就发出去了,结果活在后端全局唯一的 AI 会话里,本页订阅事件流
         (外加 onMounted 的 GET /api/ai/run)就能看到全部步骤与输出。
         只在"确实还在跑"时显示(见 analyzeNoteText),跑完自动收起,不留一句过期的话。 -->
    <div v-if="analyzeNoteText" class="analyze-note" data-ai-analyze-note="1">{{ analyzeNoteText }}</div>

    <!-- 官方通道的三段闸门(凭据 → 额度 → 条款),顺序与后端 ai.Ready() 完全一致
         (backend/internal/ai/provider.go:210-277):
           ① 凭据:`upgrade`(两份凭据都没有 ⇒ 登录入口;登录是**升级**,不是门槛)/
              `credential`(账号凭据没取到 ⇒ 「重试获取凭据」,不是再登录一次);
           ② 额度/池子:**后端 `blocks_new_chat` 说拦才拦** —— 账号额度用尽 ⇒ `quota`,
              当日公共额度用尽 ⇒ `anon`(公共池那句文案,绝不用账号那句);
           ③ 条款。
         这里只显示**当前那一个**闸门:同时摆三个引导 = 用户不知道先点哪个。
         注意:`login_need='anonymous'`(公共池在用)是**工作状态**,它不出现在任何闸门里,
         只在下面给一条**非阻断**的升级条。 -->
    <PassportLogin
      v-if="gateView === 'login'"
      class="gate-block"
      :Title="gateTitle"
      :Detail="gateDetail"
      :LoggedIn="!!effective?.passport_logged_in"
      @changed="onPassportChanged" />

    <div v-else-if="gateView === 'card'" class="gate-card" :class="`is-${gate}`" :data-ai-gate="gate">
      <svg class="spark18" width="18" height="18" viewBox="0 0 1024 1024" aria-hidden="true">
        <path :d="SPARK_PATH" stroke="none" />
      </svg>
      <div class="gate-texts">
        <WinTextBlock class="gate-title" :Text="gateTitle" FontSize="13" IsSemiBold TextWrapping="Wrap" />
        <WinTextBlock class="gate-detail" :Text="gateDetail" FontSize="12" Opacity="0.85" TextWrapping="Wrap" />
      </div>
      <!-- 普通用户看不到任何闸门动作:它们全部会写(重取凭据 / 刷新额度 / 登录 / 接受条款)。
           闸门本身仍要显示 —— 它解释了为什么发送入口不在。 -->
      <div v-if="canWrite" class="gate-actions">
        <WinButton v-if="gate === 'credential'" Style="AccentButtonStyle" data-ai-credential-retry="1"
                   :IsEnabled="!(credentialRetrying)" :Content="credentialRetrying ? '正在获取凭据…' : '重试获取凭据'"
                   @click="retryCredential" />
        <!-- 「官方服务暂时不可用」(degraded)也给这个按钮:它重取远端状态(含 AI 凭据),
             池子恢复后闸门就地消失。**不**给「前往设置配置自有服务」——用户的试用额度还在,
             把他赶去自配自己的 API 是错误归因(见 aiGate.ts 的 degraded 分支)。 -->
        <WinButton v-if="gate === 'quota' || gate === 'degraded'" Style="AccentButtonStyle" data-ai-quota-refresh="1"
                   :IsEnabled="!(refreshingQuota)" :Content="refreshingQuota ? '正在刷新…' : '刷新额度'"
                   @click="refreshQuota" />
        <!-- 公共额度用完:能立刻解决的只有登录(升级到自己的额度);「前往设置配自有服务」
             对没有账号的人既不是事实也不是他该做的事(见 aiGate.ts 的 anon 分支)。 -->
        <WinButton v-if="gate === 'anon'" Style="AccentButtonStyle" data-ai-upgrade-open="1"
                   :Content="UPGRADE_BUTTON" @click="showUpgradeLogin = !showUpgradeLogin" />
        <WinButton v-if="gate === 'terms'" Style="AccentButtonStyle" Content="接受并继续" data-ai-terms-accept="1"
                   @click="acceptTermsAndContinue" />
        <WinButton v-if="gate === 'terms'" Content="查看条款" data-ai-terms-view="1" @click="openTermsDialog" />
        <WinButton v-if="gate === 'quota'" Content="前往设置配置自有服务" @click="goSettings" />
        <WinButton v-if="gate === 'obsolete' || gate === 'blocked'" Style="AccentButtonStyle"
                   Content="前往设置" @click="goSettings" />
        <WinButton Content="重试检测" :IsEnabled="!(busy)" @click="refreshAll" />
      </div>
    </div>

    <!-- 登录**升级**入口(非阻断):只有当生效凭据是免登录公共池时才有这一条。
         它不是闸门 —— 用户现在就能聊;点开是**同一套**通行证登录组件(粘贴回调地址那条路
         一行没改)。 -->
    <div v-if="canWrite && upgradeVisible" class="upgrade-bar" data-ai-upgrade="1">
      <WinTextBlock class="upgrade-text" :Text="UPGRADE_HINT" FontSize="12" TextWrapping="Wrap" />
      <WinButton v-if="canWrite" Style="AccentButtonStyle" data-ai-upgrade-open="1"
                 :Content="UPGRADE_BUTTON" @click="showUpgradeLogin = !showUpgradeLogin" />
    </div>
    <PassportLogin
      v-if="canWrite && upgradeLoginOpen"
      class="gate-block"
      data-ai-upgrade-login="1"
      :Title="UPGRADE_LOGIN_TITLE"
      :Detail="UPGRADE_HINT"
      :LoggedIn="!!effective?.passport_logged_in"
      @changed="onPassportChanged" />

    <!-- 匿名通道的**非阻断**状态条(机器码驱动):免登录入口没开 / 服务暂时不可用 / 取凭据太频繁。
         三档的标题、后端原话与可做的动作都不一样 —— "没开"重试再多次也没用,所以它给登录入口;
         另外两档给「重试获取凭据」。pool="low" **没有**这一条(契约:low 对匿名调用方静默)。 -->
    <div v-if="anonNotice" class="anon-notice" :data-ai-anon-state="anonNotice.state">
      <WinTextBlock class="anon-notice-title" :Text="anonNotice.title" FontSize="12" IsSemiBold TextWrapping="Wrap" />
      <WinTextBlock class="anon-notice-text" :Text="anonNotice.text" FontSize="12" Opacity="0.85" TextWrapping="Wrap" />
      <div class="anon-notice-actions">
        <WinButton v-if="canWrite && anonNotice.action === 'retry'" data-ai-anon-retry="1" :IsEnabled="!(credentialRetrying)"
                   :Content="credentialRetrying ? '正在获取凭据…' : '重试获取凭据'" @click="retryCredential" />
        <!-- 闸门本身已经在摆登录组件时不再给第二个入口(同一个动作不要出现两次)。 -->
        <WinButton v-if="canWrite && anonNotice.action === 'login' && gateView !== 'login'" Style="AccentButtonStyle"
                   data-ai-upgrade-open="1" :Content="UPGRADE_BUTTON" @click="showUpgradeLogin = true" />
      </div>
    </div>

    <!-- 进页面那次 ensure 失败的原因:它**不拦**任何东西,只在页面其它地方都没说话时摆出来
         (闸门卡 / 状态条已经在说同一件事时不叠第二条)。 -->
    <div v-if="ensureNote" class="ensure-note" data-ai-ensure-note="1">
      <WinTextBlock :Text="ensureNote" FontSize="11" Opacity="0.75" TextWrapping="Wrap" />
    </div>

    <!-- 官方 AI 服务的**非阻断**预警(服务端 pool="low":运营方池子余额偏低)。
         与上面的闸门卡根本不同:这里**不禁用发送** —— 请求仍然会成功,这条只是"下一次可能
         就没了"的提前告知。文案逐字用后端下发的 notice_text(服务端产品定稿),缺席才用本地
         兜底那句(pool="ok"/"dry"/"unknown" 一律不显示;unknown 是服务端探针坏了,当停机
         提示就是误导 —— 判据全在 aiGate.ts 的 aiPoolWarning;匿名模式下一律静默)。 -->
    <div v-if="poolWarning" class="pool-warning" :data-ai-pool="effective?.pool ?? ''">
      <svg class="warn18" width="18" height="18" viewBox="0 0 1024 1024" aria-hidden="true">
        <path :d="SPARK_PATH" stroke="none" />
      </svg>
      <WinTextBlock class="pool-warning-text" :Text="poolWarning" FontSize="12" TextWrapping="Wrap" />
    </div>

    <!-- 额度条:画的是**剩余**额度(percent_remaining),不是"已用";用尽时换成告警配色,
         与"还有一点额度"在视觉上必须能一眼分开。
         自有服务商(official=false)不显示这条 —— 官方额度与它无关。
         **公共池模式另有一套**:标签是"多人共享 / 最多 2 人同时排队"那句,条的满/空只由后端
         字段派生(shows_exhausted + anon_state),**绝不**用 percent_remaining 推百分比
         (池子余额不是这个用户的额度,而且缺信息时它会算成 0%)。判据全在 aiQuotaBar。 -->
    <div v-if="bar.kind !== 'none'" class="quota-bar"
         :data-ai-quota="bar.kind === 'pool' ? (bar.exhausted ? 'pool-exhausted' : 'pool') : (bar.exhausted ? 'exhausted' : 'ok')"
         :class="{ 'is-exhausted': bar.exhausted, 'is-pool': bar.kind === 'pool' }">
      <div class="quota-head">
        <WinTextBlock class="quota-label" :Text="bar.label" FontSize="12" IsSemiBold />
        <!-- 明细拆成两段:英文界面里中文靠"整串匹配"翻译,拼在一起的动态串翻译不了,
             拆开后各自的**前缀键**('剩余 ¥' / '共 ¥')都能命中。
             公共池模式不给金额明细(额度和别人共用,画"剩余 ¥8.2"是假的归属)。 -->
        <span v-if="bar.detailLeft" class="quota-detail">
          <WinTextBlock :Text="bar.detailLeft" FontSize="11" Opacity="0.75" />
          <WinTextBlock :Text="bar.detailRight" FontSize="11" Opacity="0.75" />
        </span>
      </div>
      <div class="quota-progress">
        <WinProgressBar :Value="bar.percent" :Maximum="100" :ShowError="bar.exhausted" />
      </div>
      <WinTextBlock v-if="!quotaShown" class="quota-hint"
                    Text="官方 AI 服务凭据就绪后会显示剩余额度。" FontSize="11" Opacity="0.7" />
    </div>

    <ReadOnlyNotice Text="当前账号为只读;向 AI 发送消息与执行 AI 提出的写操作都需要管理员。" />

    <div class="ai-mid" data-ai-mid="1">

    <div class="chat-panel">
      <div class="chat-list" ref="listEl" data-ai-list="1">
        <AiSuggestionCard v-if="canWrite && !messages.length" @pick="pickSuggestion" />

        <template v-for="(m, i) in messages" :key="`${i}-${m.role}`">
          <AiMessageBubble
            :role="m.role === 'user' ? 'user' : 'assistant'"
            :content="m.content"
            :reasoning="m.reasoning"
            :is-error="isErrorMsg(m.content)"
            :reasoning-open="!!openThink[i]"
            :data-ai-msg="`${m.role}-${i}`"
            @toggle-reasoning="toggleThink(i)" />
        </template>

        <!-- 工具调用(进行中):桌面端这一个状态只出现在输入区右侧,
             这里同时映进对话流(样式与流式气泡一致),让「AI 在干什么」出现在视线里。 -->
        <AiToolRow v-if="busy && toolStatus" :text="strings.toolCalling(toolStatus)" />

        <AiMessageBubble
          v-if="streaming || streamThink"
          role="assistant"
          :content="streaming"
          :reasoning="streamThink"
          :streaming="true"
          :reasoning-open="streamThinkOpen"
          data-ai-msg="assistant-streaming"
          @toggle-reasoning="streamThinkOpen = !streamThinkOpen" />
      </div>

      <button
        v-if="showJump"
        class="jump-bottom"
        type="button"
        title="回到最新"
        @click="scrollBottom(true)">
        <span class="glyph" aria-hidden="true">&#xE74B;</span>
        <span>回到最新</span>
      </button>
    </div>

    <!-- AI 开服方案卡 / 操作卡:共用同一张卡,操作卡优先(与 Windows renderAllInner 一致)。
         两类操作卡的语义不同(见后端 OpCard.Kind):
           task    批准后依次执行这张卡列出的操作;
           confirm 单次确认:卡里有高风险写操作,只授权这张卡里列出的这几步。 -->
    <div v-if="showOp || showPlan" class="plan-card" :data-ai-card="showOp ? (op?.kind ?? 'op') : 'plan'">
      <div class="plan-main">
        <WinTextBlock class="plan-title"
                      :Text="showOp ? (op?.title ?? 'AI 操作') : 'AI 开服方案'" FontSize="15" IsSemiBold />
        <WinTextBlock :Text="showOp ? (op?.summary ?? '') : (plan?.summary ?? '')" FontSize="13" Opacity="0.85" TextWrapping="Wrap" />
        <WinTextBlock v-if="showOp"
                      :Text="cardHint" FontSize="12" Opacity="0.7" TextWrapping="Wrap"
                      :data-ai-card-hint="op?.kind ?? ''" />
      </div>
      <div v-if="canWrite" class="plan-actions">
        <WinButton Style="AccentButtonStyle" :IsEnabled="!(busy)"
                   :Content="acceptLabel"
                   :data-ai-accept="showOp ? (op?.kind ?? 'op') : 'plan'"
                   @click="showOp ? answer(true) : answerPlan(true)" />
        <WinButton :IsEnabled="!(busy)"
                   :Content="showOp ? '取消' : '放弃'"
                   :data-ai-reject="showOp ? 'op' : 'plan'"
                   @click="showOp ? answer(false) : answerPlan(false)" />
      </div>
    </div>

    <AiStepList v-if="steps.length"
                :steps="steps"
                :running="busyLike"
                :title="runTitle"
                :step-total="stepTotal" />

    </div>

    <!-- 授权条:授权来自已批准的卡片。旧文案"本任务自动执行"
         是移植期扩大授权的遗留说法;这里只陈述授权覆盖了什么、什么时候失效。 -->
    <div v-if="grantInfo" class="grant-bar" data-ai-grant="1">
      <span class="grant-dot" aria-hidden="true">●</span>
      <span class="grant-text">
        <span>{{ strings.grantTitle }}</span>
        <span>{{ grantInfo.actions.join('、') }}</span>
        <span>{{ strings.grantNote }}</span>
      </span>
    </div>

    <!-- 失败处理条:只有"确实还有失败步骤"时才出现,三个按钮都是真动作。
         重试/继续由后端在同一授权范围内续跑;放弃只是收起这条提示。 -->
    <div v-if="canWrite && failedSteps.length && !busyLike" class="fail-bar" data-ai-failbar="1">
      <span class="fail-text">有 {{ failedSteps.length }} 步失败:{{ failedSteps.map((f) => f.title).join('、') }}</span>
      <WinButton Style="AccentButtonStyle" Content="重试失败的步骤" data-ai-retry="1" @click="resume('retry')" />
      <WinButton Content="继续剩余" data-ai-continue="1" @click="resume('continue')" />
      <WinButton Content="放弃" data-ai-dismiss="1" @click="dismissFailed" />
    </div>

    <!-- 输入行:多行输入框(左) + 忙碌指示(中) + 发送/清空(右)。
         Enter 发送、Shift+Enter 换行;发送中发送按钮禁用(后端没有取消本轮的回调,
         因此不做假停止按钮 —— 见报告「未做」一节)。 -->
    <div v-if="canWrite" class="input-row">
      <WinTextBox v-model:Text="input" class="input-box"
                  :PlaceholderText="strings.inputPlaceholder"
                  :AcceptsReturn="true"
                  TextWrapping="Wrap"
                  :IsSpellCheckEnabled="false"
                  @keydown="onInputKeydown" />
      <div v-if="busyLike || busyText" class="busy-box">
        <WinProgressRing :IsActive="busyLike" :Width="16" :Height="16" />
        <div class="busy-texts">
          <WinTextBlock :Text="busyText || strings.thinking" FontSize="13" Opacity="0.8" />
          <WinTextBlock v-if="toolStatus" class="tool-text" FontSize="11" Opacity="0.65" TextWrapping="Wrap">
            <span>{{ strings.toolCalling(toolStatus) }}</span>
          </WinTextBlock>
        </div>
      </div>
      <div class="send-box">
        <WinButton Style="AccentButtonStyle" :Content="busyLike ? strings.sending : '发送'" :IsEnabled="!(busyLike)" @click="send" />
        <!-- 停止执行:只在真的有一轮在执行时出现(后端 busy),点击会取消模型请求与
             后续步骤;已经完成的步骤保留、未开始的步骤不再执行。不做死按钮:
             后端不存在可停的轮次时本按钮根本不渲染。 -->
        <WinButton v-if="busy" Content="停止执行" data-ai-stop="1" @click="stopRun" />
        <WinButton Content="清空" :IsEnabled="!(busyLike)" @click="clearInput" />
      </div>
    </div>

    <WinContentDialog
      :IsOpen="doneOpen"
      Title="开服完成"
      PrimaryButtonText="前往管理"
      CloseButtonText="稍后"
      DefaultButton="Primary"
      @PrimaryButtonClick="goManager"
      @CloseButtonClick="doneOpen = false"
      @Closed="doneOpen = false">
      <WinTextBlock Text="AI 开服任务已执行完成,可以在管理页启动服务器。" FontSize="13" TextWrapping="Wrap" />
    </WinContentDialog>

    <WinContentDialog
      :IsOpen="failOpen"
      :Title="failTitle"
      PrimaryButtonText="前往设置"
      CloseButtonText="知道了"
      DefaultButton="Primary"
      @PrimaryButtonClick="goSettings"
      @CloseButtonClick="failOpen = false"
      @Closed="failOpen = false">
      <WinTextBlock :Text="failText" FontSize="13" TextWrapping="Wrap" />
      <!-- 建议块**单独一个文字节点**(出处 components/ai/aiFailureHints.ts):
           与动态的错误正文分开后,整块才能作为一句话被词典翻译到
           (拼在同一个节点里时,它的前一半永远是运行时才有的错误原话,谁也翻不了它)。
           它**不按模式分档** —— 弹窗是拿不到可靠归因时的兜底,措辞必须对账号与
           免登录公共池同时成立(见该文件开头的注释)。 -->
      <WinTextBlock v-if="failHints" :Text="failHints" FontSize="13" TextWrapping="Wrap" />
    </WinContentDialog>

    <!-- 条款闸门:「接受并继续」是**本页原地接受**(POST /api/ai/terms)后继续这次对话,
         不再把用户丢到设置页 —— 他要发的是这句话,不是去改配置。
         正文用与服务端同一份《CCGSL AI服务条款》全文(settings 页也是这一份)。 -->
    <WinContentDialog
      v-if="canWrite"
      :IsOpen="termsOpen"
      Title="需要先接受《CCGSL AI服务条款》"
      PrimaryButtonText="接受并继续"
      CloseButtonText="稍后"
      DefaultButton="Primary"
      @PrimaryButtonClick="acceptTermsAndContinue"
      @CloseButtonClick="termsOpen = false"
      @Closed="termsOpen = false">
      <div class="ccgsl-terms-box">
        <WinTextBlock :Text="termsText" FontSize="12" TextWrapping="Wrap" IsTextSelectionEnabled class="terms-text" />
      </div>
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinButton from '../wui/WinButton.vue'
import WinProgressRing from '../wui/WinProgressRing.vue'
import WinProgressBar from '../wui/WinProgressBar.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import AiMessageBubble from '../components/ai/AiMessageBubble.vue'
import ReadOnlyNotice from '../components/ReadOnlyNotice.vue'
import AiSuggestionCard from '../components/ai/AiSuggestionCard.vue'
import AiToolRow from '../components/ai/AiToolRow.vue'
import AiStepList, { type StepRow } from '../components/ai/AiStepList.vue'
import { useAiStrings } from '../components/ai/aiStrings'
// 官方通道闸门的读模型 + 通行证登录入口(与「云存档」页共用同一个账号与同一份文案)。
import {
  aiAnonNotice, aiGateDetail, aiGateOf, aiGatePresentation, aiGateTitle, aiPoolWarning,
  aiQuotaBar, aiSendBlocked, aiUpgradeVisible, withAnonFields,
  quotaVisible,
  // 升级那三句(模板里用短名;文案**只有一份定义**,在 aiGate.ts 里与后端逐字节同串)。
  AI_ANON_UPGRADE_BUTTON as UPGRADE_BUTTON,
  AI_ANON_UPGRADE_HINT as UPGRADE_HINT,
  AI_ANON_UPGRADE_LOGIN_TITLE as UPGRADE_LOGIN_TITLE,
  type AiGate, type AiGateView, type AiProviderStatus, type AiStatusAI,
} from '../components/ai/aiGate'
// 失败弹窗那份「按原因处理」的通用建议(单一出处;**不**按模式分档的原因见该文件注释)。
import { aiFailureHintBlock } from '../components/ai/aiFailureHints'
import PassportLogin from '../components/coreyun/PassportLogin.vue'
import { AI_TERMS_TEXT } from '../strings/aiTerms'
import { apiGet, apiPost } from '../api'
import { canWrite } from '../auth'
import { withDeadline, errText } from '../components/netGuard'
import { failedStepsFromRun } from '../components/ai/failedSteps'
import type { FailedStep } from '../components/ai/failedSteps'
import { sharedEvents } from '../sharedEvents'
import { onAiPending, onNav, requestNav } from '../windowEvents'
import { pendingAiInput, pendingAiAnalyze } from '../aiPending'
import { aiAnalyzeNote } from '../aiAnalyzeNav'
import { takePendingAiAnalyze } from '../pageKeys'
import { getStr, settings } from '../settings'

interface Msg { role: string; content: string; reasoning?: string; time: number }
interface OpCard {
  id: string; title: string; summary: string
  kind?: string
  scope?: string[]
  tools: { name: string; args: Record<string, unknown> }[]
}
interface PlanAddon { name: string; category: string }
interface Plan {
  id: string; summary: string; server_name: string; loader: string
  mc_version: string; memory_mb: number; addons: PlanAddon[]; steps: string[]
}

const strings = useAiStrings()

// 火花图标原路径(Windows CardUtilsIcons.h kAiThinkingData,1024 视图盒)。
const SPARK_PATH =
  'M480 179.2 C492.8 185.6 505.6 192 512 211.2 L518.4 256 C531.2 320 563.2 377.6 608 422.4 ' +
  'C652.8 467.2 710.4 499.2 774.4 512 L819.2 524.8 C825.6 524.8 832 531.2 838.4 537.6 ' +
  'C844.8 544 844.8 550.4 844.8 563.2 C844.8 569.6 844.8 582.4 838.4 588.8 C832 595.2 ' +
  '825.6 601.6 819.2 601.6 L774.4 614.4 C710.4 627.2 652.8 659.2 608 704 C563.2 748.8 ' +
  '531.2 806.4 518.4 870.4 L512 915.2 C512 921.6 505.6 928 499.2 934.4 C492.8 940.8 ' +
  '486.4 940.8 473.6 940.8 C467.2 940.8 454.4 940.8 448 934.4 C441.6 928 435.2 921.6 ' +
  '435.2 915.2 L422.4 870.4 C409.6 806.4 377.6 748.8 332.8 704 C287.35 658.4 229.49 627.22 ' +
  '166.4 614.4 L115.2 601.6 C108.8 601.6 102.4 595.2 96 588.8 C89.6 582.4 89.6 569.6 ' +
  '89.6 563.2 C89.6 556.8 89.6 544 96 537.6 C102.4 531.2 108.8 524.8 115.2 524.8 ' +
  'L166.4 512 C230.4 499.2 288 467.2 332.8 422.4 C377.6 377.6 409.6 320 422.4 256 ' +
  'L435.2 211.2 C435.2 198.4 441.6 192 454.4 185.6 C460.8 179.2 473.6 179.2 480 179.2 Z ' +
  'M473.6 364.8 C428.8 454.4 358.4 518.4 275.2 563.2 C358.4 601.6 428.8 672 467.2 755.2 ' +
  'C505.6 672 576 601.6 659.2 563.2 C582.4 518.4 512 454.4 473.6 364.8 Z ' +
  'M780.8 76.8 C806.4 76.8 793.6 134.4 832 179.2 C870.4 217.6 934.4 204.8 934.4 230.4 ' +
  'C934.4 256 870.4 256 838.4 288 C806.4 326.4 812.8 377.6 787.2 377.6 C761.6 377.6 ' +
  '774.4 320 729.6 281.6 C684.8 243.2 633.6 256 633.6 224 C633.6 198.4 691.2 211.2 ' +
  '729.6 172.8 C768 140.8 755.2 76.8 780.8 76.8 Z'

// 条款闸门不再把用户丢到设置页:正文与服务端同一份全文,'接受并继续' 原地 POST /api/ai/terms。
// (ServerAiTab.vue 里那句"未接受《CCGSL AI服务条款》"仍然保留:那是**服务器窗口**的入口。)

const history = ref<Msg[]>([])
const sentEcho = ref<Msg[]>([])          
const localMsgs = ref<Msg[]>([])         
const seenReplyFailures = ref<string[]>([]) 
const doneOpen = ref(false)
const failOpen = ref(false)
const failText = ref('')
const failTitle = ref('AI 请求失败')
// 失败弹窗底部那份「按原因处理」的建议(与 failText 分开的原因见模板注释);
// 只有"请求失败"那一档才给建议,blockWith 那种一次性错误不叠这份清单。
const failHints = ref('')
const failErrors = ref<string[]>([])     
const termsOpen = ref(false)
// 条款全文:与服务端同一份(settings 页也用它),不在这里另抄一份。
const termsText = ref(AI_TERMS_TEXT)
const provider = ref<AiProviderStatus | null>(null)
// /api/coreyun/status 的 ai 段:它带"拉取凭据**失败**"那三档(disabled / unavailable /
// throttled),而 provider 段只在手上已经有凭据时说得出来 ⇒ 页面进页面/重试后各读一次。
const statusAi = ref<AiStatusAI | null>(null)
// **有效状态** = provider + status.ai 补齐的匿名字段(只有一个状态入口,页面不再两处各判一次)。
const effective = computed<AiProviderStatus | null>(() => withAnonFields(provider.value, statusAi.value))
// 进页面那一次 ensure 失败时记下原因(非阻断:只在页面其它地方都没说话时摆出来)。
const credentialEnsureFail = ref('')
// —— 三段闸门的动作状态(按钮的"进行中"文案与去抖)——
const credentialRetrying = ref(false)
const refreshingQuota = ref(false)
const busy = ref(false)
//
// 不能只靠 busy:canSend() 里的 refresh() 会把上一轮的 busy 写回 busy.value,本轮 run
// 还没开始,后端必然返回 false —— 「先 await 再上锁」会被自己那次 refresh 解掉。
const sending = ref(false)
// 内容锁的保险丝:POST 万一卡死(浏览器 fetch 没有超时),锁不能一直扣着。
let sendingTimer: number | undefined
const op = ref<OpCard | null>(null)
const steps = ref<StepRow[]>([])
const failedSteps = ref<FailedStep[]>([])
const resumeRunId = ref('')
// step_total:后端下发的"本轮预期步骤总数"(0 = 未知)。步骤是边跑边追加的,
// 没有它只能把"5 步里的第 1 步"显示成 1/1 —— 见 components/ai/stepProgress.ts。
const stepTotal = ref(0)
const runTitle = ref('AI 执行步骤')
// 当前任务的授权范围(task 卡同意后由后端 grant 事件告知)。
const grantInfo = ref<{ id: string; title: string; actions: string[] } | null>(null)
const plan = ref<Plan | null>(null)
const busyText = ref('')
const input = ref('')
const listEl = ref<HTMLElement | null>(null)
const streaming = ref('')
const streamThink = ref('')
const streamThinkOpen = ref(false)
const toolStatus = ref('')
const openThink = reactive<Record<number, boolean>>({})
const showJump = ref(false)
const handledOpIds = new Set<string>()

function suppressCard(card: OpCard): boolean {
  return handledOpIds.has(card.id)
}
const reasoningByContent = reactive<Record<string, string>>({})
let aiUnsub: (() => void) | null = null
let offNav: (() => void) | undefined
let offAiPending: (() => void) | undefined
let echoTimer: number | undefined
let pageDisposed = false

const busyLike = computed(() => busy.value || sending.value)

// 内容来自两处 —— 主窗口 App.vue 收到原生 storage 事件后暂存在 pendingAiAnalyze,
// 或本标签页就是兜底新开/切过去的 #/ai 深链、没人消费过那个 localStorage 键(这里自己取一次)。
const analyzeNote = ref('')
const analyzeNoteText = computed(() => (analyzeNote.value && busyLike.value ? analyzeNote.value : ''))

// 因此只在"这次交接带来的一轮"里加一个**有界**的兜底轮询:每 2 秒用 REST 快照对齐一次
// (refresh 走的就是切页/刷新用的同一条 applyState,history 整体替换、幂等),服务端说
// 不忙了就停;另设 40 次(≈80 秒)硬上限,绝不留下常驻轮询。
const RUN_RESYNC_MS = 2000
const RUN_RESYNC_MAX = 40
let runResyncTimer: number | undefined
let runResyncTicks = 0
function stopRunResync() {
  if (runResyncTimer !== undefined) {
    window.clearInterval(runResyncTimer)
    runResyncTimer = undefined
  }
}
function startRunResync() {
  if (runResyncTimer !== undefined) return
  runResyncTicks = 0
  runResyncTimer = window.setInterval(() => {
    void (async () => {
      runResyncTicks++
      await refresh()
      if (!busy.value || runResyncTicks >= RUN_RESYNC_MAX) stopRunResync()
    })()
  }, RUN_RESYNC_MS)
}

// 按钮与卡说明的文案来自 aiStrings(zh/en 成对),语义以后端**当前**的门禁为准:
//   · 两种 kind 的授权范围都只是"卡里列出的这几步",而且是一次性的(runApproved → consumeGrant);
//   · 高风险工具(backend/internal/ai/naming.go 的 alwaysConfirmToolNames:启停服务器、
//     装 Java、下载/安装核心、删/移/写服务器文件、下发控制台命令、改设置、备份等)
//     一句「同意」不算,必须有一张列出它的卡被点过(见 ai/tools.go 的 cardKind)。
// 旧文案写的"同意后本任务内的建服/装核心/装 Java/启停会自动连续执行"已经过期 ——
// 那会让用户以为点一次卡就把后续高风险动作也放开了。
const acceptLabel = computed(() => {
  if (op.value) return op.value.kind === 'confirm' ? strings.value.acceptOpConfirm : strings.value.acceptOpTask
  return strings.value.acceptPlan
})
const cardHint = computed(() => {
  const cur = op.value
  if (!cur) return ''
  return cur.kind === 'confirm' ? strings.value.cardHintConfirm : strings.value.cardHintTask
})

// 两张卡片互斥:操作卡优先于方案卡(Windows:仅一张 PlanCard)。
const showOp = computed(() => op.value !== null)
const showPlan = computed(() => op.value === null && plan.value !== null)

function liveOp(card: OpCard | null | undefined, fallbackId = ''): OpCard | null {
  if (!card) return null
  if (suppressCard(card)) return null
  if (fallbackId) handledOpIds.delete(fallbackId)
  return card
}

// 聊天区消息 = 后端历史 + 待回显的用户消息 + 本端助手气泡。
const messages = computed<Msg[]>(() => [
  ...history.value.map((m) => ({ ...m, reasoning: m.reasoning ?? reasoningByContent[m.content] ?? undefined })),
  ...sentEcho.value.map((m) => ({ ...m, reasoning: undefined })),
  ...localMsgs.value.map((m) => ({ ...m, reasoning: undefined })),
])

function isErrorMsg(content: string) {
  if (isProviderFailure(content)) return true
  if (content.startsWith('开服方案执行未全部成功')) return true
  return content.startsWith('已执行以下操作') && content.includes('失败:')
}

//
// 「AI 请求失败」弹框里的处置建议都是关于 API Key / 网络 / 额度 / 上游 5xx 的,
// 对"工具执行失败"没有用,所以弹框判定必须比标红判定更窄。
function isProviderFailure(content: string) {
  return content.startsWith('请求失败') || content.startsWith('执行方案时出错')
}

function toggleThink(i: number) {
  openThink[i] = !openThink[i]
}

function scrollBottom(force = false) {
  nextTick(() => {
    const el = listEl.value
    if (!el) return
    if (!force && showJump.value) return
    el.scrollTop = el.scrollHeight
    if (force) showJump.value = false
  })
}

function onScroll() {
  const el = listEl.value
  if (!el) return
  const distance = el.scrollHeight - el.scrollTop - el.clientHeight
  showJump.value = distance > 40
}

function appendLocal(text: string) {
  localMsgs.value.push({ role: 'assistant', content: text, time: Date.now() })
  scrollBottom()
}

//
// 按本端对象身份删除(不比较时间戳:后端 Msg.Time 是秒、本端 Date.now() 是毫秒),
// 并在整个历史里一对一消耗 —— 同一条历史用户消息只能消掉一条乐观气泡,
// 界面气泡数因此恒等于后端历史条数。
function drainSentEcho(hist: Msg[]) {
  if (!sentEcho.value.length) return
  const used = new Set<Msg>()
  const drained = new Set<Msg>()
  for (const s of sentEcho.value) {
    const hit = hist.find((h) => !used.has(h) && h.role === 'user' && h.content === s.content)
    if (hit) {
      used.add(hit)
      drained.add(s)
    }
  }
  if (drained.size) sentEcho.value = sentEcho.value.filter((s) => !drained.has(s))
}

function applyHistory(hist: Msg[]) {
  history.value = hist
  drainSentEcho(hist)
  streaming.value = ''
  streamThink.value = ''
  streamThinkOpen.value = false
  // 框里的建议全是关于 API Key/网络/额度的,弹出来只会把人指错方向。
  for (const m of hist) {
    if (m.role !== 'assistant') continue
    if (!isProviderFailure(m.content)) continue
    if (seenReplyFailures.value.includes(m.content)) continue
    seenReplyFailures.value.push(m.content)
    maybeShowFailure(m.content)
  }
}

function applyState(r: { history?: Msg[]; busy?: boolean; op?: OpCard | null; plan?: Plan | null; provider?: AiProviderStatus | null }) {
  if (r.history) applyHistory(r.history)
  if (typeof r.busy === 'boolean' && !sending.value) busy.value = r.busy
  if (r.provider) provider.value = r.provider
  const fallbackId = op.value?.id ?? ''
  op.value = liveOp(r.op, fallbackId)
  plan.value = r.plan ?? null
  scrollBottom()
}

async function refresh() {
  try {
    applyState(await apiGet<{ history: Msg[]; busy: boolean; op: OpCard | null; plan: Plan | null; provider: AiProviderStatus | null }>('/api/ai/state'))
  } catch {  }
}

async function refreshAll() {
  await reloadSettings()
  await refresh()
}

// 读 /api/coreyun/status 的 ai 段(纯本地读取,不打网络)。
// 为什么要它:「拉取凭据失败」那三档(disabled / unavailable / throttled)在内层是
// aiLastAnonFetchState,provider 段只在"手上已经有凭据"时说得出来;status 的 ai 段
// 在"一份凭据都没有"时也报得出来。读失败不改判定(与 refresh 同一口径)。
async function refreshStatusAI() {
  try {
    const r = await apiGet<{ ai?: AiStatusAI }>('/api/coreyun/status')
    statusAi.value = r?.ai ?? null
  } catch { /* 读不到状态不改判定 */ }
}

/**
 * ensureCredentialOnEntry:进入页面时**尽力弄到一份能用的凭据**(桌面
 * AiServerPage.xaml.cpp:290-300 的 ensureOfficialAiCredentialNow(true) 等价物)。
 *
 * refresh_pool:true —— 公共池的 Key 每天轮换,进页面要保鲜(账号凭据不会被重取)。
 * 三条纪律:
 *   · 每次进入**只调一次**(没有轮询,不会打账号服务);
 *   · 失败**绝不**拦页面 —— 原因记下来,只在页面其它地方都没说话时摆出来(见 ensureNote);
 *   · 成功与否都重读状态:界面说的永远是后端状态,不是这次请求的返回值。
 */
let credentialEnsured = false
async function ensureCredentialOnEntry() {
  if (credentialEnsured) return
  credentialEnsured = true
  try {
    await apiPost('/api/coreyun/ai/credential/ensure', { refresh_pool: true })
    credentialEnsureFail.value = ''
  } catch (e) {
    credentialEnsureFail.value = errText(e)
  } finally {
    await refresh()
    await refreshStatusAI()
  }
}


//
// —— 官方通道的三段闸门 ——
//
// 后端 /api/ai/state 的 provider 段是**唯一真相源**:这里不再自己猜"用户有没有填 Key"
// (旧的 usingOfficialAi() 会因为存量配置里残留的 coreyun.net 旧地址而给出错的引导)。
// 判定顺序与 ai.Ready() 一致,见 components/ai/aiGate.ts。
//
// 2026-09-26:①**登录是升级,不是门槛**(`login_need='anonymous'` = 公共池在用 = 工作状态);
// ②拦不拦由后端 `blocks_new_chat` 说(上游干涸时 blocked=true 但**不拦**);
// ③页面额外读一次 /api/coreyun/status 的 ai 段,补齐"拉取凭据失败"那三档
//   (disabled / unavailable / throttled —— provider 段只在手上已有凭据时说得出来)。
const gate = computed<AiGate>(() => aiGateOf(effective.value))
// 闸门的渲染形态(模型里决定,页面只管摆位置):upgrade ⇒ 通行证登录组件;
// card ⇒ 状态卡;none ⇒ 什么都不显示。
const gateView = computed<AiGateView>(() => aiGatePresentation(gate.value))
const gateTitle = computed(() => aiGateTitle(gate.value))
const gateDetail = computed(() => aiGateDetail(gate.value, effective.value))
// 服务端 pool="low" 的**非阻断**预警(仍然可以发)。不是闸门、不进 aiSendBlocked:
// 它只是把"运营方池子余额偏低"提前说出来(见 aiGate.ts 的 aiPoolWarning;匿名模式下静默)。
const poolWarning = computed(() => aiPoolWarning(effective.value))
// 匿名通道的**非阻断**状态条(没开放 / 暂时不可用 / 太频繁):三档文案与动作都不同。
const anonNotice = computed(() => aiAnonNotice(effective.value))
// 登录**升级**入口(非阻断):只在生效凭据是公共池时出现,点开就是同一套通行证登录组件。
const upgradeVisible = computed(() => aiUpgradeVisible(effective.value))
const showUpgradeLogin = ref(false)
// 展开的登录组件:两个入口都能打开它 —— 非阻断的升级条(公共池在用),以及
// 「公共额度用完」闸门卡上的升级按钮(那一档**已经**不在工作状态,必须能登录)。
// 用同一个条件,免得按钮点下去什么都不出来(它也是同一套通行证组件)。
const upgradeLoginOpen = computed(() =>
  showUpgradeLogin.value && (upgradeVisible.value || gate.value === 'anon'))

const quotaShown = computed(() => quotaVisible(effective.value))
// 额度条的**唯一**取数口:账号条与公共池条口径不同(池子条不许用 percent_remaining 推百分比)。
const bar = computed(() => aiQuotaBar(effective.value))

// ensure 失败那句话只在**没有别的说法**时显示:闸门卡 / 匿名状态条已经在说同一件事时
// 不叠第二条(它们是后端状态面的原话,比一次请求的错误更权威)。
const ensureNote = computed(() => {
  if (!credentialEnsureFail.value) return ''
  if (gateView.value !== 'none') return ''
  if (anonNotice.value) return ''
  return credentialEnsureFail.value
})

async function ensureSettings() {
  if (settings.loaded) return
  await reloadSettings()
}

async function reloadSettings() {
  try {
    const root = await apiGet<Record<string, Record<string, unknown>>>('/api/settings')
    settings.root = root ?? {}
    settings.loaded = true
  } catch {
    // 读取失败不算"配置坏了":闸门判定一律走后端 provider,不依赖本地设置能否读到。
  }
}

/**
 * maybeShowFailure:请求失败时把后端原话与一份**通用**建议摆出来。
 *
 * ⚠ 这份建议与模式无关(账号 / 免登录公共池都用同一份),出处是
 * components/ai/aiFailureHints.ts —— 每一条都对两种模式同时成立,措辞只在那里定义一次。
 * 从前那句「等额度刷新,或到「设置 → AI 服务器助手」填写自己的 API Key」对**免登录
 * 公共池**用户不是他的实情(池子每天 00:00 重置,正解是登录升级;自配 Key 只是备选)。
 */
function maybeShowFailure(err: string) {
  const raw = err.replace(/^请求失败:/, '')
  if (failErrors.value.includes(raw)) return
  failErrors.value.push(raw)
  failText.value = raw
  failHints.value = aiFailureHintBlock()
  failOpen.value = true
}

/** blockWith:一次性错误(不是"按原因处理"那一类)⇒ 只给标题 + 原话,不叠建议清单。 */
function blockWith(title: string, text: string) {
  failTitle.value = title
  failText.value = text
  failHints.value = ''
  failOpen.value = true
}

// 打开条款全文对话框:用户必须能读到他要接受的东西。
function openTermsDialog() {
  termsText.value = AI_TERMS_TEXT
  termsOpen.value = true
}

// 通行证登录成功:重读非秘密状态(凭据/额度/条款都由后端判定),并把待发的这句发出去。
async function onPassportChanged() {
  showUpgradeLogin.value = false
  await refresh()
  await refreshStatusAI()
  await continuePendingSend()
}

// 闸门拦住发送时,把用户想发的那句**留住**:接受条款/登录成功后就继续发,
// 而不是让用户把刚才那句话重新打一遍。
const pendingGateText = ref('')

async function continuePendingSend() {
  const text = pendingGateText.value
  if (!text) return
  if (aiSendBlocked(effective.value)) return
  pendingGateText.value = ''
  await sendText(text, true)
}

// 「接受并继续」:原地接受(服务端记同一个配置键),然后继续这次对话。
async function acceptTermsAndContinue() {
  try {
    await apiPost('/api/ai/terms', {})
  } catch (e) {
    termsOpen.value = false
    blockWith('接受条款失败', errText(e))
    return
  }
  termsOpen.value = false
  await refresh()
  await continuePendingSend()
}

// 「重试获取凭据」:走 **ensure**(它按 未登录→池子 / 已登录→账号→池子 的顺序尽力弄一份;
// 旧的 /credential/refresh 是**账号专用**、未登录必然 400,那条路由的语义原样保留)。
// refresh_pool:false ⇒ 手上那份还能用就**零请求**(池子 Key 每天轮换,进页面才保鲜)。
async function retryCredential() {
  if (credentialRetrying.value) return
  credentialRetrying.value = true
  credentialEnsureFail.value = ''
  try {
    await apiPost('/api/coreyun/ai/credential/ensure', { refresh_pool: false })
  } catch (e) {
    busyText.value = errText(e)
    credentialEnsureFail.value = errText(e)
  } finally {
    credentialRetrying.value = false
    await refresh()
    await refreshStatusAI()
    await continuePendingSend()
  }
}

// 「刷新额度」:主动刷新远端状态(滑动续期 + /me 配额 + AI 凭据),任何一步失败都不清凭据。
async function refreshQuota() {
  if (refreshingQuota.value) return
  refreshingQuota.value = true
  try {
    await apiPost('/api/coreyun/refresh', {})
  } catch (e) {
    busyText.value = errText(e)
  } finally {
    refreshingQuota.value = false
    await refresh()
  }
}

async function canSend(text: string): Promise<boolean> {
  await reloadSettings()
  await refresh()
  if (aiSendBlocked(effective.value)) {
    // 拿不到状态(unknown)不拦:交给后端 409 + 可读原因,总比在本地凭空拦住好。
    pendingGateText.value = text
    if (gate.value === 'terms') {
      // 条款可以直接原地接受 ⇒ 直接把全文摆出来(而不是只给一句提示)。
      openTermsDialog()
    }
    return false
  }
  return true
}


async function doSend(text: string) {
  input.value = ''
  const mine: Msg = { role: 'user', content: text, time: Date.now() }
  sentEcho.value.push(mine)
  scrollBottom()
  try {
    await apiPost('/api/ai/send', { message: text })
  } catch (e) {
    busy.value = false
    busyText.value = errText(e)
    maybeShowFailure(errText(e))
  }
}

// 锁(sending)必须在**任何 await 之前**同步生效 —— 一条意图只产生一条消息。
// 后端 /api/ai/send 的 busy 守卫只覆盖"同一轮 run 内",挡不住重复点击产生的第二次 POST。
async function sendText(text: string, restoreOnBlock = false) {
  if (!canWrite.value) return
  if (busy.value || sending.value) return
  sending.value = true
  if (sendingTimer !== undefined) window.clearTimeout(sendingTimer)
  sendingTimer = window.setTimeout(() => { sending.value = false; sendingTimer = undefined }, 20000)
  try {
    if (!(await canSend(text))) {
      busy.value = false 
      if (restoreOnBlock) input.value = text
      return
    }
    await doSend(text)
  } finally {
    if (sendingTimer !== undefined) { window.clearTimeout(sendingTimer); sendingTimer = undefined }
    sending.value = false
  }
}

async function send() {
  if (busy.value || sending.value) return
  const text = input.value.trim()
  if (text === '') return
  await sendText(text)
}

async function pickSuggestion(text: string) {
  if (busy.value || sending.value) return
  input.value = text
  await sendText(text)
}

function onInputKeydown(e: KeyboardEvent) {
  if (e.key !== 'Enter') return
  if (e.shiftKey || e.ctrlKey || e.altKey || e.metaKey || e.isComposing) return
  e.preventDefault()
  void send()
}

// 主页 AI 框带来的预填需求:自动发送(与 Windows setPendingAiInput 一致)。
async function sendPending(text: string) {
  if (busy.value || sending.value || text === '') return
  // 未配置时不能静默丢掉主页带来的需求:回填到输入框并给出可行动弹窗。
  await sendText(text, true)
}
function onPending(text: string) {
  void sendPending(text)
}

// 导航回本页(= Windows AiServerPage 重新 Construct):重读设置与服务商状态。
function onNavEvent(tag: string) {
  if (tag !== 'ai') return
  void reloadSettings()
  void refresh()
  void refreshRun()
}

async function stopRun() {
  try {
    const r = await apiPost<{ ok: boolean; stopped: boolean }>('/api/ai/stop', {})
    if (!r.stopped) busyText.value = '这一轮已经结束了。'
  } catch (e) {
    busyText.value = errText(e)
  }
}

// 「重试失败的步骤 / 继续剩余」:沿用上一轮的授权范围在后端续跑(不重新计一次授权)。
async function resume(mode: 'retry' | 'continue') {
  if (busy.value || sending.value) return
  sending.value = true
  try {
    await apiPost('/api/ai/resume', { run_id: resumeRunId.value, mode })
    failedSteps.value = []
  } catch (e) {
    busyText.value = errText(e)
  } finally {
    sending.value = false
  }
}

function dismissFailed() {
  failedSteps.value = []
}

async function refreshRun() {
  try {
    const r = await withDeadline(apiGet<{
      run_id?: string; steps?: StepRow[]
      // step_total = 本轮**预期**步骤总数(0/缺失 = 未知,由模型决定)。
      step_total?: number
      failed_steps?: { name?: string; tool?: string; title?: string; index?: number; args?: Record<string, unknown> }[]
      can_resume?: boolean; resume_run_id?: string
      grant?: { id: string; title: string; actions?: string[] }
    }>('/api/ai/run'), 'AI 本轮执行状态')
    if (Array.isArray(r.steps)) steps.value = r.steps
    // step_total 要与本轮步骤**一起**落到界面上:刷新/切页后恢复的计数必须与
    // 实时事件流里显示的一致(否则刷新一次"还剩几步"就变了)。
    stepTotal.value = Number(r.step_total) || 0
    if (r.resume_run_id) resumeRunId.value = r.resume_run_id
    else if (r.run_id) resumeRunId.value = r.run_id
    if (Array.isArray(r.failed_steps)) {
      failedSteps.value = failedStepsFromRun(r.failed_steps, r.steps)
    }
    grantInfo.value = r.grant
      ? { id: r.grant.id, title: r.grant.title, actions: r.grant.actions ?? [] }
      : null
  } catch {  }
}

async function answer(approve: boolean) {
  const cur = op.value
  if (!cur) return
  // 后端也会按 opId 幂等兜底(backend/internal/ai/session.go 的 handledOps)。
  handledOpIds.add(cur.id)
  op.value = null
  try {
    await apiPost('/api/ai/op', { id: cur.id, approve })
    if (!approve) {
      appendLocal(`操作「${cur.title}」已被你取消。你可以提出新的要求。`)
    }
  } catch (e) {
    // 通知后端失败:把卡片原样还给用户,忽略失败(与 Windows 一致)。
    handledOpIds.delete(cur.id)
    op.value = cur
    busyText.value = errText(e)
  }
}

async function answerPlan(approve: boolean) {
  const cur = plan.value
  if (!cur) return
  plan.value = null
  try {
    await apiPost('/api/ai/plan', { id: cur.id, approve })
    if (!approve) {
      appendLocal('好的,已放弃该方案。你可以继续提出新的需求。')
    }
  } catch (e) {
    plan.value = cur
    busyText.value = errText(e)
  }
}

function clearInput() {
  input.value = ''
}

async function clear() {
  if (!canWrite.value) return
  try {
    await apiPost('/api/ai/clear', {})
    history.value = []
    sentEcho.value = []
    localMsgs.value = []
    seenReplyFailures.value = []
    failErrors.value = []
    handledOpIds.clear()
    op.value = null
    plan.value = null
    streaming.value = ''
    streamThink.value = ''
    toolStatus.value = ''
    steps.value = []
    failedSteps.value = []
    stepTotal.value = 0
    grantInfo.value = null
    analyzeNote.value = ''
    pendingGateText.value = ''
    stopRunResync()
  } catch {  }
}

function goManager() {
  doneOpen.value = false
  requestNav('manager')
}
function goSettings() {
  failOpen.value = false
  termsOpen.value = false
  requestNav('settings')
}

onMounted(async () => {
  void refresh()
  // 进入 AI 页先**尽力弄到一份能用的凭据**(池子保鲜;每次进入只调一次,失败不拦页面)。
  // 只读账号不发这个写请求(后端会 403):页面照样渲染只读的那一半。
  if (canWrite.value) void ensureCredentialOnEntry()
  void refreshRun()
  await ensureSettings()
  if (pageDisposed) return
  offNav = onNav(onNavEvent)
  offAiPending = onAiPending(onPending)
  listEl.value?.addEventListener('scroll', onScroll, { passive: true })
  if (pendingAiInput.value) {
    const text = pendingAiInput.value
    pendingAiInput.value = ''
    void sendPending(text)
  }
  // 服务器详情窗口「错误分析」交来的提示:读取一次就清(与 localStorage 键的"读一次就删"
  // 同一语义;这里不传任何上下文给分析本身,只是给用户一句话)。
  const handoff = pendingAiAnalyze.value ?? takePendingAiAnalyze()
  pendingAiAnalyze.value = null
  analyzeNote.value = aiAnalyzeNote(handoff)
  // 这条交接意味着"有一轮分析已经先跑起来了":给它挂上兜底重同步(见 startRunResync)。
  if (analyzeNote.value) startRunResync()
  aiUnsub = sharedEvents.subscribeAi((f) => {
    // 后端 ai 事件结构随 kind 变化(data 可能是对象或数组),这里按 any 处理。
    const e = f.payload as { kind?: string; data?: any; text?: string }
    if (!e || typeof e !== 'object') return
    switch (e.kind) {
      case 'snapshot':
        applyState(e.data ?? {})
        break
      case 'history':
        applyHistory(e.data ?? [])
        break
      case 'reply_delta':
        streaming.value += e.text ?? ''
        break
      case 'reasoning_delta':
        streamThink.value += e.text ?? ''
        break
      case 'tool':
        toolStatus.value = e.text ?? ''
        break
      case 'reply':
        // 历史事件随后到达,这里先按正文留住深度思考过程(后端不回传 reasoning)。
        if (e.text && streamThink.value) reasoningByContent[e.text] = streamThink.value
        streaming.value = ''
        streamThink.value = ''
        streamThinkOpen.value = false
        toolStatus.value = ''
        break
      case 'busy':
        busy.value = e.text === 'true'
        if (!busy.value) {
          busyText.value = ''
          toolStatus.value = ''
          // 「正在分析服务器 X 的日志」只在分析进行中有意义:本轮结束时一并收起,
          // 兜底重同步也跟着停(事件流已经明确告诉我们跑完了)。
          analyzeNote.value = ''
          stopRunResync()
          // 兜底:历史回显若丢失(未发送 history 事件),清掉本端乐观气泡避免残留。
          if (echoTimer !== undefined) window.clearTimeout(echoTimer)
          echoTimer = window.setTimeout(() => { sentEcho.value = [] }, 2000)
        }
        break
      case 'status':
        busyText.value = e.text ?? ''
        break
      case 'op':
        op.value = liveOp(e.data ?? null)
        break
      case 'step': {
        // 后端每执行一步发一次:同一 index 覆盖同一条(running → ok/failed)。
        const st = e.data as StepRow | undefined
        if (st && typeof st.index === 'number') {
          const i = steps.value.findIndex((x) => x.index === st.index)
          if (i >= 0) steps.value[i] = { ...steps.value[i], ...st }
          else steps.value = [...steps.value, st]
          if (st.run_id) resumeRunId.value = st.run_id
          scrollBottom()
        }
        break
      }
      case 'run': {
        const r = e.data as {
          run_id?: string; steps?: StepRow[]
          // 后端在**执行前**就发一次带 step_total 的 run 事件(setRunTotal),
          // 执行结束时再发一次带 failed_steps 的总结;两者都要消费。
          step_total?: number
          failed_steps?: { name?: string; tool?: string; title?: string; index?: number }[]
        } | null
        if (r) {
          if (Array.isArray(r.steps) && r.steps.length) steps.value = r.steps
          if (typeof r.step_total === 'number' && r.step_total > 0) stepTotal.value = r.step_total
          // 与 refreshRun() 走同一个映射:实时事件与"刷新后恢复"必须显示同样的标题。
          failedSteps.value = failedStepsFromRun(r.failed_steps ?? [], r.steps)
          if (r.run_id) resumeRunId.value = r.run_id
          if (resumeRunId.value) runTitle.value = `AI 执行步骤(本轮)`
        } else {
          steps.value = []
          failedSteps.value = []
          stepTotal.value = 0
        }
        break
      }
      case 'grant': {
        const g = e.data as { id: string; title: string; actions: string[] } | null
        grantInfo.value = g
        break
      }
      case 'plan':
        plan.value = e.data ?? null
        break
      case 'done':
        doneOpen.value = true
        break
    }
    scrollBottom()
  })
})
onBeforeUnmount(() => {
  pageDisposed = true
  if (aiUnsub) { aiUnsub(); aiUnsub = null }
  stopRunResync()
  if (echoTimer !== undefined) window.clearTimeout(echoTimer)
  if (sendingTimer !== undefined) window.clearTimeout(sendingTimer)
  offNav?.()
  offAiPending?.()
  listEl.value?.removeEventListener('scroll', onScroll)
})
</script>

<style scoped>
/* 页面根:固定高度的纵向 flex 列。
   overflow:hidden 是必须的:高度链到 .ccgsl-content(App.vue 的滚动容器)是
   html/body/#app → .ccgsl-shell → .ccgsl-body → .ccgsl-nav → .ccgsl-content
   (flex:1 1 0% + min-height:0 + overflow:auto),而本页用 height:100% 认领了可视高度。
   本页子项溢出必须留在本页内部:否则会逃到 .ccgsl-content 里让整页变成可滚动,
   输入框一长高,浏览器为了把焦点里的 textarea 留在视野内就会滚动外层容器。 */
.ai-page {
  display: flex; flex-direction: column; height: 100%; min-height: 0;
  padding: 16px; box-sizing: border-box; overflow: hidden;
}
.head { display: flex; align-items: flex-start; gap: 12px; margin-bottom: 12px; flex: 0 0 auto; }
.head-texts { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.head-actions { flex: 0 0 auto; }

/* 中间弹性区:聊天区 / 方案卡 / 执行步骤面板。
   只有这一层"吸收空间":flex:1 1 auto + min-height:0 让它拿到剩下的高度,
   overflow:auto 让极端情况(窗口极矮、状态条全开)由它自己滚动,
   而不是把上面的面板、下面的输入行顶出可视区。 */
.ai-mid {
  flex: 1 1 auto; min-height: 0; overflow: auto;
  display: flex; flex-direction: column;
  overscroll-behavior: contain;
}

/* 空间不足时聊天区先收缩，执行步骤保持内容高度。 */
.chat-panel {
  position: relative;
  flex: 1 2 auto;
  min-height: 0;
  border-radius: 8px;
  box-sizing: border-box;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  overflow: hidden;
}
.chat-list {
  height: 100%;
  overflow: auto;
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px;
  box-sizing: border-box;
  /* 长对话滚动:让浏览器把滚动放到合成线程(不阻塞主线程),
     并用 contain 把重排限制在列表内部 —— 桌面端 ChatList 是虚拟化友好写法,
     这里用 CSS 达到「长对话滚动不掉帧」的同一目的。 */
  overscroll-behavior: contain;
  contain: layout paint;
}
.chat-list > :deep(.empty-wrap) { margin: auto; }

.analyze-note {
  flex: 0 0 auto; margin-bottom: 12px; padding: 8px 12px; border-radius: 8px; box-sizing: border-box;
  font-size: 12px; color: var(--text-secondary, rgba(0, 0, 0, 0.72));
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}

/* 闸门卡(凭据缺失 / 额度用尽 / 官方服务暂时不可用 / 条款未接受 / 地址失效 / 其它不可用)。
   颜色一律走**主题令牌**(--SystemFillColor*Brush 系列在 theme.css 里浅/深两套都有值),
   不写死浅色字面量:否则深色主题下这些面板会亮成一片白。 */
.gate-block, .gate-card { flex: 0 0 auto; margin-bottom: 12px; }
.gate-card {
  display: flex; align-items: center; gap: 12px; flex-wrap: wrap;
  padding: 12px 14px; border-radius: 8px; box-sizing: border-box;
  background: var(--SystemFillColorCautionBackgroundBrush, #fff4ce);
  border: 1px solid var(--SystemFillColorCautionBrush, #9d5d00);
}
/* degraded(官方服务侧暂时不可用)与 blocked/obsolete 同一档:都是"发不出去"的错误色,
   与"注意"色的 pool-warning 必须一眼可分。 */
.gate-card.is-blocked, .gate-card.is-obsolete, .gate-card.is-degraded {
  background: var(--SystemFillColorCriticalBackgroundBrush, #fde7e9);
  border-color: var(--SystemFillColorCriticalBrush, #c42b1c);
}
/* anon(当日公共额度用尽)与 quota 同档:额度是真没了(要等 00:00 / 登录),用错误色。 */
.gate-card.is-anon {
  background: var(--SystemFillColorCriticalBackgroundBrush, #fde7e9);
  border-color: var(--SystemFillColorCriticalBrush, #c42b1c);
}
.gate-card.is-terms {
  background: var(--SystemFillColorAttentionBackgroundBrush, rgba(246, 246, 246, 0.5));
  border-color: var(--fill-color-accent-default, #005fb8);
}
.gate-card .spark18 { fill: var(--SystemFillColorCautionBrush, #9d5d00); display: block; flex: 0 0 auto; }
.gate-card.is-blocked .spark18, .gate-card.is-obsolete .spark18, .gate-card.is-degraded .spark18,
.gate-card.is-anon .spark18 {
  fill: var(--SystemFillColorCriticalBrush, #c42b1c);
}
.gate-texts { flex: 1 1 320px; min-width: 0; display: flex; flex-direction: column; gap: 3px; }
.gate-title { color: var(--text-primary, rgba(0, 0, 0, 0.89)); }
.gate-detail { white-space: pre-wrap; word-break: break-word; }
.gate-actions { flex: 0 0 auto; display: flex; gap: 8px; flex-wrap: wrap; }

/* 官方服务预警条(服务端 pool="low"):**非阻断** —— 请求照发,发送按钮不禁用,
   所以用"注意"色(Caution)而不是错误色(上面 is-degraded 那档才是错误色)。 */
.pool-warning {
  flex: 0 0 auto; margin-bottom: 12px; padding: 8px 12px; border-radius: 8px; box-sizing: border-box;
  display: flex; align-items: center; gap: 10px;
  background: var(--SystemFillColorCautionBackgroundBrush, #fff4ce);
  border: 1px solid var(--SystemFillColorCautionBrush, #9d5d00);
}
.pool-warning .warn18 { fill: var(--SystemFillColorCautionBrush, #9d5d00); display: block; flex: 0 0 auto; }
.pool-warning-text {
  flex: 1 1 auto; min-width: 0; word-break: break-word;
  color: var(--text-primary, rgba(0, 0, 0, 0.89));
}

/* 额度条:剩余额度进度条 + 数字明细。用尽(quota_exhausted)时整条换成告警配色,
   与"还剩一点"必须一眼可分 —— 这里**不**用颜色表达"少了",而是用颜色表达"没了"。 */
.quota-bar {
  flex: 0 0 auto; margin-bottom: 12px; padding: 8px 12px; border-radius: 8px; box-sizing: border-box;
  display: flex; align-items: center; gap: 12px; flex-wrap: wrap;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.quota-bar.is-exhausted {
  background: var(--SystemFillColorCriticalBackgroundBrush, #fde7e9);
  border-color: var(--SystemFillColorCriticalBrush, #c42b1c);
}
/* 公共池条:条是"共享体验额度"的可用性指示(满 = 可用,空 = 用完/暂不可用),
   颜色与账号条区分开(中性描边 + 中性填充),避免被读成"这是你的额度"。 */
.quota-bar.is-pool {
  background: var(--fill-color-card-background-secondary, rgba(0, 0, 0, 0.02));
}
.quota-bar.is-pool :deep(.quota-label) { color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }
.quota-bar.is-pool.is-exhausted :deep(.quota-label) { color: var(--SystemFillColorCriticalBrush, #c42b1c); }
.quota-head { display: flex; flex-direction: column; gap: 1px; flex: 0 0 auto; }
.quota-label { color: var(--text-primary, rgba(0, 0, 0, 0.89)); }
.quota-bar.is-exhausted :deep(.quota-label) { color: var(--SystemFillColorCriticalBrush, #c42b1c); }
.quota-detail { color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }
.quota-progress { flex: 1 1 160px; min-width: 120px; }
.quota-hint { flex: 1 1 200px; color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }

/* 升级条(登录是**升级**,不是门):**非阻断** —— 用户现在就能聊,这只是一条可选的路。
   所以用强调色而不是警告色:它不是"出问题了",而是"可以更好"。 */
.upgrade-bar {
  flex: 0 0 auto; margin-bottom: 12px; padding: 8px 12px; border-radius: 8px; box-sizing: border-box;
  display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
  background: var(--SystemFillColorAttentionBackgroundBrush, rgba(246, 246, 246, 0.5));
  border: 1px solid var(--fill-color-accent-default, #005fb8);
}
.upgrade-text {
  flex: 1 1 320px; min-width: 0; word-break: break-word;
  color: var(--text-primary, rgba(0, 0, 0, 0.89));
}

/* 匿名通道的**非阻断**状态条(没开放 / 暂时不可用 / 太频繁):同样是"注意"色 ——
   它不禁用发送,只是把后端状态面的原话摆出来。 */
.anon-notice {
  flex: 0 0 auto; margin-bottom: 12px; padding: 8px 12px; border-radius: 8px; box-sizing: border-box;
  display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
  background: var(--SystemFillColorCautionBackgroundBrush, #fff4ce);
  border: 1px solid var(--SystemFillColorCautionBrush, #9d5d00);
}
.anon-notice-title { flex: 0 0 auto; color: var(--text-primary, rgba(0, 0, 0, 0.89)); }
.anon-notice-text {
  flex: 1 1 320px; min-width: 0; word-break: break-word;
  color: var(--text-primary, rgba(0, 0, 0, 0.89));
}
.anon-notice-actions { flex: 0 0 auto; display: flex; gap: 8px; flex-wrap: wrap; }

/* 进页面那次 ensure 失败的原因(非阻断,一行小字)。 */
.ensure-note {
  flex: 0 0 auto; margin-bottom: 12px; padding: 0 2px; box-sizing: border-box;
  color: var(--text-secondary, rgba(0, 0, 0, 0.62)); word-break: break-word;
}

/* 条款正文:与服务端同一份全文,对话框里给足高度并允许选择复制。 */
.ccgsl-terms-box { max-height: 380px; overflow: auto; padding-right: 4px; }
.terms-text { white-space: pre-wrap; }

.jump-bottom {
  position: absolute;
  right: 12px;
  bottom: 12px;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px 10px;
  font: inherit;
  font-size: 11px;
  cursor: pointer;
  border-radius: 16px;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--flyout-bg, rgba(252, 252, 252, 0.9));
  color: var(--text-primary, rgba(0, 0, 0, 0.89));
  box-shadow: 0 2px 6px rgba(0, 0, 0, 0.1);
}
.jump-bottom:hover { background: var(--ctrl-fill-secondary, rgba(0, 0, 0, 0.05)); }
.jump-bottom .glyph {
  font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', 'CCGSL Icons';
  font-size: 12px;
  line-height: 1;
}

.plan-card {
  flex: 0 0 auto; margin-top: 12px; padding: 16px; border-radius: 8px; box-sizing: border-box;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--fill-color-card-background-default, #fcfcfc);
  display: flex; align-items: center; gap: 16px;
}
.plan-main { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; gap: 6px; }
.plan-title { color: var(--fill-color-accent-default, #005fb8); }
.plan-actions { flex: 0 0 auto; display: flex; gap: 8px; }

.grant-bar {
  flex: 0 0 auto; margin-top: 8px; padding: 6px 12px; border-radius: 8px; box-sizing: border-box;
  display: flex; align-items: center; gap: 8px;
  background: var(--system-fill-color-success-background, #f0f9f0);
  border: 1px solid var(--system-fill-color-success-stroke, #b7e0b7);
}
.grant-bar .grant-dot { color: var(--system-fill-color-success, #0f7b0f); font-size: 10px; }
.grant-bar .grant-text { font-size: 11px; color: var(--text-secondary, rgba(0, 0, 0, 0.72)); }

.fail-bar {
  flex: 0 0 auto; margin-top: 8px; padding: 8px 12px; border-radius: 8px; box-sizing: border-box;
  display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
  background: var(--system-fill-color-critical-background, #fde7e9);
  border: 1px solid var(--system-fill-color-critical-stroke, #f1b8bb);
}
.fail-bar .fail-text { flex: 1 1 240px; font-size: 12px; color: var(--text-primary, rgba(0, 0, 0, 0.89)); }

.input-row { flex: 0 0 auto; margin-top: 12px; display: flex; align-items: flex-end; gap: 8px; }
.input-box { flex: 1 1 auto; min-width: 0; }
.input-box :deep(.win-textbox-textarea) { max-height: 140px; overflow-y: auto; }
.busy-box { flex: 0 0 auto; display: flex; align-items: center; gap: 8px; margin: 0 12px; padding-bottom: 6px; }
.busy-texts { display: flex; flex-direction: column; gap: 1px; }
.tool-text { color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }
.send-box { flex: 0 0 auto; display: flex; gap: 8px; padding-bottom: 2px; }

.ai-page :deep(.win-content-dialog-body) { white-space: pre-wrap; }
</style>
