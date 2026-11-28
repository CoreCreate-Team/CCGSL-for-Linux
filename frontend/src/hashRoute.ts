// hashRoute.ts —— 主壳层地址栏路由的判定(纯函数,唯一来源)。
//
// 地址栏是主壳层与「应用内导航 / 浏览器前进后退」之间唯一的契约,两种 hash 形状:
//   1. #/server/<名字>[/<页签>] —— 服务器详情独立窗口(不套主壳层,见 App.vue 的分支);
//   2. #/<页签>              —— 主壳层页面,必须命中 pages 表里的键(pages 表是
//                              ccgsl-nav 事件的 wire 值,判定由调用方传入)。
// 其余(空 hash、#/、未知页签)一律落回主页:这样「后退到无 hash 的地址」与「冷启动
// 同一个无 hash 的地址」渲染的是同一个页面,URL 和视图不会再各说各话。
//
// 导航点击写地址栏用 hashFor();pushState 不触发 hashchange,所以不会和监听器回环。
export interface ShellRoute {
  /** 'server' 或 pages 表里的键;未命中/未知一律 'home'。 */
  page: string
  /** 仅 page === 'server' 时有意义。 */
  name: string
  tab: string
}

const SERVER_ROUTE = /^#\/server\/([^/]+)(?:\/([^/]+))?$/
const PAGE_ROUTE = /^#\/([a-z][a-z0-9-]*)$/

/** routeFor 把一条 hash 解析成主壳层的落点(isKnownPage 判定页签是不是真的存在)。 */
export function routeFor(hash: string, isKnownPage: (tag: string) => boolean): ShellRoute {
  const server = hash.match(SERVER_ROUTE)
  if (server) {
    return {
      page: 'server',
      name: decodeURIComponent(server[1]),
      tab: server[2] ? decodeURIComponent(server[2]) : 'overview',
    }
  }
  const page = hash.match(PAGE_ROUTE)
  if (page && isKnownPage(page[1])) return { page: page[1], name: '', tab: 'overview' }
  return { page: 'home', name: '', tab: 'overview' }
}

/** hashFor 是应用内导航要写进地址栏的 hash(与 routeFor 的语法成对)。 */
export function hashFor(tag: string): string {
  return '#/' + tag
}
