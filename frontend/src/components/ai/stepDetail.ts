// stepDetail.ts — 「AI 执行步骤(本轮)」面板里**工具结果**的读法(纯函数,可单测)。
//
// 为什么需要它:面板把后端 StepEvent.detail 原样显示,而后端的 stepDetail
// (backend/internal/ai/tools.go:15)只认 file / core_file_name / dest / dir / message /
// status 这几个键,**认不出来就回退成工具返回的原始 JSON 文本** ——
// 于是用户看到的是 `{"ok":true,"bytes":32,…}` 这种机器话(如 write_server_file 返回
// 的 {"ok":true,"path":"…","bytes":37};字段名是 path/bytes,不在后端白名单里)。
//   · backend/internal/ai/tools.go     stepDetail  —— error 优先;键优先序;整行 200 上限;
//   · backend/internal/ai/opvalue.go   humanValue / compactText —— 布尔「是/否」、
//     数组「a、b」、对象「k=v、k=v」、单值 72 字符留头尾;
//
// 与后端**有意不同**的一处:后端 truncate(model.go:18)按**字节**切(s[:n]),中文会被
// 切成乱码;这里一律按**字符**(码点)切 —— 这是之前修过的老问题,不能再犯。
//
// 本模块不 import 任何东西:与 failedSteps.ts 一样,要能被 `node *.test.mjs` 直接跑
// (Node 的 ESM 不认无扩展名的相对导入)。需要复用既有格式化时由调用方注入,
// 例如 AiStepList.vue 把 components/server/serverFormat.ts 的 fmtBytes 传进来。

/** 整行上限(字符数):与后端 stepDetail 的 truncate(_, 200) 同量级。 */
export const STEP_DETAIL_MAX_RUNES = 200
/** 单个值上限(字符数):与后端 opvalue.go 的 opValMaxRunes 一致。 */
export const STEP_VALUE_MAX_RUNES = 72
/** 单值留头尾时的头部长(与后端 compactText 的 head 一致)。 */
const VALUE_HEAD_RUNES = 26
/** 数组/嵌套对象的元素上限:再读下去就只是噪音,超过的部分折成「…等 N 项」。 */
const MAX_LIST_ITEMS = 8

export interface StepDetailOptions {
  /** 字节数格式化(复用既有实现:components/server/serverFormat.ts 的 fmtBytes)。 */
  formatBytes?: (n: number) => string
}

/** 与 components/server/serverFormat.ts 的 fmtBytes 同一规则(调用方通常会注入那一个)。 */
function defaultFormatBytes(n: number): string {
  if (n >= 1024 * 1024) return (n / 1024 / 1024).toFixed(1) + ' MB'
  if (n >= 1024) return Math.round(n / 1024) + ' KB'
  return n + ' B'
}

// opKeyLabels(backend/internal/ai/opvalue.go:22)的词条逐条搬过来;带「结果侧」注释的
// 几条是前端补的 —— 工具**返回**里的字段(ok/bytes/updated/tasks…)后端那张表里没有。
const STEP_KEY_LABELS: Record<string, string> = {
  // —— 结果侧(前端补:后端参数词表里没有的返回字段) ——
  ok: '结果', error: '错误', message: '消息', status: '状态', warning: '提示',
  bytes: '大小', size: '大小', updated: '修改', count: '数量', total: '总数',
  items: '条目', entries: '条目', files: '文件', servers: '服务器', tasks: '任务',
  dest: '目标', dir: '目录', reused: '复用', installed: '已安装',
  // —— 与后端 opKeyLabels 逐条一致 ——
  server_name: '服务器', name: '服务器', new_name: '改名为',
  id: 'id', query: '搜索', name_query: '名称', slug: 'slug',
  loader: '加载器', server_type: '类型', type: '类型',
  mc_version: 'MC 版本', game_version: '游戏版本',
  min_memory_mb: '最小内存', max_memory_mb: '最大内存',
  min_memory: '最小内存', max_memory: '最大内存', memory_mb: '内存',
  major: 'Java 版本', build: '构建号',
  path: '路径', file: '文件', file_name: '文件名',
  core_file_name: '核心文件', core_file: '核心文件',
  from: '源文件', to: '目标',
  command: '命令', content: '内容',
  settings: '设置项', properties: '设置项', applied: '已应用', restart: '改完重启', restarted: '改完重启',
  zip_path: '整合包', url: '下载地址', source: '来源', category: '分类',
  version_id: '版本', version_key: '版本', world: '存档',
  game: '游戏', appid: 'AppID', max_mb: '大小上限(MB)',
  cron: 'cron', interval_seconds: '间隔(秒)', run_at: '执行时间',
  action: '动作', pattern: '匹配', value: '值',
  java_path: 'Java 路径', output_decoding: '输出编码',
  accept_eula: '同意 EULA', bedrock_version: '基岩版版本',
  bedrock_download_source: '基岩版下载源', lines: '行数',
}

