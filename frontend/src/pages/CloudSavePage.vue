<template>
  <!-- 云存档页。后端契约(只读来源):
       backend/internal/api/cloudsave_routes.go:69-96  路由表
         POST /api/cloudsave/upload/start | /upload/cancel, GET /api/cloudsave/upload/status
         GET  /api/cloudsave/list
         GET|POST /api/cloudsave/selection                每服务器备份内容选择(读优先级 / 写 / 清除)
         POST /api/cloudsave/backups/{id}/rename | /delete | /abandon | /resume
         POST /api/cloudsave/restore/preview | /start | /confirm | /cancel, GET /api/cloudsave/restore/status
       backend/internal/api/cloudsave_routes.go:1122-1130  阶段 4 的确认时限(默认 10 分钟,start 可覆盖 5..3600 秒)
       backend/internal/cloudsave/restore.go:389-396      取消边界(阶段 6 起「已经落地的文件不回滚」)
       账号态复用通行证:GET /api/coreyun/status(纯本地读取,可高频轮询)
         POST /api/coreyun/logout
       上传/恢复进度复用任务中心的任务视图(progress 0-100 / -1 = 不确定,cancel_url / clear_url),
       不新开进度系统:见 backend/internal/api/cloudsave_routes.go:35-40 的说明。 -->
  <div class="page cloud-page">
    <div class="cloud-scroll">
      <div class="head">
        <div class="head-texts">
          <WinTextBlock Text="云存档" FontSize="20" IsSemiBold />
          <WinTextBlock Text="把服务器存档备份到云端:换机、重装后都能取回。上传在后台进行,可在「任务中心」查看进度。"
                        Opacity="0.7" TextWrapping="Wrap" FontSize="12" />
        </div>
        <div class="head-actions">
          <WinButton Content="刷新" :IsEnabled="!(busy)" @click="reloadAll" />
        </div>
      </div>

      <WinTextBlock v-if="notice" class="notice" :Text="notice" FontSize="12"
                    data-cloudsave-notice="1" TextWrapping="Wrap" />

      <ReadOnlyNotice Text="当前账号为只读;上传、恢复、重命名与删除云端备份都需要管理员。" />

      <!-- ① 账号/登录态:未登录就给登录入口(与「AI 开服」页同一个通行证、同一个组件)。 -->
      <PassportLogin
        v-if="!loggedIn"
        :Title="'登录 / 注册 CCGSL 通行证'"
        :Detail="'云存档需要登录后使用。一次登录,云存档与 AI 开服共用同一个账号。'"
        :LoggedIn="false"
        @changed="onPassportChanged" />

      <template v-else>
        <div class="account-bar" data-cloudsave-account="1">
          <span class="acc-dot" aria-hidden="true">●</span>
          <WinTextBlock class="acc-text" :Text="accountText" FontSize="12" TextWrapping="Wrap" />
          <WinButton v-if="canWrite" Content="退出通行证登录" FontSize="12" @click="askLogout" />
        </div>

        <!-- ② 配额条:文案与数字逐字来自服务端(QuotaView.text),这里只画条。 -->
        <div v-if="quota" class="quota-bar" data-cloudsave-quota="1">
          <div class="quota-head">
            <WinTextBlock class="quota-label" :Text="quota.text || ''" FontSize="12" TextWrapping="Wrap" />
          </div>
          <WinProgressBar class="quota-progress" :Value="quotaPercent(quota)" :Maximum="100" />
        </div>

        <!-- ③ 上传:选服务器 + 立即上传。每台服务器同一时刻只能有一个上传任务(后端 409 拦第二个)。 -->
        <div class="card" data-cloudsave-upload="1">
          <WinTextBlock Text="上传备份" FontSize="14" IsSemiBold />
          <div class="row">
            <WinTextBlock Text="服务器" class="lbl" FontSize="12" />
            <WinComboBox :ItemsSource="serverItems" :SelectedIndex="serverIndex" MinWidth="220"
                         @update:SelectedIndex="(i: number) => (serverIndex = i)" />
            <WinButton v-if="canWrite" Style="AccentButtonStyle" Content="立即上传" :IsEnabled="canUpload" @click="openUploadMode" />
            <WinTextBlock class="dim" :Text="uploadHint" FontSize="11" TextWrapping="Wrap" />
          </div>
          <!-- 备份内容**取自哪儿**:如实指向下面「这台服务器的备份范围」;
               没单独设置过的服务器走全局兜底(后端 selection_source 会报 contract_defaults /
               legacy_auto_sel,只有 backup_content 才是"这台服务器自己的设置")。 -->
          <WinTextBlock class="dim" Text="自定义模式使用下面保存的备份范围。"
                        FontSize="11" TextWrapping="Wrap" data-cloudsave-selection-note="1" />
        </div>

        <!-- ③b 每服务器「备份范围」:GET/POST /api/cloudsave/selection。
             选择来自哪一层由**后端**说了算(selection_source),界面只如实转述。 -->
        <div v-if="serverNames.length" class="card" data-cloudsave-selection="1">
          <div class="row">
            <WinTextBlock Text="这台服务器的备份范围" FontSize="14" IsSemiBold />
            <WinButton Content="重新读取" FontSize="12" :IsEnabled="!busy && !!selectedServer" @click="loadSelection" />
          </div>
          <div class="row">
            <WinTextBlock Text="服务器" class="lbl" FontSize="12" />
            <WinComboBox :ItemsSource="serverItems" :SelectedIndex="serverIndex" MinWidth="220"
                         @update:SelectedIndex="(i: number) => (serverIndex = i)" />
          </div>

          <WinTextBlock v-if="!selection" class="dim" Text="正在读取这台服务器的备份范围…"
                        FontSize="11" TextWrapping="Wrap" data-cloudsave-selection-pending="1" />
          <template v-else>
            <div class="row">
              <WinTextBlock Text="当前范围来自:" class="lbl" FontSize="12" />
              <WinTextBlock :Text="selectionLayerLabel" FontSize="12"
                            :data-cloudsave-selection-layer="selection.source || 'unknown'" />
            </div>
            <WinTextBlock class="dim" :Text="selectionLayerHint" FontSize="11" TextWrapping="Wrap" />
            <WinTextBlock v-if="selection.detail" class="warn" :Text="selection.detail" FontSize="11" TextWrapping="Wrap" />
            <WinTextBlock v-if="!selection.registered" class="warn"
                          Text="这台服务器还没有登记到面板里:备份范围只能看,还不能单独保存。"
                          FontSize="11" TextWrapping="Wrap" />
            <WinTextBlock v-else-if="!selection.writable" class="warn"
                          Text="这台服务器当前写不进每服配置(面板数据目录可能不可写):请检查数据目录权限后再试。"
                          FontSize="11" TextWrapping="Wrap" />

            <template v-if="canWrite">
              <div v-for="s in SELECTION_SWITCHES" :key="'sel-' + s.key" class="row">
                <WinTextBlock :Text="s.label" class="lbl" FontSize="12" />
                <WinToggleSwitch :IsOn="perServerValue(s.key)" @Toggled="(e) => setPerServer(s.key, !!e.IsOn)" />
                <WinTextBlock class="dim" :Text="s.hint" FontSize="11" TextWrapping="Wrap" />
              </div>
              <div class="row">
                <WinTextBlock Text="额外包含" class="lbl" FontSize="12" />
                <WinTextBox class="wide-box" :Text="perIncludes" PlaceholderText="每行一条相对路径,例如 config/xx.yml"
                            AcceptsReturn TextWrapping="Wrap" @update:Text="(v: string) => (perIncludes = v)" />
              </div>
              <div class="row">
                <WinTextBlock Text="额外排除" class="lbl" FontSize="12" />
                <WinTextBox class="wide-box" :Text="perExcludes" PlaceholderText="每行一条相对路径,例如 logs"
                            AcceptsReturn TextWrapping="Wrap" @update:Text="(v: string) => (perExcludes = v)" />
              </div>
              <div class="row">
                <WinButton Style="AccentButtonStyle" Content="保存到这台服务器"
                           :IsEnabled="!busy && selectionWritable" @click="saveSelection" />
                <WinButton Content="清除,改用全局设置"
                           :IsEnabled="!busy && selectionWritable && selection.source === 'backup_content'"
                           @click="askClearSelection" />
                <WinTextBlock class="dim" Text="保存后:这台服务器按这里的范围备份,不再受「云存档设置」里的全局开关影响。"
                              FontSize="11" TextWrapping="Wrap" />
              </div>
            </template>
            <WinTextBlock v-else class="dim" Text="当前账号为只读:上面是这台服务器正在使用的备份范围,修改需要管理员。"
                          FontSize="11" TextWrapping="Wrap" data-cloudsave-selection-readonly="1" />
          </template>
        </div>

        <div v-if="task && !taskStatusRunning" class="card" data-cloudsave-task="1">
          <WinTextBlock :Text="taskTitle" FontSize="13" IsSemiBold TextWrapping="Wrap" />
          <WinProgressBar :Value="taskProgress(task) < 0 ? 0 : taskProgress(task)"
                          :IsIndeterminate="taskProgress(task) < 0" />
          <WinTextBlock v-if="taskLine" :Text="taskLine" FontSize="11" Opacity="0.7" TextWrapping="Wrap" />
          <div class="row">
            <WinButton Content="转到任务中心" FontSize="12" @click="goTasks" />
          </div>
        </div>

        <!-- ⑤ 未完成的上传(本地续传清单):后端的 resumable 是**本地**记账,不打网络。 -->
        <div v-if="resumables.length" class="card" data-cloudsave-resumable="1">
          <WinTextBlock Text="未完成的上传" FontSize="14" IsSemiBold />
          <WinTextBlock class="dim" Text="这些备份还没传完。点「继续上传」会从服务端已收到的地方接着传,不用重传已经传过的部分。"
                        FontSize="11" TextWrapping="Wrap" />
          <div v-for="r in resumables" :key="r.id" class="res-row">
            <div class="res-main">
              <WinTextBlock :Text="r.title" FontSize="13" TextWrapping="Wrap" />
              <WinTextBlock class="dim" :Text="r.text" FontSize="11" TextWrapping="Wrap" />
              <WinProgressBar :Value="r.percent" :Maximum="100" />
            </div>
            <div v-if="canWrite" class="res-actions">
              <WinButton Style="AccentButtonStyle" Content="继续上传" FontSize="12" @click="resumeUpload(r.id)" />
              <WinButton Content="放弃并删除" FontSize="12" @click="askAbandon(r.id, r.title)" />
            </div>
          </div>
        </div>

        <!-- ⑥ 备份列表:名称 / 服务器 / 大小 / 创建时间 / 状态 / 分卷。 -->
        <div class="card" data-cloudsave-list="1">
          <div class="row">
            <WinTextBlock Text="云端备份" FontSize="14" IsSemiBold />
            <WinTextBlock class="dim" :Text="listLine" FontSize="11" />
          </div>
          <WinTextBlock v-if="!items.length && !busy" class="dim"
                        Text="云端还没有备份。选一台服务器点「立即上传」,就会在这里出现。"
                        FontSize="12" TextWrapping="Wrap" data-cloudsave-empty="1" />
          <div v-for="b in items" :key="b.id" class="bk-row" :data-cloudsave-backup="b.id">
            <div class="bk-main">
              <WinTextBlock :Text="b.title" FontSize="13" TextWrapping="Wrap" />
              <WinTextBlock class="dim" :Text="backupSub(b)" FontSize="11" TextWrapping="Wrap" />
              <!-- 服务端的备注原话:没有就不显示这一行(不留空标签)。 -->
              <WinTextBlock v-if="b.note" class="bk-note" :Text="b.note" FontSize="11"
                            TextWrapping="Wrap" data-cloudsave-backup-note="1" />
            </div>
            <div v-if="canWrite" class="bk-actions">
              <WinButton Content="恢复存档" FontSize="12" :IsEnabled="!busy" @click="openRestore(b)" />
              <WinButton v-if="b.unfinished" Content="继续上传" FontSize="12" @click="resumeUpload(b.id)" />
              <WinButton Content="重命名" FontSize="12" @click="askRename(b.id, b.title)" />
              <WinButton v-if="b.unfinished" Content="放弃并删除" FontSize="12" @click="askAbandon(b.id, b.title)" />
              <WinButton Content="删除" FontSize="12" @click="askDelete(b.id, b.title)" />
            </div>
          </div>
        </div>

        <!-- ⑥b 恢复存档(九阶段):预检 → 开始 → 阶段 4 确认 → 阶段/记录/结果。
             两段逐字文案与可取消边界**逐字来自后端**(preview 与 status 都给)。 -->
        <div v-if="canWrite && restoreOpen" class="card" data-cloudsave-restore="1">
          <div class="row">
            <WinTextBlock Text="恢复存档" FontSize="14" IsSemiBold />
            <WinTextBlock :Text="restoreTitle" FontSize="14" IsSemiBold TextWrapping="Wrap" />
            <WinButton Content="关闭" FontSize="12" @click="closeRestore" />
          </div>

          <!-- ① 预检(还没开始):零写入,先让用户看清会发生什么。 -->
          <template v-if="!restoreStatus">
            <div class="row">
              <WinTextBlock Text="恢复到" class="lbl" FontSize="12" />
              <WinComboBox v-if="!restoreNewServer" :ItemsSource="serverItems" :SelectedIndex="restoreTargetIndex"
                           MinWidth="220" @update:SelectedIndex="(i: number) => (restoreTargetIndex = i)" />
              <WinTextBox v-else class="wide-box" :Text="restoreNewName" PlaceholderText="新服务器名(按面板的命名规则)"
                          @update:Text="(v: string) => (restoreNewName = v)" />
              <WinToggleSwitch :IsOn="restoreNewServer" @Toggled="(e) => onRestoreNewServer(!!e.IsOn)" />
              <WinTextBlock class="dim" Text="开 = 恢复成一台新服务器(目标名必须是没被占用的新名字)。"
                            FontSize="11" TextWrapping="Wrap" />
            </div>
            <template v-if="restoreNewServer">
              <div class="row">
                <WinTextBlock Text="服务端类型" class="lbl" FontSize="12" />
                <WinTextBox class="num-box" :Text="restoreNewType" PlaceholderText="例如 paper"
                            @update:Text="(v: string) => (restoreNewType = v)" />
                <WinTextBlock Text="核心文件名" class="lbl" FontSize="12" />
                <WinTextBox class="num-box" :Text="restoreCoreFile" PlaceholderText="例如 server.jar"
                            @update:Text="(v: string) => (restoreCoreFile = v)" />
              </div>
              <div class="row">
                <WinTextBlock Text="Java 路径" class="lbl" FontSize="12" />
                <WinTextBox class="wide-box" :Text="restoreJavaPath" PlaceholderText="本机 JDK 的 java 可执行文件路径(可留空)"
                            @update:Text="(v: string) => (restoreJavaPath = v)" />
              </div>
            </template>
            <div class="row">
              <WinButton Content="重新检查" FontSize="12" :IsEnabled="!restoreBusy" @click="loadRestorePreview" />
              <WinTextBlock v-if="restoreBusy" Text="正在检查…" FontSize="11" Opacity="0.7" />
            </div>
            <WinTextBlock v-if="restoreBlocked" class="warn" :Text="restoreBlocked" FontSize="12"
                          TextWrapping="Wrap" data-cloudsave-restore-blocked="1" />
            <template v-if="restorePreview">
              <div class="row">
                <WinTextBlock class="dim" :Text="restorePreviewFacts" FontSize="11" TextWrapping="Wrap" />
              </div>
              <WinTextBlock class="warn" :Text="restorePreview.overwrite_warning || ''" FontSize="12"
                            TextWrapping="Wrap" data-cloudsave-restore-overwrite="1" />
              <WinTextBlock class="warn" :Text="restorePreview.visibility_notice || ''" FontSize="12"
                            TextWrapping="Wrap" data-cloudsave-restore-visibility="1" />
              <WinTextBlock v-if="restorePreview.scope_notice" class="dim" :Text="restorePreview.scope_notice"
                            FontSize="11" TextWrapping="Wrap" />
              <WinTextBlock Text="这次恢复会依次经过这九步:" FontSize="12" IsSemiBold />
              <ol class="stage-list" data-cloudsave-restore-stage-list="1">
                <li v-for="s in restorePreviewStages" :key="'pv-' + s.step">
                  <span class="stage-no">{{ s.step }}.</span> <span>{{ s.name }}</span>
                </li>
              </ol>
              <WinTextBlock Text="取消会怎样(哪些阶段可以取消):" FontSize="12" IsSemiBold />
              <ul class="boundary-list" data-cloudsave-restore-boundaries="1">
                <li v-for="(c, i) in restorePreview.cancellable || []" :key="'c-' + i">{{ c }}</li>
              </ul>
              <WinTextBlock class="dim"
                            Text="点「开始恢复」之后:先下载全部分卷并逐卷校验、再读包内清单核对,到第 4 步会把将要覆盖 / 新增的文件与冲突逐条列出来,等你确认之后才真正写盘。"
                            FontSize="11" TextWrapping="Wrap" />
              <div class="row">
                <WinTextBlock Text="等确认的时限" class="lbl" FontSize="12" />
                <WinNumberBox v-model:Value="restoreConfirmMinutes" class="num-box" :Minimum="1" :Maximum="60" :SmallChange="1" />
                <WinTextBlock Text="分钟" FontSize="12" />
                <WinTextBlock class="dim" :Text="RESTORE_CONFIRM_TIMEOUT_TEXT" FontSize="11" TextWrapping="Wrap" />
              </div>
              <WinTextBlock v-if="restoreTimeoutState.clamped" class="warn"
                            Text="时限超出允许范围:已按 5 秒 ~ 60 分钟之间的边界值处理。"
                            FontSize="11" TextWrapping="Wrap" />
              <div class="row">
                <WinButton Style="AccentButtonStyle" Content="开始恢复" :IsEnabled="restoreCanStart"
                           @click="startRestore" />
                <WinButton v-if="restoreEnvironmentPending" Content="重试补齐环境" :IsEnabled="!restoreBusy"
                           @click="retryRestoreEnvironment" />
                <WinTextBlock v-if="!restoreCanStart" class="dim" :Text="restoreBlockedHint" FontSize="11" TextWrapping="Wrap" />
              </div>
            </template>
          </template>

          <!-- ② 正在跑 / 已结束:阶段、预览、确认、记录、结果。 -->
          <template v-else>
            <div class="row">
              <WinTextBlock Text="当前步骤" class="lbl" FontSize="12" />
              <WinTextBlock :Text="restoreStageCounter" FontSize="12" IsSemiBold
                            :data-cloudsave-restore-stage="restoreStageNo" />
              <WinTextBlock :Text="restoreStageLabelText" FontSize="12" IsSemiBold TextWrapping="Wrap"
                            data-cloudsave-restore-stageline="1" />
            </div>
            <WinProgressBar :Value="restorePercent" :Maximum="100" />
            <WinTextBlock v-if="restoreDetail" class="dim" :Text="restoreDetail" FontSize="11" TextWrapping="Wrap" />
            <ol class="stage-list" data-cloudsave-restore-stages="1">
              <li v-for="row in restoreStageRowsView" :key="'st-' + row.step"
                  :class="'is-' + row.state" :data-cloudsave-stage="row.step + '-' + row.state">
                <span class="stage-no">{{ row.step }}.</span> <span>{{ row.name }}</span>
                <span class="stage-state">{{ restoreStageStateLabel(row.state) }}</span>
              </li>
            </ol>

            <!-- ②a 阶段 4:后端停在 awaiting_confirmation ⇒ 展示"将要恢复什么"并等确认。
                 两段逐字文案在这里**再显示一次**(确认页的要求)。 -->
            <template v-if="restoreAwaiting">
              <WinTextBlock Text="将要恢复什么(确认后才写盘):" FontSize="13" IsSemiBold />
              <WinTextBlock class="warn" :Text="restoreConfirmPreview?.overwrite_warning || ''" FontSize="12"
                            TextWrapping="Wrap" data-cloudsave-confirm-overwrite="1" />
              <WinTextBlock class="warn" :Text="restoreConfirmPreview?.visibility_notice || ''" FontSize="12"
                            TextWrapping="Wrap" data-cloudsave-confirm-visibility="1" />
              <WinTextBlock class="dim" :Text="restoreConfirmSummary" FontSize="11" TextWrapping="Wrap"
                            data-cloudsave-confirm-summary="1" />
              <WinTextBlock v-if="restoreConfirmMissingCore" class="warn" :Text="restoreConfirmMissingCore"
                            FontSize="11" TextWrapping="Wrap" />
              <template v-if="restoreChecklist.length">
                <WinTextBlock Text="恢复后启动前需要你确认的项(要改的填在右边;留空 = 保持默认,不写):"
                              FontSize="12" TextWrapping="Wrap" />
                <div v-for="c in restoreChecklist" :key="'ck-' + c.key" class="row">
                  <WinTextBlock class="ck-key" :Text="c.text" FontSize="11" TextWrapping="Wrap" />
                  <WinTextBox class="num-box" :Text="restoreDecisions[c.key] ?? ''"
                              PlaceholderText="留空 = 保持默认"
                              @update:Text="(v: string) => (restoreDecisions[c.key] = v)" />
                </div>
              </template>
              <WinTextBlock v-if="restoreAuditLines.length" class="dim" :Text="restoreAuditText" FontSize="11" TextWrapping="Wrap" />
              <WinTextBlock v-if="restoreRejectedKeys.length" class="warn" :Text="restoreRejectedText"
                            FontSize="11" TextWrapping="Wrap" />
              <WinTextBlock v-if="restoreHandoff" class="warn" :Text="restoreHandoff" FontSize="11" TextWrapping="Wrap" />
              <WinTextBlock :Text="restoreCancelBoundaryText(restoreBoundary)" FontSize="11"
                            TextWrapping="Wrap" :data-cloudsave-cancel-boundary="restoreBoundary" />
              <!-- 闸门:显示**后端回显的生效上限**(不是界面请求值)与剩余时间。
                   剩余时间按后端给的截止时刻本地重算(1 秒一格),到点就是 00:00;
                   超时 = 按取消处理、零改动(这句话就在下面的时限说明里,不另写一份)。 -->
              <div v-if="restoreConfirmGateView.timeoutSec !== null" class="row" data-cloudsave-confirm-gate="1">
                <WinTextBlock class="lbl" :Text="restoreConfirmGateLabel" FontSize="12" />
                <WinTextBlock :Text="restoreConfirmGateView.timeoutNumber" FontSize="12" IsSemiBold
                              data-cloudsave-confirm-timeout="1" />
                <WinTextBlock :Text="restoreConfirmGateView.timeoutUnit" FontSize="12" />
                <template v-if="restoreConfirmGateView.remainingSec !== null">
                  <WinTextBlock class="lbl" :Text="RESTORE_CONFIRM_REMAINING_LABEL" FontSize="12" />
                  <WinTextBlock :Text="restoreConfirmGateView.remainingClock" FontSize="12" IsSemiBold
                                FontFamily="Consolas" data-cloudsave-confirm-remaining="1" />
                </template>
              </div>
              <WinTextBlock class="dim" :Text="RESTORE_CONFIRM_TIMEOUT_TEXT" FontSize="11" TextWrapping="Wrap" />
              <WinTextBlock v-if="restoreConfirmGateView.expired" class="warn" :Text="RESTORE_CONFIRM_EXPIRED_TEXT"
                            FontSize="11" TextWrapping="Wrap" data-cloudsave-confirm-expired="1" />
              <div class="row">
                <WinButton v-if="restoreConfirmPreview?.smart_available" Style="AccentButtonStyle" Content="智能恢复"
                           :IsEnabled="!restoreBusy" @click="confirmRestore('smart')" />
                <WinButton Content="手动恢复" :IsEnabled="!restoreBusy" @click="confirmRestore('manual')" />
                <WinButton Content="取消恢复" :IsEnabled="!restoreBusy" @click="cancelRestore" />
              </div>
              <WinTextBlock v-if="restoreConfirmPreview?.smart_reason" class="dim" :Text="restoreConfirmPreview.smart_reason"
                            FontSize="11" TextWrapping="Wrap" />
              <WinTextBlock v-else class="dim" Text="智能恢复会补齐核心和启动配置。手动恢复只恢复文件及可移植设置。"
                            FontSize="11" TextWrapping="Wrap" />
            </template>

            <!-- ②b 非等待确认:给取消入口(边界后果如实写在按钮旁边)。 -->
            <template v-else-if="restoreRunning">
              <!-- 会话与任务记录都是内存态:面板/服务重启后两边都可能不在了 —— 这时**不装**
                   还在跑(阶段条会是空白的九条),如实说明并关掉死按钮。 -->
              <WinTextBlock v-if="!restoreTracked" class="warn"
                            Text="这台服务器上没有正在进行的恢复(记录可能已随服务重启清空)。刷新状态,或直接关闭这一栏。"
                            FontSize="11" TextWrapping="Wrap" data-cloudsave-restore-untracked="1" />
              <WinTextBlock :Text="restoreCancelBoundaryText(restoreBoundary)" FontSize="11"
                            TextWrapping="Wrap" :data-cloudsave-cancel-boundary="restoreBoundary" />
              <div class="row">
                <WinButton Content="取消恢复" :IsEnabled="!restoreBusy && restoreTracked" @click="cancelRestore" />
                <WinTextBlock class="dim" Text="取消后已落地的文件不会回滚;可以在下面「云端备份」里再恢复一次。"
                              FontSize="11" TextWrapping="Wrap" />
              </div>
            </template>

            <!-- ②c 终态:成功 / 取消 / 失败,三种说法分开。 -->
            <template v-else>
              <WinTextBlock v-if="restoreTerminalView === 'ok'" :Text="restoreCompletionText" FontSize="13" IsSemiBold
                            data-cloudsave-restore-ok="1" />
              <template v-else-if="restoreTerminalView === 'cancelled'">
                <WinTextBlock Text="这次恢复已取消。" FontSize="13" IsSemiBold data-cloudsave-restore-cancelled="1" />
                <WinTextBlock :Text="restoreCancelViewOf.headline" FontSize="12" TextWrapping="Wrap" />
                <div v-if="restoreCancelViewOf.landedFiles" class="row" data-cloudsave-restore-landed="1">
                  <WinTextBlock :Text="String(restoreCancelViewOf.landedFiles)" FontSize="11" />
                  <WinTextBlock Text="个文件已经落地,都保留了(没有被删除)。" FontSize="11" TextWrapping="Wrap" />
                </div>
                <WinTextBlock v-if="restoreCancelViewOf.detail" class="dim" :Text="restoreCancelViewOf.detail"
                              FontSize="11" TextWrapping="Wrap" />
              </template>
              <template v-else>
                <WinTextBlock class="warn" Text="恢复失败。" FontSize="13" IsSemiBold data-cloudsave-restore-failed="1" />
                <WinTextBlock class="warn" :Text="restoreFailure" FontSize="12" TextWrapping="Wrap" />
              </template>

              <WinTextBlock v-if="restorePrestartText && !restoreStatus?.result?.environment_mode && !restoreRetryTask" class="dim" :Text="restorePrestartText" FontSize="11" TextWrapping="Wrap" />
              <WinTextBlock v-if="restoreResultProblems.length" class="warn" :Text="restoreProblemsText"
                            FontSize="11" TextWrapping="Wrap" />
              <WinTextBlock v-if="restoreRecordLines.length" Text="恢复记录:" FontSize="12" IsSemiBold />
              <pre v-if="restoreRecordLines.length" class="report" data-cloudsave-restore-record="1">{{ restoreRecordLines.join('\n') }}</pre>
              <div class="row">
                <WinButton Content="关闭" FontSize="12" @click="closeRestore" />
                <WinButton Content="刷新状态" FontSize="12" :IsEnabled="!restoreBusy" @click="loadRestoreStatus" />
                <WinButton v-if="restoreEnvironmentPending" Content="重试补齐环境" :IsEnabled="!restoreBusy" @click="retryRestoreEnvironment" />
              </div>
            </template>
          </template>
        </div>

        <!-- ⑦ 云存档设置:后端 `Cloud` 组的全部键(经 POST /api/settings 写回)。 -->
        <div v-if="canWrite" class="card" data-cloudsave-settings="1">
          <WinTextBlock Text="云存档设置" FontSize="14" IsSemiBold />
          <div class="row">
            <WinTextBlock Text="自动备份" class="lbl" FontSize="12" />
            <WinToggleSwitch :IsOn="autoEnabled" @Toggled="(e) => setAutoEnabled(!!e.IsOn)" />
            <WinTextBlock class="dim" Text="开启后按下面的时间自动备份选中的服务器(需要软件保持运行)。"
                          FontSize="11" TextWrapping="Wrap" />
          </div>
          <div class="row">
            <WinTextBlock Text="每天备份时间" class="lbl" FontSize="12" />
            <WinTextBox class="num-box" :Text="dailyAt" PlaceholderText="04:00" @update:Text="onDailyAt" />
            <WinTextBlock v-if="!dailyAtOk" class="warn" Text="时间格式应为 HH:MM(例如 04:00),写错会按 04:00 处理。"
                          FontSize="11" TextWrapping="Wrap" />
          </div>
          <div class="row">
            <WinTextBlock Text="间隔备份(分钟)" class="lbl" FontSize="12" />
            <WinNumberBox v-model:Value="intervalMinutes" class="num-box" :Minimum="0" :Maximum="1440"
                          :SmallChange="5" />
            <WinTextBlock class="dim" Text="0 = 只用每天的定时备份。" FontSize="11" TextWrapping="Wrap" />
          </div>
          <div class="row">
            <WinTextBlock Text="最多保留份数" class="lbl" FontSize="12" />
            <WinNumberBox v-model:Value="keepCount" class="num-box" :Minimum="0" :Maximum="200"
                          :SmallChange="1" />
            <WinTextBlock class="dim" Text="超出份数后,自动备份会先删掉最旧的。" FontSize="11" TextWrapping="Wrap" />
          </div>
          <div class="row">
            <WinTextBlock Text="自动备份的服务器" class="lbl" FontSize="12" />
            <WinTextBox class="wide-box" :Text="serversText" PlaceholderText="每行一台;留空 = 不自动备份"
                        AcceptsReturn TextWrapping="Wrap" @update:Text="onServersText" />
          </div>

          <WinTextBlock Text="备份内容" FontSize="13" IsSemiBold Margin="0,4,0,0" />
          <WinTextBlock class="dim" Text="下面是全局设置(兜底层):只在服务器没有单独设置过备份范围时生效;单独设置过的服务器按它自己的范围备份。"
                        FontSize="11" TextWrapping="Wrap" data-cloudsave-global-selection-note="1" />
          <div v-for="s in SELECTION_SWITCHES" :key="s.key" class="row">
            <WinTextBlock :Text="s.label" class="lbl" FontSize="12" />
            <WinToggleSwitch :IsOn="selectionValue(s.key)" @Toggled="(e) => setSelection(s.key, !!e.IsOn)" />
            <WinTextBlock class="dim" :Text="s.hint" FontSize="11" TextWrapping="Wrap" />
          </div>
          <div class="row">
            <WinTextBlock Text="额外包含" class="lbl" FontSize="12" />
            <WinTextBox class="wide-box" :Text="extraIncludesText" PlaceholderText="每行一条相对路径,例如 config/xx.yml"
                        AcceptsReturn TextWrapping="Wrap" @update:Text="onExtraIncludes" />
          </div>
          <div class="row">
            <WinTextBlock Text="额外排除" class="lbl" FontSize="12" />
            <WinTextBox class="wide-box" :Text="extraExcludesText" PlaceholderText="每行一条相对路径,例如 logs"
                        AcceptsReturn TextWrapping="Wrap" @update:Text="onExtraExcludes" />
          </div>
        </div>
      </template>
    </div>

    <div v-if="loggedIn && task && taskStatusRunning" class="card upload-progress-footer"
         data-cloudsave-task="1">
      <div class="upload-progress-detail">
        <WinTextBlock :Text="taskTitle" FontSize="13" IsSemiBold TextWrapping="Wrap" />
        <WinProgressBar :Value="taskProgress(task) < 0 ? 0 : taskProgress(task)"
                        :IsIndeterminate="taskProgress(task) < 0" />
        <WinTextBlock v-if="taskLine" :Text="taskLine" FontSize="11" Opacity="0.7" TextWrapping="Wrap" />
      </div>
      <div class="row">
        <WinButton v-if="canWrite && task.cancel" Content="取消上传" FontSize="12" @click="cancelUpload" />
        <WinButton Content="转到任务中心" FontSize="12" @click="goTasks" />
      </div>
    </div>

    <WinContentDialog v-if="canWrite" :IsOpen="uploadModeOpen" Title="选择备份方式"
                      CloseButtonText="取消" @CloseButtonClick="uploadModeOpen = false" @Closed="uploadModeOpen = false">
      <div class="dlg">
        <div class="row">
          <WinButton Style="AccentButtonStyle" Content="智能备份" :IsEnabled="canUpload" @click="startUpload('smart')" />
          <WinTextBlock Text="保存世界、模组、插件和必要配置，记录可补齐的运行环境。" FontSize="12" TextWrapping="Wrap" />
        </div>
        <div class="row">
          <WinButton Content="全量备份" :IsEnabled="canUpload" @click="startUpload('full')" />
          <WinTextBlock Text="同时保存核心、版本和依赖库。" FontSize="12" TextWrapping="Wrap" />
        </div>
        <div class="row">
          <WinButton Content="自定义备份" :IsEnabled="canUpload" @click="startUpload('custom')" />
          <WinTextBlock Text="使用这台服务器的备份范围。" FontSize="12" TextWrapping="Wrap" />
        </div>
      </div>
    </WinContentDialog>

    <!-- 重命名对话框:用户必须能看到自己改的名字(不用浏览器 prompt,里面没有主题与校验反馈)。 -->
    <WinContentDialog
      v-if="canWrite"
      :IsOpen="renameOpen"
      Title="重命名备份"
      PrimaryButtonText="保存"
      CloseButtonText="取消"
      DefaultButton="Primary"
      @PrimaryButtonClick="doRename"
      @CloseButtonClick="renameOpen = false"
      @Closed="renameOpen = false">
      <div class="dlg">
        <WinTextBox :Text="renameValue" PlaceholderText="备份名称(1-80 个字符)"
                    @update:Text="(v: string) => (renameValue = v)" />
        <WinTextBlock v-if="renameError" class="warn" :Text="renameError" FontSize="12" TextWrapping="Wrap" />
      </div>
    </WinContentDialog>

    <!-- 删除 / 放弃确认:都是不可撤销的动作,必须二次确认。 -->
    <WinContentDialog
      v-if="canWrite"
      :IsOpen="confirmOpen"
      :Title="confirmTitle"
      PrimaryButtonText="确定"
      CloseButtonText="取消"
      DefaultButton="Close"
      @PrimaryButtonClick="runConfirm"
      @CloseButtonClick="confirmOpen = false"
      @Closed="confirmOpen = false">
      <WinTextBlock :Text="confirmText" FontSize="13" TextWrapping="Wrap" />
    </WinContentDialog>

    <WinContentDialog
      v-if="canWrite"
      :IsOpen="logoutOpen"
      Title="退出通行证登录"
      PrimaryButtonText="退出登录"
      CloseButtonText="取消"
      DefaultButton="Close"
      @PrimaryButtonClick="doLogout"
      @CloseButtonClick="logoutOpen = false"
      @Closed="logoutOpen = false">
      <WinTextBlock Text="退出后云存档会断开,需要重新登录才能继续使用。AI 服务不一定会断开:公共体验额度开放时仍可用,没有公共额度时会提示你登录。本机已下载的备份不受影响。"
                    FontSize="13" TextWrapping="Wrap" />
    </WinContentDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import WinTextBlock from '../wui/WinTextBlock.vue'
