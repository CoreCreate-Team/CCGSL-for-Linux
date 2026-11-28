<template>
  <div class="page">
    <WinTextBlock Text="监控" FontSize="28" IsSemiBold />
    <WinTextBlock Text="全部服务器的总占用(最近 10 分钟):不同服务器用不同颜色折线表示,可在下方勾选是否纳入统计。"
                 Opacity="0.7" Margin="0,6,0,16" TextWrapping="Wrap" />

    <!-- 总占用折线图:CPU / 内存 / 网络(悬停显示数值与时间),与 Windows ConsoleCenterPage 同构 -->
    <div class="monitor-card">
      <div v-for="row in rows" :key="row.key" class="chart-row">
        <div class="row-info">
          <div class="row-head">
            <span class="row-icon">{{ row.icon }}</span>
            <WinTextBlock :Text="row.title" FontSize="13" Opacity="0.75" />
          </div>
          <WinTextBlock :Text="row.value" FontSize="20" IsSemiBold />
        </div>
        <div class="row-chart" @mousemove="(e) => onHover(e, row.key)" @mouseleave="hover = null">
          <svg class="chart" :viewBox="`0 0 ${W} ${H}`" preserveAspectRatio="none">
            <line v-for="g in 2" :key="g" x1="0" :y1="(H / 3) * g" :x2="W" :y2="(H / 3) * g"
                  stroke="rgba(128,128,128,0.18)" stroke-width="1" />
            <!-- 各服务器细线 -->
            <polyline v-for="s in row.series" :key="s.name" :points="s.points" fill="none"
                      :stroke="s.color" stroke-width="1.3" opacity="0.95" />
            <!-- 总占用粗线(所选服务器聚合;面积填充) -->
            <polygon :points="row.area" :fill="accent" opacity="0.14" />
            <polyline :points="row.total" fill="none" :stroke="accent" stroke-width="2" />
            <line v-if="hover && hover.key === row.key" :x1="hover.x" y1="0" :x2="hover.x" :y2="H"
                  stroke="rgba(128,128,128,0.55)" stroke-dasharray="3 3" />
          </svg>
          <div v-if="hover && hover.key === row.key" class="tip" :style="{ left: hover.px + 'px' }">{{ hover.text }}</div>
        </div>
      </div>
    </div>

    <div class="legend-block">
      <WinTextBlock Text="服务器(勾选 = 纳入总占用统计;颜色与上图折线一致)" FontSize="12" Opacity="0.7" />
      <div v-for="s in running" :key="s.name" class="legend-item">
        <WinCheckBox :IsChecked="visible[s.name] !== false"
                     @update:IsChecked="(v: boolean) => (visible[s.name] = v)" />
        <span class="swatch" :style="{ background: s.color }"></span>
        <WinTextBlock :Text="s.name" FontSize="12" />
      </div>
    </div>

    <WinTextBlock v-if="!running.length" Text="当前没有运行中的服务器" FontSize="12" Opacity="0.6"
                 Margin="0,24,0,0" HorizontalAlignment="Center" />

    <div class="procs">
      <div v-for="p in running" :key="p.name" class="prow">
        <WinTextBlock :Text="p.name" FontSize="16" IsSemiBold />
        <WinButton FontSize="12" Content="打开终端" @click="openTerminal(p.name)" />
        <WinButton v-if="canWrite" FontSize="12" Content="停止" @click="stopServer(p.name)" />
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinButton from '../wui/WinButton.vue'
import WinCheckBox from '../wui/WinCheckBox.vue'
import { apiGet, apiPost } from '../api'
import { canWrite } from '../auth'
import { POLL_MS } from '../pollIntervals'

interface ProcessStats {
  name: string; pid: number; mem_mb: number
  mem_percent: number; cpu_percent: number
}
interface HistoryPoint { t: number; cpu: number; mem_pct: number; mem_mb: number; down: number; up: number }
interface ProcPoint { t: number; cpu: number; mem_mb: number; mem_pct: number }

