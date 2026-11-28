<template>
  <div class="page">
    <div v-if="!canWrite" class="readonly-notice" data-configure-readonly="true">
      <WinTextBlock Text="当前账号为只读;创建服务器需要管理员。" FontSize="12" TextWrapping="Wrap" />
    </div>
    <!-- ===== 引导页(与 Windows GuideGrid 一致:进入子页后整块折叠) ===== -->
    <template v-if="!mode">
      <WinTextBlock Text="新建服务器" FontSize="28" IsSemiBold />
      <WinTextBlock :Text="subtitle" Opacity="0.7" Margin="0,6,0,16" />

      <!-- 新手模式待处理标记:已点「新手模式」去下载页挑核心时,回到本页也能一键继续。 -->
      <div v-if="simplePending" class="simple-hint">
        <WinTextBlock Text="简易模式进行中:请到「下载」页选择并下载核心" FontSize="14" IsSemiBold />
        <WinTextBlock Text="下载完成后由「用这个核心新建服务器」回到本页,核心与 Java 会自动填好,只需填服务器名称与内存。"
                     FontSize="12" Opacity="0.75" TextWrapping="Wrap" />
        <div class="row">
          <WinButton Content="去核心下载页" Style="AccentButtonStyle" @click="goDownloadPage" />
          <WinButton Content="进入简易模式" @click="enter('simple')" />
          <WinButton Content="清除简易模式标记" @click="clearSimplePending" />
        </div>
      </div>

      <div v-if="guideLevel > 1" class="guide-back">
        <WinButton Content="← 返回" @click="guideLevel--" />
      </div>
      <div class="guide-wrap">
        <div class="guide-grid" :class="{ narrow: guideLevel === 3 }">
          <!-- 引导卡是 div,读屏/键盘不可达。补 role=button + tabindex + aria-label,
               并接上 Enter/Space(wui 公共组件不动,页面层补齐)。 -->
          <div v-for="c in guideCards" :key="c.title" class="guide-card" :class="'lvl' + guideLevel"
               :title="c.title" role="button" tabindex="0"
               :aria-label="c.title + ':' + c.desc"
               :data-guide-card="c.title"
               @click="c.go()" @keydown.enter.prevent="c.go()" @keydown.space.prevent="c.go()">
            <span class="guide-icon" :class="'icon' + guideLevel">{{ c.icon }}</span>
            <WinTextBlock :Text="c.title" :FontSize="20" IsSemiBold />
            <WinTextBlock :Text="c.desc" :FontSize="guideLevel === 2 ? 12 : 13"
                         Opacity="0.7" TextWrapping="Wrap" />
          </div>
        </div>
      </div>
    </template>

    <template v-else>
      <div class="subhead">
        <WinButton Content="← 返回" @click="backToGuide" />
        <WinTextBlock :Text="modeTitle" FontSize="20" IsSemiBold />
      </div>

      <template v-if="mode === 'simple'">
        <div v-if="!corePath" class="simple-hint">
          <WinTextBlock Text="尚未选择服务器核心" FontSize="14" IsSemiBold />
          <WinTextBlock Text="简易模式的核心由「核心下载页」选择:去到下载页挑一个核心(核心分类 → 版本 → 构建)并下载,下载完成后点「用这个核心新建服务器」即可回到这里,核心与 Java 会自动填好。"
                       FontSize="12" Opacity="0.75" TextWrapping="Wrap" />
          <div class="row">
            <WinButton Content="去核心下载页选择核心" Style="AccentButtonStyle" @click="goDownloadPage" />
          </div>
        </div>

        <div v-if="reuseServer" class="simple-hint is-ok">
          <WinTextBlock :Text="'核心已由下载页创建服务器「' + reuseServer + '」'" FontSize="14" IsSemiBold />
          <WinTextBlock :Text="'核心文件: ' + (coreName || corePath)"
                       FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
          <WinTextBlock FontSize="11" Opacity="0.7" TextWrapping="Wrap" :Text="'路径: ' + corePath" />
          <WinTextBlock FontSize="11" Opacity="0.7" TextWrapping="Wrap" :Text="'Java: ' + (javaPath || '未检测到 Java')" />
          <WinTextBlock Text="下载时已在「Servers/服务器名/」下建好服务器与核心,这里直接去管理页启动即可,无需再次创建。"
                       FontSize="11" Opacity="0.75" TextWrapping="Wrap" />
        </div>

        <div v-else-if="corePath" class="simple-hint is-ok">
          <WinTextBlock Text="核心已从下载页带入" FontSize="14" IsSemiBold />
          <WinTextBlock :Text="coreStatus || ('核心文件: ' + (coreName || corePath))"
                       FontSize="12" Opacity="0.8" TextWrapping="Wrap" />
          <WinTextBlock FontSize="11" Opacity="0.7" TextWrapping="Wrap" :Text="'路径: ' + corePath" />
          <WinTextBlock FontSize="11" Opacity="0.7" TextWrapping="Wrap" :Text="'Java: ' + (javaPath || '未检测到 Java')" />
        </div>

        <div class="form">
          <template v-if="!reuseServer">
            <WinTextBlock Text="服务器名称" FontSize="14" IsSemiBold Margin="0,10,0,0" />
            <WinTextBox v-model:Text="name" :PlaceholderText="namePlaceholder" :MaxLength="64" MinWidth="260" />

            <WinTextBlock Text="内存" FontSize="14" IsSemiBold Margin="0,10,0,0" />
            <div class="mem-row">
              <div class="mem-col">
                <WinTextBlock Text="最小内存" FontSize="12" Opacity="0.7" />
                <WinNumberBox v-model:Value="minMem" :Minimum="memMinLimit" :SmallChange="memStepSize" SpinButtonPlacementMode="Compact" MinWidth="120" />
              </div>
              <WinTextBlock Text="~" FontSize="16" class="tilde" />
              <div class="mem-col">
                <WinTextBlock Text="最大内存" FontSize="12" Opacity="0.7" />
                <WinNumberBox v-model:Value="maxMem" :Minimum="memMinLimit" :SmallChange="memStepSize" SpinButtonPlacementMode="Compact" MinWidth="120" />
              </div>
              <div class="mem-col">
                <WinTextBlock Text="单位" FontSize="12" Opacity="0.7" />
                <div class="unit-fixed">M</div>
              </div>
            </div>
          </template>

          <div v-if="!javaList.length" class="row">
            <WinTextBlock Text="未检测到 Java,开服需要 Java 运行环境。" FontSize="12" Opacity="0.8" />
            <WinButton Content="前往下载 Java" Style="AccentButtonStyle" @click="goPage('java')" />
          </div>

          <WinTextBlock v-if="err" :Text="err" Foreground="#C42B1C" Margin="0,8,0,0" TextWrapping="Wrap" />
          <WinTextBlock v-if="statusText" :Text="statusText" Opacity="0.8" TextWrapping="Wrap" />
          <WinButton v-if="reuseServer" class="go" Style="AccentButtonStyle" @click="goManager">前往管理</WinButton>
          <template v-else>
            <WinButton v-if="canWrite" class="go" :IsEnabled="!(downloading || busyCreate) || !corePath" @click="downloadAndCreate">下载并创建</WinButton>
            <WinProgressBar v-if="downloading" :Value="pct" class="pbar" />
            <WinTextBlock v-if="downloading" :Text="dlStatus" FontSize="12" Opacity="0.7" />
            <WinTextBlock v-if="done" Text="完成!到「管理」页启动服务器。" Foreground="#0F7B0F" />
          </template>
        </div>
      </template>

      <template v-else-if="mode === 'advanced'">
        <div class="section">
          <WinTextBlock Text="服务器核心(服务器上的文件)" FontSize="14" IsSemiBold />
          <div class="row">
            <PathInput v-model:Text="corePath" :PlaceholderText="corePlaceholder" Kind="core" Mode="file" MinWidth="420" />
            <WinButton Content="从下载的核心中导入" @click="openDownloadedDialog" />
          </div>
          <WinCheckBox v-model:IsChecked="acceptEula" Content="自动同意 Mojang EULA" />
          <WinTextBlock Text="zip 为创云镜像的 Forge/NeoForge 预装服务端包时,创建时自动解压安装;客户端整合包请返回选择「整合包开服」。"
                       FontSize="11" Opacity="0.7" TextWrapping="Wrap" />
          <!-- 顺序说明:本页要求先选核心再创建(与桌面版新建页的校验一致);
               而没有核心的记录本身是合法的中间态 —— 下载页/接口/导入等路径会先建出
               服务器记录,之后再装核心。这里把两种顺序都写清楚,免得用户以为
               「还没有核心文件」是记录坏了。 -->
          <WinTextBlock Text="这里要求先选好核心再创建。也可以换个顺序:先在「核心下载」把核心装到某台服务器(或先建好服务器再装核心) —— 没有核心只影响启动,服务器本身仍然保留。"
                       FontSize="11" Opacity="0.7" TextWrapping="Wrap" />
          <WinTextBlock v-if="coreStatus" :Text="coreStatus" FontSize="11" Opacity="0.75" TextWrapping="Wrap" />
        </div>

        <div class="form section-gap">
          <WinTextBlock Text="Java" FontSize="14" IsSemiBold />
          <div class="row">
            <WinComboBox :ItemsSource="javaItems" :SelectedIndex="javaIndex" PlaceholderText="选择 Java" MinWidth="300"
                         @update:SelectedIndex="(i: number) => (javaIndex = i)" />
            <WinButton Content="重新检测" @click="loadJava" />
          </div>
          <div v-if="!javaList.length" class="row">
            <WinTextBlock Text="未检测到 Java,开服需要 Java 运行环境。" FontSize="12" Opacity="0.8" />
            <WinButton Content="前往下载 Java" Style="AccentButtonStyle" @click="goPage('java')" />
          </div>

          <WinTextBlock Text="内存" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <div class="mem-row">
            <div class="mem-col">
              <WinTextBlock Text="最小内存" FontSize="12" Opacity="0.7" />
              <WinNumberBox v-model:Value="minMem" :Minimum="memMinLimit" :SmallChange="memStepSize" SpinButtonPlacementMode="Compact" MinWidth="120" />
            </div>
            <WinTextBlock Text="~" FontSize="16" class="tilde" />
            <div class="mem-col">
              <WinTextBlock Text="最大内存" FontSize="12" Opacity="0.7" />
              <WinNumberBox v-model:Value="maxMem" :Minimum="memMinLimit" :SmallChange="memStepSize" SpinButtonPlacementMode="Compact" MinWidth="120" />
            </div>
            <div class="mem-col">
              <WinTextBlock Text="单位" FontSize="12" Opacity="0.7" />
              <WinComboBox :ItemsSource="['M', 'G']" :SelectedIndex="memUnit === 'G' ? 1 : 0" MinWidth="80"
                           @update:SelectedIndex="(i: number) => onMemUnitChange(i === 1 ? 'G' : 'M')" />
            </div>
          </div>

          <WinTextBlock Text="服务器名称" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <WinTextBox v-model:Text="name" :PlaceholderText="namePlaceholder" :MaxLength="64" MinWidth="260" />

          <WinTextBlock Text="JVM 参数" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <textarea v-model="jvmArgs" class="jvm" rows="3" placeholder="每行一个参数，例如 -XX:+UseG1GC"></textarea>
          <div class="row">
            <div class="mem-col">
              <WinTextBlock Text="输出编码" FontSize="12" Opacity="0.7" />
              <WinComboBox :ItemsSource="outputDecodes" :SelectedIndex="outputDecodeIndex" MinWidth="140"
                           @update:SelectedIndex="(i: number) => (outputDecodeIndex = i)" />
            </div>
            <div class="mem-col">
              <WinTextBlock Text="输入编码" FontSize="12" Opacity="0.7" />
              <WinComboBox :ItemsSource="inputEncodes" :SelectedIndex="inputEncodeIndex" MinWidth="140"
                           @update:SelectedIndex="(i: number) => (inputEncodeIndex = i)" />
            </div>
          </div>

          <WinTextBlock v-if="err" :Text="err" Foreground="#C42B1C" Margin="0,8,0,0" TextWrapping="Wrap" />
          <WinTextBlock v-if="statusText" :Text="statusText" Opacity="0.8" TextWrapping="Wrap" />
          <WinButton v-if="canWrite" class="go" :IsEnabled="!(downloading || busyCreate)" @click="downloadAndCreate">下载并创建</WinButton>
          <WinProgressBar v-if="downloading" :Value="pct" class="pbar" />
          <WinTextBlock v-if="downloading" :Text="dlStatus" FontSize="12" Opacity="0.7" />
          <WinTextBlock v-if="done" Text="完成!到「管理」页启动服务器。" Foreground="#0F7B0F" />
        </div>
      </template>

      <template v-else-if="mode === 'zip'">
        <WinTextBlock Text="填写服务器上的 zip 整合包路径(可手输或点「浏览服务器…」;本机文件请用「上传本机文件…」传到服务器),创建时自动解压到服务器目录;根目录的 .jar 将作为核心。"
                     FontSize="12" Opacity="0.8" TextWrapping="Wrap" Margin="0,0,0,10" />
        <WinTextBlock Text="整合包已包含服务端核心(CCGSL 自动识别解压后根目录的核心 jar,无需手动选择)。"
                     FontSize="12" Opacity="0.8" TextWrapping="Wrap" Margin="0,0,0,10" />
        <div class="form">
          <WinTextBlock Text="压缩包路径(服务器上的)" FontSize="14" IsSemiBold />
          <PathInput v-model:Text="zipPath" Kind="zip" Mode="file"
                     PlaceholderText="/home/user/paper-server.zip(服务器上的绝对路径)" MinWidth="420" />
          <WinTextBlock Text="服务器名称" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <WinTextBox v-model:Text="name" :PlaceholderText="namePlaceholder" :MaxLength="64" MinWidth="260" />
          <WinCheckBox v-model:IsChecked="acceptEula" Content="自动同意 Mojang EULA" />

          <WinTextBlock Text="Java" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <div class="row">
            <WinComboBox :ItemsSource="javaItems" :SelectedIndex="javaIndex" PlaceholderText="选择 Java" MinWidth="300"
                         @update:SelectedIndex="(i: number) => (javaIndex = i)" />
            <WinButton Content="重新检测" @click="loadJava" />
          </div>
          <div v-if="!javaList.length" class="row">
            <WinTextBlock Text="未检测到 Java,开服需要 Java 运行环境。" FontSize="12" Opacity="0.8" />
            <WinButton Content="前往下载 Java" Style="AccentButtonStyle" @click="goPage('java')" />
          </div>

          <WinTextBlock Text="内存" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <div class="mem-row">
            <div class="mem-col">
              <WinTextBlock Text="最小内存" FontSize="12" Opacity="0.7" />
              <WinNumberBox v-model:Value="minMem" :Minimum="memMinLimit" :SmallChange="memStepSize" SpinButtonPlacementMode="Compact" MinWidth="120" />
            </div>
            <WinTextBlock Text="~" FontSize="16" class="tilde" />
            <div class="mem-col">
              <WinTextBlock Text="最大内存" FontSize="12" Opacity="0.7" />
              <WinNumberBox v-model:Value="maxMem" :Minimum="memMinLimit" :SmallChange="memStepSize" SpinButtonPlacementMode="Compact" MinWidth="120" />
            </div>
            <div class="mem-col">
              <WinTextBlock Text="单位" FontSize="12" Opacity="0.7" />
              <WinComboBox :ItemsSource="['M', 'G']" :SelectedIndex="memUnit === 'G' ? 1 : 0" MinWidth="80"
                           @update:SelectedIndex="(i: number) => onMemUnitChange(i === 1 ? 'G' : 'M')" />
            </div>
          </div>

          <WinTextBlock v-if="err" :Text="err" Foreground="#C42B1C" Margin="0,8,0,0" TextWrapping="Wrap" />
          <WinTextBlock v-if="statusText" :Text="statusText" Opacity="0.8" TextWrapping="Wrap" />
          <WinButton v-if="canWrite" class="go" :IsEnabled="!(busyCreate)" @click="createFromZip">解压并创建</WinButton>
        </div>
      </template>

      <template v-else-if="mode === 'modpack'">
        <div class="form">
          <WinTextBlock Text="整合包文件(服务器上的)" FontSize="14" IsSemiBold />
          <div class="row">
            <PathInput v-model:Text="packPath" Kind="pack" Mode="file"
                       PlaceholderText="服务器上的 .zip / .mrpack 路径,可手输或点「浏览服务器…」" MinWidth="420" />
          </div>
          <WinTextBlock Text="服务器名称(可选)" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <WinTextBox v-model:Text="packName" PlaceholderText="留空则使用整合包名称" MinWidth="260" />
          <WinTextBlock Text="整合包转换全部在这台服务器上完成,你的文件不会上传到别处。"
                       FontSize="11" Opacity="0.6" TextWrapping="Wrap" />
          <div class="row">
            <WinButton v-if="canWrite" Style="AccentButtonStyle" :IsEnabled="!(packBusy)"
                       @click="startConvert">开始转换</WinButton>
            <WinButton v-if="canWrite" Content="取消" @click="cancelConvert" />
          </div>
          <WinTextBlock v-if="err" :Text="err" Foreground="#C42B1C" TextWrapping="Wrap" />
          <WinTextBlock v-if="packMsg" :Text="packMsg" Foreground="#0F7B0F" TextWrapping="Wrap" />
        </div>
      </template>

      <template v-else-if="mode === 'bedrock'">
        <div class="form">
          <WinTextBlock Text="基岩版版本" FontSize="14" IsSemiBold />
          <div class="row">
            <WinProgressRing v-if="bedrockLoading" />
            <div v-else class="ver-grid">
              <WinButton v-for="v in bedrockVersions" :key="v" class="ver-chip"
                         :class="{ 'ver-sel': bedrockVer === v }" @click="bedrockVer = v">{{ v }}</WinButton>
            </div>
            <WinButton Content="刷新版本" @click="refreshBedrock" />
          </div>
          <WinTextBlock v-if="bedrockLoading" Text="正在获取基岩版版本列表…" FontSize="12" Opacity="0.7" />
          <WinTextBlock Text="版本列表来自 Minecraft Wiki 官方版本库,每 24 小时自动更新一次。"
                       FontSize="12" Opacity="0.7" TextWrapping="Wrap" />

          <WinTextBlock Text="下载镜像源" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <WinComboBox :ItemsSource="bedrockSourceItems" :SelectedIndex="bedrockSourceIndex" MinWidth="280"
                       @update:SelectedIndex="onBedrockSourceChange" />
          <WinTextBlock Text="创云镜像提供国内直链,速度快;所选源下载失败时自动回退到另一源。"
                       FontSize="12" Opacity="0.7" TextWrapping="Wrap" />

          <WinTextBlock Text="服务器名称" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <WinTextBox v-model:Text="name" :PlaceholderText="namePlaceholder" :MaxLength="64" MinWidth="260" />

          <WinTextBlock Text="说明" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <WinTextBlock Text="• Mojang 官方 BDS 服务端,免 Java,手机/电脑基岩版直接联机(可经创云镜像高速下载)"
                       FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
          <WinTextBlock Text="• 默认端口 UDP 19132(IPv6 19133),请确保路由器已放行"
                       FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
          <WinTextBlock Text="• 插件/模组使用行为包与资源包(.mcpack/.mcaddon),AI 可代为安装"
                       FontSize="12" Opacity="0.7" TextWrapping="Wrap" />
          <WinTextBlock Text="• 不需要同意 EULA(下载即视为接受 Mojang 条款)"
                       FontSize="12" Opacity="0.7" TextWrapping="Wrap" />

          <WinTextBlock v-if="err" :Text="err" Foreground="#C42B1C" Margin="0,8,0,0" TextWrapping="Wrap" />
          <WinTextBlock v-if="bedrockStatus" :Text="bedrockStatus" :Foreground="bedrockDone ? '#0F7B0F' : ''" Opacity="0.85" TextWrapping="Wrap" />
          <WinButton v-if="canWrite" class="go" Style="AccentButtonStyle" :IsEnabled="!(bedrockBusy)" @click="createBedrock">下载并创建！</WinButton>
        </div>
      </template>

      <template v-else-if="mode === 'custom'">
        <WinTextBlock Text="填写服务器主机上的 .sh 启动脚本路径:CCGSL 不会复制文件,只在原位置代为管理启动/关闭,输出接入快捷终端(脚本在你自己的电脑上时,可用「上传本机文件…」传到服务器)。"
                     FontSize="12" Opacity="0.8" TextWrapping="Wrap" Margin="0,0,0,10" />
        <div class="form">
          <WinTextBlock Text="服务器名称" FontSize="14" IsSemiBold />
          <WinTextBox v-model:Text="name" :PlaceholderText="namePlaceholder" :MaxLength="64" MinWidth="260" />
          <WinTextBlock Text="启动脚本(服务器上的)" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <div class="row">
            <PathInput v-model:Text="customScript" Kind="script" Mode="file"
                       PlaceholderText="服务器上的 .sh 启动脚本路径,可手输或点「浏览服务器…」" MinWidth="360" />
          </div>
          <WinTextBlock v-if="err" :Text="err" Foreground="#C42B1C" Margin="0,8,0,0" TextWrapping="Wrap" />
          <WinTextBlock v-if="statusText" :Text="statusText" Opacity="0.8" TextWrapping="Wrap" />
          <WinButton v-if="canWrite" class="go" :IsEnabled="!(busyCreate)" @click="createCustom">创建服务器</WinButton>
        </div>
      </template>

      <template v-else-if="mode === 'import'">
        <!-- 语义必须是「服务器主机上已存在的目录」:Web 版管理的是远端服务器的文件,
             浏览器本地文件夹只有「上传复制到服务器」这条路,不能混为一谈。 -->
        <WinTextBlock Text="填写服务器主机上已存在的服务端文件夹路径(可手输/粘贴,或点「浏览服务器…」在服务器上挑选):CCGSL 自动识别服务器核心、模组/插件、Java 版本与配置文件。不会复制任何文件,直接管理原文件夹;启动方式可选 CCGSL 命令(自动管理)或文件夹内的 .sh 脚本。"
                     FontSize="12" Opacity="0.8" TextWrapping="Wrap" Margin="0,0,0,10" />
        <WinTextBlock Text="文件夹在你自己的电脑上?点「上传本机文件夹…」会把文件夹复制到服务器后再导入(不会直接管理你电脑上的原文件夹)。"
                     FontSize="11" Opacity="0.6" TextWrapping="Wrap" Margin="0,0,0,10" />
        <div class="form">
          <WinTextBlock Text="文件夹路径(服务器上的)" FontSize="14" IsSemiBold />
          <div class="row">
            <!-- 主入口:手输 / 服务器侧浏览 / 校验;上传按钮按字面意思执行「复制到服务器」 -->
            <PathInput v-model:Text="importDir" Kind="folder" Mode="dir"
                       PlaceholderText="/srv/minecraft/oldserver(服务器上的绝对路径)" MinWidth="420"
                       @Uploaded="() => scanFolder()" />
            <WinButton :IsEnabled="!(busyCreate)" Content="扫描" @click="scanFolder" />
          </div>
          <WinTextBlock v-if="detectText" :Text="detectText" FontSize="12" Opacity="0.85" TextWrapping="Wrap" />

          <WinTextBlock Text="服务器名称" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <WinTextBox v-model:Text="name" :PlaceholderText="namePlaceholder" :MaxLength="64" MinWidth="260" />

          <WinTextBlock Text="Java" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <div class="row">
            <WinComboBox :ItemsSource="javaItems" :SelectedIndex="javaIndex" PlaceholderText="选择 Java" MinWidth="300"
                         @update:SelectedIndex="(i: number) => (javaIndex = i)" />
            <WinButton Content="重新检测" @click="loadJava" />
          </div>
          <div v-if="!javaList.length" class="row">
            <WinTextBlock Text="未检测到 Java,开服需要 Java 运行环境。" FontSize="12" Opacity="0.8" />
            <WinButton Content="前往下载 Java" Style="AccentButtonStyle" @click="goPage('java')" />
          </div>

          <WinTextBlock Text="内存" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <div class="mem-row">
            <div class="mem-col">
              <WinTextBlock Text="最小内存" FontSize="12" Opacity="0.7" />
              <WinNumberBox v-model:Value="minMem" :Minimum="memMinLimit" :SmallChange="memStepSize" SpinButtonPlacementMode="Compact" MinWidth="120" />
            </div>
            <WinTextBlock Text="~" FontSize="16" class="tilde" />
            <div class="mem-col">
              <WinTextBlock Text="最大内存" FontSize="12" Opacity="0.7" />
              <WinNumberBox v-model:Value="maxMem" :Minimum="memMinLimit" :SmallChange="memStepSize" SpinButtonPlacementMode="Compact" MinWidth="120" />
            </div>
            <div class="mem-col">
              <WinTextBlock Text="单位" FontSize="12" Opacity="0.7" />
              <WinComboBox :ItemsSource="['M', 'G']" :SelectedIndex="memUnit === 'G' ? 1 : 0" MinWidth="80"
                           @update:SelectedIndex="(i: number) => onMemUnitChange(i === 1 ? 'G' : 'M')" />
            </div>
          </div>

          <WinTextBlock Text="启动方式" FontSize="14" IsSemiBold Margin="0,10,0,0" />
          <WinComboBox :ItemsSource="launchItems" :SelectedIndex="launchIndex" MinWidth="360"
                       @update:SelectedIndex="(i: number) => (launchIndex = i)" />
          <template v-if="launchIndex === 1">
            <WinTextBlock Text="启动脚本(服务器上的)" FontSize="14" IsSemiBold Margin="0,10,0,0" />
            <WinComboBox v-if="importScripts.length" :ItemsSource="importScripts" :SelectedIndex="importScriptIndex"
                         PlaceholderText="选择文件夹内的 .sh 启动脚本" MinWidth="320"
                         @update:SelectedIndex="onImportScriptChange" />
            <WinTextBox v-else v-model:Text="importScript" PlaceholderText="start.sh" MinWidth="260" />
          </template>

          <WinTextBlock v-if="err" :Text="err" Foreground="#C42B1C" Margin="0,8,0,0" TextWrapping="Wrap" />
          <WinTextBlock v-if="statusText" :Text="statusText" Opacity="0.8" TextWrapping="Wrap" />
          <WinButton v-if="canWrite" class="go" :IsEnabled="!(busyCreate)" @click="createImport">导入并创建</WinButton>
        </div>
      </template>
    </template>

    <!-- ===== 选择已下载的核心(Windows PickDownloadedButton_Click) ===== -->
    <WinContentDialog v-if="dlOpen" :IsOpen="dlOpen" Title="选择已下载的核心"
                      CloseButtonText="取消" DefaultButton="Close" @Closed="dlOpen = false">
      <div class="dlg">
        <WinProgressRing v-if="dlLoading" />
        <WinTextBlock v-else-if="!dlItems.length" Text="还没有下载过核心，请先到「下载」页下载。"
                      Opacity="0.7" TextWrapping="Wrap" />
        <div v-else class="dl-list">
          <div v-for="d in dlItems" :key="d.path" class="dl-row" :title="d.path" @click="pickDownloadedCore(d)">
            <span class="dl-letter">{{ (d.core_name || d.file).charAt(0) }}</span>
            <div class="dl-text">
              <WinTextBlock :Text="d.core_name || d.file" FontSize="14" IsSemiBold />
              <WinTextBlock FontSize="11" Opacity="0.7" TextWrapping="Wrap"
                            :Text="'游戏版本: ' + (d.mc_version || '—') + ' · 构建版本: ' + (d.build || '—')
                                   + ' · ' + fmtSize(d.size) + '\n' + d.file" />
            </div>
          </div>
        </div>
      </div>
    </WinContentDialog>

    <!-- ===== 整合包转服务端进度(Windows showConvertStatusDialog) ===== -->
    <WinContentDialog v-if="canWrite && packDialog" :IsOpen="packDialog" Title="整合包转服务端 - 转换中"
                      CloseButtonText="后台运行" DefaultButton="Close" @Closed="packDialog = false">
      <div class="dlg">
        <WinTextBlock FontSize="13" Opacity="0.85" TextWrapping="Wrap"
                      :Text="'服务器: ' + (modpackStatus.server_name || packName || '—') + ' · 状态: ' + modpackStatus.status" />
        <div class="pack-log"><pre>{{ modpackStatus.log_tail || '正在转换…' }}</pre></div>
        <div class="row">
          <WinButton Content="取消转换" @click="cancelConvert" />
        </div>
      </div>
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinButton from '../wui/WinButton.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinNumberBox from '../wui/WinNumberBox.vue'
import WinProgressRing from '../wui/WinProgressRing.vue'
import WinProgressBar from '../wui/WinProgressBar.vue'
import WinComboBox from '../wui/WinComboBox.vue'
import WinCheckBox from '../wui/WinCheckBox.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import PathInput from '../components/PathInput.vue'
import { withDeadline, errText } from '../components/netGuard'
import { apiGet, apiPost } from '../api'
import { canWrite } from '../auth'
import { takePendingCore, setSimpleFlag, clearSimpleFlag, simpleFlagSet } from '../pageKeys'
import { onNav } from '../windowEvents'
import { requestNav } from '../windowEvents'

