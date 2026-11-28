//
// 不写进 frontend/src/strings/**:那是 scripts/gen_i18n_dict.py 从桌面端 CCGSLI18n.cpp
// 生成的词典,而 domI18n 只能替换「词典里已有的整串」,新增中文串在英文模式下会保持中文。
// 这里只兜底本页新增的那几条;locale 从组件库的 i18n 单例读,随语言切换响应式更新。
import { computed, type ComputedRef } from 'vue'
import { useI18n } from '../../wui/i18n'

export interface AiStrings {
  clearChat: string
  clearChatTip: string
  subtitle: string
  tryAsking: string
  suggestServers: string
  suggestLogs: string
  suggestAddon: string
  suggestCreate: string
  inputPlaceholder: string
  sending: string
  thinking: string
  toolCalling: (name: string) => string
  copyCodeDone: string
  roleUser: string
  roleAssistant: string
  // —— 操作卡 / 方案卡的按钮与说明 ——
  // 文案必须与后端当前的门禁语义一致(backend/internal/ai/tools.go 的 cardKind +
  // ai/naming.go 的 toolGateOf):两种卡的授权范围**都只是卡里列出的那几步**,
  // 且是一次性的;高风险工具(start_server / install_core / delete_* / write_server_file…)
  // 一律要单独点一次,一句「同意」不算。
  acceptOpTask: string
  acceptOpConfirm: string
  acceptPlan: string
  cardHintTask: string
  cardHintConfirm: string
  grantTitle: string
  grantNote: string
}

const zh: AiStrings = {
  clearChat: '清空对话',
  clearChatTip: '清空本机保存的聊天记录',
  subtitle: '使用你配置的 AI 服务 · 建服 / 装插件这类写操作按需授权,高风险动作(启停服务器、装核心、删改文件等)永远逐次确认',
  tryAsking: '可以这样问:',
  suggestServers: '我现在有哪些服务器?哪台在跑?',
  suggestLogs: '帮我看看服务器的日志有没有报错',
  suggestAddon: '给服务器装一个领地和经济插件',
  suggestCreate: '用 Paper 1.20.1 建一台叫 demo 的服务器(4G 内存)',
  inputPlaceholder: '说点什么…(Enter 发送,Shift+Enter 换行)',
  sending: '发送中…',
  thinking: 'AI 思考中…',
  toolCalling: (name: string) => `调用 ${name} 工具中…`,
  copyCodeDone: '已复制',
  roleUser: '你',
  roleAssistant: 'AI 助手',
  acceptOpTask: '同意并执行',
  acceptOpConfirm: '确认执行(高风险)',
  acceptPlan: '同意并安装',
  cardHintTask: '这张卡里是可以直接执行的写操作(建服 / 装插件 / 改配置这类)。点「同意并执行」只执行卡里列出的这些步骤,执行完这条授权就失效;AI 之后如果再提出别的写操作,会重新出一张卡等你确认。',
  cardHintConfirm: '这张卡里有高风险步骤(启动 / 停止服务器、安装或更换服务端核心、安装 Java、删除或改写服务器文件、下发控制台命令、修改设置等)。一句「同意」不会放行它们,必须在这里点一次确认;确认后也只执行卡里列出的这些步骤,不会顺带放开其他操作。',
  grantTitle: '本轮已获授权的写操作:',
  grantNote: '授权只覆盖上面列出的操作,执行完或本轮结束即失效;高风险操作仍需单独确认。',
}

const en: AiStrings = {
  clearChat: 'Clear chat',
  clearChatTip: 'Clear the chat history saved on this machine',
  subtitle: 'Uses the AI service you configured · write actions such as creating servers or installing add-ons are approved as needed, while high-risk actions (starting or stopping servers, installing cores, deleting or rewriting files) always ask each time',
  tryAsking: 'Try asking:',
  suggestServers: 'Which servers do I have, and which one is running?',
  suggestLogs: 'Check the server log for errors',
  suggestAddon: 'Install a land-claim and economy plugin on my server',
  suggestCreate: 'Create a server called demo on Paper 1.20.1 (4G RAM)',
  inputPlaceholder: 'Say something… (Enter to send, Shift+Enter for a new line)',
  sending: 'Sending…',
  thinking: 'AI is thinking…',
  toolCalling: (name: string) => `Calling ${name}…`,
  copyCodeDone: 'Copied',
  roleUser: 'You',
  roleAssistant: 'AI assistant',
  acceptOpTask: 'Approve and run',
  acceptOpConfirm: 'Confirm (high risk)',
  acceptPlan: 'Approve and install',
  cardHintTask: 'This card lists write actions that can run directly (creating servers, installing add-ons, editing config and the like). "Approve and run" performs only the steps listed on this card, and the approval expires right after; if the AI proposes another write action later, a new card will wait for your confirmation.',
  cardHintConfirm: 'This card contains high-risk steps (starting / stopping a server, installing or switching the server core, installing Java, deleting or rewriting server files, sending console commands, changing settings, and so on). A chat reply saying "ok" will not authorise them - you must confirm here; even then only the steps listed on this card run, and nothing else is opened up.',
  grantTitle: 'Write actions approved for this turn:',
  grantNote: 'The approval covers only the actions listed above and expires once they run or when the turn ends; high-risk actions still ask separately.',
}

export function useAiStrings(): ComputedRef<AiStrings> {
  const i18n = useI18n()
  return computed(() => (i18n.locale === 'zh-CN' ? zh : en))
}