const processes = ref<ProcessStats[]>([])
const sysHist = ref<HistoryPoint[]>([])
const procHist = ref<Record<string, ProcPoint[]>>({})
const visible = reactive<Record<string, boolean>>({})
const hover = ref<{ key: string; text: string; x: number; px: number } | null>(null)
let timer: ReturnType<typeof setInterval> | null = null

const W = 600
const H = 72
const accent = '#005fb8'
// Windows 版 8 色调色板(顺序固定:取消勾选不会让其它服务器换色)。
const palette = ['#2ECC71', '#E37A4D', '#9B59B6', '#F1C40F', '#1ABC9C', '#E74C3C', '#3498DB', '#95A5A6']

const running = computed(() => {
  const names = processes.value.map((p) => p.name).slice().sort()
  return names.map((name, i) => ({ name, color: palette[i % palette.length] }))
})
const colorOf = computed<Record<string, string>>(() => {
  const m: Record<string, string> = {}
  running.value.forEach((r) => { m[r.name] = r.color })
  return m
})
const selected = computed(() => running.value.filter((r) => visible[r.name] !== false).map((r) => r.name))

function toPoints(values: number[], max: number, width = W, height = H) {
  if (!values.length) return ''
  const step = width / Math.max(1, values.length - 1)
  return values.map((v, i) =>
    `${(i * step).toFixed(1)},${(height - Math.min(1, v / (max || 1)) * (height - 6)).toFixed(1)}`).join(' ')
}
function toArea(values: number[], max: number) {
  const line = toPoints(values, max)
  if (!line) return ''
  return `0,${H} ${line} ${W},${H}`
}

function aggregate(key: 'cpu' | 'mem', len: number) {
  const out = new Array<number>(len).fill(0)
  selected.value.forEach((n) => {
    const list = procHist.value[n] ?? []
    for (let i = 0; i < len; i++) {
      const idx = list.length - len + i
      const p = idx >= 0 ? list[idx] : undefined
      if (!p) continue
      out[i] += key === 'cpu' ? p.cpu : p.mem_mb
    }
  })
  if (key === 'cpu') return out.map((v) => Math.min(100, v))
  return out
}

const rows = computed(() => {
  const sys = sysHist.value
  const len = sys.length
  const sumCpu = aggregate('cpu', len)
  const sumMem = aggregate('mem', len)
  const netTotal = sys.map((h) => h.down + h.up)
  const memMax = Math.max(128, ...sumMem)
  const netMax = Math.max(1024, ...netTotal)
  const last = (a: number[]) => (a.length ? a[a.length - 1] : 0)
  const seriesOf = (key: 'cpu' | 'mem') =>
    selected.value.map((n) => {
      const list = procHist.value[n] ?? []
      const vals = list.slice(-len || undefined).map((p) => (key === 'cpu' ? p.cpu : p.mem_mb))
      return { name: n, color: colorOf.value[n] ?? palette[0], points: toPoints(vals, key === 'cpu' ? 100 : memMax) }
    })
  return [
    {
      key: 'cpu', icon: '\uE950', title: 'CPU 总占用',
      value: '总占用 ' + Math.round(last(sumCpu)) + '%',
      total: toPoints(sumCpu, 100), area: toArea(sumCpu, 100), series: seriesOf('cpu'),
    },
    {
      key: 'mem', icon: '\uEDA2', title: '内存 总占用',
      value: '总占用 ' + fmtMb(last(sumMem)),
      total: toPoints(sumMem, memMax), area: toArea(sumMem, memMax), series: seriesOf('mem'),
    },
    {
      key: 'net', icon: '\uE968', title: '网络(系统)',
      value: '下载 ' + fmtBps(last(sys.map((h) => h.down))),
      total: toPoints(netTotal, netMax), area: toArea(netTotal, netMax), series: [],
    },
  ]
})

