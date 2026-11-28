// CCGSL 通行证(CoreYun 账号)登录的读模型 —— 纯函数,可被 node 单测直接覆盖。
//
// 后端契约(只读来源):
//   backend/internal/api/coreyun_routes.go:46-56 路由表(含 login/complete)
//   backend/internal/api/coreyun_routes.go:108-170   start / status / complete 的响应形状
//   backend/internal/coreyun/service.go:213-260  phase 取值与 LoginView(含 paste_* 字段)
//   backend/internal/coreyun/paste.go           粘贴内容的解析规则与**逐条固定中文文案**
//
// 这一份 UI 同时被「AI 开服」页(三段闸门的第一段)与「云存档」页使用:
// **同一个通行证**,所以两页必须显示同一份状态文案,不能各写一套。
//
// # 为什么要有「粘贴」这条路径
//
// 面板是 WEB 应用,运维的浏览器通常在**另一台**机器上,而登录链接里的 redirect_uri 是
// 写死的 `http://127.0.0.1:<本次临时端口>/callback`(登录服务只认这个形状)⇒ 登录成功后
// 浏览器会跳到**用户自己电脑**的 127.0.0.1,那里没有监听者:页面打不开,回调一个字节都
// 到不了面板。但授权码就在地址栏里 —— 把它(或整条地址)粘回面板,面板用自己的 redirect_uri
// 原文 + 内存里的 PKCE verifier 走同一条兑换即可完成登录。**服务端零改动。**

/** 登录阶段:与 coreyun/service.go 的 Phase* 常量逐字一致。 */
export type PassportPhase =
  | 'idle'
  | 'waiting'
  | 'success'
  | 'failed'
  | 'cancelled'
  | 'timeout'
  | 'paste_available'
  | 'paste_expired'
  | (string & {})

/** isWaitingPhase:正在等浏览器回调(此时才该显示「取消登录」)。 */
export function isWaitingPhase(phase: string | undefined | null): boolean {
  return phase === 'waiting'
}

/**
 * isPastePhase:回环等待已经结束,但会话还活着 —— 用户可以把回调地址/授权码粘回来
 * 完成登录(后端 phase = paste_available)。
 */
export function isPastePhase(phase: string | undefined | null): boolean {
  return phase === 'paste_available'
}

/**
 * isLiveLoginPhase:这一轮登录**还在进行中**(需要继续按 1s 轮询、可以取消)。
 * waiting = 等浏览器回调;paste_available = 等用户粘贴。
 */
export function isLiveLoginPhase(phase: string | undefined | null): boolean {
  return isWaitingPhase(phase) || isPastePhase(phase)
}

/**
 * isSettledPhase:这一轮登录已经结束(success / failed / cancelled / timeout / paste_expired)。
 * idle 不算结束 —— 「还没开始」与「已经结束」要分开,否则首帧会闪一句"登录已取消"。
 */
export function isSettledPhase(phase: string | undefined | null): boolean {
  return phase === 'success' || phase === 'failed' || phase === 'cancelled' ||
    phase === 'timeout' || phase === 'paste_expired'
}

/**
 * needsManualUrl:要不要把登录链接交给用户手工复制。
 * 后端 browser_opened=false(无头服务器/没有 xdg-open)时登录照旧继续等待,
 * 所以必须把 login_url 显示出来,否则用户没有任何办法完成登录。
 */
export function needsManualUrl(browserOpened: boolean | undefined, loginUrl: string | undefined): boolean {
  return !!loginUrl && browserOpened !== true
}

/**
 * pasteInputVisible:要不要显示「粘贴回调地址 / 授权码」的输入框。
 *
 * 判据(按优先级):
 *   ① 登录这一轮**已经收尾**(success / failed / cancelled / timeout / paste_expired)⇒ 不显示。
 *      必须排在字段判定**之前**:后端收尾时给 paste_enabled=false,但上一次响应里的 true
 *      还留在模型里,而取消之后轮询已经停了 —— 再没有谁来纠正它。idle 不算收尾
 *      (还没开始,字段说什么是什么)。
 *   ② 后端说 `paste_enabled === true` ⇒ 显示(等待期与粘贴窗口期后端都给真);
 *   ③ 老后端(没有这个字段)但阶段已经是 `paste_available` ⇒ 仍然显示 —— 否则用户
 *      在"窗口开着"的界面上没有任何入口;
 *   ④ 其余一律不显示(还没开始/已登录)。
 */
export function pasteInputVisible(phase: string | undefined | null, pasteEnabled: boolean | undefined): boolean {
  if (isSettledPhase(phase)) return false
  if (pasteEnabled === true) return true
  return isPastePhase(phase)
}

/**
 * pasteExpiredPhase / pasteAvailablePhase 是两个**新阶段**的字面量(供调用方比对,
 * 避免各处手写字符串)。
 */
export const PASTE_AVAILABLE_PHASE = 'paste_available'
export const PASTE_EXPIRED_PHASE = 'paste_expired'

