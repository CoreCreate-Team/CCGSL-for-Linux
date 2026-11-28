// sharedEvents.ts — 同源多窗口共享事件流(全局唯一 leader + 单连接多路复用)。
//
// 浏览器对同一主机只允许 **6 条** HTTP/1.1 连接,长连接(SSE)会把这些额度一直占着;
// 占满之后浏览器不会报错,普通请求(/api/servers 等)只是一直排队。连接数是全浏览器
// 共享的硬额度,所以必须有一个全局视角。
//   ① **全局唯一 leader**:同源全部窗口/标签页用 BroadcastChannel 选出一个窗口持有
//      连接,其余窗口是 follower,靠广播收同一份事件;
//   ② **单连接多路复用**:leader 只开 1 条 `GET /api/events/mux`(后端一条流同时
//      携带控制台/下载/AI 三路事件),连接数与标签页数、流数完全解耦;旧后端没有这条
//      路由时退回"每条流一条连接",但由 `ssePolicy.planConnections` 把总数
//      **卡在预算(缺省 2)以内**;
//   ③ **降级轮询**:SSE 反复失败、或流数超出预算时,那一路自动降级为 1 秒轮询,
//      并在界面上给出可读提示(不出现"连接被占满 → 永久骨架屏、无提示")。
//   - 浏览器不支持 BroadcastChannel → 每个窗口各自为 leader,但仍只开 1 条 mux 连接;
//   - 不同 profile / 隐私窗口各自独立(BroadcastChannel 不跨 profile),各自 1 条;
//   - 同源连接额度还可能被别的页面/长连接吃掉:那一部分由页面层的
//     「请求超时 + 可读错误 + 重试」(见 components/netGuard.ts)兜底;
//   ③ **让位必须通告 + 有界自愈**:让位改发 bye(老代码静默让位,对方会一直等一个不存在的
//      leader);另加看门狗:认领 3 秒无人应答就自任 leader、有订阅却 10 秒收不到帧就请
//      leader 用 REST 快照重放一次(有界 + 节流),绝不允许"永久卡在加载态"。
import { planConnections, CONNECTION_BUDGET, BROWSER_PER_HOST_LIMIT } from './components/ssePolicy'
import {
  LEADER_STALE_MS, CLAIM_TIMEOUT_MS, QUIET_BEFORE_RESYNC_MS, RESYNC_MIN_INTERVAL_MS,
  hubProvesLeader, shouldYieldLeadership, followerAction, shouldStandDown,
  nextResyncAllowedAt, resyncWanted,
} from './sharedEventsLogic'

// ---- 流名称与帧格式 ----
// 频道名与协议一起换:避免新旧版本标签页混在一起互相让位,导致两边都以为自己不是 leader。
const CHANNEL = 'ccgsl-sse-v2'
const MUX_PATH = '/api/events/mux'
const SERVERS_STREAM = 'servers'
const SERVER_PREFIX = 'server:' // 线格式:帧的 stream 字段 = 'server:<名字>'
const DOWNLOADS_STREAM = 'downloads'
const AI_STREAM = 'ai'
const ALL_STREAMS = [SERVERS_STREAM, DOWNLOADS_STREAM, AI_STREAM]

const STREAM_LABEL: Record<string, string> = {
  [SERVERS_STREAM]: '服务器控制台',
  [DOWNLOADS_STREAM]: '下载任务',
  [AI_STREAM]: 'AI 助手',
}

const HEARTBEAT_MS = 1500
const HEARTBEAT_TIMEOUT_MS = 6000
const CLAIM_WAIT_MS = 250
const CLAIM_MIN_WAIT_MS = 90
const IDLE_CLOSE_MS = 2500
const RECONNECT_MIN_MS = 1500
const RECONNECT_MAX_MS = 30000
// 降级轮询间隔(1 秒:与下载页原有轮询一致,控制台/任务状态看起来仍然是"实时"的)。
const POLL_MS = 1000
// 同一路 SSE 连续失败多少次后判定不可用 → 该路降级轮询。
const LEGACY_FAIL_LIMIT = 2
// 轮询请求自身的超时:避免轮询把连接排到队尾越积越多。
const POLL_TIMEOUT_MS = 8000

// 一帧要投递给订阅者的数据。text 一定是**可以按行切分**的控制台文本
// (与修复前 subscribeEvents 的语义一致:后端把换行转义成字面量 \r\n,
//  这里已还原成真实换行)。
export interface StreamFrame {
  text?: string
  payload?: unknown
  // replace 为真表示这是 leader 连上后端后补发的历史快照,订阅者应整体替换本地状态;
  replace?: boolean
}

interface WireFrame {
  t: 'f'
  stream: string
  from: string
  epoch: number
  text?: string
  payload?: unknown
  replace?: boolean
}