function onHover(e: MouseEvent, key: string) {
  const box = e.currentTarget as HTMLElement
  const rect = box.getBoundingClientRect()
  const ratio = Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width))
  const sys = sysHist.value
  if (!sys.length) return
  const idx = Math.min(sys.length - 1, Math.round(ratio * (sys.length - 1)))
  const p = sys[idx]
  const t = new Date(p.t * 1000)
  const hhmmss = [t.getHours(), t.getMinutes(), t.getSeconds()]
    .map((n) => String(n).padStart(2, '0')).join(':')
  let text = ''
  if (key === 'cpu') {
    const sum = aggregate('cpu', sys.length)
    text = `CPU 总占用 ${Math.round(sum[idx] ?? 0)}% @ ${hhmmss}`
  } else if (key === 'mem') {
    const sum = aggregate('mem', sys.length)
    text = `内存 总占用 ${fmtMb(sum[idx] ?? 0)} @ ${hhmmss}`
  } else {
    text = `下载 ${fmtBps(p.down)} @ ${hhmmss}`
  }
  hover.value = { key, text, x: ratio * W, px: Math.min(Math.max(ratio * rect.width - 60, 0), Math.max(0, rect.width - 130)) }
}

async function tick() {
  try {
    const r = await apiGet<{ processes: ProcessStats[] }>('/api/monitor')
    processes.value = r.processes ?? []
  } catch {  }
  try {
    const h = await apiGet<{ system: HistoryPoint[]; servers: Record<string, ProcPoint[]> }>('/api/monitor/history?seconds=600')
    sysHist.value = h.system ?? []
    procHist.value = h.servers ?? {}
  } catch {  }
}

function openTerminal(name: string) {
  const url = location.pathname + '#/server/' + encodeURIComponent(name) + '/command'
  window.open(url, '_blank')
}
async function stopServer(name: string) {
  try { await apiPost(`/api/servers/${encodeURIComponent(name)}/stop`) } catch {  }
}

function fmtMb(mb: number) {
  if (mb >= 1024) return (mb / 1024).toFixed(2) + ' GB'
  return mb.toFixed(0) + ' MB'
}
function fmtBps(bps: number) {
  if (bps >= 1 << 20) return (bps / (1 << 20)).toFixed(1) + ' MB/s'
  if (bps >= 1 << 10) return (bps / (1 << 10)).toFixed(0) + ' KB/s'
  return bps.toFixed(0) + ' B/s'
}

onMounted(() => {
  tick()
  timer = setInterval(tick, POLL_MS.monitor)
})
onBeforeUnmount(() => { if (timer) clearInterval(timer) })
</script>

<style scoped>
.monitor-card {
  border: 1px solid var(--stroke-color-card-default, #e6e6e6); border-radius: 8px;
  padding: 16px; background: var(--fill-color-card-background-default, #fcfcfc);
  display: flex; flex-direction: column; gap: 10px;
}
.chart-row { display: flex; align-items: center; gap: 16px; }
.row-info { min-width: 150px; display: flex; flex-direction: column; gap: 2px; }
.row-head { display: flex; align-items: center; gap: 8px; }
.row-icon { font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif; font-size: 16px; }
.row-chart { position: relative; flex: 1; min-width: 0; }
.chart { width: 100%; height: 72px; display: block; }
.tip {
  position: absolute; top: -6px; transform: translateY(-100%);
  background: #202020; color: #fff; font-size: 12px; border-radius: 4px;
  padding: 4px 8px; white-space: nowrap; pointer-events: none;
}
.legend-block { margin-top: 14px; display: flex; flex-direction: column; gap: 4px; }
.legend-item { display: flex; align-items: center; gap: 6px; }
.swatch { width: 14px; height: 14px; border-radius: 3px; display: inline-block; }
.procs { display: flex; flex-direction: column; gap: 8px; margin-top: 14px; }
.prow {
  display: flex; align-items: center; gap: 14px; padding: 10px 14px; border-radius: 8px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
</style>
