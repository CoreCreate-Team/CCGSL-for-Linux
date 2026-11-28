import { createI18n } from './wui/i18n/index'
import { appResources } from './strings'
import { applyDomI18n } from './domI18n'

export const i18n = createI18n(navigator.language, appResources)

export const t = i18n.t

// 切换语言:更新组件库文案 + 触发 DOM 翻译器(把页面里的中文按词典替换)。
export const setLocale = (locale: string) => {
  i18n.setLocale(locale)
  applyDomI18n(i18n.locale)
}