type WireMsg =
  | WireFrame
  | { t: 'claim'; from: string; epoch: number; hidden: boolean; want?: string[] }
  | { t: 'yield'; from: string }
  // lead=true 表示发送方**确实处于 leader 状态** —— 这是"leader 活着"的唯一一等凭据。
  // 旧版客户端不带 lead 位(undefined),但 epoch 会随选举前进,见 hubProvesLeader。
  | { t: 'hub'; from: string; epoch: number; want: string[]; hidden: boolean; lead?: boolean; notice?: string }
  | { t: 'resync'; from: string; want?: string[] }
  | { t: 'notice'; from: string; text: string; epoch: number }
  | { t: 'bye'; from: string }

interface Subscriber {
  onFrame: (f: StreamFrame) => void
  key?: string
}

interface StreamState {
  key: string
  ownSubs: Map<Subscriber, Subscriber>
  remoteSubs: number
  historyByServer: Map<string, string>
}

const canBroadcast = typeof BroadcastChannel !== 'undefined'
const clientId = (() => {
  const rnd = typeof crypto !== 'undefined' && 'randomUUID' in crypto
    ? crypto.randomUUID().replace(/-/g, '').slice(0, 12)
    : Math.random().toString(16).slice(2, 14)
  return `${rnd}`
})()

//   localStorage['ccgsl.sse'] = 'legacy'  → 不用 mux(测退路)
//   localStorage['ccgsl.sse'] = 'poll'    → 全部走轮询(测降级)
const DEBUG_MODE = (() => {
  try { return localStorage.getItem('ccgsl.sse') ?? '' } catch { return '' }
})()

class SharedStreamHub {
  private bc: BroadcastChannel | null = null
  private streams = new Map<string, StreamState>()
  // 本窗口的服务器控制台订阅者:服务器名 → 订阅者集合。
  private serverSubs = new Map<string, Set<Subscriber>>()

  // ---- 全局选主状态(不是每流一个)----
  private mode: 'closed' | 'leader' | 'off' = 'closed'
  private epoch = 0
  private leaderFrom = ''
  // leaderAliveAt 只由**leader 归属的证据**刷新:leader 的 lead=true 心跳、yield、帧、
  // 或 epoch 更大(新一届选举)。follower 的普通心跳绝不刷新它 —— 这是老缺陷的根。
  private leaderAliveAt = 0
  private claiming = false
  private claimTimer: number | undefined
  private claimStartedAt = 0
  private idleTimer: number | undefined
  private lastFrameAt = 0
  private lastResyncAt = 0
  private watchdogTimer: number | undefined

  private muxEs: EventSource | null = null
  private muxOk: boolean | null = null 
  private muxProgress = false 
  private legacyEs = new Map<string, EventSource>()
  private failCount = new Map<string, number>()
  private broken = new Set<string>()
  private pollTimers = new Map<string, number>()
  private lastPollPayload = new Map<string, string>()
  private reconnectTimer: number | undefined
  private reconnectDelay = RECONNECT_MIN_MS
  private remoteWant = new Map<string, number>()
  private remoteServers = new Map<string, number>()

  private noticeText = ''
  private noticeCbs = new Set<(text: string) => void>()

  readonly stats: {
    connections: number; framesIn: number; framesOut: number; leaders: string[]
    plan: string; mux: boolean; poll: string[]; notice: string
    framesRouted: number; framesDropped: number; serverEvents: number; serverFramesSent: number
    role: string; leaderId: string; leaderAgeMs: number; claiming: boolean; framesEmitted: number
  } = {
    connections: 0, framesIn: 0, framesOut: 0, leaders: [], plan: 'closed', mux: false, poll: [],
    notice: '', framesRouted: 0, framesDropped: 0, serverEvents: 0, serverFramesSent: 0,
    role: 'closed', leaderId: '', leaderAgeMs: -1, claiming: false, framesEmitted: 0,
  }

  constructor() {
    if (canBroadcast) {
      this.bc = new BroadcastChannel(CHANNEL)
      this.bc.onmessage = (ev: MessageEvent) => this.onMessage(ev.data as WireMsg)
      window.setInterval(() => this.beat(), HEARTBEAT_MS)
      // 有界(每条判据都有上限与节流),不可能出现"永久停在加载态"。
      this.watchdogTimer = window.setInterval(() => this.watchdog(), HEARTBEAT_MS)
      window.addEventListener('pagehide', () => this.shutdown())
    }
    if (DEBUG_MODE === 'poll') {
      for (const k of ALL_STREAMS) this.broken.add(k)
    }
  }


  subscribeServer(name: string, onFrame: (f: StreamFrame) => void): () => void {
    const s = this.stream(SERVERS_STREAM)
    const sub = { key: name, onFrame } as Subscriber
    let set = this.serverSubs.get(name)
    if (!set) { set = new Set(); this.serverSubs.set(name, set) }
    set.add(sub)
    this.afterSubscribe(s)
    return () => {
      set!.delete(sub)
      if (!set!.size) this.serverSubs.delete(name)
      this.afterUnsubscribe(s)
    }
  }

  subscribeDownloads(onFrame: (f: StreamFrame) => void): () => void {
    return this.subscribe(DOWNLOADS_STREAM, onFrame)
  }

  // AI 助手事件:payload 是后端 ai 事件对象。
  subscribeAi(onFrame: (f: StreamFrame) => void): () => void {
    return this.subscribe(AI_STREAM, onFrame)
  }