// 键的展示顺序:先「结果」(成败/状态 —— 排在头上,长内容被截断时也不会把它切掉),
// 再「操作对象」(与后端 opDetailPreferred(opsummary.go:238)同一套次序),
// 再「度量」(数量/字节),其余(定时/设置/清单/id…)按字典序兜底 ——
// 同一个调用每次渲染结果一致(后端 detailOrder 同款做法)。
const STEP_KEY_ORDER = [
  'ok', 'error', 'status', 'message', 'warning',
  'server_name', 'name', 'new_name', 'query', 'name_query', 'slug',
  'loader', 'server_type', 'type', 'mc_version', 'game_version', 'version_key', 'version_id',
  'major', 'build', 'java_path',
  'path', 'file', 'file_name', 'core_file_name', 'core_file', 'dir', 'dest', 'from', 'to',
  'zip_path', 'url', 'source', 'category', 'game', 'appid', 'world', 'content',
  'updated', 'count', 'total', 'bytes', 'size',
  'id', 'settings', 'properties', 'applied', 'restart', 'restarted', 'cron', 'interval_seconds', 'run_at',
  'action', 'pattern', 'command', 'value', 'output_decoding', 'accept_eula',
  'bedrock_version', 'bedrock_download_source', 'max_mb', 'lines',
  'files', 'servers', 'tasks', 'items', 'entries', 'installed', 'reused',
]

function emptyValue(v: unknown): boolean {
  if (v === null || v === undefined) return true
  if (typeof v === 'string') return v.trim() === ''
  if (Array.isArray(v)) return v.length === 0
  if (typeof v === 'object') return Object.keys(v as object).length === 0
  return false
}

function runeLen(s: string): number {
  return Array.from(s).length
}

function runes(s: string): string[] {
  return Array.from(s)
}

function flatten(s: string): string {
  return s.replace(/[\s\u00a0\u3000]+/g, ' ').trim()
}

function dropReplacementChars(s: string): string {
  return s.replace(/\uFFFD/g, '')
}

function truncateRunes(s: string, max = STEP_DETAIL_MAX_RUNES): string {
  const r = runes(s)
  if (r.length <= max) return s
  return r.slice(0, max - 1).join('') + '…'
}

function compactValue(s: string, max = STEP_VALUE_MAX_RUNES): string {
  const flat = flatten(s)
  const r = runes(flat)
  if (r.length <= max) return flat
  return r.slice(0, VALUE_HEAD_RUNES).join('') + '…' +
    r.slice(r.length - (max - VALUE_HEAD_RUNES - 1)).join('')
}

function keyLabel(k: string): string {
  return STEP_KEY_LABELS[k] ?? k
}

function orderKeys(keys: string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const k of STEP_KEY_ORDER) {
    if (keys.includes(k) && !seen.has(k)) { seen.add(k); out.push(k) }
  }
  const rest = keys.filter((k) => !seen.has(k)).sort()
  return out.concat(rest)
}

