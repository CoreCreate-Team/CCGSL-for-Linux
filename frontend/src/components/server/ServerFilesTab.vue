<template>
  <div class="sw-body files-body">
    <div class="files-tree-col">
      <div class="files-bar">
        <WinButton Content="刷新" @click="refreshFiles" />
        <WinButton Content="打开文件夹" @click="openFolder" />
      </div>
      <nav class="crumbs" aria-label="服务器目录路径">
        <button type="button" class="crumb" :class="{ 'is-current': !filesPath }"
                :aria-current="!filesPath ? 'location' : undefined" @click="selectDir('')">服务器目录</button>
        <template v-for="c in crumbItems" :key="c.path">
          <span class="crumb-sep" aria-hidden="true">/</span>
          <button type="button" class="crumb" :class="{ 'is-current': c.path === filesPath }"
                  :aria-current="c.path === filesPath ? 'location' : undefined" @click="selectDir(c.path)">{{ c.name }}</button>
        </template>
      </nav>
      <div ref="fileTreeEl" class="file-list tree-list" role="tree" aria-label="服务器文件">
        <div v-for="row in treeRows" :key="row.path" class="file-row tree-row"
             :class="{ 'is-selected': row.path === selectedPath }"
             :style="{ paddingLeft: 8 + row.depth * 16 + 'px' }"
             :role="row.more ? undefined : 'treeitem'"
             :tabindex="row.more ? undefined : (row.path === treeTabStop ? 0 : -1)"
             :aria-label="row.more ? undefined : row.name"
             :aria-level="row.more ? undefined : row.depth + 1"
             :aria-selected="row.more ? undefined : row.path === selectedPath"
             :aria-expanded="canExpandRow(row) ? row.open : undefined"
             :data-path="row.more ? undefined : row.path"
             @focus="treeFocusPath = row.path"
             @keydown="onTreeKeyDown($event, row)"
             @click="onTreeRowClick(row)">
          <span v-if="canExpandRow(row)" class="expander" aria-hidden="true"
                @click.stop="toggleDir(row)">{{ row.open ? '\uE70D' : '\uE70E' }}</span>
          <span v-else class="expander-empty" />
          <WinTextBlock :Text="row.dir ? '📁 ' + row.name : row.name" FontSize="13" :IsSemiBold="row.dir" />
          <WinTextBlock v-if="!row.dir && !row.more" :Text="fmtSize(row.size)" FontSize="11" Opacity="0.6" />
        </div>
        <WinTextBlock v-if="!treeRows.length" Text="暂无文件" FontSize="12" Opacity="0.6" />
      </div>
      <div v-if="canWrite" class="files-bar files-ops">
        <WinButton Content="新建文件" @click="openFileOp('newfile')" />
        <WinButton Content="新建文件夹" @click="openFileOp('newdir')" />
        <WinButton Content="重命名" :IsEnabled="!!selectedPath" @click="openFileOp('rename')" />
        <WinButton Content="删除" :IsEnabled="!!selectedPath" @click="openFileOp('delete')" />
      </div>
      <WinTextBlock :Text="store.status" FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
    </div>

    <div class="files-editor-col">
      <WinTextBlock :Text="editingPath || '未选择文件'" FontSize="13" Opacity="0.75" Margin="0,0,0,8" />
      <div class="editor-wrap" :style="editorPalette">
        <div v-if="gutterLines" class="editor-gutter">
          <div ref="gutterEl" class="editor-gutter-inner">
            <div v-for="n in gutterLines" :key="n" class="ed-ln"
                 :class="{ 'is-current': n === editorLine }">{{ n }}</div>
          </div>
        </div>
        <div class="editor-shell" :class="{ 'is-wrap': editorWrap }">
          <div class="ed-active-line" :style="activeLineStyle" aria-hidden="true"></div>
          <pre v-if="!editorTooLarge" ref="hlEl" class="hl" aria-hidden="true" v-html="highlightedCode"></pre>
          <textarea ref="taEl" class="ta-editor" :class="{ 'is-plain': editorTooLarge }" v-model="fileContent"
                    :readonly="fileTruncated || !canWrite" :wrap="editorWrap ? 'soft' : 'off'" spellcheck="false"
                    @scroll="syncEditorScroll" @keydown="onEditorKeydown" @input="onEditorInput"
                    @click="syncCaretLine" @keyup="syncCaretLine" @select="syncCaretLine"></textarea>
        </div>
      </div>
      <div class="editor-bar">
        <WinButton v-if="canWrite" Content="保存" Style="AccentButtonStyle" :IsEnabled="!!editingPath && !fileTruncated" @click="saveFile()" />
        <WinButton Content="撤销 (Ctrl+Z)" :IsEnabled="!!editingPath" @click="editorUndo" />
        <WinButton Content="重做 (Ctrl+Y)" :IsEnabled="!!editingPath" @click="editorRedo" />
        <WinCheckBox v-if="canWrite" v-model:IsChecked="autoSave" Content="自动保存 (60 秒)" />
        <WinCheckBox v-model:IsChecked="editorWrap" Content="自动换行" />
        <WinTextBlock class="editor-syntax" :Text="editorSyntaxText" FontSize="12" Opacity="0.7" />
        <WinTextBlock v-if="editingPath" :Text="`第 ${editorLine} 行，第 ${editorColumn} 列`" FontSize="12" Opacity="0.7" />
      </div>
      <WinTextBlock v-if="fileTruncated"
                    :Text="`文件较大（${fmtBytes(fileSize)}），仅显示前 ${Math.round(filePreviewLimit / 1024)} KB 的只读预览：保存已禁用，避免把截断内容写回原文件`"
                    FontSize="12" Foreground="#9D5D00" TextWrapping="Wrap" />
      <WinTextBlock v-else-if="editorTooLarge" Text="文件较大，已关闭语法着色与行号以保持编辑流畅（内容仍可正常编辑与保存）"
                    FontSize="12" Foreground="#9D5D00" TextWrapping="Wrap" />
    </div>

    <WinContentDialog
      v-if="canWrite && dlgFileOp"
      :IsOpen="!!dlgFileOp"
      :Title="dlgFileOp.title"
      PrimaryButtonText="确定"
      CloseButtonText="取消"
      DefaultButton="Primary"
      @PrimaryButtonClick="confirmFileOp"
      @CloseButtonClick="dlgFileOp = null"
      @Closed="onFileOpClosed">
      <div class="quick-dlg">
        <WinTextBlock v-if="dlgFileOp.kind === 'delete'"
                      :Text="'确定要删除「' + dlgFileOp.target + '」吗？'"
                      FontSize="14" TextWrapping="Wrap" />
        <template v-else>
          <WinTextBlock :Text="dlgFileOp.hint" FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
          <WinTextBox v-model:Text="dlgFileOp.value" PlaceholderText="名称" MinWidth="280" />
          <WinTextBlock v-if="dlgFileOp.err" :Text="dlgFileOp.err" FontSize="12"
                        Foreground="#C42B1C" TextWrapping="Wrap" data-fileop-error="1" />
        </template>
      </div>
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import WinTextBlock from '../../wui/WinTextBlock.vue'
import WinButton from '../../wui/WinButton.vue'
import WinTextBox from '../../wui/WinTextBox.vue'
import WinCheckBox from '../../wui/WinCheckBox.vue'
import WinContentDialog from '../../wui/WinContentDialog.vue'
import { apiGet, apiPost } from '../../api'
import { canWrite } from '../../auth'
import { errText } from '../netGuard'
import { fileOpNameError } from '../fileOpName'
import { copyTextToClipboard } from '../../copyText'
import { fmtBytes, fmtSize } from './serverFormat'
import { findNode, flattenTree, insideServer, joinRel, toNodes, type FileEntry, type FlatRow, type TreeNode } from './fileTree'
import {
  ED_LINE_HEIGHT, ED_PAD_TOP, GUTTER_MAX_LINES, HL_MAX, HL_MODE_NAMES, HL_PALETTE_DARK,
  HL_PALETTE_LIGHT, HL_SYNC_MAX, highlightCode, modeForPath,
} from './highlight'
import { useSwStore } from './swStore'