// 子页模式(与 Windows ConfigurePage::ShowMode 的入参对齐):
type Mode = '' | 'simple' | 'advanced' | 'bedrock' | 'zip' | 'modpack' | 'custom' | 'import'

interface DlCore {
  file: string
  path: string
  size: number
  core_name: string
  mc_version: string
  build: string
  mtime: number
}

interface ModpackState {
  status: string
  server_name: string
  log_tail: string
  error?: string
}

//    localStorage['ccgsl-simple-mode'] = '1' + CustomEvent('ccgsl-nav', { detail: 'download' })
//    该 key 的语义是「从新手模式进来」,**由下载页设置与清除**(DownloadPage.exitSimpleMode /
//    finishSimpleDownload 都会 removeItem)。新建页只读取它来显示提示,绝不重设。
//    localStorage['ccgsl-pending-core'] = JSON + CustomEvent('ccgsl-nav', { detail: 'configure' })
//    (DownloadPage.pickDownloaded / finishSimpleDownload 写入,本页 onMounted 读回并消费)
// 组件内记住「当前处于简易模式」,不依赖上面那个由下载页管理的 key。
const simpleActive = ref(false)
const reuseServer = ref('')

const ILLEGAL_NAME_MSG = '服务器名称不能包含 \\ / : * ? " < > | 字符'
const DUP_NAME_MSG = '已存在同名服务器,请更换名称'
const ZIP_RESOLVING_MSG = '正在识别核心压缩包,请稍候再试…'
const ZIP_MODPACK_MSG = '该压缩包未识别为 Forge、NeoForge 或 Quilt 预装包，请通过「导入服务器」选择导入方式。'

