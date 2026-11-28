<template>
  <div class="path-input">
    <!--
      一行:路径输入框 + 服务器侧「浏览服务器…」+「校验」+ 本机上传按钮。

      Web 版的语义边界(务必分清):
        · 输入框里的值永远是**服务器主机上的路径**(可手输/粘贴,或用「浏览服务器…」挑选);
        · 「上传本机文件…/上传本机文件夹…/上传压缩包…」是「把用户电脑上的东西**复制**到
          服务器」的动作,成功后回填的是服务器上的落地路径 —— 按钮文案必须写出「上传本机」,
          不能写成「浏览/选择」,否则用户会以为在挑服务器上的文件。
    -->
    <div class="pi-row">
      <WinTextBox
        class="pi-text"
        v-model:Text="text"
        :PlaceholderText="PlaceholderText"
        :MinWidth="MinWidth"
        :IsEnabled="!Disabled" />
      <WinButton v-if="showBrowse" :Content="browseLabel" :IsEnabled="canPick" @click="openPicker" />
      <WinButton v-if="showCheck" Content="校验" :IsEnabled="!Disabled && !checking" @click="runCheck" />
      <WinButton v-if="showFileUpload" :Content="uploadFileLabel" :IsEnabled="canPick" @click="onBrowseFile" />
      <WinButton v-if="showFolderUpload" Content="上传本机文件夹…" :IsEnabled="canPick" @click="onBrowseDir" />
      <WinButton v-if="showArchiveUpload" Content="上传压缩包…" :IsEnabled="canPick" @click="onBrowseArchive" />
    </div>

    <!-- 小字提示:这一行必须与上面按钮的真实行为一致 -->
    <WinTextBlock :Text="hintText" FontSize="12" Opacity="0.6" TextWrapping="Wrap" />

    <!-- 校验结果(后端 /api/fssel/check 的中文原文) -->
    <WinTextBlock v-if="checkMsg" :Text="checkMsg" FontSize="12"
                  :Foreground="checkOk ? '#0F7B0F' : '#C42B1C'" TextWrapping="Wrap" />

    <!-- 进度行:拆成多个文本节点,便于 DOM 翻译器逐段翻译 -->
    <div v-if="busy" class="pi-line">
      <WinTextBlock Text="上传中" FontSize="12" Opacity="0.8" />
      <WinTextBlock v-if="totalBytes > 0" :Text="percentText" FontSize="12" Opacity="0.8" />
      <WinTextBlock :Text="sentText" FontSize="12" Opacity="0.8" />
    </div>
    <div v-else-if="doneName" class="pi-line">
      <WinTextBlock Text="已上传到服务器: " FontSize="12" Foreground="#0F7B0F" />
      <WinTextBlock :Text="donePath || doneName" FontSize="12" Foreground="#0F7B0F" TextWrapping="Wrap" />
    </div>
    <div v-else-if="error" class="pi-line">
      <WinTextBlock Text="上传失败: " FontSize="12" Foreground="#C42B1C" />
      <WinTextBlock :Text="error" FontSize="12" Foreground="#C42B1C" TextWrapping="Wrap" />
    </div>

    <!-- 服务器侧路径选择器:列的是服务器主机上的目录/文件 -->
    <ServerPathPicker
      :IsOpen="pickerOpen"
      :Mode="checkMode"
      :StartPath="text"
      @Close="pickerOpen = false"
      @Picked="onPicked" />

    <!-- 隐藏的原生选择框:file/archive 用单文件,dir 用 webkitdirectory 多选 + 压缩包 -->
    <input
      v-if="Mode !== 'dir' && Mode !== 'serverdir'"
      ref="singleInput"
      class="pi-file"
      type="file"
      :accept="singleAccept"
      @change="onSingleChange" />
    <template v-else>
      <input
        v-if="Mode === 'dir'"
        ref="dirInput"
        class="pi-file"
        type="file"
        multiple
        webkitdirectory
        :accept="Accept"
        @change="onDirChange" />
      <input
        ref="archiveInput"
        class="pi-file"
        type="file"
        :accept="ARCHIVE_ACCEPT"
        @change="onArchiveChange" />
    </template>
  </div>
</template>

<script setup lang="ts">
// PathInput:需要「路径」的输入框统一走这里。
//   1. 手输/粘贴服务器路径,或用「浏览服务器…」在后端列出的服务器目录里挑(默认手段);
//   2. 用「上传本机…」把用户电脑上的文件/文件夹传到服务器(POST /api/upload*),
//      再把服务器上的落地路径回填进输入框 —— 这是**复制**,按钮文案里必须写明。
import { computed, onBeforeUnmount, ref } from 'vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinButton from '../wui/WinButton.vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import ServerPathPicker from './ServerPathPicker.vue'
import {
  apiGet,
  apiUploadArchive, apiUploadFile, apiUploadFolder,
  type UploadedItem, type UploadProgress,
} from '../api'

