// pollIntervals.ts —— 前端轮询周期的唯一来源(单位:毫秒)。
//   - 进度类(后台任务进度/下载队列/监控采样)必须看起来"实时",用快档;
export const POLL_MS = {
  progress: 500,
  restart: 500,
  downloadQueue: 1000,
  taskCenter: 1000,
  monitor: 1000,
  serverList: 3000,
  badges: 3000,
  // CCGSL 通行证登录:等的是**浏览器里那一步**(用户在浏览器里点同意),属秒级事件
  // ⇒ 与任务中心同档(1s);登录一结束就停,不做常驻轮询。
  passportLogin: 1000,
  // 云存档上传任务:进度来自内存任务(/api/cloudsave/upload/status 与 /api/tasks 都不打
  // 网络)⇒ 与任务中心同档(1s)。云端清单(/api/cloudsave/list)要打网络,**不**进这个
  // 周期:只在打开页面与动作结束后各拉一次。
  cloudSave: 1000,
  // 权限不足提示的驻留时间:它不是进度,只是"刚才那次点击没被允许"的一次性回执,
  // 给足读完一行字的时间即可,不常驻、不打断操作。
  forbiddenNotice: 6000,
} as const