const guideLevel = ref(1)
const mode = ref<Mode>('')
const simplePending = ref(false)

// 一级/二级/三级副标题逐字对齐 Windows ShowGuideLevel。
const subtitle = computed(() => (guideLevel.value === 1
  ? '选择要创建的服务器类型'
  : guideLevel.value === 2 ? '选择我的世界服务器的创建方式' : '选择整合包开服方式'))

const modeTitle = computed(() => ({
  simple: '简易模式',
  advanced: '进阶模式',
  bedrock: '基岩版开服',
  zip: '导入服务器',
  modpack: '客户端整合包智能开服',
  custom: '自定义命令(.sh)',
  import: '导入服务端文件夹',
} as Record<string, string>)[mode.value] ?? '')

const namePlaceholder = computed(() => {
  switch (mode.value) {
    case 'bedrock': return '例如: 基岩生存服'
    case 'custom': return '服务器名称(例如: 我的联机房)'
    case 'zip': return '例如: oldserver'
    case 'import': return '例如: oldserver'
    default: return '例如: 我的生存服'
  }
})

const corePlaceholder = '服务器上的核心文件路径 (jar / zip 整合包),可手输或点「浏览服务器…」'

const guideCards = computed(() => {
  if (guideLevel.value === 1) {
    return [
      { icon: '\uE7FC', title: '新建我的世界服务器', desc: '新手模式、老手模式或整合包开服,多种方式任你选择', go: () => { guideLevel.value = 2 } },
      { icon: '\uE896', title: '新建 Steam 游戏服务器', desc: '幻兽帕鲁、泰拉瑞亚等 Steam 游戏服务器,一键下载部署', go: () => goPage('steam') },
      { icon: '\uE756', title: '自定义命令服务器', desc: '用自己的 .sh 启动脚本开服,CCGSL 提供启动/停止与快捷终端', go: () => enter('custom') },
      { icon: '\uE8B7', title: '导入服务端文件夹', desc: '导入设备上已存在的服务端文件夹,自动识别核心/模组/插件/Java,可用 .sh 脚本启动', go: () => enter('import') },
    ]
  }
  if (guideLevel.value === 2) {
    return [
      { icon: '\uE7C3', title: '新手模式', desc: '跳到核心下载页挑核心,下载后自动回到简易模式,核心与 Java 自动填好', go: () => noviceMode() },
      // 与 Windows ExpertGuide_Click 一致:进入本页的进阶子页。
      { icon: '\uE713', title: '老手模式', desc: '进阶配置:核心路径、JVM 参数、编码、内存单位随心调', go: () => enter('advanced') },
      { icon: '\uE8B7', title: '整合包开服', desc: '服务端压缩包导入,或客户端整合包智能转服务端', go: () => { guideLevel.value = 3 } },
      { icon: '\uE7FC', title: '基岩版开服', desc: 'Mojang 官方 BDS 服务端一键下载开服,手机/电脑基岩版可联机,无需 Java', go: () => enter('bedrock') },
    ]
  }
  return [
    { icon: '\uE8B7', title: '服务端压缩包开服', desc: '导入现成的服务端压缩包,解压后直接开服', go: () => enter('zip') },
    { icon: '\uE895', title: '客户端整合包智能开服', desc: '客户端整合包自动过滤模组,智能转为可直接开服的服务端', go: () => enter('modpack') },
  ]
})

