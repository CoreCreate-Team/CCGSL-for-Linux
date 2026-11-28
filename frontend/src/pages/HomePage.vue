<template>
  <!-- 布局对齐 Windows HomePage.xaml:RootGrid Padding 24,三行
       (标题 / 两个大卡片 / 底部 AI 对话框),卡片在中间行垂直居中,
       AI 框贴页面底部，卡片组与 AI 框使用相同的可用宽度。 -->
  <div class="page home" ref="rootEl">
    <div v-if="!canWrite" class="readonly-notice" data-home-readonly="true">
      <WinTextBlock Text="当前账号为只读;创建与操作服务器、向 AI 发送消息都需要管理员。"
                    FontSize="12" TextWrapping="Wrap" />
    </div>
    <div class="head">
      <WinTextBlock Text="主页" FontSize="28" IsSemiBold />
      <WinTextBlock Text="[公告] 欢迎使用 CoreCreateGameServerLauncher" Opacity="0.7" TextWrapping="Wrap" />
    </div>

    <div class="cards-viewport">
      <div class="cards" :class="{ narrow: narrow }">
        <WinButton class="card-btn"
                   Content="新建服务器"
                   title="新建服务器"
                   aria-label="新建服务器"
                   Background="Transparent"
                   BorderThickness="0"
                   Padding="0"
                   CornerRadius="12"
                   HorizontalContentAlignment="Stretch"
                   VerticalContentAlignment="Stretch"
                   @Click="go('configure')">
          <div class="card">
            <span class="card-icon">&#xE710;</span>
            <WinTextBlock Text="新建服务器" FontSize="24" IsSemiBold />
            <WinTextBlock Text="创建我的世界或 Steam 游戏服务器,快速开始你的开服之旅"
                          FontSize="14" Opacity="0.7" TextWrapping="Wrap" />
          </div>
        </WinButton>

        <WinButton class="card-btn"
                   Content="管理服务器"
                   title="管理服务器"
                   aria-label="管理服务器"
                   Background="Transparent"
                   BorderThickness="0"
                   Padding="0"
                   CornerRadius="12"
                   HorizontalContentAlignment="Stretch"
                   VerticalContentAlignment="Stretch"
                   @Click="go('manager')">
          <div class="card">
            <span class="card-icon">&#xE71D;</span>
            <WinTextBlock Text="管理服务器" FontSize="24" IsSemiBold />
            <WinTextBlock Text="管理、启动与配置已创建的服务器,查看运行状态"
                          FontSize="14" Opacity="0.7" TextWrapping="Wrap" />
          </div>
        </WinButton>
      </div>
    </div>

    <div class="ai-box">
      <div class="ai-label">
        <svg class="spark" width="18" height="18" viewBox="0 0 1024 1024" aria-hidden="true">
          <path :d="SPARK_PATH" stroke="none" />
        </svg>
        <WinTextBlock Text="AI 开服" IsSemiBold />
      </div>
      <WinTextBox v-if="canWrite" v-model:Text="aiInput" class="ai-input"
                  PlaceholderText="描述你的开服需求,AI 帮你定制核心与插件…(Enter 发送)"
                  :IsSpellCheckEnabled="false"
                  @keydown="onKeydown" />
      <WinButton v-if="canWrite" class="ai-send" Style="AccentButtonStyle" Content="发送" @click="sendAi" />
      <WinTextBlock v-else class="ai-readable" Text="当前账号为只读;向 AI 发送消息需要管理员。"
                    FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinButton from '../wui/WinButton.vue'
import { canWrite } from '../auth'
import { pendingAiInput } from '../aiPending'
import { emitAiPending, requestNav } from '../windowEvents'

const emit = defineEmits<{ (e: 'navigate', tag: string): void }>()
function go(tag: string) {
  requestNav(tag)
  emit('navigate', tag)
}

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

const aiInput = ref('')

// 堆叠断点:按页面自身宽度判断(Windows RootGrid.ActualWidth() < 800),
// 不能用 window.innerWidth —— 页面可用宽度受导航栏与内边距影响。
const rootEl = ref<HTMLElement | null>(null)
const narrow = ref(false)
let ro: ResizeObserver | null = null

