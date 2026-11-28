<template>
  <div class="sw-body">
    <div class="settings-form">
      <div class="settings-head">
        <WinTextBlock Text="服务器设置" FontSize="28" IsSemiBold />
        <WinButton Content="刷新" @click="store.refreshSettings" />
      </div>
      <WinTextBlock Text="服务器名称" FontSize="12" IsSemiBold />
      <WinTextBox v-model:Text="store.setName" :IsReadOnly="!canWrite" MinWidth="220" />

      <template v-if="store.isJava">
        <WinTextBlock Text="Java" FontSize="12" IsSemiBold Margin="0,10,0,0" />
        <div class="mem-row">
          <WinComboBox :ItemsSource="javaItems" :SelectedIndex="store.setJavaIndex" :IsEnabled="canWrite" MinWidth="280"
                       @update:SelectedIndex="(i: number) => (store.setJavaIndex = i)" />
          <WinButton Content="重新检测" @click="store.loadJavaList" />
        </div>
        <WinTextBlock Text="内存" FontSize="12" IsSemiBold Margin="0,10,0,0" />
        <div class="mem-row">
          <div class="mem-cell">
            <WinTextBlock Text="最小内存" FontSize="12" Opacity="0.7" />
            <WinNumberBox v-model:Value="store.setMinMem" :Minimum="setMemMinLimit" :SmallChange="setMemStepSize"
                          :IsEnabled="canWrite" SpinButtonPlacementMode="Compact" MinWidth="120" />
          </div>
          <div class="mem-cell">
            <WinTextBlock Text="最大内存" FontSize="12" Opacity="0.7" />
            <WinNumberBox v-model:Value="store.setMaxMem" :Minimum="setMemMinLimit" :SmallChange="setMemStepSize"
                          :IsEnabled="canWrite" SpinButtonPlacementMode="Compact" MinWidth="120" />
          </div>
          <div class="mem-cell">
            <WinTextBlock Text="单位" FontSize="12" Opacity="0.7" />
            <WinComboBox :ItemsSource="memoryUnits" :SelectedIndex="store.setMemUnit === 'G' ? 1 : 0" :IsEnabled="canWrite" MinWidth="80"
                         @update:SelectedIndex="(i: number) => onSetMemUnitChange(i === 1 ? 'G' : 'M')" />
          </div>
        </div>
        <WinTextBlock Text="JVM 参数" FontSize="12" IsSemiBold Margin="0,10,0,0" />
        <textarea v-model="store.setJvmArgs" class="ta jvm-ta" spellcheck="false" :readonly="!canWrite" placeholder="每行一个参数"></textarea>
        <div class="mem-row" style="margin-top: 8px">
          <WinToggleSwitch :IsOn="store.setRestartOnCrash" :IsEnabled="canWrite"
                           @Toggled="(e: { IsOn: boolean }) => (store.setRestartOnCrash = e.IsOn)" />
          <WinTextBlock Text="崩溃后自动重启" FontSize="12" />
        </div>
        <WinTextBlock Text="更换核心" FontSize="12" IsSemiBold Margin="0,10,0,0" />
        <div class="mem-row">
          <PathInput v-model:Text="store.newCorePath" Kind="core" Mode="file" MinWidth="280"
                     :Disabled="!canWrite"
                     :PlaceholderText="store.corePathBox || '选择新的核心文件'"
                     Hint="可粘贴绝对路径或从本机上传(上传后会放到服务器数据目录)" />
        </div>
        <WinCheckBox v-model:IsChecked="store.deleteOldCore" :IsEnabled="canWrite" Content="删除旧核心" />
      </template>

      <!-- 关闭命令:每服务器可配(桌面端 ServerSettingsPage.xaml 同一控件与文案)。
           留空 = 用默认 stop;支持多条(每行一条),停服时依次发送。 -->
      <WinTextBlock Text="关闭命令" FontSize="12" IsSemiBold Margin="0,10,0,0" />
      <textarea v-model="store.setStopCommands" class="ta jvm-ta" spellcheck="false" :readonly="!canWrite"
                placeholder="留空则使用默认 stop，每行一条"></textarea>
      <WinTextBlock Text="点击「关闭服务器」时向控制台发送的命令，默认 stop。使用 Ctrl-C 关闭或外部脚本启动的服务器不受此项影响。"
                    FontSize="12" Opacity="0.7" TextWrapping="Wrap" />

      <div class="mem-row" style="margin-top: 12px">
        <div class="mem-cell">
          <WinTextBlock Text="输出编码" FontSize="12" IsSemiBold />
          <WinComboBox :ItemsSource="encodings" :SelectedIndex="store.setOutIndex" :IsEnabled="canWrite" MinWidth="140"
                       @update:SelectedIndex="(i: number) => (store.setOutIndex = i)" />
        </div>
        <div class="mem-cell">
          <WinTextBlock Text="输入编码" FontSize="12" IsSemiBold />
          <WinComboBox :ItemsSource="inputEncodings" :SelectedIndex="store.setInIndex" :IsEnabled="canWrite" MinWidth="140"
                       @update:SelectedIndex="(i: number) => (store.setInIndex = i)" />
        </div>
      </div>

      <!-- Steam: Egg 配置(启动变量,与 Windows EggConfigCard 一致) -->
      <div v-if="store.isSteam" class="egg-card">
        <WinTextBlock Text="游戏配置(启动变量)" FontSize="13" IsSemiBold />
        <WinTextBlock :Text="store.eggGameName || '未记录游戏配置'" FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
        <div v-for="v in store.eggVars" :key="v.env" class="egg-var">
          <WinTextBlock :Text="v.label" FontSize="12" IsSemiBold />
          <WinTextBlock v-if="v.desc" :Text="v.desc" FontSize="11" Opacity="0.65" TextWrapping="Wrap" />
          <WinTextBox v-model:Text="v.value" :IsReadOnly="!v.editable || !canWrite" :MinWidth="280" />
        </div>
        <WinTextBlock v-if="!store.eggVars.length" Text="该游戏没有可配置的变量。" FontSize="12" Opacity="0.6" />
      </div>

      <WinButton v-if="canWrite" Content="保存设置" Style="AccentButtonStyle" HorizontalAlignment="Left"
                 MinWidth="140" Margin="0,12,0,0" :IsEnabled="!(store.busyOp)" @click="saveSettings" />
      <WinTextBlock v-if="store.status" :Text="store.status" FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import WinTextBlock from '../../wui/WinTextBlock.vue'
