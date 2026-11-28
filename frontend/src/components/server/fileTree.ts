// fileTree.ts — 「编辑配置文件」页签的目录树数据模型与路径守卫。

export interface FileEntry { name: string; dir: boolean; size: number; path: string; editable: boolean }

export interface TreeNode {
  name: string; dir: boolean; size: number; path: string; editable: boolean
  open: boolean; loaded: boolean; loading: boolean; children: TreeNode[]
  more?: boolean
}

export interface FlatRow extends TreeNode { depth: number }

// 目录在前、名字升序(Windows dirIndex 的排序规则)。
export const MAX_CHILDREN_PER_DIR = 400

export function toNodes(list: FileEntry[]): TreeNode[] {
  const rows = list.map((e) => ({
    name: e.name, dir: !!e.dir, size: e.size || 0, path: e.path, editable: !!e.editable,
    open: false, loaded: false, loading: false, children: [] as TreeNode[],
  })).sort((a, b) => (a.dir === b.dir ? a.name.localeCompare(b.name) : a.dir ? -1 : 1))
  if (rows.length <= MAX_CHILDREN_PER_DIR) return rows
  const rest = rows.length - MAX_CHILDREN_PER_DIR
  const head = rows.slice(0, MAX_CHILDREN_PER_DIR)
  head.push({
    name: `…还有 ${rest} 项未列出（用「打开文件夹」在资源管理器中查看）`,
    dir: false, size: 0, path: '', editable: false, open: false, loaded: false, loading: false,
    children: [], more: true,
  })
  return head
}

export function findNode(nodes: TreeNode[], path: string): TreeNode | null {
  for (const n of nodes) {
    if (n.path === path) return n
    const hit = findNode(n.children, path)
    if (hit) return hit
  }
  return null
}

export function flattenTree(nodes: TreeNode[], depth: number, out: FlatRow[]): FlatRow[] {
  for (const n of nodes) {
    out.push({ ...n, depth })
    if (n.dir && n.open && n.children.length) flattenTree(n.children, depth + 1, out)
  }
  return out
}

// 路径守卫:任何写操作都不得逃出服务器目录(safeRelName 见 components/fileOpName.ts)。
export function joinRel(dir: string, childName: string) {
  return (dir ? dir.replace(/\/+$/, '') + '/' : '') + childName
}

export function insideServer(p: string) {
  return !!p && !p.startsWith('/') && !p.includes('..') && !/^[A-Za-z]:/.test(p)
}