type Mode = 'file' | 'archive' | 'dir' | 'serverdir'

const props = withDefaults(defineProps<{
  Text?: string
  PlaceholderText?: string
  Kind?: string
  Mode?: Mode
  ButtonContent?: string
  MinWidth?: number | string
  Accept?: string
  Disabled?: boolean
  Hint?: string
  ServerBrowse?: boolean
  AllowUpload?: boolean
  ShowCheck?: boolean
}>(), {
  Text: '',
  PlaceholderText: '',
  Kind: 'any',
  Mode: 'file',
  ButtonContent: '',
  MinWidth: '',
  Accept: '',
  Disabled: false,
  Hint: '',
  ServerBrowse: true,
  AllowUpload: true,
  ShowCheck: true,
})

const emit = defineEmits<{
  'update:Text': [value: string]
  Uploaded: [item: UploadedItem]
  Checked: [result: FsCheck]
}>()

interface FsCheck {
  ok?: boolean
  exists?: boolean
  is_dir?: boolean
  is_file?: boolean
  path?: string
  resolved?: string
  writable?: boolean
  message?: string
}

const MAX_FILE_BYTES = 512 * 1024 * 1024
const MAX_FOLDER_BYTES = 2048 * 1024 * 1024
const ARCHIVE_ACCEPT = '.zip,.tar,.tar.gz,.tgz'
const KIND_ACCEPT: Record<string, string> = {
  core: '.jar', jar: '.jar', zip: '.zip', pack: '.zip,.mrpack', script: '.sh,.bat',
}

const singleInput = ref<HTMLInputElement | null>(null)
const dirInput = ref<HTMLInputElement | null>(null)
const archiveInput = ref<HTMLInputElement | null>(null)

const busy = ref(false)
const error = ref('')
const doneName = ref('')
const donePath = ref('')
const loadedBytes = ref(0)
const totalBytes = ref(0)
const pickerOpen = ref(false)
const checking = ref(false)
const checkMsg = ref('')
const checkOk = ref(false)
// 卸载后不得再触碰状态(慢上传期间用户切走页面是常态)。
let disposed = false

const text = computed({
  get: () => props.Text ?? '',
  set: (v: string) => emit('update:Text', v),
})

const canPick = computed(() => !props.Disabled && !busy.value)

const isDirMode = computed(() => props.Mode === 'dir' || props.Mode === 'serverdir')
const checkMode = computed<'dir' | 'file'>(() => (isDirMode.value ? 'dir' : 'file'))

const showBrowse = computed(() => props.ServerBrowse)
const showCheck = computed(() => props.ShowCheck)
const showFileUpload = computed(() =>
  props.AllowUpload && (props.Mode === 'file' || props.Mode === 'archive'))
const showFolderUpload = computed(() => props.AllowUpload && props.Mode === 'dir')
const showArchiveUpload = computed(() =>
  props.AllowUpload && (props.Mode === 'dir' || props.Mode === 'archive'))

const uploadFileLabel = computed(() => {
  if (props.ButtonContent) return props.ButtonContent
  return props.Mode === 'archive' ? '上传压缩包…' : '上传本机文件…'
})

const browseLabel = '浏览服务器…'

const singleAccept = computed(() => {
  if (props.Accept) return props.Accept
  if (props.Mode === 'archive') return ARCHIVE_ACCEPT
  return KIND_ACCEPT[props.Kind.toLowerCase()] ?? ''
})

const archiveKind = computed(() => (props.Kind === 'pack' ? 'pack' : 'folder'))

const hintText = computed(() => {
  if (props.Hint) return props.Hint
  if (props.Mode === 'serverdir') {
    return '这里是服务器主机上的目录路径:可直接输入/粘贴,或点「浏览服务器…」在服务器上挑选;「校验」确认它存在且可写'
  }
  if (props.Mode === 'dir') {
    return '这里填服务器主机上的目录路径(可手输或用「浏览服务器…」挑选);「上传本机文件夹…/上传压缩包…」会把本机内容复制到服务器,不会改动本机原文件'
  }
  if (props.Mode === 'archive') {
    return '这里填服务器主机上的压缩包路径(可手输或用「浏览服务器…」挑选);「上传压缩包…」会把本机压缩包传到服务器并解压'
  }
  return '这里填服务器主机上的文件路径(可手输或用「浏览服务器…」挑选);「上传本机文件…」会把本机文件复制到服务器并回填服务器路径'
})

const percentText = computed(() => `${Math.min(100, Math.round((loadedBytes.value / totalBytes.value) * 100))}%`)
const sentText = computed(() => (totalBytes.value > 0
  ? `已传 ${humanSize(loadedBytes.value)} / ${humanSize(totalBytes.value)}`
  : `已传 ${humanSize(loadedBytes.value)}`))

