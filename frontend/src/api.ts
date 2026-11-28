import { useI18n } from './wui/i18n/index'
import { sharedEvents } from './sharedEvents'
import { emitForbidden, emitUnauthorized } from './windowEvents'

// 后端 REST 封装:与 Windows 版行为对齐的最小客户端。
export interface Core {
  name: string
  type: string
  description: string
  homepage: string
  icon: string
  category: string
  deprecated: boolean
}

export interface Build {
  build: string
  file: string
  size: number
  url: string
}

export interface ServerRecord {
  name: string
  server_type: string
  mc_version: string
  core_file_name: string
  java_path: string
  min_memory: number
  max_memory: number
  output_decoding: string
  input_encoding?: string
  args?: string[]
  stop_commands?: string[]
  running: boolean
  restart_when_crashed: boolean
  mc_server?: boolean
}

// 必须把后端的可读原因一起带出去(换了访问地址时后端回「检测到不同的访问地址,请重新登录」),
// 登录页要原样显示,而不是让用户对着一张空页面发呆。
function notifyUnauthorized(message: string) {
  emitUnauthorized(message)
}

// 权限不足的权威兜底:页面用 canWrite 隐藏写控件,但角色可能**在登录后**被管理员改掉
// (降级),此时隐藏的控件并不存在、用户的旧页面还能点。后端对普通用户的写接口一律回
// 403 «需要管理员权限»,这里必须在**共享传输层**广播出去 —— 各调用点的
// `.catch(() => {})` 会把它吞掉,那就成了"点了没反应/看着像保存成功"。
function notifyForbidden(message: string) {
  try {
    emitForbidden(message)
  } catch {
  }
}

async function readError(resp: Response, silent401 = false): Promise<string> {
  const body = await resp.json().catch(() => null)
  const msg = (body as { error?: string } | null)?.error ?? `HTTP ${resp.status}`
  if (resp.status === 401 && !silent401) notifyUnauthorized(msg)
  if (resp.status === 403 && msg === '需要管理员权限') notifyForbidden(msg)
  return msg
}

// 后端对普通用户的写接口使用的可读原因。任何"本地就判定该写操作不会被允许"的路径
// (如 settings.ts 的本地开关写入)都复用这一个常量与同一个事件出口,避免出现第二套措辞。
export const ADMIN_REQUIRED_ERROR = '需要管理员权限'

export function forbidden(message: string = ADMIN_REQUIRED_ERROR): string {
  notifyForbidden(message)
  return message
}

// silent401:401 只抛错、不广播「会话失效」。首次使用的引导页要读 /api/system/datadir
// (该路由只在「还没有管理员账户」时对外开放),账户一旦存在它就 401 —— 那是初始化窗口
// 已经关闭,不是会话被拒;广播出去会让「退出登录」显示成「未登录或会话已过期」。
export interface ApiGetOptions {
  silent401?: boolean
}

export async function apiGet<T>(path: string, opts?: ApiGetOptions): Promise<T> {
  const resp = await fetch(path, { headers: { 'X-CCGSL-Client': 'web' } })
  if (!resp.ok) throw new Error(await readError(resp, opts?.silent401 === true))
  return resp.json() as Promise<T>
}

export async function apiPost<T>(path: string, body?: unknown): Promise<T> {
  const resp = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-CCGSL-Client': 'web' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (!resp.ok) throw new Error(await readError(resp))
  return resp.json() as Promise<T>
}

export async function apiDelete(path: string): Promise<void> {
  const resp = await fetch(path, {
    method: 'DELETE',
    headers: { 'X-CCGSL-Client': 'web' },
  })
  if (!resp.ok) throw new Error(await readError(resp))
}

//
// 必须用 XMLHttpRequest:fetch 拿不到上传进度(upload 的 progress 事件只有 XHR 有),
// Content-Type 也不要手写 —— multipart 的 boundary 必须由浏览器生成。

export interface UploadedItem {
  id: string
  name: string
  path: string
  dir?: string
  size: number
  kind: string
  is_dir: boolean
  created_at: number
  sha256?: string
  entries?: number
}