const store = useSwStore()

const filesPath = ref('')
const files = ref<{ name: string; dir: boolean; size: number; path: string; editable: boolean }[]>([])
const editingPath = ref('')
const fileContent = ref('')
const selectedPath = ref('')
const tree = ref<TreeNode[]>([])
const fileTreeEl = ref<HTMLElement | null>(null)
const treeFocusPath = ref('')
let filePreviewGeneration = 0
// 「这份列表属于哪台服务器」:根目录加载成功时记下 store.activeName。窗口被就地改到另一台服
// (#/server/A → #/server/B,外壳的 watch(nameRef) → reloadAll)时,只清列表不够 —— 必须连目录树、
// 当前目录、选中项与「已打开的文件」一起清掉:
//   * 列表留在屏幕上而 store.activeName 已经是 B,点一行就是去读 B 的同名文件;
//   * 编辑器里还是 A 的内容、editingPath 还指着 server.properties,一次保存(或 60 秒自动保存)
//     就把 A 的内容写进 B —— 两台服的文件名高度重合(server.properties / bukkit.yml …),
//     这是一次没有任何提示的错目标写入。
// 所以本页签把「列表归属」记在 filesLoadedFor 里,loadRoot() 以此判断要不要整体重载。
const filesLoadedFor = ref('')
let filesLoadingFor = ''
const treeRows = computed(() => tree.value.length ? flattenTree(tree.value, 0, []) : [])
const treeItems = computed(() => treeRows.value.filter(row => !row.more))
const treeTabStop = computed(() => treeItems.value.find(row => row.path === treeFocusPath.value)?.path ?? treeItems.value[0]?.path)
const crumbItems = computed(() => {
  const segs = filesPath.value.split('/').filter(Boolean)
  const out: { name: string; path: string }[] = []
  let acc = ''
  for (const s of segs) {
    acc = acc ? acc + '/' + s : s
    out.push({ name: s, path: acc })
  }
  return out
})

