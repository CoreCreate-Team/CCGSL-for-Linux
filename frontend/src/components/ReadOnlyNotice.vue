<template>
  <!-- 只读账号(role=user)的写权限说明:普通用户在整页都是写操作的页面上看不到写控件,
       必须有一行解释"为什么少了入口",否则页面看起来像坏了。
       文案与配色都跟设置页同一份(共享判定见 auth.ts 的 canWrite)。 -->
  <div v-if="!canWrite" class="readonly-notice" data-readonly-notice="1">
    <WinTextBlock :Text="Text" FontSize="12" TextWrapping="Wrap" />
  </div>
</template>

<script setup lang="ts">
import WinTextBlock from '../wui/WinTextBlock.vue'
import { canWrite } from '../auth'

withDefaults(defineProps<{ Text?: string }>(), {
  Text: '当前账号为只读;写操作(创建、安装、启停、修改)需要管理员。',
})
</script>

<style scoped>
.readonly-notice {
  padding: 10px 12px; border-radius: 6px; margin-bottom: 12px;
  border: 1px solid var(--SystemFillColorCautionBrush, #9D5D00);
  background: var(--SystemFillColorCautionBackgroundBrush, rgba(255, 185, 0, 0.14));
}
</style>
