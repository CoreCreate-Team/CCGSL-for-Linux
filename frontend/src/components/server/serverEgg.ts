// serverEgg.ts — Steam Egg 启动变量(Windows EggConfigCard)的取值与回写。
//   - resolveEggArgs:用编辑后的变量值替换 {{VAR}}(与后端 steam.ResolveArgs 一致)。
import { apiGet } from '../../api'
import type { EggVarRow, ServerRecordEx, SteamGame } from './swStore'

// Pterodactyl 内置变量:面板注入,egg 通常不声明它们。后端在**启动时**用运行时真实值
// (内存/端口/名字)填充这些占位符(见 internal/server/builtinvars.go),所以这里
// **必须原样保留**:替换成空串会让 `-Xmx{{SERVER_MEMORY}}M` 变成非法的 `-XmxM`。
const EGG_BUILTIN_VARS = new Set([
  'SERVER_MEMORY', 'SERVER_PORT', 'SERVER_IP', 'SERVER_NAME', 'TZ',
  'P_SERVER_LOCATION', 'P_SERVER_UUID',
])

export function eggSavedValue(rec: ServerRecordEx | null, g: SteamGame, env: string): string {
  const args = rec?.args ?? []
  const templates = g.args ?? []
  const token = '{{' + env + '}}'
  for (let i = 0; i < templates.length && i < args.length; i++) {
    const idx = templates[i].indexOf(token)
    if (idx < 0) continue
    const pre = templates[i].slice(0, idx)
    const post = templates[i].slice(idx + token.length)
    const cur = args[i]
    if (cur.startsWith(pre) && cur.endsWith(post) && cur.length >= pre.length + post.length) {
      return cur.slice(pre.length, cur.length - post.length)
    }
  }
  return ''
}

export function resolveEggArgs(game: SteamGame | null, vars: EggVarRow[], rec: ServerRecordEx | null): string[] {
  const g = game
  if (!g) return rec?.args ?? []
  const values: Record<string, string> = {}
  for (const v of vars) values[v.env] = v.value
  for (const v of g.variables ?? []) {
    const env = v.env_variable ?? ''
    if (env && !(env in values)) values[env] = v.default_value ?? ''
  }
  return (g.args ?? []).map((a) => a.replace(/\{\{([A-Za-z0-9_]+)\}\}/g, (m, k: string) =>
    (k in values) ? values[k] : (EGG_BUILTIN_VARS.has(k) ? m : '')))
}

export interface EggConfig { game: SteamGame | null; name: string; vars: EggVarRow[] }

export async function fetchEggConfig(appid: string, rec: ServerRecordEx | null): Promise<EggConfig> {
  const r = await apiGet<{ game: SteamGame }>(`/api/steam/game?appid=${encodeURIComponent(appid)}`)
  const g = r.game ?? null
  return {
    game: g,
    name: (g?.name_cn || g?.name_en || appid),
    vars: (g?.variables ?? [])
      .filter((v) => v.user_viewable !== false && !!v.env_variable)
      .map((v) => {
        const env = v.env_variable ?? ''
        return {
          label: v.name || env,
          desc: v.description || '',
          env,
          editable: v.user_editable !== false,
          value: eggSavedValue(rec, g as SteamGame, env) || (v.default_value ?? ''),
        }
      }),
  }
}