async function fetchDir(path: string): Promise<FileEntry[]> {
  const r = await apiGet<{ path: string; files: FileEntry[] }>(
    `/api/servers/${encodeURIComponent(store.activeName)}/files?path=${encodeURIComponent(path)}`)
  return r.files ?? []
}
async function navFiles(path: string) {
  try {
    if (!path) {
      const target = store.activeName
      const list = await fetchDir('')
      // 请求期间地址栏又换了服务器(极快的连续切换):这份列表属于上一台服,必须丢弃 ——
      // 否则晚到的 A 的响应会盖住 B 的列表,页面又回到「列表是 A、写入目标是 B」。
      if (target !== store.activeName) return
      tree.value = toNodes(list)
      files.value = list
      filesPath.value = ''
      selectedPath.value = ''
      filesLoadedFor.value = target
      store.status = ''
      return
    }
    const node = findNode(tree.value, path)
    if (!node) return
    node.loading = true
    const list = await fetchDir(path)
    node.children = toNodes(list)
    node.loaded = true
    node.loading = false
    node.open = true
  } catch (e) { store.status = errText(e) }
}
function refreshFiles() {
  filePreviewGeneration++
  void navFiles('')
}

// 换服务器时清空本页签里全部「属于上一台服」的状态(列表、目录树、当前目录、选中项、已打开文件)。
// 外壳在改 hash 的那一帧(任何 await 之前)调用它,所以不存在「列表还在屏幕上、写入目标已经换了」的窗口。
function resetForServer() {
  filePreviewGeneration++
  files.value = []
  tree.value = []
  filesPath.value = ''
  selectedPath.value = ''
  treeFocusPath.value = ''
  editingPath.value = ''
  fileContent.value = ''
  fileTruncated.value = false
  fileSize.value = 0
  resetHistory('')
  filesLoadedFor.value = ''
  filesLoadingFor = ''
  store.status = ''
}

// 外壳的根加载入口(首屏挂载 / 切到本页签 / 换服务器后都由外壳调)。
// 判据是「列表是否属于当前服务器」,而不是「列表是否为空」—— 后者在换服务器时恒为 false,
// 列表就再也不会重新加载(这正是错目标写入的根因)。
function loadRoot() {
  const target = store.activeName
  if (target && filesLoadingFor === target) return
  if (target && filesLoadedFor.value === target && files.value.length) return
  resetForServer()
  filesLoadingFor = target
  void navFiles('').finally(() => { if (filesLoadingFor === target) filesLoadingFor = '' })
}

