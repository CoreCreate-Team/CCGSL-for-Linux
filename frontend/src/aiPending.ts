// 跨页面/跨窗口待处理的 AI 状态(唯一来源):
//  1. pendingAiInput:主页 AI 框 → AI 开服页自动发送(对应 Windows 的 setPendingAiInput);
//     localStorage 键由**主窗口**消费掉(那是给写入方"已被接手"的回执),内容暂存在这里,
//     供 AI 页挂载时显示一句提示并立即清空(与键的"读一次就删"同一语义)。
import { ref } from 'vue'
import type { PendingAiAnalyze } from './pageKeys'

export const pendingAiInput = ref('')

export const pendingAiAnalyze = ref<PendingAiAnalyze | null>(null)
