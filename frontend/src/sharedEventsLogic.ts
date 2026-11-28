// sharedEventsLogic.ts —— sharedEvents 选主/接管/空洞检测的**纯逻辑**(无 DOM、无副作用、可单测)。
//
// 为什么单独抽出来:同源多窗口选主曾经踩过一个只有"两个窗口 + 特定 id 序"才会现形的坑,
// 而且表现是"页面永久停在 AI 思考中…"(没有任何报错)。这种逻辑必须能被单测钉死,
// 不能只靠跑真机碰运气。判定规则全部以纯函数表达,单测见 sharedEventsLogic.test.mjs。
//   - hubProvesLeader:心跳是否**由 leader 发出**(leader 活着的唯一凭据);

// leader 心跳超时:超过它认为"leader 不在了"。
export const LEADER_STALE_MS = 6000
// 认领(claim)发出后等待应答的上限:到点还没人应答就自己当 leader(有界自愈,绝不永久卡住)。
export const CLAIM_TIMEOUT_MS = 3000
export const QUIET_BEFORE_RESYNC_MS = 10000
export const RESYNC_MIN_INTERVAL_MS = 20000

export interface HubLike {
  from: string
  epoch: number
  // 新协议字段:发送方**确实处于 leader 状态**时为 true。旧版客户端不带这个字段(undefined)。
  lead?: boolean
}

//
//   - lead === true:新协议的 leader 自报家门,唯一的一等凭据;
//     这条同时兼容**旧版客户端**(它们不带 lead 字段,但 epoch 会随选举前进)。
//   - 其余情况(普通 follower 的周期性心跳)一律**不构成** leader 活着的证据 ——
//     这正是让"leader 被顶掉后两边互相续命"的永久卡死不再可能的关键。
export function hubProvesLeader(m: HubLike, myEpoch: number): boolean {
  if (m.lead === true) return true
  return m.epoch > myEpoch
}

// follower 的普通心跳永远不可能顶掉任何人。收敛规则与原来一致:(epoch, clientId) 全序,
// 保证两个真 leader 并存时必定收敛到一个。
export function peerLeaderWins(m: HubLike, myEpoch: number, myId: string): boolean {
  if (m.epoch > myEpoch) return true
  if (m.epoch < myEpoch) return false
  return m.from > myId
}

// shouldYieldLeadership 是 leader 侧**唯一的**决策点:收到别人的心跳后,我要不要让位?
export function shouldYieldLeadership(
  m: HubLike,
  me: { epoch: number; id: string; leader: boolean },
): boolean {
  if (!me.leader) return false
  if (m.from === me.id) return false
  if (!hubProvesLeader(m, me.epoch)) return false
  return peerLeaderWins(m, me.epoch, me.id)
}

export interface FollowerView {
  // 本窗口自己的订阅者数(没有任何订阅者的窗口不该去争 leader)
  ownSubs: number
  // 本浏览器当前真正需要的流数(本窗口订阅 ∪ 别的窗口心跳里带来的诉求)
  wantStreams: number
  // 是否已经发出认领、正在等应答
  claiming: boolean
  // 本轮认领已经等了多久(毫秒);≤0 或 claiming=false 时无意义
  claimAgeMs: number
  // 当前是否认为有 leader(由 hubProvesLeader / yield / 帧证明)
  leaderKnown: boolean
  // 距上一次"leader 活着"的证据多久(毫秒)
  leaderAgeMs: number
  // 距本窗口上一次收到帧多久(毫秒)
  quietMs: number
  // 距本窗口上一次发出 resync 请求多久(毫秒);从未发过给一个大数
  lastResyncAgoMs: number
  // 是否已把 SSE 判死、正在轮询(轮询模式下不算"收不到帧")
  polling: boolean
}

export type FollowerAction = 'idle' | 'claim' | 'takeover' | 'resync'

// followerAction 是 follower 侧**唯一的**决策点:每拍问一次"我现在该做什么"。
//   2. claim:没有可信的 leader(或已超时)→ 重新竞选;
export function followerAction(v: FollowerView): FollowerAction {
  if (v.ownSubs <= 0) return 'idle'
  if (v.wantStreams <= 0) return 'idle'
  const leaderFresh = v.leaderKnown && v.leaderAgeMs < LEADER_STALE_MS
  if (v.claiming) {
    // 注意:这里只认 leader 归属的证据 —— follower 的普通心跳不能阻止本窗口接管(否则就是老缺陷)。
    if (leaderFresh && v.leaderAgeMs < v.claimAgeMs) return 'idle'
    if (v.claimAgeMs >= CLAIM_TIMEOUT_MS) return 'takeover'
    return 'idle'
  }
  if (!leaderFresh) return 'claim'
  if (!v.polling && v.quietMs >= QUIET_BEFORE_RESYNC_MS && v.lastResyncAgoMs >= RESYNC_MIN_INTERVAL_MS) {
    return 'resync'
  }
  return 'idle'
}

export function shouldStandDown(v: { ownSubs: number; wantStreams: number }): boolean {
  return v.ownSubs <= 0 && v.wantStreams <= 0
}

export function nextResyncAllowedAt(now: number, minIntervalMs = RESYNC_MIN_INTERVAL_MS): number {
  return now + Math.max(0, minIntervalMs)
}

export function resyncWanted(myWantKeys: string[], knownStreams: string[]): string[] {
  const known = new Set(knownStreams)
  const out: string[] = []
  for (const k of myWantKeys) {
    const stream = k.startsWith('server:') ? 'servers' : k
    if (known.has(stream) && !out.includes(stream)) out.push(stream)
  }
  return out
}