export type UploadProgress = (loaded: number, total: number) => void

// 上传失败文案:后端返回的是可直接展示的中文 error,原样带出去;
function uploadErrorText(status: number, body: unknown): string {
  const msg = (body as { error?: string } | null)?.error ?? ''
  if (status === 401) return '未登录,请先登录'
  return msg || `HTTP ${status}`
}

function postForm(url: string, form: FormData, onProgress?: UploadProgress): Promise<UploadedItem> {
  return new Promise<UploadedItem>((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', url, true)
    // 与 apiGet/apiPost 同一套会话 Cookie(同源),带上客户端标识头。
    xhr.withCredentials = true
    xhr.setRequestHeader('X-CCGSL-Client', 'web')
    if (onProgress) {
      xhr.upload.onprogress = (ev: ProgressEvent) => {
        onProgress(ev.loaded, ev.lengthComputable ? ev.total : 0)
      }
    }
    xhr.onload = () => {
      let body: unknown = null
      try {
        body = xhr.responseText ? JSON.parse(xhr.responseText) : null
      } catch {
        body = null
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        if (body !== null && typeof body === 'object') resolve(body as UploadedItem)
        else reject(new Error('上传响应无法解析'))
        return
      }
      if (xhr.status === 401) {
        // 外壳不存在时(非浏览器环境)不能让通知失败把 reject 吞掉:那样上传会永远卡在进度行。
        try { notifyUnauthorized(uploadErrorText(xhr.status, body)) } catch {  }
      }
      reject(new Error(uploadErrorText(xhr.status, body)))
    }
    xhr.onerror = () => reject(new Error('网络错误,上传未完成'))
    xhr.onabort = () => reject(new Error('上传已取消'))
    xhr.send(form)
  })
}

export function apiUploadFile(file: File, kind: string, onProgress?: UploadProgress): Promise<UploadedItem> {
  const form = new FormData()
  form.append('file', file, file.name)
  if (kind) form.append('kind', kind)
  return postForm('/api/upload', form, onProgress)
}

// 压缩包上传:后端解压成目录后返回目录路径。kind 为 folder(默认)| pack。
export function apiUploadArchive(file: File, kind: string, onProgress?: UploadProgress): Promise<UploadedItem> {
  const form = new FormData()
  form.append('file', file, file.name)
  if (kind) form.append('kind', kind)
  return postForm('/api/upload/archive', form, onProgress)
}

// 文件夹上传(input[webkitdirectory]):paths 与 files 顺序一一对应,
// 传的是每个文件的相对路径(webkitRelativePath),后端据此还原目录结构。
export function apiUploadFolder(
  files: File[],
  paths: string[],
  name: string,
  onProgress?: UploadProgress,
): Promise<UploadedItem> {
  const form = new FormData()
  for (const f of files) form.append('files', f, f.name)
  form.append('paths', JSON.stringify(paths))
  if (name) form.append('name', name)
  return postForm('/api/upload/folder', form, onProgress)
}

export async function apiListUploads(): Promise<UploadedItem[]> {
  const r = await apiGet<{ items: UploadedItem[] }>('/api/uploads')
  return r.items ?? []
}

export async function apiDeleteUpload(id: string): Promise<void> {
  await apiDelete(`/api/uploads/${encodeURIComponent(id)}`)
}

//
// 不每窗口直连一条 SSE:改为交给 sharedEvents 的同源多窗口共享 hub(BroadcastChannel 选主 ——
// 整个浏览器只有 leader 窗口持有 GET /api/servers/events 这一条全局流,其余窗口靠广播收同一份事件)。
export function subscribeEvents(
  name: string,
  onData: (text: string) => void,
  onReplace?: (text: string) => void,
): () => void {
  return sharedEvents.subscribeServer(name, (f) => {
    if (typeof f.text !== 'string' || f.text === '') return
    if (f.replace && onReplace) { onReplace(f.text); return }
    onData(f.text)
  })
}

export function tr(key: string): string {
  const { t } = useI18n()
  return t(key)
}