function applyWidth(w: number) {
  narrow.value = w < 800
}

// 发送:把输入交给 AI 开服页并自动发送(与 Windows setPendingAiInput 一致)。
// 注意与 Windows 相同:只判断是否为空,不 trim 后再发送内容。
function sendAi() {
  if (aiInput.value === '') return
  const text = aiInput.value
  pendingAiInput.value = text
  emitAiPending(text)
  aiInput.value = ''
  go('ai')
}
function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Enter') {
    e.preventDefault()
    sendAi()
  }
}

onMounted(() => {
  const el = rootEl.value
  if (el) {
    applyWidth(el.clientWidth)
    if (typeof ResizeObserver !== 'undefined') {
      ro = new ResizeObserver((entries) => {
        for (const en of entries) applyWidth(en.contentRect.width)
      })
      ro.observe(el)
    } else {
      window.addEventListener('resize', onResizeFallback)
    }
  }
})
function onResizeFallback() {
  if (rootEl.value) applyWidth(rootEl.value.clientWidth)
}
onBeforeUnmount(() => {
  ro?.disconnect()
  ro = null
  window.removeEventListener('resize', onResizeFallback)
})
</script>

<style scoped>
/* 只读账号说明:主页的两个大卡片(新建/管理服务器)仍然可点(那是导航),
   但创建与操作服务器需要管理员 —— 顶部一行说明,免得用户点进去才发现。 */
.readonly-notice {
  padding: 10px 12px; border-radius: 6px; margin-bottom: 12px;
  border: 1px solid var(--SystemFillColorCautionBrush, #9D5D00);
  background: var(--SystemFillColorCautionBackgroundBrush, rgba(255, 185, 0, 0.14));
}
.page.home { display: flex; flex-direction: column; height: 100%; min-height: 0; padding: 4px; }
.head { display: flex; flex-direction: column; gap: 4px; margin-bottom: 16px; flex: 0 0 auto; }

.cards-viewport {
  flex: 1 1 auto; min-height: 0; overflow: auto;
  display: flex; align-items: center; justify-content: center;
}
.cards { display: flex; gap: 24px; width: 100%; margin-block: auto; }
.cards.narrow { flex-direction: column; gap: 0; }
.cards.narrow .card-btn:first-child { margin-bottom: 12px; }

.card-btn {
  flex: 1 1 0; min-width: 0; padding: 0; background: transparent;
  border: none; border-radius: 12px; box-sizing: border-box;
  display: flex; align-items: stretch; justify-content: stretch;
  transition: transform 0.15s ease, box-shadow 0.15s ease;
}
.card-btn:hover { transform: translateY(-2px); box-shadow: 0 6px 16px rgba(0, 0, 0, 0.10); }
.card-btn:focus-visible { outline: 2px solid var(--fill-color-accent-default, #005fb8); outline-offset: 2px; }
.cards.narrow .card-btn { flex: 0 0 auto; min-height: 260px; }

.card {
  flex: 1 1 auto; box-sizing: border-box; width: 100%;
  min-height: 260px; padding: 28px; border-radius: 12px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  display: flex; flex-direction: column; justify-content: center; gap: 10px;
}
.card-icon {
  font-size: 40px; line-height: 1; text-align: left;
  font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif;
  color: var(--fill-color-accent-default, #005fb8);
}

.ai-box {
  flex: 0 0 auto; margin-top: 16px; width: 100%; align-self: center;
  display: flex; align-items: center; gap: 8px; box-sizing: border-box;
  border-radius: 8px; border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--fill-color-card-background-default, #fcfcfc);
}
.ai-label { display: flex; align-items: center; gap: 8px; margin: 0 4px 0 12px; flex: 0 0 auto; }
.ai-label .spark { fill: var(--fill-color-accent-default, #005fb8); display: block; }
.ai-input { flex: 1 1 auto; min-width: 0; margin: 8px 4px; }
.ai-send { flex: 0 0 auto; margin: 8px 8px 8px 0; }
</style>