function humanSize(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '—'
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1) + ' GB'
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MB'
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(0) + ' KB'
  return String(n) + ' B'
}

function firstSegment(p: string): string {
  return p.replace(/\\/g, '/').split('/')[0] ?? ''
}

const onProgress: UploadProgress = (loaded, total) => {
  if (disposed) return
  loadedBytes.value = loaded
  totalBytes.value = total > 0 ? total : 0
}

function resetLine() {
  error.value = ''
  doneName.value = ''
  donePath.value = ''
  loadedBytes.value = 0
  totalBytes.value = 0
  checkMsg.value = ''
}

async function run(task: () => Promise<UploadedItem>) {
  resetLine()
  busy.value = true
  try {
    const item = await task()
    if (disposed) return
    doneName.value = item.name || item.path
    donePath.value = item.path
    // 上传成功的唯一目的:把服务器上的绝对路径填回输入框。
    text.value = item.path
    emit('Uploaded', item)
  } catch (e) {
    if (disposed) return
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (!disposed) busy.value = false
  }
}

function takeFiles(el: HTMLInputElement): File[] {
  const list = Array.from(el.files ?? [])
  el.value = ''
  return list
}

// 「浏览服务器…」:打开服务器侧目录选择器(不是浏览器本地选择框)。
function openPicker() {
  checkMsg.value = ''
  pickerOpen.value = true
}

function onPicked(p: string) {
  text.value = p
  checkMsg.value = ''
}

// 「校验」:后端检查存在性/类型/权限,回中文原因。
async function runCheck() {
  const p = text.value.trim()
  if (!p) {
    checkOk.value = false
    checkMsg.value = '请先填写路径'
    return
  }
  checking.value = true
  try {
    const r = await apiGet<FsCheck>(
      `/api/fssel/check?path=${encodeURIComponent(p)}&mode=${checkMode.value}`)
    checkOk.value = !!r.ok
    let msg = r.message ?? (r.ok ? '路径可用' : '路径不可用')
    // 相对路径会被后端按数据目录解析:把实际用的绝对路径说清楚。
    if (r.resolved && r.resolved !== p) msg += `(实际使用: ${r.resolved})`
    checkMsg.value = msg
    emit('Checked', r)
  } catch (e) {
    checkOk.value = false
    checkMsg.value = '校验失败: ' + (e instanceof Error ? e.message : String(e))
  } finally {
    checking.value = false
  }
}

async function onSingleChange(ev: Event) {
  await pickSingleFile(ev, false)
}

// dir/archive 模式的「上传压缩包…」:必须走解压接口,否则只会把 .zip 原样传上去,
// 回填的路径是个文件而不是目录(serverDir / 导入文件夹都指望着它是个目录)。
async function onArchiveChange(ev: Event) {
  await pickSingleFile(ev, true)
}

async function pickSingleFile(ev: Event, forceArchive: boolean) {
  const file = takeFiles(ev.target as HTMLInputElement)[0]
  if (!file) return
  if (file.size > MAX_FILE_BYTES) {
    resetLine()
    error.value = '文件超过大小上限(512 MB)'
    return
  }
  const asArchive = forceArchive || props.Mode === 'archive'
  await run(() => (asArchive
    ? apiUploadArchive(file, archiveKind.value, onProgress)
    : apiUploadFile(file, props.Kind || 'any', onProgress)))
}

async function onDirChange(ev: Event) {
  const files = takeFiles(ev.target as HTMLInputElement)
  if (!files.length) return
  if (files.some((f) => f.size > MAX_FILE_BYTES)) {
    resetLine()
    error.value = '文件超过大小上限(512 MB)'
    return
  }
  if (files.reduce((n, f) => n + f.size, 0) > MAX_FOLDER_BYTES) {
    resetLine()
    error.value = '目录超过大小上限(2048 MB)'
    return
  }
  const paths = files.map((f) => f.webkitRelativePath || f.name)
  await run(() => apiUploadFolder(files, paths, firstSegment(paths[0]), onProgress))
}

function onBrowseFile() {
  singleInput.value?.click()
}

function onBrowseDir() {
  dirInput.value?.click()
}

function onBrowseArchive() {
  archiveInput.value?.click()
}

onBeforeUnmount(() => {
  disposed = true
  busy.value = false
  loadedBytes.value = 0
  totalBytes.value = 0
})
</script>

<style scoped>
.path-input {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  flex: 1 1 auto;
}

.pi-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  min-width: 0;
}

/* WinTextBox 根节点自带 width:100%,这里给一个显式 flex-basis,
   否则它在 flex-wrap 行里会独占一行、把按钮挤到下一行。 */
.pi-text {
  flex: 1 1 220px;
  min-width: 0;
}

.pi-line {
  display: flex;
  align-items: baseline;
  gap: 6px;
  flex-wrap: wrap;
  min-width: 0;
}

.pi-file {
  display: none;
}
</style>