async function toggleDir(row: FlatRow) {
  const node = findNode(tree.value, row.path)
  if (!node || node.loading) return
  if (node.open) { node.open = false; return }
  if (!node.loaded) {
    node.loading = true
    try {
      node.children = toNodes(await fetchDir(node.path))
      node.loaded = true
    } catch (e) { store.status = errText(e) } finally { node.loading = false }
  }
  node.open = true
}
function selectDir(path: string) {
  filePreviewGeneration++
  filesPath.value = path
  selectedPath.value = ''
}
function canExpandRow(row: FlatRow) {
  return row.dir && (!row.loaded || row.children.length > 0)
}
function focusTreeRow(path: string) {
  const items = fileTreeEl.value?.querySelectorAll<HTMLElement>('[role="treeitem"]')
  if (!items) return
  for (const item of items) {
    if (item.dataset.path === path) {
      item.focus()
      break
    }
  }
}
function onTreeKeyDown(event: KeyboardEvent, row: FlatRow) {
  if (row.more || event.altKey || event.ctrlKey || event.metaKey) return
  const items = treeItems.value
  const index = items.findIndex(item => item.path === row.path)
  let target: string | undefined
  switch (event.key) {
    case 'Enter':
    case ' ':
      if (!event.repeat) onTreeRowClick(row)
      break
    case 'ArrowUp': target = items[index - 1]?.path; break
    case 'ArrowDown': target = items[index + 1]?.path; break
    case 'Home': target = items[0]?.path; break
    case 'End': target = items.at(-1)?.path; break
    case 'ArrowRight':
      if (canExpandRow(row) && !row.open) void toggleDir(row)
      else if (items[index + 1]?.depth === row.depth + 1) target = items[index + 1].path
      break
    case 'ArrowLeft':
      if (canExpandRow(row) && row.open) void toggleDir(row)
      else if (row.depth > 0) target = row.path.slice(0, row.path.lastIndexOf('/'))
      break
    default: return
  }
  event.preventDefault()
  if (target !== undefined) focusTreeRow(target)
}
function onTreeRowClick(row: FlatRow) {
  if (row.more || !row.path) return
  filePreviewGeneration++
  selectedPath.value = row.path
  if (row.dir) {
    filesPath.value = row.path
    void toggleDir(row)
    return
  }
  if (row.editable) void editFile(row.path)
}
function openFolder() {
  void (async () => {
    try {
      const r = await apiGet<{ dir: string }>(`/api/servers/${encodeURIComponent(store.activeName)}/dir`)
      store.dirPath = r.dir
      // Web 版无法打开资源管理器:复制服务器目录路径代替(Windows openLocalFile)。
      const copied = await copyTextToClipboard(r.dir, { label: '服务器目录路径' })
      store.status = copied.ok ? '已复制服务器目录路径' : copied.message
    } catch (e) { store.status = errText(e) }
  })()
}

const dlgFileOp = ref<{ kind: 'newfile' | 'newdir' | 'rename' | 'delete'; title: string; hint: string; value: string; target: string; err?: string } | null>(null)
function openFileOp(kind: 'newfile' | 'newdir' | 'rename' | 'delete') {
  selectedDirSetup()
  // 每次都从"没有错误"开始(上一次的红字不能留在新对话框里)。
  const titles: Record<string, string> = { newfile: '新建文件', newdir: '新建文件夹', rename: '重命名', delete: '删除' }
  if ((kind === 'rename' || kind === 'delete') && !selectedPath.value) {
    store.status = '请先选择文件或文件夹'
    return
  }
  if (kind === 'rename') {
    const name = selectedPath.value.split('/').pop() ?? ''
    dlgFileOp.value = { kind, title: titles[kind], hint: '输入新的名称(仅名称,不含路径):', value: name, target: selectedPath.value }
    return
  }
  if (kind === 'delete') {
    dlgFileOp.value = { kind, title: titles[kind], hint: '', value: '', target: selectedPath.value }
    return
  }
  dlgFileOp.value = { kind, title: titles[kind], hint: '在「' + (filesPath.value || '服务器目录') + '」中创建:', value: '', target: '' }
}
function selectedDirSetup() {
  if (selectedPath.value) {
    const node = findNode(tree.value, selectedPath.value)
    if (node?.dir) filesPath.value = node.path
  }
}
async function confirmFileOp() {
  const op = dlgFileOp.value
  if (!op) return
  const name = op.value.trim()
  if (op.kind !== 'delete') {
    const why = fileOpNameError(op.kind, name)
    if (why) {
      op.err = why
      dlgFileOp.value = { ...op }
      return
    }
  }
  dlgFileOp.value = null
  filePreviewGeneration++
  try {
    if (op.kind === 'delete') {
      if (!insideServer(op.target)) { store.status = '非法路径'; return }
      // 后端路由是 POST /api/servers/{name}/file/{op}(op = mkdir|rename|delete),
      await apiPost(`/api/servers/${encodeURIComponent(store.activeName)}/file/delete`, { path: op.target })
      store.status = '已删除'
      if (editingPath.value === op.target) { editingPath.value = ''; fileContent.value = ''; fileTruncated.value = false }
      selectedPath.value = ''
      await navFiles('')
      return
    }
    if (op.kind === 'rename') {
      const from = op.target
      if (!insideServer(from)) { store.status = '非法路径'; return }
      const slash = from.lastIndexOf('/')
      const to = joinRel(slash < 0 ? '' : from.slice(0, slash), name)
      if (!insideServer(to)) { store.status = '非法路径'; return }
      await apiPost(`/api/servers/${encodeURIComponent(store.activeName)}/file/rename`, { path: from, new_name: name })
      store.status = '已重命名'
      if (editingPath.value === from) editingPath.value = to
      selectedPath.value = to
      await navFiles('')
      return
    }
    const target = joinRel(filesPath.value, name)
    if (!insideServer(target)) { store.status = '非法路径'; return }
    if (op.kind === 'newfile') {
      // 新建文件直接落一个空文本文件(后端仅允许白名单扩展名)。
      await apiPost(`/api/servers/${encodeURIComponent(store.activeName)}/file`, { path: target, content: '' })
      store.status = '已新建文件'
    } else {
      await apiPost(`/api/servers/${encodeURIComponent(store.activeName)}/file/mkdir`, { path: target })
      store.status = '已新建文件夹'
    }
    await navFiles('')
  } catch (e) {
    const msg = errText(e)
    // 后端若尚未提供文件操作接口(mkdir/rename/delete)会返回 404,给出可读提示。
    store.status = /HTTP 40[45]/.test(msg)
      ? '当前版本暂不支持该文件操作(' + msg + ')'
      : msg
  }
}

