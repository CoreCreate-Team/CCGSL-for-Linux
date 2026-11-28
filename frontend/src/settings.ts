// 启动器设置(与 Windows 版 CCGSL_Config.json 同构:组 → 键 → 值)。
import { reactive } from 'vue'
import { apiGet, apiPost, forbidden } from './api'
import { canWrite } from './auth'
import { setLocale } from './i18n'

type Group = Record<string, unknown>
export type SettingsRoot = Record<string, Group>

export const settings = reactive<{ loaded: boolean; root: SettingsRoot }>({
  loaded: false,
  root: {},
})

const pending = new Map<string, number>()

export async function loadSettings() {
  const root = await apiGet<SettingsRoot>('/api/settings')
  settings.root = root ?? {}
  settings.loaded = true
  applyTheme()
  applyLanguage()
  return settings.root
}

export function group(name: string): Group {
  if (!settings.root[name]) settings.root[name] = {}
  return settings.root[name]
}

export function get<T>(groupName: string, key: string, def: T): T {
  const v = group(groupName)[key]
  return (v === undefined || v === null ? def : v) as T
}

export function getStr(groupName: string, key: string, def = ''): string {
  const v = group(groupName)[key]
  return typeof v === 'string' ? v : def
}

export function getBool(groupName: string, key: string, def = false): boolean {
  const v = group(groupName)[key]
  return typeof v === 'boolean' ? v : def
}

export function getNum(groupName: string, key: string, def = 0): number {
  const v = group(groupName)[key]
  return typeof v === 'number' ? v : def
}

// 普通用户是只读的:本地不许改,也不发这个必然 403 的写请求。
// 以前这里 `void apiPost(…).catch(() => {})`:面板上的开关会当场翻过去,后端却什么都没写,
// 刷新才发现"没保存" —— 静默假成功。现在走与后端 403 同一条可见出口(见 api.ts),
// 并且**不改动**本地配置树,开关状态保持真实值。
function writeBlocked(): boolean {
  if (canWrite.value) return false
  forbidden()
  return true
}

export function set(groupName: string, key: string, value: unknown) {
  if (writeBlocked()) return
  group(groupName)[key] = value
  void apiPost('/api/settings', { [groupName]: { [key]: value } }).catch(() => {})
}

export function setDebounced(groupName: string, key: string, value: unknown) {
  if (writeBlocked()) return
  group(groupName)[key] = value
  const id = `${groupName}.${key}`
  const old = pending.get(id)
  if (old !== undefined) window.clearTimeout(old)
  pending.set(
    id,
    window.setTimeout(() => {
      pending.delete(id)
      void apiPost('/api/settings', { [groupName]: { [key]: value } }).catch(() => {})
    }, 400),
  )
}

export function applyTheme() {
  const mode = getNum('QFluentWidgets', 'ThemeMode', 2)
  const el = document.documentElement
  if (mode === 0) el.dataset.theme = 'light'
  else if (mode === 1) el.dataset.theme = 'dark'
  else delete el.dataset.theme
}

export function applyLanguage() {
  const lang = getStr('Software', 'language', 'zh_CN')
  setLocale(lang.startsWith('en') ? 'en-US' : 'zh-CN')
}

export function setLanguage(lang: 'zh_CN' | 'en_US') {
  set('Software', 'language', lang)
  applyLanguage()
}

export function setThemeMode(mode: number) {
  set('QFluentWidgets', 'ThemeMode', mode)
  applyTheme()
}