import WinTextBox from '../wui/WinTextBox.vue'
import WinNumberBox from '../wui/WinNumberBox.vue'
import WinButton from '../wui/WinButton.vue'
import WinComboBox from '../wui/WinComboBox.vue'
import WinToggleSwitch from '../wui/WinToggleSwitch.vue'
import WinProgressBar from '../wui/WinProgressBar.vue'
import WinContentDialog from '../wui/WinContentDialog.vue'
import PassportLogin from '../components/coreyun/PassportLogin.vue'
import ReadOnlyNotice from '../components/ReadOnlyNotice.vue'
import { apiGet, apiPost } from '../api'
import { canWrite } from '../auth'
import { errText } from '../components/netGuard'
import { POLL_MS } from '../pollIntervals'
import { loadSettings, settings, set, setDebounced } from '../settings'
import { passportSummary } from '../components/coreyun/passportLogin'
import { requestNav } from '../windowEvents'
import {
  backupRow, encodeStringList, linesText, dailyAtValid, fmtCloudBytes, normalizeDailyAt,
  parseLines, parseStringList, quotaPercent, resumeRow, selectionDefault, taskProgress, taskSettled,
  SELECTION_SWITCHES, selectionRequest, selectionView,
  parseRestoreStages, restoreStageRows, restoreTerminal, restoreCancelBoundary,
  restoreCancelBoundaryText, restoreCancelView, restoreFailureText, restoreChecklistItems,
  confirmTimeoutState, RESTORE_CONFIRM_TIMEOUT_TEXT, RESTORE_CONFIRM_TIMEOUT_DEFAULT_SEC,
  restoreConfirmGate, RESTORE_CONFIRM_GATE_LABEL, RESTORE_CONFIRM_GATE_LABEL_REQUESTED,
  RESTORE_CONFIRM_REMAINING_LABEL, RESTORE_CONFIRM_EXPIRED_TEXT,
  type BackupRow, type RestoreStageRow, type SelectionView,
} from '../components/cloudsave/cloudsaveModel'