  onNotice(cb: (text: string) => void): () => void {
    this.noticeCbs.add(cb)
    if (this.noticeText) cb(this.noticeText)
    return () => { this.noticeCbs.delete(cb) }
  }
  notice(): string { return this.noticeText }

  snapshot(): { stream: string; ownSubs: number; remoteSubs: number }[] {
    return [...this.streams.values()].map((s) => ({
      stream: s.key, ownSubs: this.ownSubCount(s), remoteSubs: s.remoteSubs,
    }))
  }

  // 当前连接方案(纯计算,便于断言"全浏览器 <= 预算")。
  //
  // muxOk 是三态:null = 还没探测过。**必须先试合并流**(它是"全浏览器 1 条连接"
  // 的唯一来源),探测失败(onerror 且没收到过合法帧)才置 false 退回逐流直连。
  currentPlan(): { mux: boolean; sse: string[]; poll: string[]; connections: number } {
    return planConnections({
      wanted: this.wantedStreams(),
      budget: CONNECTION_BUDGET,
      mux: this.muxOk !== false && DEBUG_MODE !== 'legacy' && DEBUG_MODE !== 'poll',
      broken: [...this.broken],
    })
  }


  private stream(key: string): StreamState {
    let s = this.streams.get(key)
    if (!s) {
      s = { key, ownSubs: new Map(), remoteSubs: 0, historyByServer: new Map() }
      this.streams.set(key, s)
    }
    return s
  }

  private ownSubCount(s: StreamState): number {
    if (s.key === SERVERS_STREAM) {
      let n = 0
      for (const set of this.serverSubs.values()) n += set.size
      return n
    }
    return s.ownSubs.size
  }

  private myWantedStreams(): string[] {
    return ALL_STREAMS.filter((k) => this.ownSubCount(this.stream(k)) > 0)
  }

  private myWantKeys(): string[] {
    const out = this.myWantedStreams()
    for (const name of this.serverSubs.keys()) out.push(SERVER_PREFIX + name)
    return out
  }

  // 其它窗口要轮询的服务器名(6 秒内有效的心跳记录)。
  private remotePollServers(): string[] {
    const now = Date.now()
    const out: string[] = []
    for (const [name, at] of this.remoteServers) {
      if (now - at < HEARTBEAT_TIMEOUT_MS && !this.serverSubs.has(name)) out.push(name)
    }
    return out
  }

  // 整个浏览器需要的流 = 本窗口 + 其它窗口(心跳携带,6 秒内有效)。
  private wantedStreams(): string[] {
    const now = Date.now()
    const out = new Set<string>(this.myWantedStreams())
    for (const [k, at] of this.remoteWant) {
      if (now - at < HEARTBEAT_TIMEOUT_MS) out.add(k)
    }
    return ALL_STREAMS.filter((k) => out.has(k))
  }

  private subscribe(key: string, onFrame: (f: StreamFrame) => void): () => void {
    const s = this.stream(key)
    const sub: Subscriber = { onFrame }
    s.ownSubs.set(sub, sub)
    this.afterSubscribe(s)
    return () => {
      s.ownSubs.delete(sub)
      this.afterUnsubscribe(s)
    }
  }

  private afterSubscribe(s: StreamState): void {
    if (this.idleTimer !== undefined) { window.clearTimeout(this.idleTimer); this.idleTimer = undefined }
    if (!canBroadcast) {
      // 没有 BroadcastChannel:本窗口自己就是 leader(退路,但仍然只开 1 条 mux)。
      this.mode = 'leader'
      this.leaderFrom = clientId
      this.applyPlan()
      return
    }
    this.installVisibilityHook()
    if (this.mode === 'closed') {
      this.mode = 'off'
      this.leaderFrom = ''
      // 重新订阅时不预设"有 leader":leader 归属的证据必须重新收到才算数。
      this.leaderAliveAt = 0
      this.tryClaim()
    } else if (this.mode === 'leader') {
      if (s.key === SERVERS_STREAM) {
        for (const name of this.serverSubs.keys()) {
          const hist = s.historyByServer.get(name)
          const set = this.serverSubs.get(name)
          if (hist && set) for (const sub of set.values()) sub.onFrame({ text: hist, replace: true })
        }
      }
      this.applyPlan()
    } else if (this.leaderStale() && !this.claiming) {
      this.tryClaim()
    } else {
      this.lastFrameAt = Date.now()
    }
    this.announce()
  }

  private afterUnsubscribe(s: StreamState): void {
    if (canBroadcast) {
      this.announce()
      this.maybeIdle()
      return
    }
    this.applyPlan()
  }

  private announce(): void {
    if (!this.bc) return
    this.post({
      t: 'hub', from: clientId, epoch: this.epoch, lead: this.mode === 'leader',
      want: this.myWantKeys(), hidden: document.hidden, notice: this.noticeText,
    })
  }