function goPage(tag: string) {
  requestNav(tag)
}

// Windows NoviceGuide_Click:setPendingSimple() + requestNav("download")。
function goDownloadPage() {
  setSimpleFlag()
  simplePending.value = true
  goPage('download')
}

function noviceMode() {
  goDownloadPage()
}

function clearSimplePending() {
  clearSimpleFlag()
  simplePending.value = false
}

function enter(m: Mode, reusedServer = '') {
  mode.value = m
  err.value = ''
  statusText.value = ''
  detectText.value = ''
  done.value = false
  simpleActive.value = m === 'simple'
  reuseServer.value = m === 'simple' ? reusedServer : ''
  if (m === 'bedrock') {
    bedrockDone.value = false
    bedrockStatus.value = ''
    void enterBedrock()
  }
}

// 子页「← 返回」:回到引导页(Windows BackToGuide 回到进入时的层级)。
function backToGuide() {
  mode.value = ''
  simpleActive.value = false
  reuseServer.value = ''
  if (simplePending.value) clearSimplePending()
  err.value = ''
  statusText.value = ''
  detectText.value = ''
  done.value = false
}

const name = ref('')
const minMem = ref(1024)
const maxMem = ref(2048)
const err = ref('')
const statusText = ref('')
const downloading = ref(false)
const pct = ref(0)
const dlStatus = ref('')
const done = ref(false)