interface QuotaView { quotaBytes?: number; usedBytes?: number; trashedBytes?: number; backupCount?: number; percent?: number; text?: string }
interface TaskView {
  id: string; kind?: string; title?: string; server?: string; progress?: number
  status?: string; detail?: string; created_at?: number; finished_at?: number
  cancel?: boolean; cancel_url?: string; clear_url?: string
}
interface PassportStatus { logged_in?: boolean; phone_masked?: string; expires_at?: string }

// —— 恢复端点的线上形状(只抄后端**确实**给的键;见文件头契约清单)——
interface RestoreStageWire { step?: number; name?: string; spec_ref?: string }
interface RestoreClassificationWire {
  same_name_overwrites?: string[]; new_files?: string[]; local_only_kept?: string[]
  present_core_files?: string[]; missing_core_files?: string[]
  overwrite_count?: number; new_count?: number; local_only_count?: number
}
interface RestoreVerificationWire {
  downloaded_parts?: number; manifest_entries?: number; manifest_entries_bytes?: number
  problems?: string[]; missing?: string[]; extra?: string[]; size_mismatch?: string[]
}
interface RestoreHandoffWire {
  Needed?: boolean; Headline?: string; ActionLabel?: string; NextStep?: string
}
interface RestorePreviewBody {
  smart_available?: boolean; smart_reason?: string
  backup_id?: string; target_name?: string; target_is_new?: boolean
  parts?: number; entries?: number; entries_bytes?: number
  server_name?: string; server_id_known?: boolean
  verification?: RestoreVerificationWire
  classification?: RestoreClassificationWire
  overwrite_warning?: string; visibility_notice?: string
  checklist?: string[]; audit_lines?: string[]; rejected_keys?: string[]
  core_file_handoff?: RestoreHandoffWire
  cancellable_boundaries?: string[]
}
interface PrestartWire { ok?: boolean; started?: boolean; reason?: string; core_file_handoff_needed?: boolean }
interface RestoreResultWire {
  environment_mode?: 'smart' | 'manual'; environment_ready?: boolean
  ok?: boolean; cancelled?: boolean; cancelled_before_apply?: boolean; zero_changes?: boolean
  step?: number; step_label?: string; target_name?: string; parts?: number
  error?: string; problems?: string[]
  state?: { ApplyStarted?: boolean; FilesApplied?: boolean; TargetIsNewServer?: boolean }
  merge?: { written?: string[]; overwrote?: string[]; skipped?: string[]; local_only_kept?: number; bytes?: number }
  classification?: RestoreClassificationWire
  prestart?: PrestartWire
}
interface RestorePreviewWire {   // POST /api/cloudsave/restore/preview(预检,零写入)
  ok?: boolean; stages?: RestoreStageWire[]
  overwrite_warning?: string; visibility_notice?: string; scope_notice?: string
  cancellable?: string[]
  parts?: number; size_bytes?: number; state?: string
  daily_quota?: { remaining?: number; limit?: number; used?: number; reset_at?: string }
  backup_id?: string; target?: string; target_is_new?: boolean
  can_restore?: boolean; blocked_reason?: string
}
interface RestoreStatusWire {    // GET /api/cloudsave/restore/status
  ok?: boolean; task_id?: string; stages?: RestoreStageWire[]; cancellable?: string[]
  found?: boolean; server?: string; backup_id?: string
  stage?: number; stage_label?: string; detail?: string; percent?: number
  awaiting_confirmation?: boolean; stage_log?: string[]; cancelled?: boolean
  preview?: RestorePreviewBody; error?: string; result?: RestoreResultWire
  report?: string; record_lines?: string[]; zero_changes?: boolean; prestart?: PrestartWire
  // —— 阶段 4 的确认闸门(后端**回显生效值**;纯增量可选:缺了 = 老后端 / 不在闸门)——
  // confirm_timeout_sec = 夹取后的**生效**等待上限(不是界面请求的那串数字);
  // confirm_deadline_at / confirm_remaining_sec 只在真的停在闸门时给。剩余时间本地按截止
  // 时刻重算(见 cloudsaveModel.restoreConfirmGate),后端那份快照只作退路。
  confirm_timeout_sec?: number; confirm_deadline_at?: string; confirm_remaining_sec?: number
  task?: TaskView
}
interface RestoreStartWire {     // POST /api/cloudsave/restore/start(与 status 同值同单位)
  task_id?: string; confirm_timeout_sec?: number
}
interface SelectionPayloadWire { server?: string; selection_source?: string; selection?: unknown; writable?: boolean; server_registered?: boolean; content_corrupt?: boolean; needs_persist?: boolean; detail?: string }