export function humanResultValue(v: unknown, opts: StepDetailOptions = {}): string {
  if (v === null || v === undefined) return ''
  if (typeof v === 'string') return compactValue(v)
  if (typeof v === 'boolean') return v ? '是' : '否'
  if (typeof v === 'number') return String(v)
  if (Array.isArray(v)) {
    const items = v.map((it) => humanResultValue(it, opts)).filter((s) => s !== '')
    return joinItems(items)
  }
  if (typeof v === 'object') {
    const obj = v as Record<string, unknown>
    const items = Object.keys(obj).sort()
      .filter((k) => !emptyValue(obj[k]))
      .map((k) => `${k}=${humanResultValue(obj[k], opts)}`)
    return joinItems(items)
  }
  return compactValue(String(v))
}

function joinItems(items: string[]): string {
  if (items.length === 0) return ''
  if (items.length <= MAX_LIST_ITEMS) return items.join('、')
  return items.slice(0, MAX_LIST_ITEMS).join('、') + `…等 ${items.length} 项`
}

function resultFieldValue(key: string, v: unknown, opts: StepDetailOptions): string {
  if (key === 'ok' && typeof v === 'boolean') return v ? '成功' : '失败'
  if ((key === 'bytes' || key === 'size') && typeof v === 'number') {
    return (opts.formatBytes ?? defaultFormatBytes)(v)
  }
  if ((key === 'updated' || key === 'count' || key === 'total') && typeof v === 'number') {
    return `${v} 项`
  }
  return humanResultValue(v, opts)
}

function objectPairs(obj: Record<string, unknown>, opts: StepDetailOptions): string {
  const keys = orderKeys(Object.keys(obj)).filter((k) => !emptyValue(obj[k]))
  if (keys.length === 0) return ''
  return keys.map((k) => `${keyLabel(k)} ${resultFieldValue(k, obj[k], opts)}`).join('，')
}

function tryJson(text: string): { ok: boolean; value?: unknown } {
  const t = text.trim()
  const head = t[0]
  if (!(head === '{' || head === '[' || head === '"' ||
        /^(-?\d|true|false|null)/.test(t))) {
    return { ok: false }
  }
  try {
    return { ok: true, value: JSON.parse(t) }
  } catch {
    return { ok: false }
  }
}

function looksJsonLike(text: string): boolean {
  const t = text.trim()
  return t.startsWith('{') || t.startsWith('[')
}

interface TolerantResult {
  value: unknown
  truncated: boolean
  keys: number
}

/**
 * 宽容 JSON 解析:合法输入与 JSON.parse 等价,半截输入(后端按字节截断的常见形态)
 * 也能尽力读出已完整的部分,断在哪就停在哪 —— 绝不抛异常。
 *
 * 为什么需要它:后端 detail 是**按字节**截到 200 + 「…」的,稍大的工具返回到达前端时
 * 已经不是合法 JSON(如 `{"bytes":37,…,"serv…`),JSON.parse 必然失败;而这类文本
 * 才是面板里最常出现的东西(每个 write_server_file / update_scheduled_tasks 都是它)。
 */
export function tolerantJsonParse(text: string): TolerantResult {
  let i = 0
  let truncated = false
  let keys = 0

  const ws = () => { while (i < text.length && /\s/.test(text[i] as string)) i++ }

  function parseString(): string {
    let out = ''
    while (i < text.length) {
      const ch = text[i] as string
      if (ch === '\\') {
        const n = text[i + 1]
        if (n === 'u' && /^[0-9a-fA-F]{4}$/.test(text.slice(i + 2, i + 6))) {
          out += String.fromCharCode(parseInt(text.slice(i + 2, i + 6), 16))
          i += 6
          continue
        }
        out += n === 'n' || n === 'r' || n === 't' ? ' ' : (n ?? '')
        i += 2
        continue
      }
      if (ch === '"') { i++; return out }
      out += ch
      i++
    }
    truncated = true
    return out
  }

  function parseValue(): unknown {
    ws()
    const ch = text[i]
    if (ch === '{') { i++; return parseObject() }
    if (ch === '[') { i++; return parseArray() }
    if (ch === '"') { i++; return parseString() }
    if (text.startsWith('true', i)) { i += 4; return true }
    if (text.startsWith('false', i)) { i += 5; return false }
    if (text.startsWith('null', i)) { i += 4; return null }
    const num = /^-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/.exec(text.slice(i))
    if (num && num[0] !== '') { i += num[0].length; return Number(num[0]) }
    const start = i
    while (i < text.length && !',}]'.includes(text[i] as string)) i++
    return text.slice(start, i).trim()
  }

  function parseObject(): Record<string, unknown> {
    const out: Record<string, unknown> = {}
    for (;;) {
      ws()
      if (i >= text.length) { truncated = true; return out }
      const ch = text[i] as string
      if (ch === '}') { i++; return out }
      if (ch === ',') { i++; continue }
      if (ch !== '"') { i++; continue } 
      i++
      const k = parseString()
      ws()
      if (text[i] !== ':') {
        truncated = true
        out[k] = ''
        keys++
        return out
      }
      i++
      ws()
      if (i >= text.length) { truncated = true; out[k] = ''; keys++; return out }
      out[k] = parseValue()
      keys++
    }
  }

  function parseArray(): unknown[] {
    const out: unknown[] = []
    for (;;) {
      ws()
      if (i >= text.length) { truncated = true; return out }
      const ch = text[i] as string
      if (ch === ']') { i++; return out }
      if (ch === ',') { i++; continue }
      out.push(parseValue())
    }
  }

  const value = parseValue()
  ws()
  if (i < text.length) truncated = true
  return { value, truncated, keys }
}

