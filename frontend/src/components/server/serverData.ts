// serverData.ts — 服务器详情页的纯数据整理函数(逐字搬自 ServerWindowPage.vue)。
import type { AddonRow } from './swStore'

export function avatarUrl(p: string) {
  return 'https://mc-heads.net/avatar/' + encodeURIComponent(p) + '/30'
}

export function normalizeAddons(raw: unknown[]): AddonRow[] {
  return (raw ?? []).map((a) => {
    if (typeof a === 'string') {
      const disabled = a.toLowerCase().endsWith('.lock')
      const file = a
      const shown = disabled ? a.slice(0, -'.lock'.length) : a
      return {
        name: shown.replace(/\.(jar|zip)$/i, ''), version: '', file, path: file,
        disabled, is_mod: true,
      }
    }
    const o = a as { name?: string; version?: string; file?: string; path?: string; disabled?: boolean; is_mod?: boolean }
    const path = String(o?.path ?? o?.file ?? '')
    return {
      name: String(o?.name ?? path),
      version: String(o?.version ?? ''),
      file: String(o?.file ?? path),
      path,
      disabled: !!o?.disabled,
      is_mod: o?.is_mod !== false,
    }
  }).filter((a) => a.path !== '')
}

// 从启动参数提取连接端口(Windows collectSteamConnPorts 的精简版)。
export function portsFromArgs(args: string[]) {
  const out: string[] = []
  const add = (v: string) => {
    const n = Number(v)
    if (Number.isInteger(n) && n >= 1 && n <= 65535 && !out.includes(v)) out.push(v)
  }
  let prev = ''
  for (const a of args) {
    const low = a.toLowerCase()
    const eq = a.indexOf('=')
    const key = eq < 0 ? low : low.slice(0, eq)
    if (key.includes('port') && !key.includes('rcon')) {
      if (eq >= 0) add(a.slice(eq + 1))
    } else if (prev.includes('port') && /^\d+$/.test(a)) {
      add(a)
    }
    prev = low
  }
  return out
}