const CLOUD = 'Cloud'

// 8 个内容开关的标签/说明与默认值都在读模型里(纯函数 + 单测钉住键名与默认值)。
// 选择来自哪一层、恢复九阶段的判定、取消边界与取消说明也都在读模型里(可被单测覆盖)。

const loggedIn = ref(false)
const account = ref<PassportStatus | null>(null)
const notice = ref('')
const busy = ref(false)

const serverNames = ref<string[]>([])
const serverIndex = ref(0)
const items = ref<BackupRow[]>([])
const resumables = ref<{ id: string; title: string; text: string; percent: number }[]>([])
const quota = ref<QuotaView | null>(null)
const listLine = ref('')
const task = ref<TaskView | null>(null)

// —— 每服务器备份范围(GET/POST /api/cloudsave/selection)——
const selection = ref<SelectionView | null>(null)
const uploadModeOpen = ref(false)
const uploadModeServer = ref('')
const perSwitches = ref<Record<string, boolean>>({})
const perIncludes = ref('')
const perExcludes = ref('')

// —— 恢复(预检 → 开始 → 阶段 4 确认 → 阶段/记录/结果)——
const restoreOpen = ref(false)
const restoreBackupId = ref('')
const restoreTitle = ref('')
const restoreNewServer = ref(false)
const restoreTargetIndex = ref(0)
const restoreNewName = ref('')
const restoreNewType = ref('')
const restoreCoreFile = ref('')
const restoreJavaPath = ref('')
const restoreEnvironmentPending = ref(false)
const restoreRetryTask = ref(false)
const restoreConfirmMinutes = ref(10)
/** restoreConfirmTimeoutEcho = 启动响应回显的**生效**上限(夹取后;status 里也有一份,取最新那份)。 */
const restoreConfirmTimeoutEcho = ref<number | undefined>(undefined)
/** restoreGateNowMs = 倒计时的本地时间源(1 秒一格,只在闸门期间跑;注入给读模型重算剩余时间)。 */
const restoreGateNowMs = ref(Date.now())
const restorePreview = ref<RestorePreviewWire | null>(null)
const restoreStatus = ref<RestoreStatusWire | null>(null)
const restoreTaskId = ref('')
const restoreBusy = ref(false)
const restoreDecisions = ref<Record<string, string>>({})
let restoreTimer: number | undefined