const editorMode = ref('text')
const editorWrap = ref(false)
const autoSave = ref(true)
const hlEl = ref<HTMLElement | null>(null)
const taEl = ref<HTMLTextAreaElement | null>(null)
const gutterEl = ref<HTMLElement | null>(null)
// 着色输入:小文件同步(零延迟、无闪烁),大文件延后 200ms 再重扫。
const hlText = ref('')
let hlTimer: ReturnType<typeof setTimeout> | null = null
watch(fileContent, (v) => {
  if (v.length <= HL_SYNC_MAX) {
    if (hlTimer) { clearTimeout(hlTimer); hlTimer = null }
    hlText.value = v
    return
  }
  if (hlTimer) clearTimeout(hlTimer)
  hlTimer = setTimeout(() => { hlText.value = v }, 200)
}, { immediate: true })
const editorTooLarge = computed(() => fileContent.value.length > HL_MAX)
const editorLineCount = computed(() => {
  const t = fileContent.value
  let n = 1
  for (let i = 0; i < t.length; i++) if (t.charCodeAt(i) === 10) n++
  return n
})
// 自动换行时"逻辑行"与"屏幕行"不再一一对应,行号槽/当前行条会错位,故一并隐藏。
const gutterLines = computed(() =>
  editorWrap.value || editorLineCount.value > GUTTER_MAX_LINES ? 0 : editorLineCount.value)
