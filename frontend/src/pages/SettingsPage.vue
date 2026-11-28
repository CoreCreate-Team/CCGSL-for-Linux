<template>
  <div class="page">
    <WinTextBlock :Text="t('settings.title')" FontSize="28" IsSemiBold />

    <!-- 普通用户(role=user)是只读的:后端对普通用户的写接口一律 403。
         这里按「隐藏而不是禁用」处理 —— 置灰的按钮承诺了一个永远拿不到的权限。
         每个写控件单独隐藏,卡片里可读的内容(版本、状态、路径、密钥…)全部保留;
         这一行说明放在页面顶部,替用户回答"为什么少了按钮"。 -->
    <div v-if="!canWrite" class="readonly-notice" data-settings-readonly="true">
      <WinTextBlock :Text="t('settings.readonly')" FontSize="12" TextWrapping="Wrap" />
    </div>
    <div v-if="settingsLoadFailed" class="readonly-notice" role="alert" data-settings-load-error="true">
      <WinTextBlock :Text="t('settings.loadFailed')" FontSize="12" TextWrapping="Wrap" />
    </div>

    <!--
      用户反馈「要在设置里能设置开机自启」→ 说明原来埋在「程序设置」卡片中间的那一行
      根本找不到,而且权限不足时的提示只有 11px/60% 灰字,看着像"点了没反应"。
      现在:独立区块 + 明确的标题/状态徽标 + 醒目提示框 + 可复制的命令 + 重新检测按钮。
      状态一律来自后端 /api/system/startup(systemctl is-enabled 的真实值),
      后端也保证「失败不假装成功」(ok:false + message + command)。
    -->
    <WinTextBlock :Text="t('settings.program.startup')" class="hdr" />
    <div class="card" data-startup-card="true">
      <div class="row">
        <WinTextBlock Text="开机自启(随系统启动 CCGSL)" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="startupOn" :IsEnabled="!startupBusy" @Toggled="(e) => onStartOnStartup(e.IsOn)" />
        <WinTextBlock :Text="startupBadge" FontSize="13" IsSemiBold
                      :Foreground="startupBadgeColor" data-startup-badge="true" />
        <WinButton Content="重新检测" FontSize="12" :IsEnabled="!startupBusy" @click="loadStartupStatus" />
      </div>
      <WinTextBlock :Text="'当前状态:' + (startupState || '未知')"
                    FontSize="12" Opacity="0.8" TextWrapping="Wrap" data-startup-state="true" />
      <div v-if="startupHint" class="startup-notice" :class="{ warn: startupNeedsManual }"
           data-startup-hint="true">
        <WinTextBlock :Text="startupHint" FontSize="13" TextWrapping="Wrap" />
      </div>
      <WinTextBlock v-for="w in startupWarnings" :key="w" :Text="w" FontSize="12"
                    Foreground="#9A5B00" TextWrapping="Wrap" />
      <div v-if="startupCommand" class="row">
        <WinButton Content="复制命令" FontSize="12" @click="copyStartupCommand" />
        <WinTextBlock :Text="startupCommand" FontSize="13" Opacity="0.95" TextWrapping="Wrap"
                      IsTextSelectionEnabled data-startup-command="true" />
      </div>
      <WinTextBlock v-if="startupPolkit" :Text="startupPolkit" FontSize="12" Opacity="0.75"
                    TextWrapping="Wrap" data-startup-polkit="true" />
    </div>

    <WinTextBlock :Text="t('settings.server.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.server.autoRunLast')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Server', 'autoRunLastServer')" @Toggled="(e) => set('Server', 'autoRunLastServer', e.IsOn)" />
        <WinTextBlock v-else :Text="onOffText(getBool('Server', 'autoRunLastServer'))" FontSize="13" Opacity="0.85" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.server.autoStart')" class="lbl" />
        <WinButton v-if="writable" :Content="t('settings.server.autoStartConfigure')" @click="openAutoStart" />
        <WinTextBlock v-else :Text="autoStartSummary" FontSize="13" Opacity="0.85" TextWrapping="Wrap" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.server.acceptEula')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Server', 'acceptAllMojangEula')" @Toggled="(e) => set('Server', 'acceptAllMojangEula', e.IsOn)" />
        <WinTextBlock v-else :Text="onOffText(getBool('Server', 'acceptAllMojangEula'))" FontSize="13" Opacity="0.85" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.server.stopInsteadOfKill')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Server', 'sendStopInsteadOfKill', true)" @Toggled="(e) => set('Server', 'sendStopInsteadOfKill', e.IsOn)" />
        <WinTextBlock v-else :Text="onOffText(getBool('Server', 'sendStopInsteadOfKill', true))" FontSize="13" Opacity="0.85" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.server.restartOnCrash')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Server', 'restartServerWhenCrashed')" @Toggled="(e) => set('Server', 'restartServerWhenCrashed', e.IsOn)" />
        <WinTextBlock v-else :Text="onOffText(getBool('Server', 'restartServerWhenCrashed'))" FontSize="13" Opacity="0.85" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.server.dir')" class="lbl" />
        <!--
          开服目录 = **服务器主机上**存放服务器文件的目录。
          这里以前是 Mode="dir" 的「选择文件夹…」:点开的是**浏览器本地**文件夹选择框,
          选完还会把本机整个文件夹上传到服务器,再把 <数据目录>/uploads/<id>/<名> 写进配置
          —— 语义完全错了。现在只允许手输服务器路径 / 服务器侧浏览 / 后端校验,不给上传入口。
        -->
        <PathInput v-if="writable" v-model:Text="serverDir" Mode="serverdir" :AllowUpload="false"
                   PlaceholderText="留空使用默认目录;也可填写例如 /srv/minecraft" MinWidth="320"
                   @update:Text="onServerDir" />
        <WinTextBlock v-else :Text="serverDir || '—'" FontSize="13" Opacity="0.85"
                      IsTextSelectionEnabled TextWrapping="Wrap" />
      </div>
      <WinTextBlock v-if="serverDirInfo" :Text="serverDirInfo" FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <WinTextBlock v-if="serverDirErr" :Text="serverDirErr" FontSize="11" Foreground="#C42B1C" TextWrapping="Wrap" />
      <WinTextBlock v-if="serverDirEff" :Text="serverDirEff" FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
    </div>

    <WinTextBlock :Text="t('settings.modpack.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.modpack.cfKey')" class="lbl" />
        <WinTextBox v-if="writable" v-model:Text="cfKey" :PlaceholderText="t('settings.modpack.cfKeyHint')" MinWidth="320" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.modpack.mirror')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('ModpackConverter', 'MirrorBmclapi', true)" @Toggled="(e) => set('ModpackConverter', 'MirrorBmclapi', e.IsOn)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.modpack.filterHash')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('ModpackConverter', 'FilterHashModrinth', true)" @Toggled="(e) => set('ModpackConverter', 'FilterHashModrinth', e.IsOn)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.modpack.filterMixin')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('ModpackConverter', 'FilterMixin', true)" @Toggled="(e) => set('ModpackConverter', 'FilterMixin', e.IsOn)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.modpack.filterMcmod')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('ModpackConverter', 'FilterMcmod')" @Toggled="(e) => set('ModpackConverter', 'FilterMcmod', e.IsOn)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.modpack.filterCommunity')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('ModpackConverter', 'FilterCommunityDb')" @Toggled="(e) => set('ModpackConverter', 'FilterCommunityDb', e.IsOn)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.modpack.dbUrl')" class="lbl" />
        <WinTextBox v-if="writable" v-model:Text="dbUrl" :PlaceholderText="t('settings.modpack.dbUrlHint')" MinWidth="320" />
      </div>
      <div class="row">
        <WinTextBlock Text="" class="lbl" />
        <WinButton v-if="writable" :Content="t('common.save')" @click="saveModpack" />
      </div>
    </div>

    <WinTextBlock :Text="t('settings.newServer.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.newServer.type')" class="lbl" />
        <WinComboBox v-if="writable" :ItemsSource="newServerTypes" :SelectedIndex="newServerTypeIndex" MinWidth="200"
                     @update:SelectedIndex="(i: number) => setNewServerType(i)" />
        <WinTextBlock v-else :Text="newServerTypeValues[newServerTypeIndex] ?? ''" FontSize="13" Opacity="0.85" />
      </div>
      <WinTextBlock :Text="t('settings.newServer.typeHint')" FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <div class="row">
        <WinTextBlock :Text="t('settings.newServer.onlyGlobal')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('ConfigureServer', 'onlySaveGlobalServerConfig')" @Toggled="(e) => set('ConfigureServer', 'onlySaveGlobalServerConfig', e.IsOn)" />
      </div>
      <!-- 该开关现在有真实语义(internal/server/perserverconfig.go):
           关闭(默认)= 每台服务器额外留档一份 serverconfig/<服务器名>/CCGSLServerConfig.json;
           开启 = 只保留全局服务器列表,并删除已有留档(桌面端只是不再写,Linux 版还清掉旧文件)。 -->
      <WinTextBlock Text="关闭(默认):每台服务器的配置会单独保存一份留档;开启:只保留全局服务器列表,已生成的留档会被清除(服务器本身不受影响)。"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <div class="row">
        <WinTextBlock :Text="t('settings.newServer.clearOnExit')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('ConfigureServer', 'clearAllNewServerConfigInProgram')" @Toggled="(e) => set('ConfigureServer', 'clearAllNewServerConfigInProgram', e.IsOn)" />
      </div>
      <!-- 已接线(internal/server/consolesettings.go:ClearNewServerConfigsOnExit):
           优雅退出(SIGINT/SIGTERM,即「退出 CCGSL」/systemctl stop)时,删除**本次运行
           新建**服务器的 serverconfig/<服务器名>/ 留档;服务器本身仍在全局列表里,不会丢。 -->
      <WinTextBlock Text="开启后:退出 CCGSL 时清空本次运行中新建服务器的配置留档;服务器记录本身仍在列表里,不会丢服务器。"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
    </div>

    <WinTextBlock :Text="t('settings.download.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.download.source')" class="lbl" />
        <WinComboBox v-if="writable" :ItemsSource="downloadSources" :SelectedIndex="downloadSourceIndex" MinWidth="200"
                     @update:SelectedIndex="(i: number) => setDownloadSource(i)" />
        <WinTextBlock v-else :Text="downloadSourceValues[downloadSourceIndex] ?? ''" FontSize="13" Opacity="0.85" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.download.bmclapi')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Download', 'useBMCLAPI', true)" @Toggled="(e) => set('Download', 'useBMCLAPI', e.IsOn)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.download.bmclapiForge')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Download', 'useBMCLAPIForForge', true)" @Toggled="(e) => set('Download', 'useBMCLAPIForForge', e.IsOn)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.download.bmclapiNeoForge')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Download', 'useBMCLAPIForNeoForge', true)" @Toggled="(e) => set('Download', 'useBMCLAPIForNeoForge', e.IsOn)" />
      </div>
      <!-- 三个 BMCLAPI 开关的实际作用范围:后端只把它们用在 Forge / NeoForge 安装器下载
           (整合包转换还要「整合包转换 → 使用 BMCLAPI 镜像」也开启);核心下载一律走
           上方「下载源」,Fabric 分支与模组下载没有 BMCLAPI 落点。 -->
      <WinTextBlock Text="以上三项只影响 Forge / NeoForge 安装器的下载;整合包转换里的安装器下载还要在「整合包转换」里打开镜像开关。核心下载看上方「下载源」,Fabric 分支与模组下载不受这些开关影响。"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <div class="row">
        <WinTextBlock :Text="t('settings.download.threads')" class="lbl" />
        <WinNumberBox v-if="writable" :Value="clampDownloadThreads(getNum('Download', 'downloadThreads', 16))" :Minimum="1"
                      :Maximum="MAX_DOWNLOAD_THREADS" MinWidth="160"
                      @ValueChanged="(e: { NewValue: number }) => set('Download', 'downloadThreads', Math.round(e.NewValue))" />
        <WinTextBlock v-else :Text="String(clampDownloadThreads(getNum('Download', 'downloadThreads', 16)))"
                      FontSize="13" Opacity="0.85" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.download.parallel') + '(暂不支持)'" class="lbl" />
        <WinToggleSwitch :IsEnabled="false" :IsOn="getBool('Download', 'forceParallelDownload')" />
      </div>
      <WinTextBlock Text="这项设置当前版本暂不支持,改动不会影响下载行为;想让下载更快,可以调大上方的「下载线程数」。"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <div class="row">
        <WinTextBlock :Text="t('settings.download.sameFile')" class="lbl" />
        <WinComboBox v-if="writable" :ItemsSource="sameFileItems" :SelectedIndex="sameFileIndex" MinWidth="160"
                     @update:SelectedIndex="(i: number) => setSameFile(i)" />
        <WinTextBlock v-else :Text="sameFileValues[sameFileIndex] ?? ''" FontSize="13" Opacity="0.85" />
      </div>
      <!-- Web 版没有「询问」弹窗,后端在 ask 策略下的替代行为是「继续下载并覆盖同名文件」,
           并在下载任务上带 notice(下载页的下载列表里会显示这句话)。 -->
      <WinTextBlock Text="选「询问」时:Web 版无法弹出询问框,会自动按「继续下载并覆盖同名文件」处理,并在下载列表里说明;选「停止」则跳过同名文件并说明原因。"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
    </div>

    <WinTextBlock :Text="t('settings.console.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.console.outputDecode')" class="lbl" />
        <WinComboBox v-if="writable" :ItemsSource="outputDecodeItems" :SelectedIndex="outputDecodeIndex" MinWidth="160"
                     @update:SelectedIndex="(i: number) => setEnum('Console', 'outputDeEncoding', outputDecodes, i)" />
        <WinTextBlock v-else :Text="outputDecodes[outputDecodeIndex] ?? ''" FontSize="13" Opacity="0.85" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.console.inputEncode')" class="lbl" />
        <WinComboBox v-if="writable" :ItemsSource="inputEncodeItems" :SelectedIndex="inputEncodeIndex" MinWidth="160"
                     @update:SelectedIndex="(i: number) => setEnum('Console', 'inputDeEncoding', inputEncodes, i)" />
        <WinTextBlock v-else :Text="inputEncodes[inputEncodeIndex] ?? ''" FontSize="13" Opacity="0.85" />
      </div>
      <WinTextBlock :Text="t('settings.console.encodingHint')" FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <div class="row">
        <WinTextBlock :Text="t('settings.console.quickMenu') + '(当前版本暂不支持)'" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Console', 'quickMenu', true)" @Toggled="(e) => set('Console', 'quickMenu', e.IsOn)" />
      </div>
      <!-- 桌面端的这个键控制「服务器控制台 → 快捷菜单」卡片的显示;
           Linux 版的控制台页(ServerWindowPage.vue)把该卡片写成了常显,这里只把现状写清楚。 -->
      <WinTextBlock Text="当前版本的服务器控制台固定显示快捷菜单,这个开关暂不支持(改动不会改变界面)。"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <div class="row">
        <WinTextBlock :Text="t('settings.console.clearOnStop')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Console', 'clearConsoleWhenStopServer')" @Toggled="(e) => set('Console', 'clearConsoleWhenStopServer', e.IsOn)" />
        <WinTextBlock v-else :Text="onOffText(getBool('Console', 'clearConsoleWhenStopServer'))" FontSize="13" Opacity="0.85" />
      </div>
      <!-- 该键已接线(internal/server/consolesettings.go):服务器停下时清空**服务端**的
           控制台缓冲,所以刷新页面/换设备看到的也是空控制台,不是只清了前端显示。 -->
      <WinTextBlock Text="开启后:服务器停止时清空该服务器的控制台内容(在服务器上生效,刷新页面或换设备看到的同样是空的);安排了「崩溃后自动重启」时不清空,以便保留崩溃原因。"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
    </div>

    <WinTextBlock :Text="t('settings.steam.header')" class="hdr" />
    <div class="card">
      <!-- SteamCMD 路径 = 服务器主机上的目录(内部要求 steamcmd.sh 存在)。
           桌面端 SteamPage 的失败提示会引导用户「在设置里指向已更新的 SteamCMD 目录」,
           Linux 版此前没有这个输入框(配置键 Steam.steamCmdPath 只能手改文件),
           这里补上:手输 / 服务器侧浏览 / 校验,并且不提供「上传本机文件夹」——
           把一个本机目录传到服务器再当 SteamCMD 用没有任何意义。 -->
      <div class="row">
        <WinTextBlock Text="SteamCMD 路径" class="lbl" />
        <PathInput v-if="writable" v-model:Text="steamCmdDir" Mode="serverdir" :AllowUpload="false"
                   PlaceholderText="留空使用默认目录(数据目录/SteamCMD)" MinWidth="320"
                   @update:Text="onSteamCmdDir" />
        <WinTextBlock v-else :Text="steamCmdDir || '—'" FontSize="13" Opacity="0.85"
                      IsTextSelectionEnabled TextWrapping="Wrap" />
      </div>
      <WinTextBlock v-if="steamCmdHint" :Text="steamCmdHint" FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <WinTextBlock v-if="steamCmdStatus" :Text="steamCmdStatus" FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <WinTextBlock Text="SteamCMD 需要 32 位运行库:服务器缺少它时(常见于精简版 Debian / Ubuntu),会出现「装完却启动不了」的情况。可在服务器上执行 sudo apt install lib32gcc-s1 后重试。"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <div class="row">
        <WinTextBlock :Text="t('settings.steam.gridKey')" class="lbl" />
        <WinPasswordBox v-if="writable" v-model:Password="gridKey" :PlaceholderText="t('settings.steam.gridKeyHint')" MinWidth="320" />
      </div>
      <WinTextBlock :Text="t('settings.steam.gridKeyNote')" FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <div class="row">
        <WinTextBlock Text="" class="lbl" />
        <WinButton v-if="writable" :Content="t('common.save')" @click="saveSteam" />
      </div>
    </div>

    <!-- 7. MCP 服务(含 Linux 版新增的令牌行) -->
    <WinTextBlock :Text="t('settings.mcp.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.mcp.enabled')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('MCP', 'enabled', true)" @Toggled="(e) => set('MCP', 'enabled', e.IsOn)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.mcp.port')" class="lbl" />
        <WinNumberBox v-if="writable" :Value="getNum('MCP', 'port', 8700)" :Minimum="1" :Maximum="65535" MinWidth="160"
                      @ValueChanged="(e: { NewValue: number }) => set('MCP', 'port', Math.round(e.NewValue))" />
        <WinTextBlock v-else :Text="String(getNum('MCP', 'port', 8700))" FontSize="13" Opacity="0.85" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.mcp.token')" class="lbl" />
        <WinTextBox :Text="mcpToken" IsReadOnly MinWidth="360" />
        <WinButton :Content="t('common.copy')" @click="copyToken" />
        <WinButton v-if="writable" :Content="t('settings.mcp.regenerate')" @click="regenToken" />
      </div>
      <WinTextBlock v-if="mcpCopyHint" :Text="mcpCopyHint" FontSize="11" Opacity="0.7" TextWrapping="Wrap" />
      <WinTextBlock :Text="mcpStatus" FontSize="12" Opacity="0.75" TextWrapping="Wrap" />
      <WinTextBlock :Text="mcpLiveText" FontSize="12"
                    :Foreground="mcpLiveMismatch ? '#9A5B00' : ''" TextWrapping="Wrap" />
      <WinTextBlock Text="开关与端口在软件启动时读取,改动后需要重启 CCGSL 才会生效(访问密钥立即生效)。"
                    FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <WinTextBlock :Text="t('settings.mcp.hint')" FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
    </div>

    <WinTextBlock :Text="t('settings.ai.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.ai.baseUrl')" class="lbl" />
        <WinTextBox v-if="writable" v-model:Text="baseUrl" PlaceholderText="https://api.deepseek.com" MinWidth="320"
                    @update:Text="(v: string) => persistAi('baseUrl', v)" />
        <WinTextBlock v-else :Text="baseUrl || '—'" FontSize="13" Opacity="0.85" IsTextSelectionEnabled TextWrapping="Wrap" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.ai.model')" class="lbl" />
        <WinTextBox v-if="writable" v-model:Text="model" PlaceholderText="deepseek-chat" MinWidth="320"
                    @update:Text="(v: string) => persistAi('model', v)" />
        <WinTextBlock v-else :Text="model || '—'" FontSize="13" Opacity="0.85" IsTextSelectionEnabled TextWrapping="Wrap" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.ai.apiKey')" class="lbl" />
        <WinPasswordBox v-if="writable" v-model:Password="apiKey" :PlaceholderText="t('settings.ai.apiKeyHint')" MinWidth="320"
                        @update:Password="(v: string) => persistAi('apiKey', v)" />
      </div>
      <div class="row">
        <WinTextBlock Text="" class="lbl" />
        <WinButton v-if="writable" :IsEnabled="!(testing)" :Content="t('settings.ai.test')" @click="test" />
        <WinTextBlock :Text="aiStatus" FontSize="12" Opacity="0.8" />
      </div>
      <div class="row">
        <WinTextBlock :Text="officialText" data-ai-official-text="true"
                      FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
        <WinButton v-if="writable" :Content="t('settings.ai.terms')" @click="showTerms = true" />
      </div>
      <WinTextBlock :Text="t('settings.ai.hint')" FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      <!-- 真·不可用才报警(v-if 用后端 ready 判定;未填 Key 不算不可用)。
           data-ai-key-missing 属性保留给 backend/ai-page-once.ps1 探针。 -->
      <WinTextBlock v-if="aiBlocked" class="ai-key-missing" data-ai-key-missing="true"
                    :Text="t('settings.ai.keyMissing')" FontSize="12" Foreground="#C42B1C" TextWrapping="Wrap" />
    </div>

    <WinTextBlock :Text="t('settings.program.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.program.theme')" class="lbl" />
        <WinComboBox v-if="writable" :ItemsSource="themeItems" :SelectedIndex="getNum('QFluentWidgets', 'ThemeMode', 2)" MinWidth="220"
                     @update:SelectedIndex="(i: number) => setThemeMode(i)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.program.devMode')" class="lbl" />
        <WinToggleSwitch v-if="writable" :IsOn="getBool('Software', 'devMode')" @Toggled="(e) => set('Software', 'devMode', e.IsOn)" />
      </div>
      <div class="row">
        <WinTextBlock :Text="t('settings.program.language')" class="lbl" />
        <WinComboBox v-if="writable" :ItemsSource="langItems" :SelectedIndex="langIndex" MinWidth="200"
                     @update:SelectedIndex="(i: number) => setLanguageByIndex(i)" />
      </div>
    </div>

    <WinTextBlock :Text="t('settings.about.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.about.version')" class="lbl" />
        <WinTextBlock :Text="'CCGSL ' + version + ' (Beta)'" FontSize="13" Opacity="0.9" />
      </div>
      <!-- 运行平台取后端 /api/health 的 os/arch(比浏览器 UA 更准:这是后端进程本身
           跑在什么平台上,排查「下载了错误架构的 Java/核心」时第一眼要看的信息)。 -->
      <div v-if="platform" class="row">
        <WinTextBlock Text="运行平台" class="lbl" />
        <WinTextBlock :Text="platform" FontSize="13" Opacity="0.9" />
      </div>
      <WinTextBlock Text="© 2025-2026 上海芯创和网络科技有限公司 保留所有权利" FontSize="13" Opacity="0.7" TextWrapping="Wrap" />

      <div class="credits">
        <WinTextBlock Text="本软件使用了以下开源项目 / 服务:" FontSize="13" Opacity="0.7" TextWrapping="Wrap" />
        <WinHyperlinkButton Content="MCSL2 — https://github.com/MCSLTeam/MCSL2"
                            NavigateUri="https://github.com/MCSLTeam/MCSL2" TargetName="_blank"
                            HorizontalAlignment="Left" Padding="0,2,0,2" />
        <WinHyperlinkButton Content="DeEarthX — https://github.com/Tianpao/DeEarthX"
                            NavigateUri="https://github.com/Tianpao/DeEarthX" TargetName="_blank"
                            HorizontalAlignment="Left" Padding="0,2,0,2" />
        <!-- 文案必须与实现一致:后端只有「Forge / NeoForge 安装器下载」与「整合包转换的
             安装器下载」会改写成 BMCLAPI 地址(modpack/mirrors.go:mirrorEnabledFor)。
             核心下载走上方「下载源」里选的创云 / FastMirror;Fabric 分支用
             meta.fabricmc.net 的预构建 jar(BMCLAPI 没有该端点);模组下载走
             Modrinth / CurseForge CDN —— 这三处都不经 BMCLAPI。 -->
        <WinTextBlock Text="Forge / NeoForge 安装器与整合包转换默认走国内镜像加速;核心下载使用上方「下载源」里选的镜像, Fabric 分支与模组下载走各自的官方源。"
                      FontSize="13" Opacity="0.7" TextWrapping="Wrap" />
        <WinHyperlinkButton Content="BMCLAPI — https://bmclapidoc.bangbang93.com"
                            NavigateUri="https://bmclapidoc.bangbang93.com" TargetName="_blank"
                            HorizontalAlignment="Left" Padding="0,2,0,2" />
        <WinHyperlinkButton Content="MCIM(模组信息镜像,翻译 / 加速服务)— https://github.com/mcmod-info-mirror"
                            NavigateUri="https://github.com/mcmod-info-mirror" TargetName="_blank"
                            HorizontalAlignment="Left" Padding="0,2,0,2" />
        <WinHyperlinkButton Content="WinUIonWeb — https://github.com/Furry-Xiyi/WinUIonWeb"
                            NavigateUri="https://github.com/Furry-Xiyi/WinUIonWeb" TargetName="_blank"
                            HorizontalAlignment="Left" Padding="0,2,0,2" />
      </div>

      <div class="update-panel">
        <WinTextBlock :Text="updateText" FontSize="13" Opacity="0.8" TextWrapping="Wrap" />
        <div v-if="updateNotice" class="update-verify" :class="'is-' + updateNotice.tone"
             :data-update-verification="updateNotice.verification" data-update-verify="true">
          <WinTextBlock :Text="updateNotice.tone === 'warn' ? '⚠' : '✓'" FontSize="13"
                        class="uv-icon" :Foreground="updateNoticeColor" />
          <WinTextBlock :Text="updateNotice.notice" FontSize="12" TextWrapping="Wrap"
                        :Foreground="updateNoticeColor" :FontWeight="updateNotice.tone === 'warn' ? '600' : ''"
                        data-update-verify-text="true" />
          <WinTextBlock v-if="updateNotice.version" :Text="updateVersionText(updateNotice)"
                        FontSize="12" Opacity="0.7" TextWrapping="Wrap"
                        data-update-verify-version="true" />
        </div>
        <WinProgressBar v-if="updating" :Value="updatePct" :Height="6" />
        <div class="row">
          <WinButton :IsEnabled="!(checking || updating)" :Content="t('settings.about.checkUpdate')" @click="checkUpdate" />
          <WinButton v-if="updateAvailable && writable" Style="AccentButtonStyle" :IsEnabled="!(updating)"
                     Content="立即更新" @click="startUpdate" />
          <!-- 更新完成(或后端判定"已更新未重启")后,重启动作就在网页里完成:
               不需要去服务器上敲 systemctl restart。后端先回 200,再自己 re-exec。 -->
          <WinButton v-if="restartPending && writable" Style="AccentButtonStyle" :IsEnabled="!restarting"
                     Content="立即重启使更新生效" data-restart-apply="true" @click="askRestart('update')" />
          <WinButton Content="复制日志目录路径" @click="copyLogsDir" />
          <WinButton :Content="t('settings.about.report')" @click="openReport" />
        </div>
        <div v-if="restartText" class="update-verify" :class="'is-' + restartTone"
             data-restart-state="true">
          <WinTextBlock :Text="restartTone === 'warn' ? '⚠' : '✓'" FontSize="13" class="uv-icon"
                        :Foreground="restartColor" />
          <WinTextBlock :Text="restartText" FontSize="12" TextWrapping="Wrap"
                        :Foreground="restartColor" data-restart-status="true" />
        </div>
        <div class="row">
          <WinTextBlock Text="重启应用" class="lbl" />
          <WinButton v-if="writable" :Content="restarting ? '重启中…' : '重启应用'" :IsEnabled="!restarting"
                     data-restart-button="true" @click="askRestart('manual')" />
          <!-- 「端口不断开」不能写成无条件的:监听 socket 只在重启目标与当前运行为**同一构建**
               (内容 sha256 一致,见 backend/internal/api/restart_image.go)时才交接;更新后的首次
               重启目标是新一轮构建,后端会保守地不交接 —— 那时端口会断几十毫秒。静态说明必须与
               后端判据一致,不能承诺做不到的事(点击后的实际停机代价以后端回显为准)。 -->
          <WinTextBlock Text="重启由软件自己完成:不需要你开终端、也不需要管理员操作;正在运行的游戏服务器需要先停止,否则重启会被拒绝并提示你怎么办。"
                        FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
        </div>
        <WinTextBlock v-if="logsHint" :Text="logsHint" FontSize="11" Opacity="0.7" TextWrapping="Wrap" />
        <WinTextBlock v-if="reportHint" :Text="reportHint" FontSize="11" Opacity="0.7" TextWrapping="Wrap" />
        <div class="row">
          <WinTextBlock Text="问题反馈" class="lbl" />
          <WinHyperlinkButton Content="打开反馈页面" :NavigateUri="issueUrl" TargetName="_blank"
                              :IsEnabled="!!issueUrl" HorizontalAlignment="Left" Padding="0,2,0,2" />
        </div>
        <WinTextBlock Text="崩溃/卡死/闪退等问题请到反馈页提交;把上面「系统报告」里的内容一并贴上,定位会快很多。"
                      FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
        <WinTextBlock v-if="logsHint" :Text="logsHint" FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
      </div>

      <!-- 更新源(Linux 版):**内置写死在程序里**(Go 侧 version.DefaultUpdateBase /
           DefaultUpdateRepo),所以这里只有一行**只读展示**,没有输入框、没有令牌框 ——
           用户不需要理解"源"是什么,也不可能把源配错(旧版允许填 base/repo/token,
           填错了表现为"检查更新永远失败",那种困惑不该由用户承担)。
           地址文字来自后端 /api/health 的 update_source(由 Go 常量拼出),前端不写死仓库,
           免得将来换源时只改了后端、界面还在说旧地址。
           2026-09 文案整改:界面上不再展示发行仓库地址(对普通用户是开发者语言),
           地址只在后端「检查更新失败」的可读原因里出现;这里保留该字段是为了拼反馈页链接。 -->
      <div class="update-panel" data-update-source-panel="builtin">
        <WinTextBlock Text="更新方式" FontSize="13" FontWeight="SemiBold" TextWrapping="Wrap" />
        <div class="row">
          <WinTextBlock Text="更新方式" class="lbl" />
          <WinTextBlock Text="自动(官方渠道)" FontSize="13" Opacity="0.9"
                        data-update-source="builtin" />
        </div>
        <WinTextBlock
          Text="软件会自动到官方渠道检查新版本,发现新版本时点上方的「立即更新」即可,不需要你填写任何地址。检查或下载失败时会给出可读的原因。"
          FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
      </div>
    </div>

    <!-- Linux 独有:账户与用户(为保持 Windows 卡片顺序,固定放在页面最后) -->
    <WinTextBlock :Text="t('settings.account.header')" class="hdr" />
    <div class="card">
      <div class="row">
        <WinTextBlock :Text="t('settings.account.current') + ': ' + (authState.user?.username ?? '') + '(' + (authState.user?.role === 'admin' ? t('settings.account.admin') : t('settings.account.user')) + ')'" FontSize="13" />
        <WinButton :Content="t('settings.account.changePassword')" @click="emitPwd" />
      </div>
      <WinTextBlock
        Text="未登录用户无法查看或操作任何内容;账户数据与口令只保存在本机,口令不以明文保存。"
        FontSize="11" Opacity="0.6" TextWrapping="Wrap" />

      <template v-if="authState.user?.role === 'admin'">
        <WinTextBlock :Text="t('settings.account.users')" FontSize="13" IsSemiBold Margin="8,8,0,0" />
        <div v-for="u in users" :key="u.id" class="user-row">
          <WinTextBlock :Text="u.username" FontSize="13" MinWidth="160" />
          <WinTextBlock :Text="u.role === 'admin' ? t('settings.account.admin') : t('settings.account.user')" FontSize="12" Opacity="0.75" MinWidth="90" />
          <WinTextBlock :Text="u.disabled ? t('common.disabled') : t('common.enabled')" FontSize="12" Opacity="0.75" MinWidth="70" />
          <WinButton :Content="u.disabled ? '启用' : '禁用'" FontSize="12"
                     :IsEnabled="u.id !== authState.user?.id" @click="toggleDisabled(u)" />
          <WinButton :Content="t('common.delete')" FontSize="12"
                     :IsEnabled="u.id !== authState.user?.id" @click="removeUser(u)" />
        </div>
        <div class="row account-create-row">
          <WinTextBox class="account-create-field" v-model:Text="newUser"
                      :PlaceholderText="t('settings.account.username')" :Header="t('settings.account.newUser')" />
          <WinPasswordBox class="account-create-field" v-model:Password="newPassword"
                          :PlaceholderText="t('settings.account.password')" :Header="t('settings.account.password')" />
          <WinButton :Content="t('settings.account.create')" @click="addUser" />
        </div>
        <WinTextBlock :Text="userMessage" FontSize="12" Opacity="0.8" />
      </template>
    </div>

    <!-- 自启动服务器选择(与 Windows 一致:只列服务器名) -->
    <WinContentDialog
      v-if="autoStartOpen"
      :IsOpen="autoStartOpen"
      Title="自启动服务器"
      :PrimaryButtonText="t('common.save')"
      :CloseButtonText="t('common.cancel')"
      @PrimaryButtonClick="saveAutoStart"
      @CloseButtonClick="autoStartOpen = false"
      @Closed="autoStartOpen = false">
      <div class="auto-start-list">
        <div v-for="s in autoStartRows" :key="s.name" class="pick-row">
          <WinCheckBox :IsChecked="autoStartSelected.includes(s.name)" @update:IsChecked="(v: boolean) => toggleAutoStart(s.name, v)" />
          <WinTextBlock :Text="s.name" FontSize="13" />
        </div>
        <WinTextBlock v-if="!autoStartRows.length" Text="还没有服务器。" FontSize="12" Opacity="0.7" />
      </div>
    </WinContentDialog>

    <!-- 重启二次确认:重启会让网页短暂失连(通常 1 秒内自动恢复);
         有服务器在跑时后端会拒绝,这时才额外给「停止服务器并重启」这样的强制入口。 -->
    <WinContentDialog
      v-if="restartConfirmOpen"
      :IsOpen="restartConfirmOpen"
      Title="重启 CCGSL"
      :PrimaryButtonText="restartConfirmForce ? '停止服务器并重启' : '立即重启'"
      CloseButtonText="取消"
      @PrimaryButtonClick="doRestart(restartConfirmForce)"
      @CloseButtonClick="closeRestartConfirm"
      @Closed="closeRestartConfirm">
      <div class="restart-box" data-restart-confirm="true">
        <WinTextBlock :Text="restartConfirmText" FontSize="13" TextWrapping="Wrap"
                      data-restart-confirm-text="true" />
        <WinTextBlock v-if="restartPending"
                      Text="更新已经下载并安装完成,重启后新版本立即生效(重启过程无需其它操作)。"
                      FontSize="12" Opacity="0.75" TextWrapping="Wrap" />
      </div>
    </WinContentDialog>

    <WinContentDialog
      v-if="reportOpen"
      :IsOpen="reportOpen"
      Title="系统报告"
      PrimaryButtonText="复制"
      CloseButtonText="确定"
      @PrimaryButtonClick="copyReport"
      @CloseButtonClick="reportOpen = false"
      @Closed="reportOpen = false">
      <div class="report-box">
        <pre class="report">{{ report }}</pre>
      </div>
    </WinContentDialog>

    <WinContentDialog
      v-if="showTerms"
      :IsOpen="showTerms"
      Title="CCGSL AI服务条款"
      PrimaryButtonText="接受并继续"
      CloseButtonText="拒绝"
      DefaultButton="Close"
      @PrimaryButtonClick="acceptTerms"
      @CloseButtonClick="showTerms = false"
      @Closed="showTerms = false">
      <div class="ccgsl-terms-box">
        <WinTextBlock :Text="AI_TERMS_TEXT" FontSize="12" TextWrapping="Wrap" IsTextSelectionEnabled class="terms-text" />
      </div>
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinPasswordBox from '../wui/WinPasswordBox.vue'
import WinButton from '../wui/WinButton.vue'
import WinToggleSwitch from '../wui/WinToggleSwitch.vue'
import WinComboBox from '../wui/WinComboBox.vue'
import WinNumberBox from '../wui/WinNumberBox.vue'
import WinCheckBox from '../wui/WinCheckBox.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import WinHyperlinkButton from '../wui/WinHyperlinkButton.vue'
import WinProgressBar from '../wui/WinProgressBar.vue'
import PathInput from '../components/PathInput.vue'
import { AI_TERMS_TEXT } from '../strings/aiTerms'
import { useI18n } from '../wui/i18n/index'
import { apiGet, apiPost } from '../api'
import { POLL_MS } from '../pollIntervals'
import { parseUpdateDoneMessage, updateVersionText, type UpdateDoneView } from '../updateNotice'
import {
  RESTART_CONFIRM_TEXT, RESTART_FORCE_CONFIRM_TEXT, RESTART_TIMEOUT_MS,
  restartDoneText, restartProgressText, restartRejectedText, restartStatusErrorText,
  restartTimeoutText, restartedSince, type HealthSnapshot, type RestartStatus,
} from '../restartFlow'
import { emitPasswordRequest } from '../windowEvents'
import { copyTextToClipboard } from '../copyText'
import { authState, canWrite, createUser, deleteUser, listUsers, setUserDisabled, type UserRecord } from '../auth'
import {
  getBool, getNum, getStr, group, loadSettings, set,
  setLanguage, setThemeMode,
} from '../settings'