  private tryClaim(): void {
    if (this.mode === 'leader' || !this.bc) return
    if (!this.myWantedStreams().length) return
    this.claiming = true
    this.claimStartedAt = Date.now()
    this.stats.claiming = true
    const epoch = this.epoch + 1
    this.post({ t: 'claim', from: clientId, epoch, hidden: document.hidden, want: this.myWantKeys() })
    this.armClaimTimer(CLAIM_MIN_WAIT_MS + Math.floor(Math.random() * (CLAIM_WAIT_MS - CLAIM_MIN_WAIT_MS)))
  }

  private armClaimTimer(ms: number): void {
    if (this.claimTimer !== undefined) window.clearTimeout(this.claimTimer)
    this.claimTimer = window.setTimeout(() => {
      this.claimTimer = undefined
      this.claiming = false
      this.stats.claiming = false
      if (this.mode === 'leader' || this.mode === 'closed') return
      if (!this.myWantedStreams().length) return
      if (this.leaderFrom && !this.leaderStale()) return
      this.becomeLeader()
    }, ms)
  }

  private leaderStale(): boolean {
    return !this.leaderAliveAt || Date.now() - this.leaderAliveAt > LEADER_STALE_MS
  }

  private watchdog(): void {
    const now = Date.now()
    this.stats.role = this.mode
    this.stats.leaderId = this.leaderFrom
    this.stats.leaderAgeMs = this.leaderAliveAt ? now - this.leaderAliveAt : -1
    if (this.mode === 'leader') {
      if (this.bc && shouldStandDown({
        ownSubs: this.ownWantedCount(), wantStreams: this.wantedStreams().length,
      })) {
        this.releaseLeader(true)
        this.mode = 'closed'
        return
      }
      if (this.wantedStreams().length && !this.muxEs && !this.legacyEs.size && !this.pollTimers.size) {
        this.applyPlan()
      }
      return
    }
    const lastResyncAgo = this.lastResyncAt ? now - this.lastResyncAt : Number.MAX_SAFE_INTEGER
    const act = followerAction({
      ownSubs: this.ownWantedCount(),
      wantStreams: this.wantedStreams().length,
      claiming: this.claiming,
      claimAgeMs: this.claimStartedAt ? now - this.claimStartedAt : 0,
      leaderKnown: !!this.leaderFrom && !!this.leaderAliveAt,
      leaderAgeMs: this.leaderAliveAt ? now - this.leaderAliveAt : Number.MAX_SAFE_INTEGER,
      quietMs: this.lastFrameAt ? now - this.lastFrameAt : Number.MAX_SAFE_INTEGER,
      lastResyncAgoMs: lastResyncAgo,
      polling: this.pollTimers.size > 0,
    })
    if (act === 'claim') this.tryClaim()
    else if (act === 'takeover') this.becomeLeader()
    else if (act === 'resync') this.requestResync()
  }

  private requestResync(): void {
    if (!this.bc) return
    if (!this.leaderFrom) return
    const want = resyncWanted(this.myWantKeys(), ALL_STREAMS)
    if (!want.length) return
    this.lastResyncAt = Date.now()
    this.post({ t: 'resync', from: clientId, want })
  }

  private becomeLeader(): void {
    this.mode = 'leader'
    this.epoch += 1
    this.leaderFrom = clientId
    // 自己是 leader 时本窗口的 leaderAliveAt 恒为"现在"(它是"我活着"的自我记录,
    // 别的窗口靠我的 lead=true 心跳判断)。
    this.leaderAliveAt = Date.now()
    this.claiming = false
    this.stats.claiming = false
    this.reconnectDelay = RECONNECT_MIN_MS
    this.applyPlan()
    this.announce()
  }

  private releaseLeader(notifyPeers: boolean): void {
    if (this.mode !== 'leader') return
    this.closeAllConnections()
    this.mode = 'off'
    this.leaderFrom = ''
    this.leaderAliveAt = 0
    this.claiming = false
    this.stats.claiming = false
    if (this.claimTimer !== undefined) { window.clearTimeout(this.claimTimer); this.claimTimer = undefined }
    // 让位**必须**通告:老代码这里静默让位,别的窗口会继续以为"leader 还活着",
    // 于是谁都不接手 —— 页面就永久停在「AI 思考中…」。
    if (notifyPeers) this.post({ t: 'bye', from: clientId })
  }

  private maybeIdle(): void {
    // 本窗口没有订阅者了:若整个浏览器都没人需要流,过 IDLE_CLOSE_MS 收掉连接。
    if (this.ownWantedCount()) return
    if (this.idleTimer !== undefined) window.clearTimeout(this.idleTimer)
    this.idleTimer = window.setTimeout(() => {
      this.idleTimer = undefined
      if (this.ownWantedCount()) return
      if (this.wantedStreams().length) {
        this.applyPlan()
        return
      }
      this.releaseLeader(true)
      this.mode = 'closed'
      for (const s of this.streams.values()) s.historyByServer.clear()
    }, IDLE_CLOSE_MS)
  }

  private ownWantedCount(): number {
    let n = 0
    for (const s of this.streams.values()) n += this.ownSubCount(s)
    return n
  }

  // ---- 连接方案(核心:全浏览器 <= 预算)----