import WinButton from '../../wui/WinButton.vue'
import WinTextBox from '../../wui/WinTextBox.vue'
import WinNumberBox from '../../wui/WinNumberBox.vue'
import WinComboBox from '../../wui/WinComboBox.vue'
import WinToggleSwitch from '../../wui/WinToggleSwitch.vue'
import WinCheckBox from '../../wui/WinCheckBox.vue'
import PathInput from '../PathInput.vue'
import { apiPost } from '../../api'
import { canWrite } from '../../auth'
import { errText } from '../netGuard'
import { ENCODINGS, INPUT_ENCODINGS, MEMORY_UNITS, useSwStore } from './swStore'

const store = useSwStore()

const javaItems = computed(() => store.javaList.map((j) => ({ Content: `Java ${j.major} · ${j.path}` })))
const encodings = ENCODINGS
const inputEncodings = INPUT_ENCODINGS
const memoryUnits = MEMORY_UNITS

// 内存「显示单位」与后端 MB 的换算。
//
// 后端一律以 MB 存(MinMemMB / MaxMemMB)并固定下发 `-Xms/-Xmx nM`,memory_unit 只是
// 显示用的记录。所以单位是 G 时:回显要 ÷1024、保存要 ×1024。
const setMemFactor = computed(() => (store.setMemUnit === 'G' ? 1024 : 1))
// 下限/步进同样要跟着单位走:单位 G 时下限还是 M 的 64 会被 NumberBox clamp 回 64。
const setMemMinLimit = computed(() => (store.setMemUnit === 'G' ? 1 : 64))
const setMemStepSize = computed(() => (store.setMemUnit === 'G' ? 1 : 64))

function onSetMemUnitChange(next: 'M' | 'G') {
  if (next === store.setMemUnit) return
  if (next === 'G') {
    store.setMinMem = Math.max(1, Math.round((store.setMinMem / 1024) * 10) / 10)
    store.setMaxMem = Math.max(1, Math.round((store.setMaxMem / 1024) * 10) / 10)
  } else {
    store.setMinMem = Math.round(store.setMinMem * 1024)
    store.setMaxMem = Math.round(store.setMaxMem * 1024)
  }
  store.setMemUnit = next
}

async function saveSettings() {
  const target = store.activeName
  store.status = '正在保存…'
  try {
    if (store.isJava && store.newCorePath.trim()) {
      await apiPost(`/api/servers/${encodeURIComponent(target)}/core`,
        { path: store.newCorePath.trim(), delete_old: store.deleteOldCore })
      store.newCorePath = ''
    }
    const payload: Record<string, unknown> = {
      name: store.setName.trim() || target,
      min_memory: Math.round(store.setMinMem * setMemFactor.value),
      max_memory: Math.round(store.setMaxMem * setMemFactor.value),
      memory_unit: store.setMemUnit,
      output_decoding: encodings[store.setOutIndex],
      input_encoding: inputEncodings[store.setInIndex],
      restart_when_crashed: store.setRestartOnCrash,
    }
    payload.stop_commands = store.setStopCommands.split('\n').map((s) => s.trim()).filter(Boolean)
    if (store.isJava) {
      payload.java_path = store.javaList[store.setJavaIndex]?.path ?? ''
      payload.args = store.setJvmArgs.split('\n').map((s) => s.trim()).filter(Boolean)
    }
    if (store.isSteam && store.eggGame) payload.args = store.resolveEggArgs()
    const r = await apiPost<{ ok: boolean; name?: string }>(
      `/api/servers/${encodeURIComponent(target)}/settings`, payload)
    const finalName = (r?.name || '').trim()
    if (finalName && finalName !== target) {
      store.activeName = finalName
      store.nameRefUpdate(finalName)
    }
    store.status = store.isSteam ? '已保存(启动变量若服务器正在运行,重启后生效)' : '已保存'
    await store.refreshSettings()
  } catch (e) { store.status = '保存失败: ' + errText(e) }
}
</script>

<style scoped>
.sw-body { flex: 1; min-height: 0; overflow: auto; display: flex; gap: 16px; }
.ta {
  width: 100%; min-height: 300px; padding: 8px; border-radius: 6px;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  font-family: Consolas, monospace; font-size: 12px; background: #1c1c1c; color: #dcdcdc;
}
.settings-form { display: flex; flex-direction: column; gap: 6px; max-width: 760px; }
.settings-head { display: flex; align-items: center; gap: 12px; margin-bottom: 8px; }
.mem-row { display: flex; gap: 8px; align-items: flex-start; flex-wrap: wrap; }
.mem-cell { display: flex; flex-direction: column; gap: 2px; }
.jvm-ta { min-height: 72px; }
.egg-card {
  display: flex; flex-direction: column; gap: 8px; margin-top: 14px; padding: 14px 16px;
  border-radius: 8px; border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--fill-color-card-background-default, #fcfcfc);
}
.egg-var { display: flex; flex-direction: column; gap: 4px; }
</style>
