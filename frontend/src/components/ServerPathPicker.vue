<template>
  <!--
    ServerPathPicker:服务器侧路径选择器。

    为什么需要它:Web 版的浏览器永远看不到服务器主机的文件系统,
    `<input type=file>` 只会把本机文件传上去,**不会给出任何本地真实路径**。
    所以「服务器上的目录/文件」只能由后端列目录:GET /api/fssel/list。
    这个弹窗就是那个浏览器:列出的每一项都是**服务器主机上**的真实路径。
    本机文件要不要传上去由调用方(PathInput 的「上传本机…」按钮)决定,与这里无关。
  -->
  <WinContentDialog
    v-if="IsOpen"
    :IsOpen="IsOpen"
    :Title="Mode === 'file' ? '选择服务器上的文件' : '选择服务器上的目录'"
    :PrimaryButtonText="Mode === 'file' ? '使用此文件' : '使用此目录'"
    :IsPrimaryButtonEnabled="canConfirm"
    CloseButtonText="取消"
    @PrimaryButtonClick="confirm"
    @CloseButtonClick="close"
    @Closed="close">
    <div class="spp">
      <div class="spp-roots">
        <WinTextBlock Text="快捷位置:" FontSize="12" Opacity="0.7" />
        <WinButton v-for="r in roots" :key="r.path" :Content="r.label" FontSize="12"
                   @click="open(r.path)" />
      </div>

      <div class="spp-nav">
        <WinButton Content="↑ 上级" FontSize="12" :IsEnabled="!!parent" @click="open(parent)" />
        <WinTextBox v-model:Text="draft" PlaceholderText="服务器上的路径,例如 /srv/minecraft" MinWidth="320" />
        <WinButton Content="前往" FontSize="12" @click="open(draft)" />
        <WinButton Content="刷新" FontSize="12" @click="open(path || draft)" />
      </div>

      <WinTextBlock :Text="'当前目录: ' + (path || '—')" FontSize="12" IsTextSelectionEnabled TextWrapping="Wrap" />
      <WinTextBlock v-if="message" :Text="message" FontSize="12" Foreground="#C42B1C" TextWrapping="Wrap" />

      <div class="spp-list">
        <div v-if="loading" class="spp-empty">正在读取服务器目录…</div>
        <template v-else>
          <div v-for="d in dirs" :key="d.path" class="spp-item spp-dir"
               :class="{ sel: selected === d.path }"
               @click="enter(d.path)">
            <span class="spp-icon">&#xE8B7;</span>
            <span class="spp-name">{{ d.name }}</span>
          </div>
          <div v-for="f in files" :key="f.path" class="spp-item"
               :class="{ sel: Mode === 'file' && selected === f.path }"
               @click="pickFile(f.path)">
            <span class="spp-icon">&#xE7C3;</span>
            <span class="spp-name">{{ f.name }}</span>
            <span class="spp-size">{{ humanSize(f.size) }}</span>
          </div>
          <div v-if="!dirs.length && !files.length" class="spp-empty">(这个目录是空的)</div>
          <div v-if="truncated" class="spp-empty">(条目过多,只显示前 {{ dirs.length + files.length }} 项)</div>
        </template>
      </div>

      <WinTextBlock :Text="Mode === 'file' ? '点目录进入;点文件选中后按「使用此文件」。' : '点目录进入;按「使用此目录」选中当前目录。'"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
    </div>
  </WinContentDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinButton from '../wui/WinButton.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import { apiGet } from '../api'

interface FsEntry { name: string; path: string; is_dir: boolean; size: number }
interface FsRoot { label: string; path: string }
interface FsList {
  ok: boolean
  path: string
  parent?: string
  message?: string
  dirs?: FsEntry[]
  files?: FsEntry[]
  roots?: FsRoot[]
  truncated?: boolean
}

const props = withDefaults(defineProps<{
  IsOpen: boolean
  Mode?: 'dir' | 'file'
  StartPath?: string
}>(), {
  Mode: 'dir',
  StartPath: '',
})

const emit = defineEmits<{
  Close: []
  Picked: [path: string]
}>()

const path = ref('')
const parent = ref('')
const draft = ref('')
const dirs = ref<FsEntry[]>([])
const files = ref<FsEntry[]>([])
const roots = ref<FsRoot[]>([])
const truncated = ref(false)
const loading = ref(false)
const message = ref('')
const selected = ref('')

const canConfirm = computed(() => {
  if (props.Mode === 'file') return !!selected.value
  return !!path.value && !message.value
})

function humanSize(n: number): string {
  if (!Number.isFinite(n) || n < 0) return ''
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1) + ' GB'
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MB'
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(0) + ' KB'
  return String(n) + ' B'
}

async function open(p: string) {
  loading.value = true
  message.value = ''
  try {
    const r = await apiGet<FsList>(`/api/fssel/list?path=${encodeURIComponent(p || '')}`)
    path.value = r.path ?? ''
    draft.value = r.path ?? ''
    parent.value = r.parent ?? ''
    dirs.value = r.dirs ?? []
    files.value = r.files ?? []
    roots.value = r.roots ?? []
    truncated.value = !!r.truncated
    selected.value = ''
    if (r.ok === false && r.message) message.value = r.message
  } catch (e) {
    message.value = e instanceof Error ? e.message : String(e)
  } finally {
    loading.value = false
  }
}

function enter(p: string) {
  void open(p)
}

function pickFile(p: string) {
  if (props.Mode !== 'file') return
  selected.value = p
}

function confirm() {
  if (!canConfirm.value) return
  const use = props.Mode === 'file' ? selected.value : path.value
  if (!use) return
  emit('Picked', use)
  close()
}

function close() {
  emit('Close')
}

// 每次打开都从 StartPath 重新开始(StartPath 是文件时后端会退到它所在目录)。
watch(() => props.IsOpen, (v) => {
  if (v) {
    selected.value = ''
    void open(props.StartPath)
  }
}, { immediate: true })
</script>

<style scoped>
.spp {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 560px;
  max-width: 720px;
}

.spp-roots,
.spp-nav {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.spp-list {
  display: flex;
  flex-direction: column;
  min-height: 160px;
  max-height: 320px;
  overflow: auto;
  border: 1px solid rgba(128, 128, 128, 0.25);
  border-radius: 4px;
  padding: 4px;
}

.spp-item {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 4px 6px;
  border-radius: 3px;
  cursor: pointer;
  min-width: 0;
}

.spp-item:hover {
  background: rgba(128, 128, 128, 0.15);
}

.spp-item.sel {
  background: rgba(0, 120, 212, 0.18);
}

.spp-icon {
  font-family: 'CCGSLIcons', 'Segoe Fluent Icons', sans-serif;
  flex: 0 0 auto;
  opacity: 0.8;
}

.spp-name {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 13px;
}

.spp-size {
  flex: 0 0 auto;
  font-size: 11px;
  opacity: 0.6;
}

.spp-empty {
  padding: 8px;
  font-size: 12px;
  opacity: 0.7;
}
</style>