const editorLine = ref(1)
const editorColumn = ref(1)
const editorScrollTop = ref(0)
function syncCaretLine() {
  const ta = taEl.value
  if (!ta) return
  const pos = ta.selectionStart ?? 0
  const before = fileContent.value.slice(0, pos)
  const nl = before.lastIndexOf('\n')
  editorLine.value = (before.match(/\n/g)?.length ?? 0) + 1
  editorColumn.value = pos - nl
}
const activeLineStyle = computed(() => {
  if (editorWrap.value || !gutterLines.value) return { display: 'none' }
  const top = ED_PAD_TOP + (editorLine.value - 1) * ED_LINE_HEIGHT - editorScrollTop.value
  return { top: top + 'px', height: ED_LINE_HEIGHT + 'px' }
})
const editorSyntaxText = computed(() => '语法: ' + (HL_MODE_NAMES[editorMode.value] ?? '纯文本'))
const highlightedCode = computed(() => highlightCode(hlText.value, editorMode.value))
const editorDark = ref(false)
const editorPalette = computed(() => (editorDark.value ? HL_PALETTE_DARK : HL_PALETTE_LIGHT))
let themeObserver: MutationObserver | null = null
let themeMq: MediaQueryList | null = null
function syncEditorTheme() {
  const attr = document.documentElement.dataset.theme
  editorDark.value = attr === 'dark' || (!attr && !!themeMq?.matches)
}
// <pre> 覆盖层跟着 textarea 滚动(Windows RichEditBox 的横向滚动条行为)。
function syncEditorScroll() {
  const ta = taEl.value
  const hl = hlEl.value
  if (!ta) return
  editorScrollTop.value = ta.scrollTop
  if (hl) hl.style.transform = `translate(${-ta.scrollLeft}px, ${-ta.scrollTop}px)`
  // 行号槽只纵向滚动(与 <pre> 同一套行高,靠 transform 对齐,不改布局)。
  const gut = gutterEl.value
  if (gut) gut.style.transform = `translateY(${-ta.scrollTop}px)`
}
const histStack: string[] = []
let histIndex = -1
let lastPushAt = 0
function resetHistory(value: string) {
  histStack.length = 0
  histStack.push(value)
  histIndex = 0
  lastPushAt = 0
}
function pushHistory(value: string) {
  if (histIndex >= 0 && histStack[histIndex] === value) return
  const now = Date.now()
  if (histIndex > 0 && now - lastPushAt < 500) {
    histStack[histIndex] = value
  } else {
    histStack.splice(histIndex + 1)
    histStack.push(value)
    if (histStack.length > 200) histStack.shift()
    histIndex = histStack.length - 1
  }
  lastPushAt = now
}
function tryExec(cmd: string, value?: string): boolean {
  const ta = taEl.value
  if (!ta) return false
  ta.focus()
  type ExecFn = (c: string, ui: boolean, v?: string) => boolean
  const exec = (document as Document & { execCommand?: ExecFn }).execCommand
  if (typeof exec !== 'function') return false
  try { return exec.call(document, cmd, false, value) === true } catch { return false }
}
function editorUndo() {
  if (!editingPath.value) return
  if (histIndex > 0) {
    filePreviewGeneration++
    histIndex--
    fileContent.value = histStack[histIndex] ?? fileContent.value
    void nextTick(syncEditorScroll)
    return
  }
  if (tryExec('undo')) void nextTick(syncEditorScroll)
}
function editorRedo() {
  if (!editingPath.value) return
  if (histIndex < histStack.length - 1) {
    filePreviewGeneration++
    histIndex++
    fileContent.value = histStack[histIndex] ?? fileContent.value
    void nextTick(syncEditorScroll)
    return
  }
  if (tryExec('redo')) void nextTick(syncEditorScroll)
}
function onEditorInput(e: Event) {
  filePreviewGeneration++
  const v = (e.target as HTMLTextAreaElement | null)?.value ?? fileContent.value
  pushHistory(v)
  syncCaretLine()
  void nextTick(syncEditorScroll)
}
// 单光标:insertText 走原生编辑栈(撤销能一起回退);选中多行:整块加/去 4 个空格。
function indentSelection(outdent: boolean) {
  const ta = taEl.value
  if (!ta) return
  const start = ta.selectionStart ?? 0
  const end = ta.selectionEnd ?? 0
  const value = fileContent.value
  const multiline = value.slice(start, end).includes('\n')
  if (!outdent && (!multiline || start === end)) {
    if (tryExec('insertText', '    ')) { syncCaretLine(); return }
  }
  const lineStart = value.lastIndexOf('\n', Math.max(0, start - 1)) + 1
  const blockEnd = end > start ? end : lineStart + (value.slice(lineStart).split('\n')[0]?.length ?? 0)
  const block = value.slice(lineStart, blockEnd)
  const changed = block.split('\n').map((l) => (outdent ? l.replace(/^ {1,4}/, '') : '    ' + l)).join('\n')
  if (changed === block && outdent) return
  const next = value.slice(0, lineStart) + changed + value.slice(blockEnd)
  filePreviewGeneration++
  fileContent.value = next
  pushHistory(next)
  void nextTick(() => {
    ta.selectionStart = lineStart
    ta.selectionEnd = lineStart + changed.length
    syncCaretLine()
  })
}
// Ctrl+S 保存(与 Windows 控件原生快捷键一致)+ Tab 缩进。
function onEditorKeydown(e: KeyboardEvent) {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
    e.preventDefault()
    void saveFile()
    return
  }
  if (e.key === 'Tab' && !e.ctrlKey && !e.metaKey && !e.altKey) {
    if (fileTruncated.value || !canWrite.value) return
    e.preventDefault()
    indentSelection(e.shiftKey)
  }
}