const renameOpen = ref(false)
const renameId = ref('')
const renameValue = ref('')
const renameError = ref('')
const confirmOpen = ref(false)
const confirmTitle = ref('')
const confirmText = ref('')
const logoutOpen = ref(false)
let confirmAction: (() => Promise<void>) | null = null
let timer: number | undefined
let pageDisposed = false
// 从配置同步到编辑态时不再写回配置(否则加载会把"默认值"当成用户改动存盘)。
let syncing = false

// —— Cloud 组设置的本地编辑态(初值来自已加载的配置,改动即写回)——
const autoEnabled = ref(false)
const dailyAt = ref('04:00')
const intervalMinutes = ref(0)
const keepCount = ref(7)
const serversText = ref('')
const extraIncludesText = ref('')
const extraExcludesText = ref('')

const serverItems = computed(() => (serverNames.value.length ? serverNames.value : ['(还没有服务器)']))
const selectedServer = computed(() => serverNames.value[serverIndex.value] ?? '')
const taskStatusRunning = computed(() => !!task.value && !taskSettled(task.value.status))
const uploadRunning = computed(() => taskStatusRunning.value)
const canUpload = computed(() => !busy.value && !!selectedServer.value && !uploadRunning.value)
const uploadHint = computed(() => {
  if (!serverNames.value.length) return '还没有服务器:先到「新建」页创建一台。'
  if (uploadRunning.value) return '这台服务器正在上传:等它结束,或先在下面取消。'
  return '上传会打包服务器目录并在后台上传;中途可以取消,之后能接着传。'
})
const taskTitle = computed(() => (task.value?.title ?? '云存档上传') + (task.value?.server ? `(${task.value.server})` : ''))
const taskLine = computed(() => {
  const t = task.value
  if (!t) return ''
  const label: Record<string, string> = {
    queued: '等待中', running: '进行中', done: '已完成', failed: '失败', cancelled: '已取消', paused: '已暂停',
  }
  let text = label[t.status ?? ''] ?? (t.status ?? '')
  if (t.detail) text += ' · ' + t.detail
  return text
})
const accountText = computed(() => passportSummary(account.value?.phone_masked, account.value?.expires_at))
const dailyAtOk = computed(() => dailyAtValid(dailyAt.value))

// 一份备份的一行副标题:服务器 · 大小 · 创建时间 · 状态 · 分卷。
function backupSub(b: BackupRow): string {
  return [b.server, b.sizeText, b.timeText, b.stateLabel, b.partsText].filter(Boolean).join(' · ')
}

// —— 每服务器备份范围:显示与写入 ——

/** selectionLayerLabel/Hint:来源层是**后端判的**,界面只转述(默认层绝不说成"已生效")。 */
const selectionLayerLabel = computed(() => selection.value?.layer.label ?? '来源未知')
const selectionLayerHint = computed(() => selection.value?.layer.hint ?? '还看不出这份范围来自哪一层,刷新后再看。')
const selectionWritable = computed(() => selection.value?.writable === true)

/** perServerValue:开关的当前值(还没读到后端判定时按契约默认值显示,不假装关)。 */
function perServerValue(key: string): boolean {
  const v = perSwitches.value[key]
  return typeof v === 'boolean' ? v : selectionDefault(key)
}

function setPerServer(key: string, on: boolean) {
  perSwitches.value = { ...perSwitches.value, [key]: on }
}

/** loadSelection:读这台服务器的生效范围(纯本地读取,不打网络)。 */
async function loadSelection() {
  const server = selectedServer.value
  if (!server || !loggedIn.value) {
    selection.value = null
    return
  }
  try {
    const r = await apiGet<SelectionPayloadWire>(`/api/cloudsave/selection?server=${encodeURIComponent(server)}`)
    applySelection(r)
  } catch (e) {
    selection.value = null
    notice.value = errText(e)
  }
}

function applySelection(payload: SelectionPayloadWire) {
  const v = selectionView(payload)
  selection.value = v
  perSwitches.value = { ...v.switches }
  perIncludes.value = linesText(v.includes)
  perExcludes.value = linesText(v.excludes)
}

/** saveSelection:把这台服务器的范围写进它的每服配置(此后全局开关盖不动它)。 */
async function saveSelection() {
  const server = selectedServer.value
  if (!server) return
  busy.value = true
  try {
    const body = selectionRequest(perSwitches.value, parseLines(perIncludes.value), parseLines(perExcludes.value))
    const r = await apiPost<SelectionPayloadWire>('/api/cloudsave/selection', { server, selection: body })
    applySelection(r)
    notice.value = '已保存到这台服务器:它以后按这份范围备份,不再受全局开关影响。'
  } catch (e) {
    notice.value = errText(e)
  } finally {
    busy.value = false
  }
}

function askClearSelection() {
  const server = selectedServer.value
  askConfirm('清除这台服务器的备份范围', `确定清除「${server}」单独保存的备份范围吗?清除后它会改用「云存档设置」里的全局开关。`, async () => {
    try {
      const r = await apiPost<SelectionPayloadWire>('/api/cloudsave/selection', { server, clear: true })
      applySelection(r)
      notice.value = '已清除:这台服务器改用全局设置里的备份范围。'
    } catch (e) {
      notice.value = errText(e)
    }
  })
}

// —— 读取 ——

async function loadAccount() {
  try {
    const r = await apiGet<PassportStatus>('/api/coreyun/status')
    account.value = r
    loggedIn.value = r.logged_in === true
  } catch {
    // 读不到就保持"未登录"(不假装已登录 —— 那会让页面上的按钮全是坏的)。
    loggedIn.value = false
  }
}

async function loadServers() {
  try {
    const r = await apiGet<{ servers: { name: string }[] }>('/api/servers')
    serverNames.value = (r.servers ?? []).map((s) => s.name).filter(Boolean)
    if (serverIndex.value >= serverNames.value.length) serverIndex.value = 0
  } catch {
  }
}

// 云端清单(/api/cloudsave/list)要打网络:只在打开页面、动作结束后、上传结束后拉。
async function loadList() {
  if (!loggedIn.value) return
  try {
    const r = await apiGet<{
      items?: unknown[]; pages?: number; quota?: QuotaView
      auto_backup?: { enabled?: boolean; dailyAt?: string; intervalMinutes?: number; keepCount?: number; servers?: string[] }
      resumable?: unknown[]
    }>('/api/cloudsave/list')
    items.value = (r.items ?? []).map((x) => backupRow(x as Record<string, unknown>))
    quota.value = r.quota ?? null
    resumables.value = (r.resumable ?? []).map((x) => resumeRow(x as Record<string, unknown>))
    listLine.value = r.pages && r.pages > 1 ? `${items.value.length} 份 · 分 ${r.pages} 页读取` : `${items.value.length} 份`
    notice.value = ''
  } catch (e) {
    const msg = errText(e)
    // 未登录/登录失效是**状态**,不是错误:交给登录入口,不要弹成报错。
    if (msg.includes('未登录') || msg.includes('登录已失效')) {
      loggedIn.value = false
    }
    notice.value = msg
  }
}

// 上传任务状态(内存任务 + 本地续传清单,不打网络)。
async function loadTask() {
  try {
    const r = await apiGet<{ resumable?: unknown[]; task?: TaskView; logged_in?: boolean }>(
      '/api/cloudsave/upload/status' + (selectedServer.value ? `?server=${encodeURIComponent(selectedServer.value)}` : ''))
    task.value = r.task ?? null
    if (r.resumable) resumables.value = r.resumable.map((x) => resumeRow(x as Record<string, unknown>))
    if (typeof r.logged_in === 'boolean' && !r.logged_in) loggedIn.value = false
  } catch {
  }
}

async function reloadAll() {
  busy.value = true
  try {
    await loadAccount()
    await loadServers()
    if (loggedIn.value) {
      await loadList()
      await loadTask()
      await loadSelection()
      if (taskStatusRunning.value) startPoll()
      if (restoreOpen.value && restoreTerminalView.value === '') startRestorePoll()
    }
  } finally {
    busy.value = false
  }
}

// —— 上传 / 续传 / 取消 ——

function openUploadMode() {
  uploadModeServer.value = selectedServer.value
  uploadModeOpen.value = !!uploadModeServer.value
}

