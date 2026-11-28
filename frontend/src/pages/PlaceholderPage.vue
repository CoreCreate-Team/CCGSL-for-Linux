<template>
  <div class="page">
    <WinTextBlock :Text="title" FontSize="28" IsSemiBold />
    <WinTextBlock Text="该功能正在移植中,将保持与 Windows 版一致。" Opacity="0.7" Margin="0,6,0,16" />
  </div>
</template>

<script setup lang="ts">
import WinTextBlock from '../wui/WinTextBlock.vue'
defineProps<{ title?: string }>()
</script>
