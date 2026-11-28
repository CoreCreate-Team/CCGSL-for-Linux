// serverMonitor.ts — 服务器详情页的资源采样(1 秒节拍,与拆分前一致)。
import { ref } from 'vue'
import { apiGet } from '../../api'

export interface ProcPoint { t: number; cpu: number; mem_mb: number; mem_pct: number }
export interface SysPoint { t: number; cpu: number; mem_mb: number; mem_pct: number; down: number; up: number }
export interface LiveSample { cpu: number; memMb: number; memPct: number; netDown: number; netUp: number }

export interface ServerMonitor {
  procHist: ReturnType<typeof ref<ProcPoint[]>>
  netHist: ReturnType<typeof ref<SysPoint[]>>
  procAlive: ReturnType<typeof ref<boolean>>
  live: ReturnType<typeof ref<LiveSample>>
  tick: () => Promise<void>
  start: (intervalMs: number) => void
  stop: () => void
}

export function createServerMonitor(serverName: () => string, afterTick: () => Promise<void>): ServerMonitor {
  const procHist = ref<ProcPoint[]>([])
  const netHist = ref<SysPoint[]>([])
  // 进程是否存活: 不存活时数值显示 "-" 并清空曲线(Windows did not push 0)。
  const procAlive = ref(false)
  const live = ref<LiveSample>({ cpu: 0, memMb: 0, memPct: 0, netDown: 0, netUp: 0 })
  let timer: ReturnType<typeof setInterval> | null = null

  // 资源采样:数值取最近一次采样,曲线取后端中心历史(最近 10 分钟,切换页面不丢)。
  async function tick() {
    try {
      const snap = await apiGet<{
        system: { net_down_bps?: number; net_up_bps?: number }
        processes: { name: string; cpu_percent: number; mem_mb: number; mem_percent: number }[]
      }>('/api/monitor')
      const sys = snap.system ?? {}
      const p = (snap.processes ?? []).find((x) => x.name === serverName())
      const alive = !!p && p.mem_mb > 0
      procAlive.value = alive
      if (alive && p) {
        live.value.cpu = Math.min(100, Math.max(0, p.cpu_percent))
        live.value.memMb = p.mem_mb
        live.value.memPct = Math.min(100, Math.max(0, p.mem_percent))
      }
      live.value.netDown = sys.net_down_bps ?? 0
      live.value.netUp = sys.net_up_bps ?? 0
    } catch {  }
    try {
      const h = await apiGet<{ system: SysPoint[]; servers: Record<string, ProcPoint[]> }>(
        '/api/monitor/history?seconds=600')
      netHist.value = h.system ?? []
      procHist.value = (h.servers ?? {})[serverName()] ?? []
    } catch {  }
    await afterTick()
  }

  return {
    procHist, netHist, procAlive, live, tick,
    start(intervalMs: number) { timer = setInterval(() => { void tick() }, intervalMs) },
    stop() { if (timer) clearInterval(timer); timer = null },
  }
}