function startUpload(mode: 'smart' | 'full' | 'custom') {
  const server = uploadModeServer.value
  if (!server) return
  uploadModeOpen.value = false
  void (async () => {
    busy.value = true
    try {
      await apiPost('/api/cloudsave/upload/start', { server, mode })
      notice.value = ''
    } catch (e) {
      notice.value = errText(e)
    } finally {
      busy.value = false
      await loadTask()
    }
  })()
}

function resumeUpload(id: string) {
  void (async () => {
    busy.value = true
    try {
      await apiPost(`/api/cloudsave/backups/${encodeURIComponent(id)}/resume`, {})
      notice.value = ''
    } catch (e) {
      notice.value = errText(e)
    } finally {
      busy.value = false
      await loadTask()
    }
  })()
}

async function cancelUpload() {
  const t = task.value
  try {
    // 后端在任务视图里给了 cancel_url 就用它(与任务中心同一套约定);
    // 没有时回退到云存档自己的取消入口(按 task_id)。
    if (t?.cancel_url) await apiPost(t.cancel_url, { task_id: t.id })
    else await apiPost('/api/cloudsave/upload/cancel', { task_id: t?.id ?? '', server: selectedServer.value })
  } catch (e) {
    notice.value = errText(e)
  }
  await loadTask()
}

// —— 恢复存档:预检 → 开始 → 阶段 4 确认 → 阶段/记录/结果 ——
//
// 阶段推进由后端的状态机说了算(九阶段、stage_log、awaiting_confirmation、result),
// 界面只做两件事:把后端给的**原话**显示出来,以及把用户的操作送回对应端点。

/** restoreTargetName 是本次恢复的目标名(新建时用输入框里的新名字)。 */
const restoreTargetName = computed(() => (restoreNewServer.value ? restoreNewName.value.trim() : (serverNames.value[restoreTargetIndex.value] ?? '')))
const restorePreviewStages = computed(() => parseRestoreStages(restorePreview.value?.stages))
const restoreTimeoutState = computed(() => confirmTimeoutState(restoreConfirmMinutes.value))
const restoreBlocked = computed(() => (restorePreview.value?.can_restore === false
  ? (restorePreview.value.blocked_reason || '现在还不能恢复;请按上面的原因处理后再试。')
  : ''))
const restoreCanStart = computed(() => !restoreBusy.value && !restoreStatus.value
  && restorePreview.value?.can_restore === true && !!restoreTargetName.value)
const restoreBlockedHint = computed(() => {
  if (restoreStatus.value) return '这次恢复已经开始;要重新开始请先关掉这一栏。'
  if (!restoreTargetName.value) return restoreNewServer.value ? '先填新服务器名。' : '先选一台要恢复到的服务器。'
  if (!restorePreview.value) return '正在检查这个备份能不能恢复…'
  if (restorePreview.value.can_restore === false) return '按上面的原因处理后再试。'
  return ''
})
const restorePreviewFacts = computed(() => {
  const p = restorePreview.value
  if (!p) return ''
  const bits: string[] = []
  if (typeof p.parts === 'number' && p.parts > 0) bits.push(`${p.parts} 卷`)
  if (typeof p.size_bytes === 'number' && p.size_bytes > 0) bits.push(fmtCloudBytes(p.size_bytes))
  if (p.state) bits.push('服务端标记:' + p.state)
  const q = p.daily_quota
  if (q) bits.push(`今日下载额度:已用 ${q.used ?? 0} / 共 ${q.limit ?? 0},还剩 ${q.remaining ?? 0}`)
  return bits.join(' · ')
})

const restoreTerminalView = computed(() => restoreTerminal(restoreStatus.value))
const restoreCompletionText = computed(() => {
  if (restoreStatus.value?.result?.environment_ready || restoreRetryTask.value) return '存档和启动环境已准备好，请手动启动。'
  if (restoreStatus.value?.result?.environment_mode === 'manual') return '存档已恢复，请手动配置启动环境。'
  return '恢复完成。'
})
const restoreRunning = computed(() => !restoreStatus.value || restoreTerminalView.value === '')
/** restoreTracked = 后端还认得这次恢复(会话或任务记录在)⇒ 取消按钮才有意义。 */
const restoreTracked = computed(() => !!restoreStatus.value && (restoreStatus.value.found === true || !!restoreStatus.value.task))
const restoreAwaiting = computed(() => restoreStatus.value?.awaiting_confirmation === true && !!restoreStatus.value?.preview)
/**
 * restoreConfirmGateView:阶段 4 闸门的显示模型。
 * 生效上限取**后端回显**(status → start),两处都没有才退回界面请求值(并换成如实标注的标签);
 * 剩余时间按 status 的 confirm_deadline_at 本地重算(1 秒一格),缺了才用后端快照。
 */
const restoreConfirmGateView = computed(() => restoreConfirmGate({
  statusEchoSec: restoreStatus.value?.confirm_timeout_sec,
  startEchoSec: restoreConfirmTimeoutEcho.value,
  requestedSec: restoreTimeoutState.value.seconds,
  deadlineAt: restoreStatus.value?.confirm_deadline_at,
  remainingSec: restoreStatus.value?.confirm_remaining_sec,
  nowMs: restoreGateNowMs.value,
}))
const restoreConfirmGateLabel = computed(() => (restoreConfirmGateView.value.fromEcho
  ? RESTORE_CONFIRM_GATE_LABEL
  : RESTORE_CONFIRM_GATE_LABEL_REQUESTED))
const restoreStageRowsView = computed<RestoreStageRow[]>(() => restoreStageRows(
  parseRestoreStages(restoreStatus.value?.stages),
  { stage: restoreStatus.value?.stage, stageLog: restoreStatus.value?.stage_log, terminal: restoreTerminalView.value },
))
/** 当前步骤拆成三段显示(编号 / 阶段名 / 状态各自是独立的文字节点),英文界面下才翻得动。 */
const restoreStageNo = computed(() => Math.floor(Number(restoreStatus.value?.stage) || 0))
const restoreStageCounter = computed(() => {
  const total = restoreStageRowsView.value.length || 9
  const n = restoreStageNo.value
  return n > 0 ? `${n} / ${total}` : ''
})
const restoreStageLabelText = computed(() => String(restoreStatus.value?.stage_label ?? '').trim() || (restoreStatus.value ? '正在推进…' : ''))
const restoreDetail = computed(() => String(restoreStatus.value?.detail ?? restoreStatus.value?.task?.detail ?? '').trim())
const restorePercent = computed(() => {
  const p = Number(restoreStatus.value?.percent)
  if (!Number.isFinite(p) || p <= 0) return 0
  return p > 100 ? 100 : p
})
const restoreBoundary = computed(() => restoreCancelBoundary({
  stage: restoreStatus.value?.stage,
  awaitingConfirmation: restoreStatus.value?.awaiting_confirmation === true,
  targetIsNew: restoreNewServer.value,
}))
const restoreCancelViewOf = computed(() => restoreCancelView(restoreStatus.value))
const restoreFailure = computed(() => restoreFailureText(restoreStatus.value) ||
  restoreStatus.value?.task?.detail || '这次恢复没有成功完成;上面是后端给出的原因。')

const restoreConfirmPreview = computed(() => restoreStatus.value?.preview ?? null)
const restoreConfirmSummary = computed(() => {
  const p = restoreConfirmPreview.value
  if (!p) return ''
  const bits: string[] = []
  const v = p.verification
  if (v) {
    bits.push(`分卷 ${v.downloaded_parts ?? 0} 卷 / 包内清单 ${v.manifest_entries ?? 0} 个条目 / ${fmtCloudBytes(v.manifest_entries_bytes ?? 0)}`)
    const problems = Array.isArray(v.problems) ? v.problems : []
    if (problems.length) bits.push('核对问题:' + problems.join(';'))
  }
  const c = p.classification
  if (c) {
    bits.push(`同名覆盖 ${c.overwrite_count ?? 0} 个 · 新增文件 ${c.new_count ?? 0} 个 · 目标里已有、不会被删掉的 ${c.local_only_count ?? 0} 个`)
  }
  if (p.target_name) bits.push(`目标:${p.target_name}${p.target_is_new ? '(新建服务器)' : '(既有服务器)'}`)
  if (p.server_name) bits.push(`包内记录的服务器名:${p.server_name}`)
  return bits.join(' · ')
})
const restoreConfirmMissingCore = computed(() => {
  const missing = restoreConfirmPreview.value?.classification?.missing_core_files ?? []
  if (!missing.length) return ''
  return '包里没有、目标目录里也没有的核心游戏文件:' + missing.join('、') + '(恢复后要到「服务器安装/修复」里补齐)'
})
const restoreChecklist = computed(() => restoreChecklistItems(restoreConfirmPreview.value?.checklist))
const restoreAuditLines = computed(() => restoreConfirmPreview.value?.audit_lines ?? [])
const restoreRejectedKeys = computed(() => restoreConfirmPreview.value?.rejected_keys ?? [])
const restoreAuditText = computed(() => {
  const lines = restoreAuditLines.value
  return lines.length ? '自动补齐的配置项:' + lines.join(';') : ''
})
const restoreRejectedText = computed(() => {
  const keys = restoreRejectedKeys.value
  return keys.length ? '拒绝落地的键(不在面板白名单里):' + keys.join('、') : ''
})
const restoreHandoff = computed(() => {
  const h = restoreConfirmPreview.value?.core_file_handoff
  if (!h?.Needed) return ''
  return [h.Headline, h.ActionLabel, h.NextStep].filter(Boolean).join(' · ')
})
const restorePrestartText = computed(() => {
  const pre = restoreStatus.value?.prestart ?? restoreStatus.value?.result?.prestart
  if (!pre) return ''
  if (pre.started) return '启动前置校验通过,已启动服务器。'
  if (pre.ok) return '启动前置校验通过(没有自动启动服务器)。'
  return '启动前置校验未通过:' + (String(pre.reason ?? '').trim() || '原因未给出')
})
const restoreResultProblems = computed(() => restoreStatus.value?.result?.problems ?? [])
const restoreProblemsText = computed(() => {
  const problems = restoreResultProblems.value
  return problems.length ? '这次恢复记录到的问题:' + problems.join(';') : ''
})
const restoreRecordLines = computed(() => {
  const s = restoreStatus.value
  const lines = Array.isArray(s?.record_lines) ? (s?.record_lines as string[]) : []
  if (lines.length) return lines
  const report = String(s?.report ?? '').trim()
  return report ? report.split('\n') : []
})

/** restoreStageStateLabel:阶段行右边那个短标签(状态的字面说法)。 */
function restoreStageStateLabel(state: string): string {
  switch (state) {
    case 'done': return '已完成'
    case 'current': return '进行中'
    case 'failed': return '停在这里'
    case 'cancelled': return '在这里被取消'
    default: return '未开始'
  }
}

