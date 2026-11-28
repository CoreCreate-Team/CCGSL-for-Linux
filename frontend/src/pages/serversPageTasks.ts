// serversPageTasks.ts — 「管理服务器」页后台任务的两条用户可见契约(纯函数,可单测):
//   ① 卡片徽标点击后去哪里:部署任务看实时日志对话框,其余任务一律进任务中心;
//   ② 备份接口是异步的(200 只代表任务已开始),所以能说的只有「已开始」。
export type TaskBadgeTarget = 'deploy' | 'tasks'

/** 徽标点击的去向。徽标对所有活跃任务都渲染,所以任何 kind 都必须有落点。 */
export function taskBadgeAction(kind?: string): TaskBadgeTarget {
  return kind === 'deploy' ? 'deploy' : 'tasks'
}

/** 备份/备份存档的「已开始」提示:保留后端给出的文件名,并指向任务中心看结果。 */
export function backupStartMessage(kind: 'all' | 'saves', file: string): string {
  const head = kind === 'saves' ? '已开始备份存档' : '已开始备份'
  return `${head}: ${file}(进度见任务中心)`
}