/** loginPhaseText:每个阶段给用户一句可读的话(error 是后端原话,优先显示)。 */
export function loginPhaseText(phase: string | undefined | null, error?: string): string {
  const err = (error ?? '').trim()
  switch (phase) {
    case 'waiting':
      return '正在等待浏览器完成登录…'
    case 'success':
      return '登录成功。'
    case 'failed':
      return err ? '登录失败:' + err : '登录失败,请重新发起登录。'
    case 'cancelled':
      return '已取消这次登录。'
    case 'timeout':
      return '登录等待超时,请重新发起登录。'
    case PASTE_AVAILABLE_PHASE:
      // 阶段本身只说明"回调没到本机";怎么做在下面那段粘贴说明里(含授权码有效期)。
      return '浏览器回调没有到达本机。可以粘贴回调地址完成登录(见下方说明)。'
    case PASTE_EXPIRED_PHASE:
      return '粘贴登录已超时,请重新发起登录。'
    case 'idle':
      return err || ''
    default:
      return err
  }
}

// ---------------------------------------------------------------------------
// 粘贴路径的固定文案(全部导出:单测要逐条断言它们能在 zh→en 词典里找到,
// 免得英文界面下这几句**静默**留在中文)。
// ---------------------------------------------------------------------------

/** PASTE_INSTRUCTION:粘贴方式的完整操作说明(**不含数字**,便于词典整串翻译)。 */
export const PASTE_INSTRUCTION =
  '浏览器不在这台机器上也能登录:登录成功后页面会打不开(回调地址指向本机),这没关系 —— ' +
  '把浏览器地址栏里的整条地址复制下来,粘贴到下面的输入框,再点「完成登录」。'

/**
 * PASTE_TTL_PREFIX / PASTE_TTL_SUFFIX:授权码有效期那句。
 * 秒数由**后端**给(paste_code_ttl_sec = 服务端 AuthCodeTTL 的镜像,60s),
 * 界面上单独一个节点放数字,所以这两段能各自整串进词典。
 */
export const PASTE_TTL_PREFIX = '授权码有效期很短(约'
export const PASTE_TTL_SUFFIX = '秒):请尽快粘贴;已过期就重新发起登录。'

/** PASTE_DEADLINE_LABEL / PASTE_DEADLINE_UNIT:粘贴窗口剩余时间(数字单独一个节点)。 */
export const PASTE_DEADLINE_LABEL = '粘贴窗口剩余:'
export const PASTE_DEADLINE_UNIT = '秒'
/** PASTE_EXPIRED_HINT:窗口到点之后那句(与阶段文案不同:这里要说清"再来一次")。 */
export const PASTE_EXPIRED_HINT = '粘贴窗口已经关闭,请重新发起登录。'

/** PASTE_SUBMIT_LABEL / PASTE_PLACEHOLDER:按钮与输入框。 */
export const PASTE_SUBMIT_LABEL = '完成登录'
export const PASTE_PLACEHOLDER = '把浏览器地址栏里的整条地址粘贴到这里(形如 http://127.0.0.1:端口/callback?code=…&state=…)'

/** PASTE_COPY_HINT:提醒用户"复制的是地址栏那一整条"。 */
export const PASTE_COPY_HINT = '提示:回调地址只在浏览器地址栏里;站点的页面上不会显示它。'

/**
 * pasteCodeTTLSeconds:把后端给的授权码 TTL 折成一个可显示的正整数。
 * 后端没给(老后端)时回退 60(服务端 AuthCodeTTL,authorization.go:36)。
 */
export function pasteCodeTTLSeconds(ttlSec: number | undefined): number {
  if (typeof ttlSec !== 'number' || !Number.isFinite(ttlSec) || ttlSec <= 0) return 60
  return Math.floor(ttlSec)
}

/**
 * pasteDeadlineSeconds:粘贴窗口剩余秒数(0 或负 ⇒ 视为到点,显示 0)。
 *
 * 界面把它拆成三个节点渲染(「粘贴窗口剩余:」/ 数字 / 「秒」):数字单独成节点,
 * 两段文字才能整串进 zh→en 词典 —— 拼成一整句带数字的字符串在英文界面下会静默留在中文。
 */
export function pasteDeadlineSeconds(remainingSec: number | undefined): number {
  if (typeof remainingSec !== 'number' || !Number.isFinite(remainingSec) || remainingSec <= 0) return 0
  return Math.floor(remainingSec)
}

/**
 * pasteFailureText:粘贴失败时显示哪一句。
 *
 * 优先用**本次请求**的失败原因(后端在响应体 error 里给的原话,前端已 errText 剥壳),
 * 没有就退回状态视图里记着的上一次原因(页面刷新之后仍然能看见),再没有就是空串。
 */
export function pasteFailureText(requestError?: string, viewError?: string): string {
  const a = (requestError ?? '').trim()
  if (a) return a
  return (viewError ?? '').trim()
}

/** pasteSubmitEnabled:粘贴按钮什么时候可点(不能空提交、不能在提交中重复点)。 */
export function pasteSubmitEnabled(text: string | undefined, busy: boolean | undefined): boolean {
  return !!busy ? false : (text ?? '').trim().length > 0
}

/**
 * passportSummary:已登录时的账号摘要(打码手机号 + 到期时间)。
 * 后端只回非秘密字段(phone_masked / expires_at),这里不做任何解码。
 */
export function passportSummary(phoneMasked: string | undefined, expiresAt: string | undefined): string {
  const phone = (phoneMasked ?? '').trim()
  const expires = (expiresAt ?? '').trim()
  if (!phone && !expires) return '已登录 CCGSL 通行证。'
  let out = phone ? '已登录:' + phone : '已登录 CCGSL 通行证。'
  if (expires) out += '(有效期至 ' + expires + ')'
  return out
}