  private applyPlan(): void {
    // 非 leader(且支持 BroadcastChannel)绝不允许持有连接。
    // 为什么必须挡住:帧的投递判据是"我是不是 leader"(见 emitFrame),一个 follower 若
    // 自己偷偷开了 mux,就会**收到每一帧然后全部丢掉** —— 页面永远停在加载态,而连接数
    // 还多占了一份额度(全浏览器 <= 2 的不变量也被破坏)。
    if (canBroadcast && this.mode !== 'leader') {
      const held = (this.muxEs ? 1 : 0) + this.legacyEs.size
      if (held) this.closeAllConnections()
      return
    }
    const plan = this.currentPlan()
    this.stats.plan = plan.mux ? 'mux' : `sse:${plan.sse.join(',')} poll:${plan.poll.join(',')}`
    this.stats.mux = plan.mux
    this.stats.poll = [...plan.poll]
    this.stats.leaders = plan.connections ? [clientId] : []
    if (plan.mux) {
      this.closeLegacyAll()
      this.stopAllPolling()
      this.openMux()
    } else {
      this.closeMux()
      // 只保留计划内的直连 SSE。
      for (const [key, es] of [...this.legacyEs]) {
        if (!plan.sse.includes(key)) { try { es.close() } catch { /* 忽略 */ } this.legacyEs.delete(key) }
      }
      for (const key of plan.sse) this.openLegacy(key)
      const pollSet = new Set(plan.poll)
      for (const key of [...this.pollTimers.keys()]) if (!pollSet.has(key)) this.stopPolling(key)
      for (const key of plan.poll) this.startPolling(key)
      if (plan.poll.length) {
        this.setNotice('实时更新暂时不可用,已改为每秒自动刷新:' +
          plan.poll.map((k) => STREAM_LABEL[k] ?? k).join('、') + '(数据仍会自动更新)')
      } else if (this.noticeText) {
        this.setNotice('')
      }
    }
    this.stats.connections = (this.muxEs ? 1 : 0) + this.legacyEs.size
    // 硬断言:连接数绝不允许超过预算,也不允许接近浏览器上限。
    if (this.stats.connections > Math.min(CONNECTION_BUDGET, BROWSER_PER_HOST_LIMIT)) {
      // 只可能是代码 bug:立刻收敛到预算内,避免把整站连接额度吃光。
      for (const [key, es] of [...this.legacyEs]) { try { es.close() } catch { /* 忽略 */ } this.legacyEs.delete(key); this.broken.add(key) }
      this.closeMux()
      this.stats.connections = 0
      this.setNotice('实时更新连接异常,已自动改用每秒刷新。')
    }
  }

  private closeAllConnections(): void {
    this.closeMux()
    this.closeLegacyAll()
    this.stopAllPolling()
    this.stats.connections = 0
    this.stats.leaders = []
    this.stats.plan = 'closed'
  }

  // ---- leader 侧:单条 mux 连接 ----

  private openMux(): void {
    if (this.muxEs || DEBUG_MODE === 'legacy' || this.muxOk === false) return
    if (this.reconnectTimer !== undefined) { window.clearTimeout(this.reconnectTimer); this.reconnectTimer = undefined }
    let es: EventSource
    try {
      es = new EventSource(MUX_PATH)
    } catch {
      this.muxOk = false
      this.applyPlan()
      return
    }
    this.muxEs = es
    this.stats.connections = 1
    es.onmessage = (ev) => {
      const raw = ev.data as string
      if (!raw || raw.charAt(0) !== '{') return
      let f: {
        stream?: string; snapshot?: boolean; servers?: { server?: string; data?: string }[]
        server?: string; data?: string; task?: unknown; event?: unknown; state?: unknown
      }
      try { f = JSON.parse(raw) } catch { return }
      if (!f || typeof f.stream !== 'string') return
      this.muxProgress = true
      this.muxOk = true
      this.reconnectDelay = RECONNECT_MIN_MS
      this.failCount.clear()
      this.dispatch({
        stream: f.stream,
        snapshot: !!f.snapshot,
        servers: f.servers,
        server: f.server,
        data: f.data,
        task: f.task,
        event: f.event,
        state: f.state,
      })
    }
    es.onerror = () => {
      const neverWorked = !this.muxProgress
      try { es.close() } catch { /* 忽略 */ }
      if (this.muxEs === es) this.muxEs = null
      this.stats.connections = 0
      if (neverWorked) {
        // 后端是旧版本(没有 /api/events/mux)或该路由不可用 → 退回逐流连接 + 预算限制。
        this.muxOk = false
        this.setNotice('当前版本不支持合并实时更新,已自动改用逐项刷新。')
        this.applyPlan()
        return
      }
      if (this.mode !== 'leader') return
      // 断线:后端会重放快照,可安全自动重连。
      this.muxProgress = false
      const delay = this.reconnectDelay
      this.reconnectDelay = Math.min(RECONNECT_MAX_MS, this.reconnectDelay * 2)
      this.reconnectTimer = window.setTimeout(() => {
        this.reconnectTimer = undefined
        if (this.mode === 'leader') this.openMux()
      }, delay)
    }
  }