// 大文件只读截断预览的状态(桌面端 ServerFilesPage.xaml.cpp 的 kMaxPreviewBytes=256KB 同款)。
const fileTruncated = ref(false)
const fileSize = ref(0)
const filePreviewLimit = ref(256 * 1024)
async function editFile(path: string) {
  // A later selection or local edit supersedes this read, even for the same file.
  const generation = filePreviewGeneration
  const target = store.activeName
  const current = () => generation === filePreviewGeneration && target === store.activeName
  try {
    let content = ''
    let truncated = false
    let size = 0
    let limit = 256 * 1024
    try {
      const r = await apiGet<{ content: string; truncated?: boolean; size?: number; limit?: number }>(
        `/api/servers/${encodeURIComponent(target)}/file/preview?path=${encodeURIComponent(path)}`)
      content = r.content ?? ''
      truncated = !!r.truncated
      size = r.size ?? content.length
      limit = r.limit ?? limit
    } catch (e) {
      if (!current()) return
      // 后端没有 preview 路由(旧版本)时退回原接口;它会对 >2MB 直接报错。
      if (!/HTTP 404|HTTP 40[45]/.test(errText(e))) throw e
      const r = await apiGet<{ content: string }>(
        `/api/servers/${encodeURIComponent(target)}/file?path=${encodeURIComponent(path)}`)
      content = r.content ?? ''
      size = content.length
    }
    if (!current()) return
    editingPath.value = path
    selectedPath.value = path
    fileContent.value = content
    fileTruncated.value = truncated
    fileSize.value = size
    filePreviewLimit.value = limit
    editorMode.value = modeForPath(path, fileContent.value)
    resetHistory(fileContent.value)
    store.status = truncated
      ? `文件较大（${fmtBytes(size)}），仅显示前 ${Math.round(limit / 1024)} KB 的只读预览，保存已禁用`
      : ''
    await nextTick()
    if (taEl.value) taEl.value.scrollTop = 0
    syncEditorScroll()
    editorLine.value = 1
    editorColumn.value = 1
  } catch (e) { if (current()) store.status = errText(e) }
}
async function saveFile() {
  if (!editingPath.value) return
  if (fileTruncated.value) {
    // 只读预览:写回等于用截断内容覆盖原文件,直接拒绝(与桌面端一致)。
    store.status = '只读预览:文件过大,已禁用保存(请在文件管理器中下载/编辑)'
    return
  }
  // 保存前后保持光标/选区不变:着色层重绘不能把用户正在编辑的位置弄丢
  // (尤其 Ctrl+S 或 60 秒自动保存发生在输入过程中时)。
  const ta = taEl.value
  const selStart = ta?.selectionStart ?? null
  const selEnd = ta?.selectionEnd ?? null
  try {
    await apiPost(`/api/servers/${encodeURIComponent(store.activeName)}/file`,
      { path: editingPath.value, content: fileContent.value })
    store.status = '已保存'
  } catch (e) { store.status = errText(e) }
  await nextTick()
  if (ta && selStart !== null && selEnd !== null && document.activeElement === ta) {
    ta.selectionStart = selStart
    ta.selectionEnd = selEnd
  }
  syncEditorScroll()
}

// 自动保存(Windows AutoSaveBox,默认勾选):文件打开期间每 60 秒写盘一次。
let autoSaveTimer: ReturnType<typeof setInterval> | null = null
onMounted(() => {
  // 根加载入口交给外壳:拆分前由外壳在首屏挂载/切到本页签的**同一时刻**调用 navFiles(''),
  // 这里不能自己提前发请求,否则接口序列会变。
  // loadRoot 自己保证「列表属于当前服务器」(换服/未加载都会整体重载);
  // reset 是外壳在改 hash 的那一帧调用的,用来消掉「列表还留在屏幕上」的时间窗。
  store.registerFiles({ loadRoot, reset: resetForServer })
  if (autoSaveTimer) return
  autoSaveTimer = setInterval(() => {
    if (autoSave.value && editingPath.value && !fileTruncated.value) void saveFile()
  }, 60000)
  themeMq = window.matchMedia('(prefers-color-scheme: dark)')
  themeMq.addEventListener('change', syncEditorTheme)
  themeObserver = new MutationObserver(syncEditorTheme)
  themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] })
  syncEditorTheme()
})
onBeforeUnmount(() => {
  if (autoSaveTimer) { clearInterval(autoSaveTimer); autoSaveTimer = null }
  themeMq?.removeEventListener('change', syncEditorTheme)
  themeObserver?.disconnect()
  themeObserver = null
  themeMq = null
})

// 关闭事件(点「确定」也会触发)不能把"校验失败、想留在原地"的状态清掉。
function onFileOpClosed() {
  if (dlgFileOp.value?.err) return
  dlgFileOp.value = null
}
</script>