const { t } = useI18n()

// 本页的写权限开关 = 共享判定(auth.ts 的 canWrite)**并且**配置已读回。
// 第二个条件不能省:普通用户读到的是脱敏后的配置(密钥是 *** 而不是真值),若在
// loadSettings 完成前渲染出可编辑的输入框,用户可能在"空配置"上编辑并保存。
const settingsLoaded = ref(false)
const settingsLoadFailed = ref(false)
const writable = computed(() => canWrite.value && settingsLoaded.value)

function errText(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

// 只读形态下把布尔项显示成与开关同义的文字:开关本身对普通用户不渲染
// (置灰的开关承诺了一个他永远拿不到的权限)。
function onOffText(on: boolean): string {
  return on ? t('common.enabled') : t('common.disabled')
}

const version = ref('1.0.0')
const platform = ref('')
const report = ref('')

// 页面挂载与**重启完成后**都走它:否则会出现"已重启(版本 1.4.3)"与上方仍写着旧版本
// 同时存在的自相矛盾。
async function refreshHealth() {
  try {
    const h = await apiGet<{ version: string; os?: string; arch?: string; update_source?: string }>('/api/health')
    version.value = h.version
    // 老后端没有 os/arch 字段时保持空白(不显示半截信息)。
    platform.value = h.os && h.arch ? `${h.os}/${h.arch}` : ''
    // 内置更新源文字(只读展示 + 反馈页地址)同样来自后端常量;老后端没有该字段时留空。
    builtinSource.value = (h.update_source ?? '').trim()
  } catch {
  }
}

// 后端会校验/创建目录并做一次真实写测试,同时把绝对路径换算成
// filepath.Join(数据目录, 值) 之后正好等于该绝对路径的存储值(见 fssel.go 注释)。
const serverDir = ref('')
const serverDirInfo = ref('')
const serverDirErr = ref('')
const serverDirEff = ref('')
let serverDirTimer: number | undefined

function onServerDir(v: string) {
  serverDirInfo.value = ''
  serverDirErr.value = ''
  if (serverDirTimer) window.clearTimeout(serverDirTimer)
  // 500ms 内连续输入合并成一次保存(与其它设置项的 debounce 行为一致)。
  serverDirTimer = window.setTimeout(() => { void saveServerDir(v) }, 500)
}

async function saveServerDir(v: string) {
  try {
    const r = await apiPost<{ ok: boolean; stored?: string; resolved?: string; message?: string }>(
      '/api/fssel/serverdir', { path: v })
    if (r.ok) {
      serverDirInfo.value = r.message ?? '已保存'
      serverDirEff.value = r.resolved ? `实际生效位置: ${r.resolved}` : ''
    } else {
      serverDirInfo.value = ''
      serverDirErr.value = r.message ?? '保存失败'
    }
  } catch (e) {
    serverDirInfo.value = ''
    serverDirErr.value = '保存失败: ' + errText(e)
  }
}

// 读回真实生效位置(绝对路径在配置里存成相对值,界面必须显示用户看到的绝对路径)。
async function loadServerDir() {
  try {
    const r = await apiGet<{ value: string; resolved: string; message: string }>('/api/fssel/serverdir')
    serverDir.value = r.resolved || r.value || 'Servers'
    serverDirInfo.value = r.message ?? ''
    serverDirEff.value = r.resolved ? `实际生效位置: ${r.resolved}` : ''
    serverDirErr.value = ''
  } catch {
    serverDir.value = getStr('Server', 'serverDirectory', 'Servers')
  }
}

const autoStartOpen = ref(false)
const allServers = ref<{ name: string; server_type: string }[]>([])
const autoStartSelected = ref<string[]>([])

// 只保留真实的服务器名:历史缺陷会把 null 写进 Server.autoStartServers(如 "[null]")。
function autoStartNames(v: unknown): string[] {
  if (!Array.isArray(v)) return []
  return v.filter((n): n is string => typeof n === 'string' && n !== '')
}

const autoStartRows = computed(() =>
  allServers.value.filter((s) => !!s && typeof s.name === 'string' && s.name !== ''))

// 只读形态下替「配置自启动服务器…」按钮显示当前值:不留一个空白行,
// 也不去掉这张卡片(卡片里其它开关的状态仍要能读)。
const autoStartSummary = computed(() => {
  const names = autoStartNames(safeJson(getStr('Server', 'autoStartServers', '[]')))
  return names.length ? names.join('、') : t('common.disabled')
})

function safeJson(raw: string): unknown {
  try {
    return JSON.parse(raw || '[]')
  } catch {
    return []
  }
}

async function openAutoStart() {
  try {
    const r = await apiGet<{ servers: { name: string; server_type: string }[] }>('/api/servers')
    allServers.value = Array.isArray(r.servers) ? r.servers : []
  } catch {
    allServers.value = []
  }
  const raw = getStr('Server', 'autoStartServers', '[]')
  try {
    autoStartSelected.value = autoStartNames(JSON.parse(raw || '[]'))
  } catch {
    autoStartSelected.value = []
  }
  autoStartOpen.value = true
}

function toggleAutoStart(name: string, on: boolean) {
  const set0 = new Set(autoStartNames(autoStartSelected.value))
  if (on) set0.add(name)
  else set0.delete(name)
  autoStartSelected.value = autoStartNames([...set0])
}

function saveAutoStart() {
  set('Server', 'autoStartServers', JSON.stringify(autoStartNames(autoStartSelected.value)))
  autoStartOpen.value = false
}

const cfKey = ref('')
const dbUrl = ref('')
const gridKey = ref('')

function saveModpack() {
  set('ModpackConverter', 'CurseForgeApiKey', cfKey.value)
  set('ModpackConverter', 'CommunityDbUrl', dbUrl.value)
}

function saveSteam() {
  set('Steam', 'steamGridDbApiKey', gridKey.value)
}

const steamCmdDir = ref('')
const steamCmdHint = ref('')
const steamCmdStatus = ref('')
let steamCmdTimer: number | undefined

function onSteamCmdDir(v: string) {
  steamCmdHint.value = ''
  if (steamCmdTimer) window.clearTimeout(steamCmdTimer)
  steamCmdTimer = window.setTimeout(() => { void saveSteamCmdDir(v) }, 500)
}

async function saveSteamCmdDir(v: string) {
  const p = v.trim()
  set('Steam', 'steamCmdPath', p)
  if (!p) {
    steamCmdHint.value = '已留空:将使用默认目录(数据目录/SteamCMD)。'
    await loadSteamCmdStatus()
    return
  }
  try {
    const dir = await apiGet<{ ok?: boolean; message?: string; resolved?: string }>(
      `/api/fssel/check?path=${encodeURIComponent(p)}&mode=dir`)
    if (!dir.ok) {
      steamCmdHint.value = dir.message ?? '目录不可用'
      return
    }
    // SteamCMD 目录里必须有 steamcmd.sh,否则 Steam 页仍然装不上/起不来。
    const sh = await apiGet<{ ok?: boolean; resolved?: string; message?: string }>(
      `/api/fssel/check?path=${encodeURIComponent((dir.resolved ?? p) + '/steamcmd.sh')}&mode=file`)
    steamCmdHint.value = sh.ok
      ? `已保存,并检测到 ${sh.resolved}。`
      : `已保存,但没找到 ${(dir.resolved ?? p)}/steamcmd.sh:请确认该目录就是 SteamCMD 的安装目录(里面有 steamcmd.sh)。`
    await loadSteamCmdStatus()
  } catch (e) {
    steamCmdHint.value = '保存失败: ' + errText(e)
  }
}

async function loadSteamCmdStatus() {
  try {
    const r = await apiGet<{ steamcmd_installed?: boolean; steamcmd_dir?: string }>('/api/steam/status')
    if (!r.steamcmd_dir) { steamCmdStatus.value = ''; return }
    steamCmdStatus.value = r.steamcmd_installed
      ? `后端实际使用的目录: ${r.steamcmd_dir}(已检测到 steamcmd.sh)`
      : `后端实际使用的目录: ${r.steamcmd_dir}(未检测到 steamcmd.sh)`
  } catch {
    steamCmdStatus.value = ''
  }
}

// ---- 新建服务器设置 ----
const newServerTypeValues = ['Default', 'Noob', 'Extended', 'Import']
const newServerTypes = newServerTypeValues.map((v) => ({ Content: v }))
const newServerTypeIndex = computed(() => {
  const i = newServerTypeValues.indexOf(getStr('ConfigureServer', 'newServerType', 'Default'))
  return i < 0 ? 0 : i
})
function setNewServerType(i: number) {
  if (i >= 0 && i < newServerTypeValues.length) set('ConfigureServer', 'newServerType', newServerTypeValues[i])
}

// ---- 下载设置 ----
// 与 backend/internal/download/download.go 的 maxDownloadThreads 保持一致(实际下载按 [1,64] 分段)。
const MAX_DOWNLOAD_THREADS = 64
const clampDownloadThreads = (v: number) => Math.min(MAX_DOWNLOAD_THREADS, Math.max(1, Math.round(v)))

// 与下载页的下拉保持同一份取值:只保留后端真正实现的两个源
// (MCSL-Sync / 极星 PolarsAPI / 雨云 RainYun 已按需求整段删除)。
// 老配置里若还存着被删的值,下面的 indexOf + `i < 0 ? 0 : i` 会回落到创云镜像。
const downloadSourceValues = ['CoreYun', 'FastMirror']
const downloadSources = computed(() =>
  ['创云镜像', 'FastMirror'].map((label) => ({ Content: label })))
const downloadSourceIndex = computed(() => {
  const i = downloadSourceValues.indexOf(getStr('Download', 'downloadSource', 'CoreYun'))
  return i < 0 ? 0 : i
})
function setDownloadSource(i: number) {
  if (i >= 0 && i < downloadSourceValues.length) set('Download', 'downloadSource', downloadSourceValues[i])
}

const sameFileValues = ['ask', 'overwrite', 'stop']
const sameFileItems = computed(() => [
  { Content: t('common.ask') }, { Content: t('common.overwrite') }, { Content: t('common.stop') },
])
const sameFileIndex = computed(() => {
  const i = sameFileValues.indexOf(getStr('Download', 'saveSameFileException', 'ask'))
  return i < 0 ? 0 : i
})
function setSameFile(i: number) {
  if (i >= 0 && i < sameFileValues.length) set('Download', 'saveSameFileException', sameFileValues[i])
}

// ---- 终端设置 ----
const outputDecodes = ['utf-8', 'GB18030', 'ansi']
const outputDecodeItems = outputDecodes.map((v) => ({ Content: v }))
const outputDecodeIndex = computed(() => {
  const i = outputDecodes.indexOf(getStr('Console', 'outputDeEncoding', 'ansi'))
  return i < 0 ? 0 : i
})
const inputEncodes = ['follow', 'utf-8', 'GB18030', 'ansi']
const inputEncodeItems = inputEncodes.map((v) => ({ Content: v }))
const inputEncodeIndex = computed(() => {
  const i = inputEncodes.indexOf(getStr('Console', 'inputDeEncoding', 'follow'))
  return i < 0 ? 0 : i
})
function setEnum(group0: string, key: string, values: string[], i: number) {
  if (i >= 0 && i < values.length) set(group0, key, values[i])
}

// ---- MCP ----
const mcpToken = ref('')
// 复制反馈(必须有:失败不能空 catch 吞掉,用户点了「复制」要有反应)。
const mcpCopyHint = ref('')
const mcpStatus = computed(() => {
  const enabled = getBool('MCP', 'enabled', true)
  const url = `${location.protocol}//${location.host}/mcp`
  return enabled ? t('settings.mcp.statusRunning', { url }) : t('settings.mcp.statusStopped')
})
const mcpLive = ref<'unknown' | 'on' | 'off'>('unknown')
const mcpLiveText = computed(() => {
  const cfg = getBool('MCP', 'enabled', true)
  if (mcpLive.value === 'unknown') {
    return '当前状态读取失败(不影响其它设置)。'
  }
  const real = mcpLive.value === 'on' ? '正在运行' : '未运行'
  const base = `当前状态:${real}。`
  const changed = (cfg && mcpLive.value === 'off') || (!cfg && mcpLive.value === 'on')
  return changed ? `${base} ⚠ 与上面的开关不一致:改动尚未生效,需重启 CCGSL。` : base
})
const mcpLiveMismatch = computed(() =>
  (getBool('MCP', 'enabled', true) && mcpLive.value === 'off') ||
  (!getBool('MCP', 'enabled', true) && mcpLive.value === 'on'))
async function refreshMcpLive() {
  try {
    const r = await apiGet<{ live: boolean }>('/api/mcp/live')
    mcpLive.value = r.live ? 'on' : 'off'
  } catch {
    mcpLive.value = 'unknown' // 旧后端没有这条路由:保持未知,不误报
  }
}
async function copyToken() {
  const r = await copyTextToClipboard(mcpToken.value, { label: '访问密钥' })
  mcpCopyHint.value = r.message
}
async function regenToken() {
  try {
    const r = await apiPost<{ token: string }>('/api/mcp/token', {})
    mcpToken.value = r.token
  } catch {
    // 忽略
  }
}

// ---- AI ----
const baseUrl = ref('')
const model = ref('')
const apiKey = ref('')
const aiStatus = ref('')
const testing = ref(false)
const showTerms = ref(false)

// 后端 /api/ai/state 的 provider 段(AiPage.vue 用同一份协议)。本页只拿它显示
// 真实状态,不参与请求;里面不含任何 Key(后端只回 key_configured 布尔值)。
interface AiProviderStatus {
  ready?: boolean
  reason?: string
  code?: string
  base_url?: string
  model?: string
  official?: boolean
  key_configured?: boolean
}
const aiProvider = ref<AiProviderStatus | null>(null)

async function refreshAiProvider() {
  try {
    const r = await apiGet<{ provider: AiProviderStatus | null }>('/api/ai/state')
    aiProvider.value = r.provider ?? null
  } catch {
    // 拿不到就保持 null:宁可显示"未知",也不猜一个不实的状态。
    aiProvider.value = null
  }
}

// 说明文案里的主机名(去掉协议与路径段)。
function aiHostLabel(p: AiProviderStatus): string {
  return (p.base_url ?? '').replace(/^https?:\/\//, '').replace(/\/.*$/, '')
}

// 这段文案必须反映后端的真实判定,不能写死「当前将使用官方 AI 服务器」:
//   - 后端说不可用     → 直说不可用并给出真实原因。
const officialText = computed(() => {
  const p = aiProvider.value
  if (!p) return t('settings.ai.officialUnknown')
  if (p.ready !== true) {
    return t('settings.ai.officialUnavailable', { reason: p.reason ?? '' })
  }
  if (p.official === false) return t('settings.ai.officialOwn')
  const host = aiHostLabel(p)
  const model0 = p.model ?? ''
  return getBool('AiDirect', 'officialTermsAccepted')
    ? t('settings.ai.officialAccepted', { host, model: model0 })
    : t('settings.ai.officialPending', { host, model: model0 })
})

// AI 确实不可用时才报警。「没填 Key」不再等于不可用(未填 Key 走**官方 AI 服务**:
// 需要通行证登录、凭据由服务端按账号下发),所以判定必须用后端的 ready,而不是输入框是否为空。
const aiBlocked = computed(() => aiProvider.value !== null && aiProvider.value.ready === false)

// 与 Windows 的 TextChanged / PasswordChanged 一致:输入即写入配置,
// 500ms 内的连续输入合并为一次后端写入(不是只在「测试连接」时才保存)。
const aiPending = new Map<string, number>()
type AiKey = 'baseUrl' | 'model' | 'apiKey'

function aiValue(key: AiKey): string {
  const raw = key === 'baseUrl' ? baseUrl.value : key === 'model' ? model.value : apiKey.value
  return key === 'apiKey' ? raw : raw.trim()
}

function persistAi(key: AiKey, value: string) {
  const stored = key === 'apiKey' ? value : value.trim()
  group('AiDirect')[key] = stored
  const old = aiPending.get(key)
  if (old !== undefined) window.clearTimeout(old)
  aiPending.set(key, window.setTimeout(() => {
    aiPending.delete(key)
    void apiPost('/api/settings', { AiDirect: { [key]: stored } }).catch(() => {})
  }, 500))
}

// 立即落盘全部 AI 配置(清掉待写入的防抖任务,保证后端读到最新值)。
async function saveAi(): Promise<void> {
  for (const id of aiPending.values()) window.clearTimeout(id)
  aiPending.clear()
  const payload = { baseUrl: aiValue('baseUrl'), model: aiValue('model'), apiKey: aiValue('apiKey') }
  group('AiDirect').baseUrl = payload.baseUrl
  group('AiDirect').model = payload.model
  group('AiDirect').apiKey = payload.apiKey
  await apiPost('/api/settings', { AiDirect: payload })
}

function acceptTerms() {
  set('AiDirect', 'officialTermsAccepted', true)
  showTerms.value = false
}

async function test() {
  aiStatus.value = ''
  testing.value = true
  try {
    await saveAi()
    await apiGet('/api/ai/test')
    aiStatus.value = t('settings.ai.ok')
  } catch (e) {
    aiStatus.value = t('settings.ai.fail', { error: errText(e) })
  } finally {
    testing.value = false
    await refreshAiProvider()
  }
}

const themeItems = computed(() => [
  { Content: t('settings.program.themeLight') },
  { Content: t('settings.program.themeDark') },
  { Content: t('settings.program.themeAuto') },
])
const langItems = computed(() => [{ Content: '简体中文' }, { Content: 'English' }])
const langIndex = computed(() => (getStr('Software', 'language', 'zh_CN').startsWith('en') ? 1 : 0))
function setLanguageByIndex(i: number) {
  setLanguage(i === 1 ? 'en_US' : 'zh_CN')
}

const startupOn = ref(false)
const startupBusy = ref(false)
const startupHint = ref('')
const startupState = ref('')
const startupWarnings = ref<string[]>([])
const startupCommand = ref('')
const startupNeedsManual = ref(false)
const startupPolkit = ref('')
const startupMode = ref('')
const startupStateWord = ref('')

const startupBadge = computed(() => {
  if (!startupStateWord.value || startupStateWord.value === 'unknown') return '状态未知'
  return startupOn.value ? '已启用' : '未启用'
})
const startupBadgeColor = computed(() => {
  if (!startupStateWord.value || startupStateWord.value === 'unknown') return '#9A5B00'
  return startupOn.value ? '#0F7B0F' : '#8A8886'
})

interface StartupView {
  enabled: boolean
  active: boolean
  mode: string
  scope: string
  unit: string
  unit_path: string
  state: string
  linger?: string
  can_manage: boolean
  command?: string
  polkit?: string
  message: string
  warnings?: string[]
}

function applyStartupView(v: StartupView) {
  startupOn.value = !!v.enabled
  startupHint.value = v.message ?? ''
  startupWarnings.value = v.warnings ?? []
  startupCommand.value = v.command ?? ''
  startupMode.value = v.mode ?? ''
  startupStateWord.value = v.state ?? ''
  startupPolkit.value = v.polkit ? polkitText(v.polkit) : ''
  const scopeText = v.mode === 'system-service' ? '系统服务'
    : v.mode === 'user-service' ? '用户服务' : '后台进程'
  startupState.value = `${scopeText} · ${startupStateWordText(v.state)}`
  // 需要人工执行的判据:后端给不出可自行执行的路径(can_manage=false),或给出了命令。
  startupNeedsManual.value = !v.can_manage || !!v.command
}

// startupStateWordText 把后端给的开机自启状态词翻成用户能读的中文。
// 界面不展示 unit 名/原始状态词这类实现细节(需要时去「系统报告」里看)。
function startupStateWordText(state: string): string {
  switch ((state || '').toLowerCase()) {
    case 'enabled': return '已启用'
    case 'enabled-runtime': return '已启用(仅本次运行)'
    case 'disabled': return '未启用'
    case 'masked': return '已被系统屏蔽'
    case 'masked-runtime': return '已被系统屏蔽(仅本次运行)'
    case 'static': return '由系统统一管理'
    case 'indirect': return '由其它服务间接启用'
    case 'not-found': return '未注册为开机自启'
    case '': return '未知'
    default: return state
  }
}

// polkit 判定的中文说明(与后端 polkitText 保持一致的语义)。
function polkitText(state: string): string {
  switch (state) {
    case 'authorized': return '当前账户可以自行设置开机自启。'
    case 'not-authorized': return '当前账户没有权限自行设置,请把下面的命令交给管理员在服务器上执行。'
    case 'auth-required': return '这项设置需要管理员确认;CCGSL 在后台运行、弹不出确认框,请把下面的命令复制到服务器终端执行。'
    default: return '无法确认权限状态;如果自动设置没生效,请按下面的提示手动执行。'
  }
}

async function loadStartupStatus() {
  try {
    const r = await apiGet<StartupView>('/api/system/startup')
    applyStartupView(r)
  } catch (e) {
    // 读不到真实状态时**不能**假装知道:显示未知,并说明原因(留到用户操作时也会再提示)。
    startupOn.value = getBool('Software', 'startOnStartup')
    startupState.value = ''
    startupStateWord.value = 'unknown'
    startupNeedsManual.value = false
    startupPolkit.value = ''
    startupHint.value = '读取开机自启状态失败:' + errText(e) + '(显示的是上次保存的记录,可能不是系统当前的真实状态)'
  }
}

async function onStartOnStartup(on: boolean) {
  if (startupBusy.value) return
  startupBusy.value = true
  startupHint.value = on ? '正在启用开机自启…' : '正在关闭开机自启…'
  try {
    const r = await apiPost<{ ok: boolean; enabled: boolean; message: string; command?: string; view?: StartupView }>(
      '/api/system/startup', { enabled: on })
    // 后端**同时**返回 view 与 command,两者互不冲突,都要取:只取 view 会让
    // 「复制命令」按钮永远不渲染(后端给的手动 sudo systemctl enable 命令取不到)。
    if (r.view) applyStartupView(r.view)
    else startupOn.value = !!r.enabled
    startupCommand.value = typeof r.command === 'string' ? r.command : ''
    // 配置键与真实状态保持一致(别处读配置时不会看到假值)。
    group('Software').startOnStartup = !!r.enabled
    startupHint.value = r.message || (r.enabled ? '已启用开机自启。' : '已关闭开机自启。')
  } catch (e) {
    startupOn.value = !on
    startupNeedsManual.value = true
    startupHint.value = '设置开机自启失败: ' + errText(e)
  } finally {
    startupBusy.value = false
  }
}

async function copyStartupCommand() {
  if (!startupCommand.value) return
  const r = await copyTextToClipboard(startupCommand.value, { label: '命令' })
  startupHint.value = r.ok ? '已复制命令,请到服务器终端执行。' : r.message
}

interface UpdateCheck {
  ok: boolean
  current: string
  latest: string
  has_update: boolean
  error?: string
}
interface UpdateStatus {
  status: 'idle' | 'running' | 'done' | 'failed' | 'cancelled'
  pct: number
  message: string
  error?: string
}

const checking = ref(false)
const updating = ref(false)
const updateAvailable = ref(false)
const updatePct = ref(0)
const updateText = ref('点击「检查更新」获取最新版本。')
// 内容来自后端 status.message 的解析,见 updateNotice.parseUpdateDoneMessage。
const updateNotice = ref<UpdateDoneView | null>(null)
const updateNoticeColor = computed(() => updateNotice.value?.tone === 'warn'
  ? 'var(--SystemFillColorCautionBrush, #9A5B00)'
  : 'var(--SystemFillColorSuccessBrush, #0F7B0F)')
let updateTimer: number | undefined

function stopUpdatePolling() {
  if (updateTimer !== undefined) {
    window.clearInterval(updateTimer)
    updateTimer = undefined
  }
}

function startUpdatePolling() {
  stopUpdatePolling()
  updateTimer = window.setInterval(() => { void pollUpdate() }, POLL_MS.progress)
}

// applyUpdateStatus 是更新状态的**唯一渲染入口**(轮询与页面重挂载都走这里),
// 保证"刷新页面后看到的状态"与"更新过程中看到的状态"完全一致。
function applyUpdateStatus(s: UpdateStatus) {
  if (typeof s.pct === 'number') updatePct.value = Math.max(0, Math.min(100, s.pct))
  if (s.status === 'done') {
    updatePct.value = 100
    // 完成态文案不再写死:后端 installDoneMessage 里带着校验结论,前端如实呈现。
    // 后端若换了措辞,parseUpdateDoneMessage 会把原文当作主行返回(不臆造结论)。
    const view = parseUpdateDoneMessage(s.message)
    updateText.value = view.main
    updateNotice.value = view.notice ? view : null
    // (后端判定同样以 .old 备份为准,见 GET /api/system/restart/status 的 plan.pending。)
    void loadRestartStatus()
    return
  }
  // 失败态照旧展示可读错误原文(后端已带「更新失败: 」前缀),它不属于校验结论行。
  updateNotice.value = null
  if (s.status === 'failed') {
    updateAvailable.value = true
    updateText.value = s.message || ('更新失败: ' + (s.error ?? ''))
    return
  }
  if (s.message) updateText.value = s.message
}

//
// 为什么放在网页里:自更新只把新二进制换到规范路径上,必须重启才会生效;
// 而后端能自己重执行(syscall.Exec)并交接监听 socket —— 用户不需要进终端敲
// systemctl restart(见 backend/internal/api/restart.go)。
const restarting = ref(false)
const restartText = ref('')
const restartTone = ref<'ok' | 'warn'>('ok')
// 后端判定"当前进程是更新前留下的 .old 备份"(与「已更新未重启就不能再更新」同一份判据):
const restartPending = ref(false)
const restartConfirmOpen = ref(false)
const restartConfirmForce = ref(false)
const restartConfirmText = ref(RESTART_CONFIRM_TEXT)
let restartTimer: number | undefined
let restartStartedAt = 0
// 重启前的进程身份:重启后 instance_id 必须变(re-exec 时 PID 不变,只能看它)。
let restartBefore: HealthSnapshot | null = null

const restartColor = computed(() => restartTone.value === 'warn'
  ? 'var(--SystemFillColorCautionBrush, #9A5B00)'
  : 'var(--SystemFillColorSuccessBrush, #0F7B0F)')

function stopRestartPolling() {
  if (restartTimer !== undefined) {
    window.clearInterval(restartTimer)
    restartTimer = undefined
  }
}

function askRestart(_from: 'update' | 'manual') {
  restartConfirmForce.value = false
  restartConfirmText.value = RESTART_CONFIRM_TEXT
  restartConfirmOpen.value = true
}

function closeRestartConfirm() {
  restartConfirmOpen.value = false
}

// 后端先回 200(带策略与目标),然后自己执行重启。
async function doRestart(force: boolean) {
  if (restarting.value) return
  restartConfirmOpen.value = false
  restarting.value = true
  restartTone.value = 'ok'
  restartText.value = '正在请求重启…'
  try {
    restartBefore = await apiGet<HealthSnapshot>('/api/health').catch(() => null)
  } catch {
    restartBefore = null
  }
  try {
    const r = await apiPost<{ message?: string; strategy?: string; handoff?: boolean; warnings?: string[] }>(
      '/api/system/restart', force ? { force: true } : {})
    restartStartedAt = Date.now()
    restartText.value = (r.message || '正在重启…') + (r.warnings?.length ? ' ' + r.warnings.join(' ') : '')
    startRestartPolling()
  } catch (e) {
    restarting.value = false
    const rejected = restartRejectedText(errText(e))
    restartTone.value = 'warn'
    restartText.value = rejected.text
    if (rejected.offerForce) {
      restartConfirmForce.value = true
      restartConfirmText.value = `${RESTART_FORCE_CONFIRM_TEXT}\n\n${rejected.text}`
      restartConfirmOpen.value = true
    }
  }
}

function startRestartPolling() {
  stopRestartPolling()
  restartTimer = window.setInterval(() => { void pollRestartHealth() }, POLL_MS.restart)
}

async function pollRestartHealth() {
  const elapsed = Date.now() - restartStartedAt
  try {
    const h = await apiGet<HealthSnapshot>('/api/health')
    if (restartedSince(restartBefore, h)) {
      stopRestartPolling()
      restarting.value = false
      restartTone.value = 'ok'
      restartText.value = restartDoneText(h, elapsed)
      restartPending.value = false
      // 版本号可能变了:把页面上显示的版本/平台一起刷新,免得"已重启(版本 X)"与
      // 上方仍显示旧版本自相矛盾。
      await refreshHealth()
      return
    }
    restartText.value = restartProgressText(elapsed)
  } catch {
    restartText.value = restartProgressText(elapsed)
  }
  if (elapsed >= RESTART_TIMEOUT_MS) {
    stopRestartPolling()
    restarting.value = false
    restartTone.value = 'warn'
    // 服务又用同一个实例回来了(重启没成功)时,把后端的可读原因一并显示出来。
    const backendError = await restartBackendError()
    restartText.value = restartTimeoutText(elapsed, backendError)
  }
}

// restartBackendError 读上次重启的结果;拿不到就回空串(不凭空造失败原因)。
async function restartBackendError(): Promise<string> {
  try {
    return restartStatusErrorText(await apiGet<RestartStatus>('/api/system/restart/status'))
  } catch {
    return ''
  }
}

// loadRestartStatus 页面挂载时读一次:后端会说明"当前是否需要重启"(plan.pending)。
async function loadRestartStatus() {
  try {
    const st = await apiGet<RestartStatus>('/api/system/restart/status')
    restartPending.value = st.plan?.pending === true
    if (st.state === 'failed') {
      restartTone.value = 'warn'
      restartText.value = restartStatusErrorText(st)
    }
  } catch {
    // 老后端没有这个接口:不显示重启入口(按钮仍可用,点了会给可读错误)。
  }
}

// 后端没给出内置源文字时留空:链接跟着禁用,宁可不给入口,也不显示一个猜出来的地址。
const issueUrl = computed(() => {
  const s = builtinSource.value.replace(/\/+$/, '')
  return s ? `https://${s}/issues/new` : ''
})

const builtinSource = ref('')

// isPlainSemver 判断是不是纯数字点分版本号(与后端 updater.SemverLess 的认识一致):
const isPlainSemver = (v: string) => /^\d+(\.\d+)*$/.test((v || '').trim())

async function checkUpdate() {
  checking.value = true
  updateNotice.value = null
  updateText.value = t('settings.about.checking')
  try {
    const r = await apiGet<UpdateCheck>('/api/update/check')
    if (!r.ok) {
      updateAvailable.value = false
      // 后端的错误文案已带「检查更新失败: 」前缀,直接展示避免重复。
      updateText.value = r.error || t('settings.about.updateFail', { error: '' })
    } else if (r.has_update) {
      updateAvailable.value = true
      updateText.value = `发现新版本 ${r.latest}(当前 ${r.current})。更新会保留你的服务器、配置与 AI 设置。`
    } else if (!r.latest || r.latest === r.current) {
      updateAvailable.value = false
      updateText.value = `已是最新版本(当前 ${r.current})。`
    } else if (isPlainSemver(r.current) && isPlainSemver(r.latest)) {
      updateAvailable.value = false
      updateText.value = `无需更新:当前版本 ${r.current} 不低于发行版最新 ${r.latest}。`
    } else {
      updateAvailable.value = false
      updateText.value = `当前版本 ${r.current},服务端最新版本为 ${r.latest},无法自动比较版本号,请手动查看发行说明。`
    }
  } catch (e) {
    updateAvailable.value = false
    updateText.value = t('settings.about.updateFail', { error: errText(e) })
  } finally {
    checking.value = false
  }
}

async function startUpdate() {
  if (updating.value) return
  updatePct.value = 0
  updating.value = true
  updateAvailable.value = false
  updateNotice.value = null
  updateText.value = '正在下载更新包…'
  try {
    // 有服务器运行时后端返回 400:有服务器正在运行,请先停止所有服务器再更新。
    await apiPost('/api/update/apply', {})
  } catch (e) {
    updating.value = false
    updateAvailable.value = true
    updateText.value = errText(e)
    return
  }
  startUpdatePolling()
}

async function pollUpdate() {
  try {
    const s = await apiGet<UpdateStatus>('/api/update/status')
    // 三种终态(done / failed / cancelled)都停止轮询,不能让计时器一直空转。
    if (s.status === 'done' || s.status === 'failed' || s.status === 'cancelled') {
      stopUpdatePolling()
      updating.value = false
    }
    applyUpdateStatus(s)
  } catch (e) {
    stopUpdatePolling()
    updating.value = false
    updateNotice.value = null
    updateText.value = '更新状态读取失败: ' + errText(e)
  }
}

//
// 为什么必须接:更新完成后要**重启 CCGSL 才生效**,用户很可能在重启前刷新页面或
// 切走再回来 —— 那正是最该看到「未校验」警告的时刻。状态只在后端内存里
// (/api/update/status),前端如果每次挂载都退回"点击「检查更新」",警告就又消失了。
async function resumeUpdateStatus() {
  try {
    const s = await apiGet<UpdateStatus>('/api/update/status')
    if (s.status === 'idle') return
    applyUpdateStatus(s)
    if (s.status === 'running') {
      updating.value = true
      startUpdatePolling()
    }
  } catch {
  }
}

const logsHint = ref('')
async function copyLogsDir() {
  logsHint.value = ''
  try {
    const r = await apiGet<{ dir: string }>('/api/system/logs')
    const copied = await copyTextToClipboard(r.dir, { label: '日志目录路径' })
    logsHint.value = copied.ok
      ? 'Web 版无法打开服务器上的文件管理器,已复制日志目录路径: ' + r.dir
      : copied.message + '\n日志目录: ' + r.dir
  } catch (e) {
    logsHint.value = errText(e)
  }
}

const reportOpen = ref(false)
const reportHint = ref('')
async function openReport() {
  reportOpen.value = true
  try {
    const r = await apiGet<{ text: string }>('/api/system/report')
    // Windows 版的报告正文以「CCGSL 系统报告」开头(SettingsPageBuildMisc.cpp:311),
    // 后端只回正文,这里补上标题,两份报告的结构保持一致。
    report.value = 'CCGSL 系统报告\n\n' + (r.text ?? '')
  } catch (e) {
    report.value = errText(e)
  }
}
async function copyReport() {
  const r = await copyTextToClipboard(report.value, { label: '系统报告' })
  reportHint.value = r.message
}

const users = ref<UserRecord[]>([])
const newUser = ref('')
const newPassword = ref('')
const userMessage = ref('')

function emitPwd() {
  emitPasswordRequest()
}

async function loadUsers() {
  if (authState.user?.role !== 'admin') return
  try {
    users.value = await listUsers()
  } catch (e) {
    userMessage.value = errText(e)
  }
}

async function addUser() {
  userMessage.value = ''
  if (!newUser.value.trim() || !newPassword.value) {
    userMessage.value = '请输入用户名与口令'
    return
  }
  const err = await createUser(newUser.value.trim(), newPassword.value, 'user')
  if (err) {
    userMessage.value = err
    return
  }
  newUser.value = ''
  newPassword.value = ''
  userMessage.value = '已创建'
  await loadUsers()
}

async function toggleDisabled(u: UserRecord) {
  const err = await setUserDisabled(u.id, !u.disabled)
  userMessage.value = err
  await loadUsers()
}

async function removeUser(u: UserRecord) {
  const err = await deleteUser(u.id)
  userMessage.value = err
  await loadUsers()
}

onMounted(async () => {
  try {
    await loadSettings()
    cfKey.value = getStr('ModpackConverter', 'CurseForgeApiKey')
    dbUrl.value = getStr('ModpackConverter', 'CommunityDbUrl')
    gridKey.value = getStr('Steam', 'steamGridDbApiKey')
    steamCmdDir.value = getStr('Steam', 'steamCmdPath', '')
    mcpToken.value = getStr('MCP', 'token')
    baseUrl.value = getStr('AiDirect', 'baseUrl', 'https://api.deepseek.com')
    model.value = getStr('AiDirect', 'model', 'deepseek-chat')
    apiKey.value = getStr('AiDirect', 'apiKey')
    settingsLoaded.value = true
  } catch {
    settingsLoadFailed.value = true
  }
  await loadServerDir()
  await loadSteamCmdStatus()
  void refreshMcpLive()
  // 更新状态在后端内存里(完成态含「未校验」结论):页面重挂载时接回来,别退回默认提示。
  void resumeUpdateStatus()
  await refreshHealth()
  // 重启入口:后端判定"当前进程是更新前留下的 .old 备份"时,更新卡片上多一个
  // 「立即重启使更新生效」按钮(判据与「已更新未重启就不能再更新」是同一份)。
  void loadRestartStatus()
  // 说明文案按后端真实判定显示(官方 AI 是否生效),不能靠输入框猜测。
  await refreshAiProvider()
  await loadStartupStatus()
  await loadUsers()
})

onBeforeUnmount(() => {
  stopUpdatePolling()
  // 离开设置页时停掉重启轮询(重启本身的进展在后端,回到页面会重新读状态)。
  stopRestartPolling()
  // 以下三处收尾写入对普通用户必然 403,直接跳过(否则只是白打三个写请求,
  // 还会在控制台留下 403;它们要写的内容本来就是从配置里读出来的)。
  if (!writable.value) return
  if (serverDirTimer) {
    window.clearTimeout(serverDirTimer)
    serverDirTimer = undefined
    void saveServerDir(serverDir.value)
  }
  if (steamCmdTimer) {
    window.clearTimeout(steamCmdTimer)
    steamCmdTimer = undefined
    void saveSteamCmdDir(steamCmdDir.value)
  }
  if (aiPending.size > 0) void saveAi().catch(() => {})
})
</script>

<style scoped>
/* 布局对齐 Windows SettingsPage.xaml:RootPanel Padding=24 / Spacing=16 / MaxWidth=860 */
.page { display: flex; flex-direction: column; gap: 16px; padding: 24px; max-width: 860px; }
.hdr { display: block; font-size: 18px; font-weight: 600; }
.card {
  display: flex; flex-direction: column; gap: 12px; padding: 16px 14px; border-radius: 8px;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.row { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
/* 标签列固定 220px,与 Windows SettingsPageDetail.h:33 的 makeRow 一致 */
.lbl { flex: 0 0 220px; width: 220px; font-size: 13px; opacity: 0.8; }
.user-row { display: flex; align-items: center; gap: 10px; padding: 4px 0; }
.account-create-row { margin-top: 10px; }
/* 输入框失焦时会移除清空按钮。固定外宽，避免提交按钮在按下和松开之间位移。 */
.account-create-row .account-create-field { width: 180px; min-width: 0; max-width: 100%; }
.pick-row { display: flex; align-items: center; gap: 8px; }
/* 只读账号说明:与「权限不足」同一套警示色令牌,深色主题下自动跟随。
   它只解释"为什么少了按钮",不是错误,所以不做成红色。 */
.readonly-notice {
  padding: 10px 12px; border-radius: 6px;
  border: 1px solid var(--SystemFillColorCautionBrush, #9D5D00);
  background: var(--SystemFillColorCautionBackgroundBrush, rgba(255, 185, 0, 0.14));
}
/* 开机自启区块:把「需要人工在服务器上执行」的结论做成醒目提示框
   (用户反馈:失败时只有 11px/60% 灰字,看着像"点了没反应")。 */
.startup-notice {
  margin: 6px 0 2px;
  padding: 10px 12px;
  border-radius: 6px;
  border: 1px solid rgba(128, 128, 128, 0.28);
  background: rgba(128, 128, 128, 0.08);
}
.startup-notice.warn {
  border-color: rgba(154, 91, 0, 0.5);
  background: rgba(255, 185, 0, 0.14);
  color: #7a4a00;
}
.credits { display: flex; flex-direction: column; gap: 2px; margin-top: 10px; }
.update-panel { display: flex; flex-direction: column; gap: 8px; margin-top: 12px; }
/* 完成态校验结论:未校验用警示色(与开机自启提示同一套设计令牌,深色主题下自动跟随),
   不弹窗、不打断操作;已校验用低饱和的中性样式,只做陈述。
   文字颜色由模板的 Foreground 属性给出(scoped CSS 到不了 WinTextBlock 的根节点)。 */
.update-verify {
  display: flex; align-items: baseline; gap: 6px; flex-wrap: wrap;
  padding: 6px 10px; border-radius: 6px;
  border: 1px solid var(--CardStrokeColorDefaultBrush, rgba(128, 128, 128, 0.28));
  background: var(--SystemFillColorSolidNeutralBackgroundBrush, rgba(128, 128, 128, 0.08));
}
.update-verify.is-warn {
  border-color: var(--SystemFillColorCautionBrush, #9D5D00);
  background: var(--SystemFillColorCautionBackgroundBrush, rgba(255, 185, 0, 0.14));
}
.auto-start-list { display: flex; flex-direction: column; gap: 6px; max-height: 400px; overflow: auto; min-width: 320px; }
.report-box { max-height: 420px; min-width: 480px; overflow: auto; }
.report { white-space: pre-wrap; font-size: 12px; opacity: 0.85; margin: 0; user-select: text; }
.ccgsl-terms-box { max-height: 420px; min-width: 520px; overflow: auto; }
.terms-text { font-size: 12px; white-space: pre-wrap; }
/* 重启确认框:文案可能带后端原文(较长),给它一个能换行的最小宽度 */
.restart-box { min-width: 420px; display: flex; flex-direction: column; gap: 8px; }
</style>

<style>
/* AI 条款正文要求 520px 的滚动区,而 WinContentDialog 默认内容区宽 500px
   (548px 面板 - 左右各 24px 内边距),会让正文右侧被裁切:
   只放宽承载该正文的对话框,其余对话框不受影响。 */
.win-content-dialog:has(.ccgsl-terms-box) {
  width: min(100%, 604px);
}
</style>