  private closeMux(): void {
    if (this.muxEs) { try { this.muxEs.close() } catch {  } this.muxEs = null }
    if (this.reconnectTimer !== undefined) { window.clearTimeout(this.reconnectTimer); this.reconnectTimer = undefined }
  }

  private dispatch(f: {
    stream: string; snapshot: boolean; servers?: { server?: string; data?: string }[]
    server?: string; data?: string; task?: unknown; event?: unknown; state?: unknown
  }): void {
    const s = this.stream(f.stream === SERVERS_STREAM ? SERVERS_STREAM : f.stream)
    if (f.stream === SERVERS_STREAM) {
      if (f.snapshot || Array.isArray(f.servers)) {
        for (const item of f.servers ?? []) {
          if (!item || !item.server) continue
          this.emitFrame(s, { text: String(item.data ?? ''), replace: true }, item.server)
        }
        return
      }
      if (!f.server) return
      this.stats.serverEvents += 1
      this.emitFrame(s, { text: String(f.data ?? ''), replace: false }, f.server)
      return
    }
    if (f.stream === DOWNLOADS_STREAM) {
      if (f.task === undefined) return
      this.emitFrame(s, { payload: f.task })
      return
    }
    if (f.stream === AI_STREAM) {
      if (f.snapshot && f.state !== undefined) {
        this.emitFrame(s, { payload: { kind: 'snapshot', data: f.state } })
        return
      }
      if (f.event !== undefined) this.emitFrame(s, { payload: f.event })
    }
  }

  // name 非空表示服务器控制台帧(共用 SERVERS_STREAM,线格式 stream='server:<名字>')。
  private emitFrame(s: StreamState | undefined, f: StreamFrame, name?: string): void {
    if (this.mode !== 'leader' && canBroadcast) return
    this.lastFrameAt = Date.now()
    this.stats.framesEmitted += 1
    if (!s) s = this.stream(name ? SERVERS_STREAM : AI_STREAM)
    if (f.text && name) {
      const prev = s.historyByServer.get(name) ?? ''
      const merged = prev + f.text
      s.historyByServer.set(name, merged.length > 256 * 1024 ? merged.slice(-128 * 1024) : merged)
    }
    if (name) {
      this.stats.serverFramesSent += 1
      const set = this.serverSubs.get(name)
      if (set) for (const sub of set.values()) sub.onFrame(f)
      this.post({ t: 'f', stream: SERVER_PREFIX + name, from: clientId, epoch: this.epoch, text: f.text, replace: f.replace })
      return
    }
    for (const sub of s.ownSubs.values()) sub.onFrame(f)
    this.post({ t: 'f', stream: s.key, from: clientId, epoch: this.epoch, text: f.text, payload: f.payload, replace: f.replace })
  }


  private openLegacy(key: string): void {
    if (this.legacyEs.has(key)) return
    const s = this.stream(key)
    const path = key === SERVERS_STREAM ? '/api/servers/events'
      : key === DOWNLOADS_STREAM ? '/api/downloads/events' : '/api/ai/events'
    let es: EventSource
    try {
      es = new EventSource(path)
    } catch {
      this.markBroken(key)
      return
    }
    this.legacyEs.set(key, es)
    es.onmessage = (ev) => {
      const raw = ev.data as string
      if (!raw) return
      this.failCount.set(key, 0)
      if (key === SERVERS_STREAM) {
        if (raw.charAt(0) !== '{') return
        let obj: { snapshot?: boolean; servers?: { server?: string; data?: string }[]; server?: string; data?: string }
        try { obj = JSON.parse(raw) } catch { return }
        this.stats.serverEvents += 1
        if (obj.snapshot) {
          for (const item of obj.servers ?? []) {
            if (!item || !item.server) continue
            this.emitFrame(s, { text: String(item.data ?? ''), replace: true }, item.server)
          }
          return
        }
        if (!obj.server) return
        this.emitFrame(s, { text: String(obj.data ?? ''), replace: false }, obj.server)
        return
      }
      try { this.emitFrame(s, { payload: JSON.parse(raw) }) } catch {  }
    }
    es.onerror = () => {
      try { es.close() } catch {  }
      if (this.legacyEs.get(key) === es) this.legacyEs.delete(key)
      const n = (this.failCount.get(key) ?? 0) + 1
      this.failCount.set(key, n)
      if (n >= LEGACY_FAIL_LIMIT) {
        this.markBroken(key)
      } else if (this.mode === 'leader') {
        window.setTimeout(() => { if (this.mode === 'leader') this.applyPlan() }, RECONNECT_MIN_MS)
      }
    }
  }

  private closeLegacyAll(): void {
    for (const [, es] of this.legacyEs) { try { es.close() } catch {  } }
    this.legacyEs.clear()
  }

  private markBroken(key: string): void {
    this.broken.add(key)
    this.applyPlan()
  }


