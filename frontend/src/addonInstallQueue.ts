import { computed, ref, watch } from 'vue'
import { ADMIN_REQUIRED_ERROR, apiGet, apiPost } from './api'
import { authState, canWrite } from './auth'
import { POLL_MS } from './pollIntervals'

interface QueuedAddon {
  source: string
  id: string
  title: string
}

interface InstallRequest {
  source: string
  id: string
  server_name: string
  mc_version: string
  loader: string
  mcim: boolean
  version_key?: string
}

type InstallStatus = 'done' | 'failed' | 'cancelled' | 'unknown'

interface InstallResult {
  status: InstallStatus
  detail?: string
}

interface InstallTask {
  id: string
  run_id: string
  status: string
  detail?: string
}

interface QueueEntry {
  addon: QueuedAddon
  kind?: 'mod' | 'plugin'
  mcim: boolean
  server?: string
  status: 'pending' | 'installing' | InstallStatus
  detail?: string
}

export function addonKey(addon: Pick<QueuedAddon, 'source' | 'id'>) {
  return `${addon.source}:${addon.id}`
}

export async function installAddonAndWait(
  request: InstallRequest,
  stillActive: () => boolean,
  onProgress?: (detail?: string) => void,
): Promise<InstallResult> {
  let run: { task_id?: string; run_id?: string }
  try {
    run = await apiPost('/api/addons/install', request)
  } catch (error) {
    if (error instanceof TypeError || error instanceof SyntaxError) return { status: 'unknown' }
    throw error
  }
  if (!run.task_id || !run.run_id) return { status: 'unknown' }

  let missed = 0
  while (stillActive() && missed < 15) {
    let task: InstallTask | undefined
    try {
      const tasks = await apiGet<{ active: InstallTask[]; done: InstallTask[] }>('/api/tasks')
      task = [...tasks.active, ...tasks.done].find(
        (candidate) => candidate.id === run.task_id && candidate.run_id === run.run_id,
      )
    } catch {
      // A transient network error need not interrupt an installation.
    }
    if (task) {
      const { status, detail } = task
      if (status === 'done' || status === 'failed' || status === 'cancelled') return { status, detail }
      missed = 0
      onProgress?.(detail)
    } else {
      missed += 1
    }
    await new Promise<void>((resolve) => setTimeout(resolve, POLL_MS.taskCenter))
  }
  return { status: 'unknown' }
}

export const addonQueue = ref<QueueEntry[]>([])
export const queueServer = ref('')
export const queueBusy = ref(false)
export const queuePending = computed(() =>
  addonQueue.value.filter((entry) => entry.status === 'pending' || entry.status === 'failed' || entry.status === 'cancelled'),
)

let sessionGeneration = 0
watch(() => authState.user?.id, () => {
  sessionGeneration += 1
  addonQueue.value = []
  queueServer.value = ''
  queueBusy.value = false
}, { flush: 'sync' })

export function enqueueAddon(addon: QueuedAddon, mcim: boolean, kind?: QueueEntry['kind']) {
  const key = addonKey(addon)
  const existing = addonQueue.value.find((entry) => addonKey(entry.addon) === key)
  if (queueBusy.value || (existing && existing.status !== 'done')) return
  addonQueue.value = addonQueue.value.filter((entry) => entry !== existing)
  addonQueue.value.push({
    addon: { source: addon.source, id: addon.id, title: addon.title },
    mcim,
    kind,
    status: 'pending',
  })
}

export async function runAddonQueue(target: {
  name: string
  mc: string
  loader: string
  modLoader: string
  pluginLoader: string
}) {
  if (!canWrite.value || queueBusy.value || !queuePending.value.length) return
  const generation = sessionGeneration
  const stillActive = () => canWrite.value && sessionGeneration === generation
  queueBusy.value = true
  try {
    for (const entry of queuePending.value) {
      if (!stillActive()) break
      entry.server = target.name
      entry.detail = ''
      const loader = entry.kind === 'plugin' ? target.pluginLoader
        : entry.kind === 'mod' ? target.modLoader
        : target.loader
      if (!loader) {
        entry.status = 'failed'
        entry.detail = '所选服务器不支持这类资源。'
        continue
      }
      entry.status = 'installing'
      try {
        const result = await installAddonAndWait({
          source: entry.addon.source, id: entry.addon.id, server_name: target.name,
          mc_version: target.mc, loader, mcim: entry.mcim,
        }, stillActive, (detail) => { entry.detail = detail })
        entry.status = result.status
        entry.detail = result.detail
        if (result.status === 'cancelled' || result.status === 'unknown') break
      } catch (error) {
        entry.status = 'failed'
        entry.detail = error instanceof Error ? error.message : String(error)
        if (entry.detail === ADMIN_REQUIRED_ERROR) break
      }
    }
  } finally {
    if (sessionGeneration === generation) queueBusy.value = false
  }
}