function openRestore(b: BackupRow) {
  restoreBackupId.value = b.id
  restoreTitle.value = b.title
  restoreNewServer.value = false
  restoreTargetIndex.value = serverIndex.value
  restoreNewName.value = ''
  restoreNewType.value = ''
  restoreCoreFile.value = ''
  restoreJavaPath.value = ''
  restoreEnvironmentPending.value = false
  restoreRetryTask.value = false
  restoreConfirmMinutes.value = RESTORE_CONFIRM_TIMEOUT_DEFAULT_SEC / 60
  restorePreview.value = null
  restoreStatus.value = null
  restoreTaskId.value = ''
  restoreConfirmTimeoutEcho.value = undefined
  restoreDecisions.value = {}
  restoreOpen.value = true
  stopRestorePoll()
  void loadRestorePreview()
}

function onRestoreNewServer(on: boolean) {
  restoreNewServer.value = on
  void loadRestorePreview()
}

/** loadRestorePreview:预检(**零写入、不下载字节**;两段逐字文案与九阶段都在响应里)。 */
async function loadRestorePreview() {
  if (!restoreOpen.value || !restoreBackupId.value) return
  void loadRestoreEnvironmentStatus()
  const server = restoreTargetName.value
  if (!server) {
    restorePreview.value = null
    return
  }
  restoreBusy.value = true
  try {
    restorePreview.value = await apiPost<RestorePreviewWire>('/api/cloudsave/restore/preview', {
      id: restoreBackupId.value, server, new_server: restoreNewServer.value,
    })
  } catch (e) {
    restorePreview.value = null
    notice.value = errText(e)
  } finally {
    restoreBusy.value = false
  }
}

/** startRestore:启动九阶段恢复。确认时限**如实发送**(后端夹取 5..3600 秒)。 */
async function startRestore() {
  const server = restoreTargetName.value
  if (!server || !restoreBackupId.value) return
  restoreBusy.value = true
  try {
    const r = await apiPost<RestoreStartWire>('/api/cloudsave/restore/start', {
      id: restoreBackupId.value,
      server,
      new_server: restoreNewServer.value,
      environment_choice: true,
      confirm_timeout_sec: restoreTimeoutState.value.seconds,
      server_type: restoreNewServer.value ? restoreNewType.value.trim() : undefined,
      core_file_name: restoreNewServer.value ? restoreCoreFile.value.trim() : undefined,
      java_path: restoreJavaPath.value.trim() || undefined,
    })
    restoreTaskId.value = r?.task_id ?? ''
    // 落住启动响应回显的**生效**上限(面板刷新/重开后 status 里还有一份,但失会话后就只剩这里)。
    restoreConfirmTimeoutEcho.value = r?.confirm_timeout_sec
    restorePreview.value = null
    notice.value = ''
    await loadRestoreStatus()
    startRestorePoll()
  } catch (e) {
    notice.value = errText(e)
  } finally {
    restoreBusy.value = false
  }
}

/** loadRestoreStatus:阶段 / 阶段序列 / 预览 / 记录 / 结果(内存任务,不打网络)。 */
async function loadRestoreStatus() {
  if (pageDisposed || !restoreOpen.value) return
  const taskId = restoreTaskId.value
  const server = restoreTargetName.value
  if (!taskId && !server) return
  const query = taskId ? `task_id=${encodeURIComponent(taskId)}` : `server=${encodeURIComponent(server)}`
  try {
    const r = await apiGet<RestoreStatusWire>(`/api/cloudsave/restore/status?${query}`)
    if (pageDisposed) return
    restoreStatus.value = r
    if (!taskId && r?.task_id) restoreTaskId.value = String(r.task_id)
    if (restoreTerminal(r) !== '') {
      stopRestorePoll()
      await loadRestoreEnvironmentStatus()
      // 恢复可能新建了服务器 / 改了目录:结束后重拉服务器列表与云端清单。
      await loadServers()
      await loadList()
    }
  } catch (e) {
    notice.value = errText(e)
  }
}

/** confirmRestore:阶段 4 的确认(清单上每一项都如实带过去:填了就写,留空 = 保持默认)。 */
async function confirmRestore(mode: 'smart' | 'manual') {
  restoreBusy.value = true
  try {
    const decisions: Record<string, string> = {}
    for (const c of restoreChecklist.value) decisions[c.key] = String(restoreDecisions.value[c.key] ?? '')
    const r = await apiPost<{ stage?: string }>('/api/cloudsave/restore/confirm', {
      task_id: restoreTaskId.value, server: restoreTargetName.value, decisions, mode,
    })
    // 注意:后端把确认后的阶段名放在 stage 里;这里只说"已确认",阶段名由下面的阶段条自己显示
    // (否则这句会变成"已确认,继续恢复:登记目标服务器"这种半动态的中英混排文案)。
    void r
    notice.value = '已确认,继续恢复。'
    restoreDecisions.value = {}
    await loadRestoreStatus()
    startRestorePoll()
  } catch (e) {
    notice.value = errText(e)
  } finally {
    restoreBusy.value = false
  }
}

async function loadRestoreEnvironmentStatus() {
  const server = restoreTargetName.value
  const id = restoreBackupId.value
  restoreEnvironmentPending.value = false
  if (!restoreOpen.value || !server || !id) return
  const query = new URLSearchParams({ server, id })
  try {
    const r = await apiGet<{ pending?: boolean }>(`/api/cloudsave/restore/environment?${query}`)
    if (server === restoreTargetName.value && id === restoreBackupId.value) {
      restoreEnvironmentPending.value = r?.pending === true
    }
  } catch (e) {
    notice.value = errText(e)
  }
}

async function retryRestoreEnvironment() {
  if (restoreBusy.value || !restoreEnvironmentPending.value) return
  restoreBusy.value = true
  try {
    const r = await apiPost<RestoreStartWire>('/api/cloudsave/restore/environment', {
      server: restoreTargetName.value, id: restoreBackupId.value,
    })
    restoreRetryTask.value = true
    restoreStatus.value = null
    restoreTaskId.value = r?.task_id ?? ''
    startRestorePoll()
    await loadRestoreStatus()
  } catch (e) {
    notice.value = errText(e)
  } finally {
    restoreBusy.value = false
  }
}

/** cancelRestore:取消(边界后果由后端判;响应里的 note 是后端原话)。 */
async function cancelRestore() {
  restoreBusy.value = true
  try {
    const r = await apiPost<{ note?: string }>('/api/cloudsave/restore/cancel', {
      task_id: restoreTaskId.value, server: restoreTargetName.value,
    })
    notice.value = r?.note || '取消已受理。'
    await loadRestoreStatus()
    startRestorePoll()
  } catch (e) {
    notice.value = errText(e)
  } finally {
    restoreBusy.value = false
  }
}

function closeRestore() {
  stopRestorePoll()
  stopRestoreGateTick()
  restoreOpen.value = false
  restorePreview.value = null
  restoreStatus.value = null
  restoreTaskId.value = ''
  restoreConfirmTimeoutEcho.value = undefined
  void loadList()
}

// 轮询:只在这次恢复还没到终态时跑;到终态立刻停(并重拉清单/服务器列表)。
function stopRestorePoll() {
  if (restoreTimer !== undefined) {
    window.clearInterval(restoreTimer)
    restoreTimer = undefined
  }
}

function startRestorePoll() {
  if (pageDisposed || restoreTimer !== undefined) return
  if (restoreTerminalView.value !== '') return
  restoreTimer = window.setInterval(() => { void loadRestoreStatus() }, POLL_MS.cloudSave)
}

// 倒计时:只在**真的停在闸门**时跑 1 秒一格(其余时候不占定时器)。剩余时间由截止时刻本地
// 重算,所以即使某次轮询慢/丢,秒数也照走(不靠轮询推动)。
let restoreGateTick: number | undefined

function stopRestoreGateTick() {
  if (restoreGateTick !== undefined) {
    window.clearInterval(restoreGateTick)
    restoreGateTick = undefined
  }
}

function startRestoreGateTick() {
  if (restoreGateTick !== undefined) return
  restoreGateNowMs.value = Date.now()
  restoreGateTick = window.setInterval(() => { restoreGateNowMs.value = Date.now() }, 1000)
}

watch(restoreAwaiting, (on) => { if (on) startRestoreGateTick(); else stopRestoreGateTick() }, { immediate: true })

// —— 重命名 / 删除 / 放弃 ——

function askRename(id: string, current: string) {
  renameId.value = id
  renameValue.value = current
  renameError.value = ''
  renameOpen.value = true
}

async function doRename() {
  const name = renameValue.value.trim()
  if (name.length < 1 || name.length > 80) {
    renameError.value = '名称需要 1 到 80 个字符。'
    return
  }
  renameOpen.value = false
  try {
    await apiPost(`/api/cloudsave/backups/${encodeURIComponent(renameId.value)}/rename`, { name })
  } catch (e) {
    notice.value = errText(e)
  }
  await loadList()
}

function askConfirm(title: string, text: string, action: () => Promise<void>) {
  confirmTitle.value = title
  confirmText.value = text
  confirmAction = action
  confirmOpen.value = true
}

async function runConfirm() {
  confirmOpen.value = false
  const action = confirmAction
  confirmAction = null
  if (action) await action()
}

function askDelete(id: string, title: string) {
  // 删除 404 也算成功(后端 cloudSaveDelete 的语义):服务端说没有这份备份,
  // 与"删掉了"对用户是同一个结果,不该报错。
  askConfirm('删除这份备份', `确定删除「${title}」吗?删除后云端会先放进回收站,不能在本页恢复。`, async () => {
    try {
      const r = await apiPost<{ note?: string }>(`/api/cloudsave/backups/${encodeURIComponent(id)}/delete`, {})
      notice.value = r?.note || '已删除这份备份。'
    } catch (e) {
      notice.value = errText(e)
    }
    await loadList()
  })
}

function askAbandon(id: string, title: string) {
  askConfirm('放弃这份未完成的上传', `确定放弃「${title}」吗?已上传的分卷不会保留,需要重新上传。`, async () => {
    try {
      const r = await apiPost<{ message?: string; note?: string }>(`/api/cloudsave/backups/${encodeURIComponent(id)}/abandon`, {})
      notice.value = [r?.message, r?.note].filter(Boolean).join(' ')
    } catch (e) {
      notice.value = errText(e)
    }
    await loadList()
    await loadTask()
  })
}

// —— 账号 ——

function askLogout() {
  logoutOpen.value = true
}