  private rawGet(path: string): Promise<unknown> {
    const ctl = typeof AbortController !== 'undefined' ? new AbortController() : null
    const timer = ctl ? window.setTimeout(() => ctl.abort(), POLL_TIMEOUT_MS) : undefined
    return fetch(path, {
      headers: { 'X-CCGSL-Client': 'web' },
      credentials: 'same-origin',
      signal: ctl ? ctl.signal : undefined,
    }).then(async (r) => {
      if (timer !== undefined) window.clearTimeout(timer)
      if (!r.ok) throw new Error(`HTTP ${r.status}`)
      return r.json()
    }, (e) => {
      if (timer !== undefined) window.clearTimeout(timer)
      throw e
    })
  }

  private startPolling(key: string): void {
    if (this.pollTimers.has(key)) return
    this.pollTimers.set(key, window.setInterval(() => void this.pollOnce(key), POLL_MS))
    void this.pollOnce(key)
  }

  private stopPolling(key: string): void {
    const t = this.pollTimers.get(key)
    if (t !== undefined) { window.clearInterval(t); this.pollTimers.delete(key) }
    this.lastPollPayload.delete(key)
  }

  private stopAllPolling(): void {
    for (const key of [...this.pollTimers.keys()]) this.stopPolling(key)
  }

  private async pollOnce(key: string, force = false): Promise<void> {
    if (this.mode !== 'leader' && canBroadcast) return
    const s = this.stream(key)
    try {
      if (key === SERVERS_STREAM) {
        for (const name of [...this.serverSubs.keys(), ...this.remotePollServers()]) {
          const r = await this.rawGet(`/api/servers/${encodeURIComponent(name)}/log`) as { log_tail?: string }
          const tail = String(r?.log_tail ?? '')
          const sig = `${name}:${tail.length}:${tail.slice(-64)}`
          if (!force && this.lastPollPayload.get(`${key}:${name}`) === sig) continue
          this.lastPollPayload.set(`${key}:${name}`, sig)
          this.emitFrame(s, { text: tail, replace: true }, name)
        }
        return
      }
      if (key === DOWNLOADS_STREAM) {
        const r = await this.rawGet('/api/downloads') as { tasks?: { id?: string; status?: string }[] }
        for (const task of r?.tasks ?? []) {
          const sig = `${task.id}:${task.status}:${JSON.stringify(task).length}`
          if (!force && this.lastPollPayload.get(`${key}:${task.id}`) === sig) continue
          this.lastPollPayload.set(`${key}:${task.id}`, sig)
          this.emitFrame(s, { payload: task })
        }
        return
      }
      // AI:整份 /api/ai/state 原样作为 snapshot 帧喂给页面(与后端 SSE 快照同构)。
      // 必须**整份透传**:AiPage.applyState() 还认 plan / provider,只挑 history/busy/op
      // 会让降级模式下"方案卡"永远不出现。
      const st = await this.rawGet('/api/ai/state') as Record<string, unknown>
      const sig = `ai:${JSON.stringify(st).length}:${st?.busy}`
      if (force || this.lastPollPayload.get(key) !== sig) {
        this.lastPollPayload.set(key, sig)
        this.emitFrame(s, { payload: { kind: 'snapshot', data: st ?? {} } })
      }
      const run = await this.rawGet('/api/ai/run')
      const runSig = `run:${JSON.stringify(run).length}`
      if (force || this.lastPollPayload.get(`${key}:run`) !== runSig) {
        this.lastPollPayload.set(`${key}:run`, runSig)
        this.emitFrame(s, { payload: { kind: 'run', data: run } })
      }
    } catch {
    }
  }

  private setNotice(text: string): void {
    if (this.noticeText === text) return
    this.noticeText = text
    this.stats.notice = text
    for (const cb of this.noticeCbs) { try { cb(text) } catch {  } }
    if (this.mode === 'leader' || !canBroadcast) this.post({ t: 'notice', from: clientId, text, epoch: this.epoch })
  }


