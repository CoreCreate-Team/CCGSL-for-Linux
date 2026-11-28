<template>
  <div class="tool-row" data-ai-tool="running">
    <WinProgressRing :IsActive="true" :Width="14" :Height="14" />
    <svg class="icon14" width="14" height="14" viewBox="0 0 1024 1024" aria-hidden="true">
      <path :d="SPARK_PATH" stroke="none" />
    </svg>
    <span class="tool-text">{{ text }}</span>
  </div>
</template>

<script setup lang="ts">
import WinProgressRing from '../../wui/WinProgressRing.vue'

defineProps<{ text: string }>()

// 与 CardUtilsIcons.h kAiThinkingData 一致的火花路径。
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
</script>

<style scoped>
.tool-row {
  align-self: flex-start;
  display: flex;
  align-items: center;
  gap: 8px;
  max-width: 600px;
  padding: 6px 12px;
  border-radius: 8px;
  box-sizing: border-box;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.tool-row .icon14 {
  fill: var(--fill-color-accent-default, #005fb8);
  flex: 0 0 auto;
}
.tool-text {
  font-size: 11px;
  color: var(--text-secondary, rgba(0, 0, 0, 0.62));
  word-break: break-word;
}
</style>