const corePath = ref('')
const coreName = ref('')
const coreStatus = ref('')
const acceptEula = ref(true)
const dlOpen = ref(false)
const dlLoading = ref(false)
const dlItems = ref<DlCore[]>([])
const zipState = ref<'none' | 'checking' | 'forge' | 'quilt' | 'modpack'>('none')
let zipToken = 0

type JavaDet = { path: string; version: string; major: number }
const javaList = ref<JavaDet[]>([])
const javaIndex = ref(0)
const memUnit = ref<'M' | 'G'>('M')
const jvmArgs = ref('')
const outputDecodeIndex = ref(0)
const inputEncodeIndex = ref(0)
const outputDecodes = ['utf-8', 'GB18030', 'ansi', 'utf-16le', 'utf-16be']
const inputEncodes = ['follow', 'utf-8', 'GB18030', 'ansi', 'utf-16le', 'utf-16be']

const javaItems = computed(() =>
  javaList.value.map((j) => ({ Content: `Java ${j.major} · ${j.path}` })),
)
const javaPath = computed(() => javaList.value[javaIndex.value]?.path ?? '')
// 简易模式单位固定为 M(Windows ShowMode("simple") 固定「M」标签)。
const effectiveUnit = computed(() => (mode.value === 'simple' ? 'M' : memUnit.value))
const memFactor = computed(() => (effectiveUnit.value === 'G' ? 1024 : 1))

// 内存输入框的下限/步进必须跟着单位走。
//
// 无论单位都写死 :Minimum="64" 会出问题:切到 G 之后下限仍是 64,WinNumberBox 提交时
// 会把值 clamp 到 [Minimum, Maximum],"选 G 后输入 8"会被夹回 64(存下去就是 64G);
// 桌面版 ConfigurePage.xaml 是同一个写法。这里用 effectiveUnit 而不是 memUnit:
const memMinLimit = computed(() => (effectiveUnit.value === 'G' ? 1 : 64))
const memStepSize = computed(() => (effectiveUnit.value === 'G' ? 1 : 64))

function onMemUnitChange(next: 'M' | 'G') {
  if (next === memUnit.value) return
  if (next === 'G') {
    minMem.value = Math.max(1, Math.round((minMem.value / 1024) * 10) / 10)
    maxMem.value = Math.max(1, Math.round((maxMem.value / 1024) * 10) / 10)
  } else {
    minMem.value = Math.round(minMem.value * 1024)
    maxMem.value = Math.round(maxMem.value * 1024)
  }
  memUnit.value = next
}

// Java 自动填好:取 /api/java 的第一项(Windows ApplyJavaResults 也默认选第一项)。
async function loadJava() {
  try {
    const r = await apiGet<{ available: JavaDet[] }>('/api/java')
    javaList.value = r.available ?? []
    if (javaIndex.value >= javaList.value.length) javaIndex.value = 0
  } catch {
    javaList.value = []
  }
}

