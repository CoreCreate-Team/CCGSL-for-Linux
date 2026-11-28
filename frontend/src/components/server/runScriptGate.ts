// runScriptGate.ts —— 「生成启动脚本」按钮的可用性判据(纯函数,可单测)。
//
// 为什么单独一份:这个判据同时被「概览页按钮」与后端落盘保护使用,历史上它是
// **按核心文件名**判断的(`/\.(sh|bat|cmd)$/`),于是 Forge/NeoForge 整合包服
// (安装器顺手写的 run.sh 就是它的核心名)即使按钮已经可见(不再被当成 Steam 服),
// 一点就被「该服务器使用自带的启动脚本「run.sh」启动…」挡住 —— 按钮可见却不能用。
//
// 与后端两处同源,改判据时必须一起改:
//   - backend/internal/server/runscript.go   IsForgeFamilyServer
//   - backend/internal/api/command.go        runScriptBlockedByOwnScript

export interface RunScriptGateRec {
  server_type?: string | null
  core_file_name?: string | null
}

export function isCustomType(serverType?: string | null): boolean {
  const t = (serverType || '').trim().toLowerCase()
  return t === 'custom' || t === 'external'
}

// Forge/NeoForge 服(整合包转换登记的类型;预装包导入时后端还会按服目录产物判一次)。
export function isForgeFamilyType(serverType?: string | null): boolean {
  const t = (serverType || '').trim().toLowerCase()
  return t === 'forge' || t === 'neoforge'
}

const SHELL_SCRIPT_RE = /\.(sh|bat|cmd)$/i

// 前端用它即时拒绝;后端用同一判据兜底(curl / MCP 绕不过)。
export function scriptLaunchedServer(rec?: RunScriptGateRec | null): boolean {
  const type = rec?.server_type
  if (isCustomType(type)) return true
  if (isForgeFamilyType(type)) return false
  return SHELL_SCRIPT_RE.test((rec?.core_file_name || '').trim())
}
