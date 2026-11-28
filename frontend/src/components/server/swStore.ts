// swStore.ts — 服务器详情窗口(外壳 + 六个页签子组件)之间的共享契约。
import { inject, type InjectionKey } from 'vue'
import type { ServerRecord } from '../../api'
import type { ConfigMeta } from './configLabels'

export interface AddonRow {
  name: string; version: string; file: string; path: string; disabled: boolean; is_mod: boolean
}
export interface ProcPoint { t: number; cpu: number; mem_mb: number; mem_pct: number }
export interface SysPoint { t: number; cpu: number; mem_mb: number; mem_pct: number; down: number; up: number }
export interface LiveSample { cpu: number; memMb: number; memPct: number; netDown: number; netUp: number }
export type ServerRecordEx = ServerRecord & { memory_unit?: string; appid?: string; ports?: number[] }
export interface TaskExtra { interval_seconds?: number; run_at?: number; executed?: boolean; next_due?: number }
export interface TaskView {
  id: string; name: string; server_name: string; type: string; cron: string; pattern: string
  action: string; value: string; enabled: boolean; trigger_text: string; action_text: string
  next_run?: number; last_run?: number; executed?: boolean; interval_seconds?: number; run_at?: number
  extra_data?: TaskExtra
}
export interface EggVariable {
  name?: string; description?: string; env_variable?: string; default_value?: string
  user_viewable?: boolean; user_editable?: boolean
}
export interface SteamGame {
  key?: string; name_cn?: string; name_en?: string; appid?: string
  program?: string; args?: string[]; variables?: EggVariable[]
}
export interface EggVarRow { label: string; desc: string; env: string; editable: boolean; value: string }
export interface JavaEntry { path: string; version: string; major: number }

// 「编辑配置文件」页签的根加载入口:外壳在切页 / 首屏挂载的**同一时刻**调用它
// (拆分前这两处是外壳直接调 navFiles('')),所以不能改由子组件自己在 mounted 里加载,
// 否则请求会跑到 /api/servers 前面去,接口序列就变了。
//
// loadRoot 必须保证「加载出来的列表属于当前服务器」:窗口被就地改到另一台服时
// (#/server/A → #/server/B),旧实现只在「列表为空」时才加载 —— 列表非空就什么都不做,
// 于是列表还是 A 的、写入目标已经是 B,点一行/点保存都是错目标读写。
// reset 由外壳在改 hash 的那一帧(任何 await 之前)调用:立刻清掉属于上一台服的
// 列表/目录树/已打开文件,不给「列表还留在屏幕上」留任何时间窗。
export interface SwFilesBridge { loadRoot: () => void; reset: () => void }

export interface SwStore {
  tab: string
  tabs: { Tag: string; Icon: string; Content: string }[]

  name: string
  activeName: string
  rec: ServerRecordEx | null
  dirPath: string
  loadError: string

  status: string
  busyOp: boolean
  lastOpError: string
  dlgOpError: { title: string; message: string } | null

  runtimeState: string
  runtimeReason: string
  restartPending: boolean
  autoRestartCount: number
  runtimeText: string
  runtimeColor: string | undefined
  restartBadge: string
  restartTitle: string
  runtimeErrorText: string

  serverType: string
  isCustom: boolean
  isSteam: boolean
  isJava: boolean
  hasMcFeatures: boolean
  simpleType: boolean
  pluginServer: boolean
  scriptLaunched: boolean
  serverLogoGlyph: string

  props: Record<string, string>
  configMeta: Record<string, ConfigMeta>
  configOrder: string[]

  procAlive: boolean
  procHist: ProcPoint[]
  netHist: SysPoint[]
  live: LiveSample
  players: string[]
  avatarFailed: string[]
  addons: AddonRow[]
  addonBusy: string
  steamPorts: string
  steamRcon: string

  consoleLines: string[]
  streamNotice: string

  aiText: string
  aiBusy: boolean
  aiOp: { id: string; title: string; summary: string } | null

  setName: string
  setJavaIndex: number
  javaList: JavaEntry[]
  setMinMem: number
  setMaxMem: number
  setMemUnit: 'M' | 'G'
  setJvmArgs: string
  setStopCommands: string
  setRestartOnCrash: boolean
  setOutIndex: number
  setInIndex: number
  corePathBox: string
  newCorePath: string
  deleteOldCore: boolean
  eggGame: SteamGame | null
  eggGameName: string
  eggVars: EggVarRow[]

  tasks: TaskView[]

  difficultyIndex: number

  loadRecord: () => Promise<void>
  retryLoad: () => void
  refreshSettings: () => Promise<void>
  refreshRuntime: () => Promise<void>
  waitRuntime: (want: 'running' | 'stopped', tries?: number, delay?: number, aborted?: () => boolean) => Promise<void>
  toggleRun: () => Promise<void>
  stopFromConsole: (title: string, force: boolean) => Promise<void>
  killServer: () => Promise<void>
  setProp: (key: string, value: string) => void
  saveProps: () => Promise<void>
  loadAddons: () => Promise<void>
  toggleAddon: (a: AddonRow) => Promise<void>
  avatarUrl: (p: string) => string
  onAvatarError: (p: string) => void
  loadJavaList: () => Promise<void>
  loadEggConfig: () => Promise<void>
  resolveEggArgs: () => string[]
  loadTasks: () => Promise<void>
  appendConsole: (line: string) => void
  sendCommand: (line: string) => Promise<boolean>
  ensureRunning: () => Promise<boolean>
  syncDifficulty: () => void
  nameRefUpdate: (name: string) => void

  files: SwFilesBridge | null
  registerFiles: (b: SwFilesBridge) => void

  registerConsoleScroll: (fn: (() => void) | null) => void
}

export const SW_STORE: InjectionKey<SwStore> = Symbol('ccgsl-sw-store')

export const ENCODINGS = ['utf-8', 'GB18030', 'ansi', 'utf-16le', 'utf-16be']
export const INPUT_ENCODINGS = ['follow', 'utf-8', 'GB18030', 'ansi', 'utf-16le', 'utf-16be']
export const MEMORY_UNITS = ['M', 'G']

export function useSwStore(): SwStore {
  const store = inject(SW_STORE)
  if (!store) throw new Error('useSwStore: 组件必须挂在 ServerWindowPage 内部(未注入 sw-store)')
  return store
}