async function doLogout() {
  logoutOpen.value = false
  try {
    const r = await apiPost<{ warning?: string }>('/api/coreyun/logout', {})
    notice.value = r?.warning ?? ''
  } catch (e) {
    notice.value = errText(e)
  }
  items.value = []
  resumables.value = []
  quota.value = null
  task.value = null
  listLine.value = ''
  selection.value = null
  // 退出登录:正在看的那次恢复也要停轮询、收起(状态读不到了,继续显示旧数据就是骗人)。
  stopRestorePoll()
  restoreOpen.value = false
  restorePreview.value = null
  restoreStatus.value = null
  restoreTaskId.value = ''
  stopPoll()
  await loadAccount()
}

async function onPassportChanged() {
  await loadAccount()
  if (loggedIn.value) {
    await loadList()
    await loadTask()
    await loadSelection()
    if (taskStatusRunning.value) startPoll()
  }
}

function goTasks() {
  requestNav('tasks')
}

// —— Cloud 组设置:写入既有 POST /api/settings({group:{key:value}}),后端接受任意组 ——

function syncSettingsFields() {
  const g = (settings.root[CLOUD] ?? {}) as Record<string, unknown>
  syncing = true
  autoEnabled.value = g.autoBackupEnabled === true
  dailyAt.value = normalizeDailyAt(typeof g.dailyAt === 'string' ? g.dailyAt : '04:00')
  intervalMinutes.value = Number(g.intervalMinutes) || 0
  keepCount.value = Number(g.keepCount) || 0
  serversText.value = linesText(parseStringList(g.servers))
  extraIncludesText.value = linesText(parseStringList(g.extraIncludes))
  extraExcludesText.value = linesText(parseStringList(g.extraExcludes))
  syncing = false
}

function setAutoEnabled(on: boolean) {
  autoEnabled.value = on
  set(CLOUD, 'autoBackupEnabled', on)
}

// 时间输入:边打字边写回会把半截的 "0" 也存进去(后端会把它回落成 04:00)⇒ 只有
// 合法的时间才防抖写入;非法时给出提示,不动配置。
function onDailyAt(v: string) {
  dailyAt.value = v
  if (!dailyAtValid(v) || syncing) return
  setDebounced(CLOUD, 'dailyAt', v.trim())
}

function onServersText(v: string) {
  serversText.value = v
  if (syncing) return
  setDebounced(CLOUD, 'servers', encodeStringList(parseLines(v)))
}

function onExtraIncludes(v: string) {
  extraIncludesText.value = v
  if (syncing) return
  setDebounced(CLOUD, 'extraIncludes', encodeStringList(parseLines(v)))
}

function onExtraExcludes(v: string) {
  extraExcludesText.value = v
  if (syncing) return
  setDebounced(CLOUD, 'extraExcludes', encodeStringList(parseLines(v)))
}

// 数字框走 v-model:改动落在本端 ref 上,再由下面两个 watch 写回配置。
watch(intervalMinutes, (v) => {
  if (syncing) return
  const n = Number.isFinite(Number(v)) && Number(v) > 0 ? Math.floor(Number(v)) : 0
  setDebounced(CLOUD, 'intervalMinutes', n)
})
watch(keepCount, (v) => {
  if (syncing) return
  const n = Number.isFinite(Number(v)) && Number(v) > 0 ? Math.floor(Number(v)) : 0
  setDebounced(CLOUD, 'keepCount', n)
})

// 显式依赖:配置里**尚不存在**这个键时,读 settings.root 不会建立依赖,开关点了不改样
// (Vue 的响应式只跟踪"读过的键",缺失键的默认值分支不在依赖图里)。
const selectionTick = ref(0)

function selectionValue(key: string): boolean {
  void selectionTick.value
  const g = (settings.root[CLOUD] ?? {}) as Record<string, unknown>
  const v = g[key]
  return typeof v === 'boolean' ? v : selectionDefault(key)
}

function setSelection(key: string, on: boolean) {
  set(CLOUD, key, on)
  selectionTick.value++
}

// —— 轮询:只在上传进行中(内存任务),任务一结束就停并重拉一次清单 ——

function stopPoll() {
  if (timer !== undefined) {
    window.clearInterval(timer)
    timer = undefined
  }
}

function startPoll() {
  if (pageDisposed || timer !== undefined) return
  timer = window.setInterval(() => {
    void (async () => {
      const runningBefore = taskStatusRunning.value
      await loadTask()
      if (pageDisposed) return
      if (!taskStatusRunning.value) {
        stopPoll()
        if (runningBefore) {
          // 上传刚结束(成功/失败/取消都有意义):重拉一次云端清单与配额。
          await loadList()
        }
      }
    })()
  }, POLL_MS.cloudSave)
}

// 任务出现/结束是单一收口:接上或停掉轮询,避免各处漏调。
watch(uploadRunning, (on) => {
  if (on) startPoll()
})

// 服务器选择变化后,任务卡要跟着换(任务按服务器区分),每服备份范围也要跟着换。
watch(selectedServer, () => {
  void loadTask()
  void loadSelection()
})

onMounted(async () => {
  if (!settings.loaded) {
    try { await loadSettings() } catch { /* 读不到就用契约默认值显示 */ }
  }
  if (pageDisposed) return
  syncSettingsFields()
  await loadAccount()
  if (pageDisposed) return
  await loadServers()
  if (loggedIn.value && !pageDisposed) {
    await loadList()
    await loadTask()
    await loadSelection()
    if (taskStatusRunning.value) startPoll()
  }
})

onBeforeUnmount(() => {
  pageDisposed = true
  stopPoll()
  stopRestorePoll()
  stopRestoreGateTick()
})
</script>

<style scoped>
/* 卡片一律用主题令牌(--fill-color-card-background-default / --stroke-color-card-default
   / --text-primary / --text-secondary):深色主题下才能一起跟随,不写死白色。 */
.cloud-page { display: flex; flex-direction: column; height: 100%; min-height: 0; }
.cloud-scroll {
  display: flex; flex-direction: column; gap: 12px;
  flex: 1 1 auto; min-height: 0; overflow: auto;
}
.cloud-scroll > * { flex-shrink: 0; }
.head { display: flex; align-items: flex-start; gap: 12px; }
.head-texts { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.head-actions { flex: 0 0 auto; }
.notice {
  padding: 8px 12px; border-radius: 8px; box-sizing: border-box;
  background: var(--SystemFillColorCautionBackgroundBrush, #fff4ce);
  border: 1px solid var(--SystemFillColorCautionBrush, #9d5d00);
  color: var(--text-primary, rgba(0, 0, 0, 0.89));
  white-space: pre-wrap; word-break: break-word;
}
.account-bar {
  display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
  padding: 8px 12px; border-radius: 8px; box-sizing: border-box;
  background: var(--SystemFillColorSuccessBackgroundBrush, #dff6dd);
  border: 1px solid var(--SystemFillColorSuccessBrush, #0f7b0f);
}
.account-bar .acc-dot { color: var(--SystemFillColorSuccessBrush, #0f7b0f); font-size: 10px; }
.account-bar .acc-text { flex: 1 1 240px; min-width: 0; color: var(--text-primary, rgba(0, 0, 0, 0.89)); }
.quota-bar {
  display: flex; align-items: center; gap: 12px; flex-wrap: wrap;
  padding: 8px 12px; border-radius: 8px; box-sizing: border-box;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.quota-head { flex: 1 1 300px; min-width: 0; }
.quota-label { color: var(--text-secondary, rgba(0, 0, 0, 0.72)); }
.quota-progress { flex: 1 1 200px; min-width: 140px; }
.card {
  padding: 12px 14px; border-radius: 8px; box-sizing: border-box;
  background: var(--fill-color-card-background-default, #fcfcfc);
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  display: flex; flex-direction: column; gap: 8px;
}
.upload-progress-footer {
  flex: 0 0 auto; margin-top: 12px; flex-direction: row; align-items: center; flex-wrap: wrap;
}
.upload-progress-detail { display: flex; flex: 1 1 180px; flex-direction: column; gap: 4px; min-width: 0; }
.row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.lbl { flex: 0 0 auto; min-width: 96px; color: var(--text-primary, rgba(0, 0, 0, 0.89)); }
.dim { color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }
.warn { color: var(--SystemFillColorCriticalBrush, #c42b1c); }
.num-box { flex: 0 0 auto; min-width: 120px; }
.wide-box { flex: 1 1 320px; min-width: 0; }
.res-row, .bk-row {
  display: flex; align-items: flex-start; gap: 12px; flex-wrap: wrap;
  padding: 8px; border-radius: 6px; box-sizing: border-box;
  background: var(--ctrl-fill-tertiary, rgba(0, 0, 0, 0.02));
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
}
.res-main, .bk-main { flex: 1 1 280px; min-width: 0; display: flex; flex-direction: column; gap: 3px; }
.res-actions, .bk-actions { flex: 0 0 auto; display: flex; gap: 6px; flex-wrap: wrap; }
/* 服务端备注:用警示色,但背景跟随主题(深色下也读得清)。 */
.bk-note { color: var(--SystemFillColorCautionBrush, #9d5d00); }
/* 九阶段:一行一步,状态用文字 + 左边框表达(不靠颜色单独承载信息)。 */
.stage-list, .boundary-list {
  margin: 0; padding-left: 20px; display: flex; flex-direction: column; gap: 3px;
  color: var(--text-primary, rgba(0, 0, 0, 0.89)); font-size: 12px; line-height: 1.5;
}
.stage-list li { padding-left: 4px; border-left: 2px solid transparent; }
.stage-list li.is-done { color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }
.stage-list li.is-current { border-left-color: var(--AccentFillColorDefaultBrush, #005fb8); font-weight: 600; }
.stage-list li.is-pending { color: var(--text-secondary, rgba(0, 0, 0, 0.48)); }
.stage-list li.is-failed { border-left-color: var(--SystemFillColorCriticalBrush, #c42b1c); }
.stage-list li.is-cancelled { border-left-color: var(--SystemFillColorCautionBrush, #9d5d00); }
.stage-state { margin-left: 6px; font-size: 11px; color: var(--text-secondary, rgba(0, 0, 0, 0.62)); }
.ck-key { flex: 1 1 320px; min-width: 0; color: var(--text-primary, rgba(0, 0, 0, 0.89)); }
/* 恢复记录:等宽、可横向滚动、不写死背景色。 */
.report {
  margin: 0; padding: 8px 10px; border-radius: 6px; box-sizing: border-box;
  max-height: 260px; overflow: auto; white-space: pre-wrap; word-break: break-word;
  font-size: 11px; line-height: 1.55;
  background: var(--ctrl-fill-tertiary, rgba(0, 0, 0, 0.02));
  border: 1px solid var(--stroke-color-card-default, #e6e6e6);
  color: var(--text-primary, rgba(0, 0, 0, 0.89));
}
.dlg { display: flex; flex-direction: column; gap: 8px; min-width: 0; }
</style>
