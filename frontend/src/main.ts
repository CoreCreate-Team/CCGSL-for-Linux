// 应用入口:创建 i18n 单例、挂载根组件、按语言应用 DOM 翻译。
import { createApp } from 'vue'
import App from './App.vue'
import './styles/theme.css'
import './styles/theme-override.css'
import { i18nKey } from './wui/i18n/index'
import { i18n } from './i18n'
import { applyDomI18n } from './domI18n'

document.documentElement.lang = i18n.locale
document.title = i18n.t('app.title')

const app = createApp(App)
app.provide(i18nKey, i18n)
// 组件渲染/生命周期错误兜底:生产构建下 Vue 会把出错组件的子树替换成空注释,
// 页面看起来「什么都没渲染」。这里记录到 window.__vueErr 便于排查。
app.config.errorHandler = (err, _instance, info) => {
  const text = (err instanceof Error ? err.stack || err.message : String(err)) + ' | ' + String(info)
  ;(window as unknown as { __vueErr?: string }).__vueErr = text
  console.error('[CCGSL] 组件错误:', text)
}
app.mount('#app')

// 浏览器语言为英文时,首屏即按词典翻译页面文案(登录后设置里的语言会再次覆盖)。
applyDomI18n(i18n.locale)
