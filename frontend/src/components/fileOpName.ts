// fileOpName.ts — 「新建文件 / 新建文件夹 / 重命名」的名称校验(纯函数,可单测)。
export type FileOpKind = 'newfile' | 'newdir' | 'rename' | 'delete'

// safeRelName:名称必须是"单个名字",不能是路径、不能是 . / .. / 含 ..。
export function safeRelName(n: string): boolean {
  const t = (n ?? '').trim()
  if (!t || t === '.' || t === '..') return false
  if (/[\\/:]/.test(t)) return false
  if (t.includes('..')) return false
  return true
}

export function fileOpNameError(kind: FileOpKind, raw: string): string {
  if (kind === 'delete') return ''
  const name = (raw ?? '').trim()
  if (!name) return kind === 'rename' ? '请输入新的名称' : '请输入名称(不能为空)'
  if (name === '.' || name === '..') return '名称不能是 . 或 ..'
  if (/[\\/:]/.test(name)) return '名称不能包含 \\ / : 等路径分隔符'
  if (name.includes('..')) return '名称不能包含 ..(会跑到文件夹外面)'
  return ''
}