/** 把"宽容解析"出来的值渲染成人话(与合法 JSON 走同一套渲染,顺序/标签完全一致)。 */
function renderTolerant(t: TolerantResult, opts: StepDetailOptions): string {
  const v = t.value
  const tail = t.truncated ? '，…' : ''
  if (v !== null && typeof v === 'object' && !Array.isArray(v)) {
    const obj = v as Record<string, unknown>
    if (!emptyValue(obj.error)) {
      const e = obj.error
      const s = typeof e === 'string' ? e : humanResultValue(e, opts)
      return flatten(s) + tail
    }
    const body = objectPairs(obj, opts)
    if (body === '') return t.keys > 0 ? '（工具返回被截断）' : '（工具返回无法显示）'
    return body + tail
  }
  if (Array.isArray(v)) {
    const s = humanResultValue(v, opts)
    return (s === '' ? '（空结果）' : s) + tail
  }
  const s = humanResultValue(v, opts)
  return s === '' ? '（工具返回无法显示）' : s + tail
}

/** 读一读工具返回(或任何"结果文本"),给用户一句中文人话。 */
export function humanStepDetail(raw: unknown, opts: StepDetailOptions = {}): string {
  if (raw === null || raw === undefined) return ''
  const text = flatten(dropReplacementChars(String(raw)))
  if (text === '') return ''

  const parsed = tryJson(text)
  if (parsed.ok) {
    const v = parsed.value
    if (v !== null && typeof v === 'object' && !Array.isArray(v)) {
      const obj = v as Record<string, unknown>
      // 失败优先:与后端 stepDetail 一致 —— error 非空就只给失败原因(它是人写的文字)。
      if (!emptyValue(obj.error)) {
        const e = obj.error
        const s = typeof e === 'string' ? e : humanResultValue(e, opts)
        return truncateRunes(flatten(s))
      }
      return truncateRunes(objectPairs(obj, opts) || '（无内容）')
    }
    if (Array.isArray(v)) {
      const s = humanResultValue(v, opts)
      return truncateRunes(s === '' ? '（空结果）' : s)
    }
    if (typeof v === 'string') return truncateRunes(compactValue(v))
    if (typeof v === 'boolean') return v ? '是' : '否'
    if (v === null) return '无结果'
    return truncateRunes(String(v))
  }
  // JSON 但半截(后端按字节截断的常见形态):宽容解析 + 同一套渲染,并标明被截断。
  if (looksJsonLike(text)) return truncateRunes(renderTolerant(tolerantJsonParse(text), opts))
  return truncateRunes(text)
}

export function humanStepRows<T extends { detail?: string }>(steps: T[], opts: StepDetailOptions = {}):
  (T & { rawDetail?: string })[] {
  return steps.map((s) => {
    const raw = s.detail
    const human = humanStepDetail(raw, opts)
    if (human === (raw ?? '')) return s
    return { ...s, detail: human, rawDetail: raw }
  })
}