// ---- 名称校验(与 Windows CreateBedrock/CreateCustomButton 的前置校验一致)----
async function validateServerName(nm: string): Promise<string> {
  if (!nm) return '请填写服务器名称'
  if (/[\\/:*?"<>|]/.test(nm)) return ILLEGAL_NAME_MSG
  try {
    const r = await apiGet<{ servers: { name: string }[] }>('/api/servers')
    if ((r.servers ?? []).some((s) => s.name === nm)) return DUP_NAME_MSG
  } catch { /* 列表读取失败时不阻塞创建,由后端兜底判重 */ }
  return ''
}

// ---- 服务器核心路径:zip 识别 / 已下载核心导入 / 下载页待处理核心预填 ----
function fileBase(p: string): string {
  const clean = p.replace(/[\\/]+$/, '')
  const parts = clean.split(/[\\/]/)
  return parts[parts.length - 1] || ''
}

// 创云镜像的 Forge/NeoForge 预装包命名(forge-<mc>-<ver>-server.zip / neoforge-…-server.zip)。
function looksLikeForgePack(p: string): boolean {
  const base = fileBase(p).toLowerCase()
  if (!base.endsWith('.zip')) return false
  return /(^|[-_.])(neo)?forge[-_.]/.test(base) || base === 'server.zip' || base === 'server-pack.zip'
}

async function resolveCorePath(raw: string) {
  const path = raw.trim()
  coreName.value = path ? fileBase(path) : ''
  if (!path) { zipState.value = 'none'; coreStatus.value = ''; return }
  const low = path.toLowerCase()
  if (!low.endsWith('.zip')) {
    zipState.value = 'none'
    coreStatus.value = low.endsWith('.jar') ? '' : '请选择服务器核心(.jar)或整合包压缩包(.zip)'
    return
  }
  zipState.value = 'checking'
  coreStatus.value = ZIP_RESOLVING_MSG
  const token = ++zipToken
  await new Promise((r) => setTimeout(r, 600))
  if (token !== zipToken) return
  if (looksLikeForgePack(path)) {
    zipState.value = 'forge'
    coreStatus.value = '已识别为 Forge 预装服务端包,创建时将自动解压安装。'
  } else if (/^quilt-[a-z0-9._+~-]+\.zip$/.test(fileBase(path).toLowerCase())) {
    zipState.value = 'quilt'
    coreStatus.value = '已识别为 Quilt 预装服务端包，创建时将校验镜像文件并安装。'
  } else {
    zipState.value = 'modpack'
    coreStatus.value = ZIP_MODPACK_MSG
  }
}

watch(corePath, (v) => { reuseServer.value = ''; void resolveCorePath(v) })

async function openDownloadedDialog() {
  dlOpen.value = true
  dlLoading.value = true
  try {
    const r = await withDeadline(apiGet<{ items: DlCore[] }>('/api/cores/downloaded'), '已下载核心列表')
    dlItems.value = r.items ?? []
  } catch (e) {
    dlItems.value = []
    err.value = errText(e)
  } finally {
    dlLoading.value = false
  }
}

function pickDownloadedCore(d: DlCore) {
  corePath.value = d.path
  coreName.value = d.core_name || d.file
  dlOpen.value = false
}

const CORE_TYPES = ['neoforge', 'forge', 'fabric', 'quilt', 'aspaper', 'paper', 'purpur', 'spigot',
  'folia', 'velocity', 'waterfall', 'bungeecord', 'mohist', 'arclight', 'leaves', 'pufferfish', 'vanilla']

function guessCoreType(file: string, fallback = ''): string {
  const low = fileBase(file).toLowerCase()
  if (/(^|[^a-z0-9])leaf($|[^a-z0-9])/.test(low)) return 'leaf'
  return CORE_TYPES.find((t) => low.includes(t)) ?? fallback
}

function guessMcVersion(file: string): string {
  const m = /\d+\.\d+(\.\d+)?/.exec(fileBase(file))
  return m ? m[0] : ''
}

async function downloadAndCreate() {
  const nm = name.value.trim()
  // 核心已归属某台服务器(下载页建过记录)→ 绝不重复创建第二台,并给界面提示,
  // 不要静默 return 让「下载并创建」按钮看起来没反应。
  if (reuseServer.value) {
    reuseServer.value = ''
    statusText.value = ''
    err.value = ''
    const stillMine = await matchPendingServer()
    if (stillMine) {
      reuseServer.value = stillMine
      err.value = `核心已由下载页创建服务器「${stillMine}」,请到「管理」页启动;如需另建一台,请先换一个核心或改到「进阶模式」。`
      return
    }
  }
  const nerr = await validateServerName(nm)
  if (nerr) { err.value = nerr; return }
  if (!minMem.value || !maxMem.value) { err.value = '请填写内存'; return }
  if (minMem.value > maxMem.value) { err.value = '最小内存不能大于最大内存'; return }
  err.value = ''
  done.value = false
  statusText.value = ''
  if (corePath.value.trim()) {
    if (!javaPath.value) { err.value = '未检测到 Java,开服需要 Java 运行环境。'; return }
    await createFromCorePath(nm)
    return
  }
  if (mode.value === 'simple') {
    err.value = '尚未选择服务器核心:请先到「核心下载页」选择并下载核心(下载页点「用这个核心新建服务器」会自动带回本页)。'
    return
  }
  err.value = '请先填写服务器核心文件路径(可点「从下载的核心中导入」选择已下载的核心)。'
}

async function createFromCorePath(nm: string) {
  const path = corePath.value.trim()
  const low = path.toLowerCase()
  if (low.endsWith('.zip')) {
    if (zipState.value === 'checking') { err.value = ZIP_RESOLVING_MSG; return }
    if (zipState.value !== 'forge' && zipState.value !== 'quilt') { err.value = ZIP_MODPACK_MSG; return }
  }
  busyCreate.value = true
  statusText.value = '正在创建服务器…'
  const factor = memFactor.value
  try {
    if (low.endsWith('.zip')) {
      const r = await apiPost<{ type: string; core_file: string }>('/api/servers/import-zip', {
        name: nm, path, java_path: javaPath.value,
        min_memory: Math.round(minMem.value * factor),
        max_memory: Math.round(maxMem.value * factor),
        accept_eula: acceptEula.value,
      })
      statusText.value = `解压完成(${r.type} / ${r.core_file})!到「管理」页即可启动。`
      done.value = true
      // 核心已消费:清掉简易模式标记(Windows consumePendingSimple)。
      clearSimplePending()
      return
    }
    try {
      await apiPost('/api/servers', {
        name: nm, server_type: guessCoreType(path, 'paper'), core_file_name: fileBase(path),
        mc_version: guessMcVersion(path),
        java_path: javaPath.value,
        min_memory: Math.round(minMem.value * factor),
        max_memory: Math.round(maxMem.value * factor),
        memory_unit: effectiveUnit.value,
        output_decoding: outputDecodes[outputDecodeIndex.value],
        input_encoding: mode.value === 'advanced' ? inputEncodes[inputEncodeIndex.value] : 'follow',
        args: mode.value === 'advanced' ? jvmArgs.value.split('\n').map((s) => s.trim()).filter(Boolean) : [],
        accept_eula: acceptEula.value,
      })
    } catch (e) {
      err.value = createOutcomeMessage('record', nm, errText(e))
      return
    }
    try {
      const r = await apiPost<{ core_file: string }>(`/api/servers/${encodeURIComponent(nm)}/core`, { path })
      statusText.value = `创建成功(核心 ${r.core_file})!到「管理」页即可启动。`
    } catch (e) {
      // 记录与目录都已落盘(页面上明说的合法中间态):给带恢复路径的告警,不回滚。
      statusText.value = createOutcomeMessage('core', nm, errText(e))
      done.value = true
      return
    }
    done.value = true
    // 核心已消费:清掉简易模式标记(Windows consumePendingSimple)。
    clearSimplePending()
  } catch (e) {
    err.value = '创建失败: ' + errText(e)
  } finally {
    busyCreate.value = false
  }
}

function createOutcomeMessage(phase: 'record' | 'core', nm: string, detail: string) {
  if (phase === 'record') return '创建失败: ' + detail
  return `已创建服务器「${nm}」,但安装核心失败:${detail}。可到「管理」页删除它,或在「服务器设置」里重新指定核心。`
}

const zipPath = ref('')

async function createFromZip() {
  err.value = ''
  statusText.value = ''
  const nm = name.value.trim()
  const nerr = await validateServerName(nm)
  if (nerr) { err.value = nerr; return }
  if (!zipPath.value.trim()) { err.value = '请输入服务端压缩包路径'; return }
  busyCreate.value = true
  const factor = memFactor.value
  try {
    const r = await apiPost<{ type: string; core_file: string }>('/api/servers/import-zip', {
      name: nm,
      path: zipPath.value.trim(),
      java_path: javaPath.value,
      min_memory: Math.round(minMem.value * factor),
      max_memory: Math.round(maxMem.value * factor),
      accept_eula: acceptEula.value,
    })
    statusText.value = `解压完成(${r.type} / ${r.core_file})!到「管理」页即可启动。`
  } catch (e) {
    err.value = '导入失败: ' + errText(e)
  } finally {
    busyCreate.value = false
  }
}

const bedrockVersions = ref<string[]>([])
const bedrockVer = ref('')
const bedrockSource = ref('coreyun')
const bedrockSourceItems = ['创云镜像 (默认, 国内高速)', 'Minecraft 官方']
const bedrockSourceIndex = computed(() => (bedrockSource.value === 'official' ? 1 : 0))
const bedrockStatus = ref('')
const bedrockLoading = ref(false)
const bedrockBusy = ref(false)
const bedrockDone = ref(false)

function onBedrockSourceChange(i: number) {
  bedrockSource.value = i === 1 ? 'official' : 'coreyun'
}

async function enterBedrock() {
  bedrockLoading.value = true
  bedrockStatus.value = '正在获取基岩版版本列表…'
  try {
    const r = await withDeadline(apiGet<{ versions: string[]; latest: string; source?: string }>('/api/bedrock/versions'), '基岩版版本列表')
    bedrockVersions.value = r.versions ?? []
    bedrockVer.value = bedrockVersions.value.includes(r.latest) ? r.latest : (bedrockVersions.value[0] ?? '')
    bedrockStatus.value = `版本列表已更新(${r.source ?? '—'},共 ${bedrockVersions.value.length} 个版本)`
  } catch (e) {
    err.value = errText(e)
    bedrockStatus.value = ''
  } finally {
    bedrockLoading.value = false
  }
}

function refreshBedrock() {
  bedrockStatus.value = '正在获取基岩版版本列表…'
  void enterBedrock()
}

async function createBedrock() {
  if (!bedrockVer.value) { err.value = '请选择 BDS 版本'; return }
  const nm = name.value.trim()
  const nerr = await validateServerName(nm)
  if (nerr) { err.value = nerr; return }
  err.value = ''
  bedrockBusy.value = true
  bedrockDone.value = false
  bedrockStatus.value = ''
  try {
    await apiPost('/api/servers', {
      name: nm,
      server_type: 'bedrock',
      bedrock_version: bedrockVer.value,
      bedrock_download_source: bedrockSource.value,
    })
    bedrockDone.value = true
    bedrockStatus.value = `创建成功!基岩版服务器 ${nm} 已就绪。`
  } catch (e) {
    err.value = '创建失败: ' + errText(e)
  } finally {
    bedrockBusy.value = false
  }
}

const packPath = ref('')
const packName = ref('')
const packBusy = ref(false)
const packDialog = ref(false)
const packMsg = ref('')
const modpackStatus = ref<ModpackState>({ status: 'idle', server_name: '', log_tail: '' })
let packTimer: number | undefined

function stopPackPoll() {
  if (packTimer !== undefined) { window.clearInterval(packTimer); packTimer = undefined }
}

function packDisplayName(): string {
  return packName.value.trim() || fileBase(packPath.value.trim()).replace(/\.(zip|mrpack)$/i, '') || 'modpack1'
}

function startPackPoll() {
  stopPackPoll()
  packTimer = window.setInterval(async () => {
    try {
      const r = await apiGet<{ convert: ModpackState }>('/api/modpack/status')
      modpackStatus.value = r.convert
      if (r.convert.status === 'done') {
        stopPackPoll()
        packDialog.value = false
        packBusy.value = false
        packMsg.value = `转换完成!服务器「${r.convert.server_name || packDisplayName()}」已加入管理列表。`
      } else if (r.convert.status === 'failed') {
        stopPackPoll()
        packDialog.value = false
        packBusy.value = false
        err.value = '转换失败: ' + (r.convert.error || '未知错误')
      }
    } catch {  }
  }, 2000)
}

async function startConvert() {
  err.value = ''
  packMsg.value = ''
  const p = packPath.value.trim()
  if (!p) { err.value = '请选择或输入 .zip / .mrpack 文件路径'; return }
  const low = p.toLowerCase()
  if (!low.endsWith('.zip') && !low.endsWith('.mrpack')) { err.value = '请选择 .zip / .mrpack 整合包文件'; return }
  packBusy.value = true
  try {
    await apiPost('/api/modpack/import', { path: p, name: packName.value.trim() })
    packDialog.value = true
    startPackPoll()
  } catch (e) {
    err.value = '转换启动失败: ' + errText(e)
    packBusy.value = false
  }
}

async function cancelConvert() {
  try {
    await apiPost('/api/modpack/cancel')
  } catch { /* 取消失败忽略 */ }
  stopPackPoll()
  packDialog.value = false
  packBusy.value = false
}

// ---- 自定义命令服务器 / 导入服务端文件夹 ----
const busyCreate = ref(false)
const customScript = ref('')
const importDir = ref('')
const importScript = ref('')
const importScripts = ref<string[]>([])
const importScriptIndex = ref(0)
const detectText = ref('')
const launchItems = [
  'CCGSL 命令(推荐,自动管理)',
  '文件夹内的 .sh 启动脚本',
]
const launchIndex = ref(0)

function onImportScriptChange(i: number) {
  importScriptIndex.value = i
  importScript.value = importScripts.value[i] ?? ''
}

// 自定义命令服务器的创建体:core_file_name 用**完整脚本路径** —— 后端 corePath() 对
// 绝对路径直接用(与「导入服务端文件夹 → 文件夹内脚本」同一条路),只给 fileBase() 会
// 让启动时的 preflight 去服务器目录里找同名文件并 400「未找到启动脚本」。
// 记录里没有 launch_script 字段(创建路由直接解码进 server.Record),不再发送。
function customServerBody(nm: string, script: string, jp: string, min: number, max: number, unit: string) {
  return {
    name: nm,
    server_type: 'external',
    core_file_name: script,
    external_dir: '',
    java_path: jp,
    min_memory: min,
    max_memory: max,
    memory_unit: unit,
  }
}

async function createCustom() {
  err.value = ''
  statusText.value = ''
  const nm = name.value.trim()
  const nerr = await validateServerName(nm)
  if (nerr) { err.value = nerr; return }
  if (!customScript.value.trim()) { err.value = '请选择有效的 .sh 启动脚本'; return }
  busyCreate.value = true
  try {
    await apiPost('/api/servers', customServerBody(
      nm,
      customScript.value.trim(),
      javaPath.value,
      // 后端一律按 MB 使用内存(启动命令固定 -Xms/-Xmx nM),所以这里必须和其它创建路径
      // 一样乘 memFactor,否则单位是 G 时会把 8 当成 8MB。
      Math.round(minMem.value * memFactor.value),
      Math.round(maxMem.value * memFactor.value),
      effectiveUnit.value,
    ))
    statusText.value = `创建成功!到「管理」页即可启动 ${nm}。`
  } catch (e) {
    err.value = '创建失败: ' + errText(e)
  } finally {
    busyCreate.value = false
  }
}

// ---- 导入服务端文件夹:识别摘要(逐字对齐 Windows ConfigurePageImportFolder.cpp
//      ApplyImportFolderDetect 的措辞:已识别:核心 X · 类型 Y · MC Z / 模组 n 个(mods/) ·
//      插件 n 个(plugins/) · 含 server.properties / Java: 已自动匹配 <path> / 发现启动脚本: a, b)----
interface FolderDetect {
  exists?: boolean
  dir?: string
  core_file?: string
  core_type?: string
  mc_version?: string
  mods?: number
  plugins?: number
  has_properties?: boolean
  bedrock?: boolean
  forge?: boolean
  folder_name?: string
  script?: string
  scripts?: string[]
}

// 失败出口(Windows ApplyImportFolderDetect 的 fail lambda):
// 必须复位识别结果,禁止用失败结果创建服务器。
function scanFailed(why: string) {
  detectText.value = '识别失败: ' + why
  err.value = '识别失败: ' + why + '(请重新填写服务器上的文件夹路径再试)'
  importScripts.value = []
  importScriptIndex.value = -1
  importScript.value = ''
}

async function scanFolder() {
  err.value = ''
  statusText.value = ''
  detectText.value = ''
  const dir = importDir.value.trim()
  if (!dir) { err.value = '请输入文件夹路径'; return }
  busyCreate.value = true
  try {
    const d = await apiGet<FolderDetect>(`/api/servers/detect-folder?dir=${encodeURIComponent(dir)}`)
    if (!d.exists) { scanFailed('文件夹不存在: ' + dir); return }
    const core = String(d.core_file ?? '')
    // 后端已返回 core_type / mc_version(与 Windows detectServerFolder 同源),
    // 缺失时按文件名兜底(Windows 同样在无类型时省略该段)。
    const ctype = String(d.core_type ?? '') || (core ? guessCoreType(core) : '')
    const cver = String(d.mc_version ?? '') || (core ? guessMcVersion(core) : '')
    const mods = Number(d.mods ?? 0)
    const plugins = Number(d.plugins ?? 0)
    // 启动脚本候选:Windows 是 .bat 数组,这里对应后端 scripts([]string,.sh/.bat/.cmd)。
    const scripts = d.scripts ?? (d.script ? [String(d.script)] : [])

    let summary = '已识别: 核心 ' + (core || '未识别')
    if (ctype) summary += ' · 类型 ' + ctype
    if (cver) summary += ' · MC ' + cver
    let counts = ''
    if (mods > 0) counts += `模组 ${mods} 个(mods/)`
    if (plugins > 0) counts += (counts ? ' · ' : '') + `插件 ${plugins} 个(plugins/)`
    if (counts) summary += '\n' + counts
    if (d.has_properties) summary += ' · 含 server.properties'
    const jp = javaPath.value
    summary += jp ? `\nJava: 已自动匹配 ${jp}` : '\nJava: 未检测到匹配版本,请先到「Java 下载」页安装'
    if (d.bedrock) summary += '\n检测到基岩版 BDS'
    if (scripts.length) summary += '\n发现启动脚本: ' + scripts.join(', ')
    detectText.value = summary

    // 名称默认取文件夹名(Windows 用 folder_name)。
    if (!name.value.trim()) name.value = String(d.folder_name ?? '') || fileBase(dir) || 'imported'
    importScripts.value = scripts
    importScriptIndex.value = scripts.length ? 0 : -1
    importScript.value = scripts[0] ?? ''
    if (!core && !scripts.length) {
      err.value = '尚未识别到服务端核心:请重新填写服务器上的文件夹路径并扫描,待识别完成后再创建'
    }
  } catch (e) {
    scanFailed(errText(e))
  } finally {
    busyCreate.value = false
  }
}

async function createImport() {
  err.value = ''
  statusText.value = ''
  const nm = name.value.trim()
  const nerr = await validateServerName(nm)
  if (nerr) { err.value = nerr; return }
  if (!importDir.value.trim()) { err.value = '请输入文件夹路径'; return }
  // Windows CreateImportFolderButton_Click:必须先识别完成才能创建。
  if (!detectText.value) { err.value = '请先扫描文件夹并等待识别完成'; return }
  if (launchIndex.value === 1 && !importScript.value.trim()) {
    err.value = '请选择文件夹内的 .sh 启动脚本'
    return
  }
  busyCreate.value = true
  const factor = memFactor.value
  try {
    const r = await apiPost<{ type: string; core_file: string }>('/api/servers/import', {
      name: nm,
      dir: importDir.value.trim(),
      launch: launchIndex.value === 1 ? 'script' : 'command',
      script: importScript.value.trim(),
      java_path: javaPath.value,
      min_memory: Math.round(minMem.value * factor),
      max_memory: Math.round(maxMem.value * factor),
    })
    statusText.value = `导入成功(${r.type} / ${r.core_file})!到「管理」页即可启动。`
  } catch (e) {
    err.value = '导入失败: ' + errText(e)
  } finally {
    busyCreate.value = false
  }
}

function fmtSize(n: number) {
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MB'
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(0) + ' KB'
  return String(n) + ' B'
}

// 消费下载页带回来的待处理核心(Windows AppBus.takePendingCore + Construct 里的
// ApplyPickedCore):键的读取/删除在 pageKeys.takePendingCore(唯一来源),这里负责
// 把它套用到表单上。下载页 pickDownloaded 写入后 requestNav('configure') 跳回本页。
function applyPendingCore(): boolean {
  const p = takePendingCore()
  if (!p || !p.path) return false
  corePath.value = p.path
  coreName.value = p.core_name || p.file || fileBase(p.path)
  coreStatus.value = '核心已从下载页带入: ' + coreName.value
  return true
}

// ---- 待处理核心是否已归属某台已存在的服务器 ----
// 简易模式下下载时,后端已经按 server 字段建好记录,jar 落在 Servers/<name>/<file>
// (不是 Downloads/),所以「已下载的核心」列表里看不到它;此时必须复用那台服务器,
// 否则再点「下载并创建」会重复建出第二台。
function serverNameFromPath(p: string): string {
  const m = /[/\\]Servers[/\\]([^/\\]+)[/\\][^/\\]*$/.exec(p.trim())
  return m ? m[1] : ''
}

async function matchPendingServer(): Promise<string> {
  const p = corePath.value.trim()
  if (!p) return ''
  const base = fileBase(p)
  let servers: { name: string; dir?: string; core_file_name?: string }[] = []
  try {
    const r = await apiGet<{ servers: { name: string; core_file_name?: string }[] }>('/api/servers')
    servers = r.servers ?? []
  } catch {
    return ''
  }
  const guess = serverNameFromPath(p)
  if (guess && servers.some((s) => s.name === guess)) return guess
  const root = p.replace(/[/\\][^/\\]*$/, '')
  for (const s of servers) {
    if (s.core_file_name && s.core_file_name !== base) continue
    try {
      const d = (await apiGet<{ dir?: string }>(`/api/servers/${encodeURIComponent(s.name)}/dir`)).dir ?? ''
      const dr = d.replace(/[/\\]+$/, '')
      if (!dr) continue
      if (p === dr || p.startsWith(dr + '/') || p.startsWith(dr + '\\')) return s.name
    } catch {  }
  }
  return ''
}

function goManager() {
  goPage('manager')
}

function simpleEntryFor(hasCore: boolean, flagSet: boolean): 'simple' | 'hint' | 'none' {
  if (hasCore) return 'simple'
  if (flagSet) return 'hint'
  return 'none'
}

async function consumePending() {
  const hasCore = applyPendingCore()
  const entry = simpleEntryFor(hasCore, simpleFlagSet())
  if (entry === 'none') return
  if (entry === 'hint') {
    // 只有标记、没有待处理核心:留在引导页显示「简易模式进行中」提示条,不强行进子页。
    simplePending.value = true
    return
  }
  // Windows Construct:ApplyPickedCore(...) 后非基岩版一律 ShowMode("simple")。
  // 注意:这里**不重设** ccgsl-simple-mode(该 key 由下载页设置与清除,是一次性的);
  clearSimplePending()
  simplePending.value = true
  enter('simple')
  reuseServer.value = await matchPendingServer()
  if (reuseServer.value) {
    coreStatus.value = `核心已由下载页创建服务器「${reuseServer.value}」: ${coreName.value}`
  }
}

// 导航到本页 = Windows ConfigurePage::Construct 重新执行:
// 必须回到一级引导(否则从下载页返回时会停在「简易模式」子页),
// 再消费下载页带回来的待处理核心(→ 非基岩版 ShowMode("simple"))。
// 外壳用 <component :is> 复用同一组件实例,onMounted 不会再次触发,因此监听 ccgsl-nav。
function onConfigureNav(tag: string) {
  if (tag !== 'configure') return
  guideLevel.value = 1
  mode.value = ''
  simpleActive.value = false
  reuseServer.value = ''
  err.value = ''
  statusText.value = ''
  detectText.value = ''
  done.value = false
  void loadJava()
  void consumePending()
}

// 监听器必须在任何 await 之前同步注册:Java 检测较慢,若注册前就发生了
// 「下载页 → 新建页」的导航,这次跳转会被漏掉(停留在上一次的子页)。
let offConfigureNav: (() => void) | undefined

onMounted(() => {
  offConfigureNav = onNav(onConfigureNav)
  void loadJava().then(consumePending)
})

onBeforeUnmount(() => {
  offConfigureNav?.()
  stopPackPoll()
})
</script>

<style scoped>
/* 只读账号说明:本页只有「创建服务器」这一类写动作,普通用户看得到选项但点不动,
   必须有一行说明原因。配色与设置页同一套警示令牌,深色主题下自动跟随。 */
.readonly-notice {
  padding: 10px 12px; margin-bottom: 12px; border-radius: 6px;
  border: 1px solid var(--SystemFillColorCautionBrush, #9D5D00);
  background: var(--SystemFillColorCautionBackgroundBrush, rgba(255, 185, 0, 0.14));
}
/* 引导卡片:与 Windows VariableSizedWrapGrid(ItemWidth 266 / ItemHeight 276)一致 */
.guide-wrap { display: flex; justify-content: center; }
.guide-grid { display: flex; flex-wrap: wrap; gap: 16px; max-width: 1064px; }
.guide-grid.narrow { max-width: 532px; }
.guide-card {
  width: 250px; height: 260px; box-sizing: border-box; cursor: pointer;
  border-radius: 12px; border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--fill-color-card-background-default, #fcfcfc);
  display: flex; flex-direction: column; justify-content: center; gap: 10px;
}
.guide-card.lvl1, .guide-card.lvl3 { padding: 24px; }
.guide-card.lvl2 { padding: 20px; gap: 8px; }
.guide-card:hover { transform: translateY(-2px); }
.guide-icon {
  line-height: 1; color: var(--fill-color-accent-default, #005fb8);
  font-family: 'Segoe Fluent Icons', 'Segoe MDL2 Assets', sans-serif;
}
.guide-icon.icon1, .guide-icon.icon3 { font-size: 36px; }
.guide-icon.icon2 { font-size: 30px; }
.guide-back { margin-bottom: 10px; }
.subhead { display: flex; align-items: center; gap: 12px; margin-bottom: 12px; }

/* 简易模式提示条:核心来自核心下载页时的显式提示 / 未选核心时的引导 */
.simple-hint {
  display: flex; flex-direction: column; gap: 6px; margin-bottom: 14px; padding: 12px 14px; max-width: 720px;
  border-radius: 8px; border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--fill-color-card-background-default, #fcfcfc);
}
.simple-hint.is-ok { border-color: var(--fill-color-accent-default, #005fb8); }
.simple-hint .row { margin-top: 6px; }

.toolbar { display: flex; align-items: center; gap: 12px; margin-bottom: 12px; }
.pack-log {
  max-height: 260px; overflow: auto; background: #1f1f1f; color: #d6d6d6;
  border-radius: 8px; padding: 10px 12px; font-family: Consolas, monospace; font-size: 11px;
}
.pack-log pre { margin: 0; white-space: pre-wrap; word-break: break-all; }
/* 强调底上的文字:深色主题的强调色是浅色(#4CC2FF),白字会糊在上面,改用 --accent-text
   (浅色 #FFFFFF 不变、深色 #000000)。 */
.ver-sel { background: var(--fill-color-accent-default, #005fb8); color: var(--accent-text, #fff); }
.ver-grid { display: flex; flex-wrap: wrap; gap: 8px; }
.ver-chip { min-width: 90px; }
.form { display: flex; flex-direction: column; gap: 6px; }
.section { display: flex; flex-direction: column; gap: 6px; margin-bottom: 14px; }
.section-gap { margin-top: 16px; }
.row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.mem-row { display: flex; gap: 12px; align-items: flex-end; }
.mem-col { display: flex; flex-direction: column; gap: 4px; }
.tilde { align-self: flex-end; margin-bottom: 6px; }
.unit-fixed { font-size: 14px; padding: 5px 10px; }
/* JVM 参数输入框:底色/描边原来写的是桌面端令牌名(--fill-color-control-default /
   --stroke-color-control-default),本移植版没有定义,于是恒定取兜底值 —— 深色主题下
   就是一个纯白输入框。改用组件库真实的输入态令牌:浅色下 --ctrl-fill-input-active = #FFFFFF、
   --ctrl-border-accent = 黑 16%(描边由 #d0d0d0 变为约 #d6d6d6,差 6/255),深色下自动转深。 */
.jvm { width: 100%; min-height: 64px; resize: vertical; font-family: Consolas, monospace; font-size: 12px; padding: 6px 8px; border-radius: 4px; border: 1px solid var(--ctrl-border-accent, #d0d0d0); background: var(--ctrl-fill-input-active, #fff); color: inherit; }
.go { align-self: flex-start; margin-top: 10px; }
.pbar { margin-top: 8px; max-width: 260px; }

/* 已下载的核心列表(卡片 + Logo,与 Windows PickDownloadedButton_Click 一致) */
.dlg { display: flex; flex-direction: column; gap: 10px; }
.dl-list { display: flex; flex-direction: column; gap: 8px; max-height: 420px; overflow: auto; }
.dl-row {
  display: flex; gap: 12px; align-items: center; cursor: pointer;
  padding: 10px 12px; border-radius: 8px;
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  background: var(--fill-color-card-background-default, #fcfcfc);
}
.dl-row:hover { border-color: var(--fill-color-accent-default, #005fb8); }
.dl-letter {
  width: 40px; height: 40px; flex: 0 0 40px; display: grid; place-items: center;
  font-size: 20px; font-weight: 700; opacity: 0.5;
  /* 已下载核心列表的字母块:原来引用未定义的 --fill-color-control-default,
     恒取 #f3f3f3(浅色主题的页面底色)—— 深色下就是一块浅色方块。
     改用已分主题定义的 SystemFillColorSolidNeutralBackgroundBrush:浅色 #F3F3F3(不变)、深色 #2E2E2E。 */
  border-radius: 8px; background: var(--SystemFillColorSolidNeutralBackgroundBrush, #f3f3f3);
}
.dl-text { display: flex; flex-direction: column; gap: 2px; }
</style>