<style scoped>
.sw-body { flex: 1; min-height: 0; overflow: auto; display: flex; gap: 16px; }
.files-bar { display: flex; align-items: center; gap: 12px; margin-bottom: 8px; flex-wrap: wrap; }
.file-list { display: flex; flex-direction: column; gap: 4px; max-width: 860px; }
.file-row {
  display: flex; align-items: center; gap: 12px; padding: 6px 12px; border-radius: 8px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.editor { margin-top: 10px; }
.files-body { align-items: stretch; }
.files-tree-col {
  width: 380px; flex: 0 0 auto; min-width: 0; display: flex; flex-direction: column;
  padding-right: 14px; border-right: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.crumbs { display: flex; align-items: center; flex-wrap: wrap; gap: 2px; margin-bottom: 6px; font-size: 12px; }
.crumb {
  cursor: pointer; padding: 1px 4px; border: 0; border-radius: 4px; font: inherit;
  background: transparent; color: var(--accent-text-fill-color-primary, #005fb8);
}
.crumb:hover { background: var(--ctrl-fill-secondary, #f0f0f0); }
.crumb.is-current { color: var(--text-primary, #1b1b1b); cursor: default; font-weight: 600; }
.crumb-sep { opacity: 0.5; }
.tree-list { flex: 1; min-height: 160px; max-width: none; overflow: auto; }
.tree-row { cursor: pointer; gap: 6px; padding: 4px 8px; }
.tree-row.is-selected { border-color: var(--accent-fill-default, #005fb8); background: var(--fill-color-accent-tertiary, #d9efff); }
.crumb:focus-visible, .tree-row:focus-visible { outline: 2px solid var(--text-primary, #1b1b1b); outline-offset: -2px; }
.tree-row .avatar { font-size: 13px; }
.expander, .expander-empty {
  width: 14px; flex: 0 0 auto; text-align: center; opacity: 0.75;
  font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif; font-size: 10px;
}
.files-ops { margin-top: 8px; margin-bottom: 6px; gap: 8px; }
.files-editor-col { flex: 1; min-width: 0; display: flex; flex-direction: column; }
/* 语法着色编辑器:行号槽 + <pre> 着色层 + 当前行高亮条 + 透明 textarea
   (Consolas 13px,行高统一用 --ed-line,否则行号/当前行条与文本错位)。 */
.editor-wrap {
  --ed-line: 19px;
  /* 调色板:浅色为默认,深色/浅色由 :style 上的 editorPalette 覆盖
     (键名对应桌面端 ServerFilesPageHighlight.h 的 Palette)。
     必须挂在祖先元素:.hl 自身不能再声明 --tk-*,否则内联深色调色板会被
     "自身声明胜过继承"吃掉,永远停在浅色。 */
  --tk-def: #1F1F1F; --tk-key: #0451A5; --tk-str: #A31515; --tk-num: #098658;
  --tk-kw: #0000FF; --tk-comment: #008000; --tk-ts: #6B7280; --tk-var: #267F99;
  --tk-info: #2563EB; --tk-warn: #B45309; --tk-err: #DC2626; --tk-dbg: #9A9A9A;
  display: flex; flex: 1; min-height: 320px; min-width: 0; overflow: hidden;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6); border-radius: 6px;
  background: var(--fill-color-card-background-default, #fcfcfc);
}
.editor-gutter {
  flex: 0 0 auto; width: 48px; position: relative; overflow: hidden;
  border-right: 1px solid var(--stroke-color-card-default, #e6e6e6);
  color: var(--tk-ts);
}
.editor-gutter-inner { position: absolute; top: 0; left: 0; right: 0; padding-top: 8px; will-change: transform; }
.ed-ln {
  height: var(--ed-line); line-height: var(--ed-line); text-align: right; padding-right: 8px;
  font-family: Consolas, 'Courier New', monospace; font-size: 12px; user-select: none;
}
.ed-ln.is-current { color: var(--tk-def); font-weight: 600; }
.editor-shell { position: relative; flex: 1; min-width: 0; overflow: hidden; }
.ed-active-line {
  position: absolute; left: 0; right: 0; top: 0; z-index: 0; pointer-events: none;
  background: rgba(0, 120, 215, 0.09);
}
.editor-shell .hl, .editor-shell .ta-editor {
  position: absolute; inset: 0; margin: 0; padding: 8px 10px; border: 0; outline: none;
  font-family: Consolas, 'Courier New', monospace; font-size: 13px; line-height: var(--ed-line);
  tab-size: 4; white-space: pre; word-break: normal; overflow-wrap: normal;
}
.editor-shell .hl { overflow: hidden; pointer-events: none; color: var(--tk-def); z-index: 1; }
.editor-shell .ta-editor {
  width: 100%; height: 100%; resize: none; background: transparent; color: transparent;
  caret-color: var(--tk-def); overflow: auto; white-space: pre; z-index: 2;
}
.editor-shell .ta-editor::selection { background: rgba(0, 120, 215, 0.3); }
/* 超大文件(不着色)时文本必须由 textarea 自己显示,否则一片空白 */
.editor-shell .ta-editor.is-plain { color: var(--tk-def); }
/* 自动换行开启时 textarea(wrap=soft)与覆盖层必须同样换行才对得齐 */
.editor-shell.is-wrap .hl, .editor-shell.is-wrap .ta-editor { white-space: pre-wrap; word-break: break-word; }
.editor-bar { display: flex; align-items: center; gap: 10px; margin-top: 8px; flex-wrap: wrap; }
.quick-dlg { display: flex; flex-direction: column; gap: 8px; min-width: 300px; }
</style>