  private onMessage(m: WireMsg): void {
    if (!m || typeof m !== 'object' || !('t' in m)) return
    if (m.t === 'bye') {
      if (m.from === this.leaderFrom || !this.leaderFrom) {
        this.leaderFrom = ''
        this.leaderAliveAt = 0
        if (this.mode !== 'leader' && this.myWantedStreams().length) this.tryClaim()
      }
      return
    }
    if (m.t === 'notice') {
      if (m.from !== clientId) this.noticeText = m.text
      this.stats.notice = m.text
      for (const cb of this.noticeCbs) { try { cb(m.text) } catch {  } }
      return
    }
    if (m.t === 'resync') {
      if (this.mode !== 'leader') return
      const keys = Array.isArray(m.want) ? m.want.filter((k): k is string => typeof k === 'string') : []
      for (const k of keys) void this.pollOnce(k, true)
      this.announce()
      return
    }
    if (m.t === 'claim') {
      this.noteRemoteWant(m.want)
      if (this.mode === 'leader') {
        this.post({ t: 'yield', from: clientId })
        this.announce()
        this.applyPlan()
        return
      }
      if (m.epoch > this.epoch) this.epoch = m.epoch
      if (this.claiming) {
        this.claimStartedAt = Date.now()
        this.armClaimTimer(CLAIM_WAIT_MS + Math.floor(Math.random() * 60))
      } else if (this.myWantedStreams().length && this.leaderStale()) {
        // 对面在抢 leader 而本窗口认为没有 leader:一起竞争(有界,由看门狗兜底)。
        this.tryClaim()
      }
      return
    }
    if (m.t === 'yield') {
      if (this.claiming) {
        if (this.claimTimer !== undefined) { window.clearTimeout(this.claimTimer); this.claimTimer = undefined }
        this.claiming = false
        this.stats.claiming = false
        this.leaderFrom = m.from
        this.leaderAliveAt = Date.now()
      }
      return
    }
    if (m.t === 'hub') {
      this.noteRemoteWant(m.want)
      const myEpoch = this.epoch
      // 这条心跳是否**证明有 leader 活着**(旧版客户端不带 lead,靠 epoch 前进识别)。
      const provesLeader = hubProvesLeader(m, myEpoch)
      if (provesLeader) {
        if (m.epoch > this.epoch) this.epoch = m.epoch
        this.leaderFrom = m.from
        this.leaderAliveAt = Date.now()
        if (m.notice && m.from !== clientId) {
          this.noticeText = m.notice
          this.stats.notice = m.notice
          for (const cb of this.noticeCbs) { try { cb(m.notice) } catch {  } }
        }
        if (shouldYieldLeadership(m, { epoch: myEpoch, id: clientId, leader: this.mode === 'leader' })) {
          this.releaseLeader(true)
          this.announce()
          return
        }
      }
      if (this.mode === 'leader') this.applyPlan()
      return
    }
    if (m.t === 'f') {
      this.leaderFrom = m.from
      this.leaderAliveAt = Date.now()
      this.lastFrameAt = Date.now()
      if (m.epoch > this.epoch) this.epoch = m.epoch
      this.stats.framesIn += 1
      if (m.stream.startsWith(SERVER_PREFIX)) {
        const name = m.stream.slice(SERVER_PREFIX.length)
        const set = this.serverSubs.get(name)
        if (set && set.size) {
          this.stats.framesRouted += 1
          for (const sub of set.values()) sub.onFrame({ text: m.text, replace: m.replace })
        } else {
          this.stats.framesDropped += 1
        }
        return
      }
      const s = this.streams.get(m.stream)
      if (!s) return
      for (const sub of s.ownSubs.values()) sub.onFrame({ text: m.text, payload: m.payload, replace: m.replace })
    }
  }

  private noteRemoteWant(want: string[] | undefined): void {
    if (!Array.isArray(want)) return
    const now = Date.now()
    for (const k of want) {
      if (typeof k !== 'string') continue
      if (k.startsWith(SERVER_PREFIX)) {
        this.remoteServers.set(k.slice(SERVER_PREFIX.length), now)
        this.remoteWant.set(SERVERS_STREAM, now)
        continue
      }
      this.remoteWant.set(k, now)
    }
  }

  private beat(): void {
    const now = Date.now()
    if (this.mode === 'leader') {
      this.post({
        t: 'hub', from: clientId, epoch: this.epoch, lead: true,
        want: this.myWantKeys(), hidden: document.hidden, notice: this.noticeText,
      })
      // 别窗口的诉求超时(窗口关了却没来得及 bye)→ 收缩连接。
      this.applyPlan()
    } else if (this.wantedStreams().length) {
      this.post({
        t: 'hub', from: clientId, epoch: this.epoch, lead: false,
        want: this.myWantKeys(), hidden: document.hidden,
      })
      // 没有可信 leader 时立刻竞选(看门狗是同一判据的兜底,二者都不依赖别的窗口的心跳续命)。
      if (this.myWantedStreams().length && this.leaderStale() && !this.claiming) this.tryClaim()
    }
  }

  private installVisibilityHook(): void {
    if (this.visHookInstalled) return
    this.visHookInstalled = true
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) return
      if (this.mode === 'leader') { this.applyPlan(); return }
      if (this.myWantedStreams().length && this.leaderStale() && !this.claiming) this.tryClaim()
    })
  }
  private visHookInstalled = false

  private shutdown(): void {
    if (this.mode === 'leader') this.releaseLeader(true)
  }

  private post(m: WireMsg): void {
    if (!this.bc) return
    try {
      this.bc.postMessage(m)
      this.stats.framesOut += 1
    } catch {  }
  }
}

export const sharedEvents = new SharedStreamHub()

// 验收断言(见 /tmp/ccgsl-dev):整个浏览器的长连接数 <= CONNECTION_BUDGET(2),
// 用合并流时恒为 1。
;(window as unknown as { __ccgslSse?: unknown }).__ccgslSse = {
  stats: () => ({
    hub: sharedEvents.stats,
    streams: sharedEvents.snapshot(),
    plan: sharedEvents.currentPlan(),
    notice: sharedEvents.notice(),
    bc: canBroadcast,
    id: clientId,
    budget: CONNECTION_BUDGET,
    hostLimit: BROWSER_PER_HOST_LIMIT,
  }),
}