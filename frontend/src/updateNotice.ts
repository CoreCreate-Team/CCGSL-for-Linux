// updateNotice.ts —— 自更新「完成态」文案的解析(纯函数,便于 node 单测)。
//   - 认得出结论:主行保留原有中文语气(不把后端整句塞进主行),结论单独一行;
//   - 认不出结论(后端换了措辞、或 message 为空):主行直接回显后端原文 ——
//     宁可话多,也不能让"校验方式"这件事被一句笼统的"更新完成"盖过去。
//
// 判定顺序:先看「未校验」再看「已校验」。两者同时出现时按未校验示警(fail-safe:
// 不确定就示警,不能因为文案里恰好也有"已校验"三个字就宣布校验通过)。

export type UpdateVerification = 'verified' | 'unverified' | 'unknown'

export interface UpdateDoneView {
  main: string
  notice: string
  tone: 'ok' | 'warn'
  verification: UpdateVerification
  version: string
}

export const UPDATE_DONE_MAIN = '更新完成,请重启 CCGSL 以完成更新。'

export const UPDATE_UNVERIFIED_NOTICE = '未校验(官方未提供校验信息)'

export const UPDATE_VERIFIED_NOTICE = '已校验安装包完整性'

const VERSION_RE = /已更新到\s*([^\s()（）,,。]+)/

/** parseUpdateDoneMessage 把后端完成态状态文案解析成界面要展示的两行。 */
export function parseUpdateDoneMessage(raw: string): UpdateDoneView {
  const message = (raw || '').trim()
  const version = (message.match(VERSION_RE)?.[1] ?? '').trim()
  if (message.includes('未校验')) {
    return {
      main: UPDATE_DONE_MAIN, notice: UPDATE_UNVERIFIED_NOTICE,
      tone: 'warn', verification: 'unverified', version,
    }
  }
  if (message.includes('已校验')) {
    return {
      main: UPDATE_DONE_MAIN, notice: UPDATE_VERIFIED_NOTICE,
      tone: 'ok', verification: 'verified', version,
    }
  }
  // 认不出校验结论:如实回显后端原文(套用"更新完成"会掩盖校验状态)。
  return {
    main: message || UPDATE_DONE_MAIN, notice: '',
    tone: 'warn', verification: 'unknown', version,
  }
}

export function updateVersionText(view: UpdateDoneView): string {
  return view.version ? `已更新到 ${view.version}` : ''
}
