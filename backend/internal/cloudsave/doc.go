// Package cloudsave 是云存档的**数据面 + 传输流水线**。
//
// ⚠ 本包**曾经**是"纯库:不发起任何网络请求"(打包切片)。传输切片落地后,网络只出现在
// **被点名**的文件里(upload.go / lifecycle.go);恢复 + 下载切片再点名两个
// (download.go / restoreapply.go);其余文件(收集/判定/打包/清单/zip/
// 凭据/规划/续传 meta/回收/白名单表/落点判定/九阶段状态机/三层配置)仍然一行网络代码都没有
// —— 这条纪律由 TestDataPlaneNoNetworkInThisSlice 的源码扫描钉住(白名单与范围重划的
// 理由就在那个测试里;把闸门对准"纯数据面不得引网络"这个真正要保护的东西,而不是
// 一份会随着切片推进而过期的文件名清单)。
//
// 本包**不注册任何 HTTP 路由**(那是 internal/api/cloudsave_routes.go 的事),
// 也**不读用户配置**(只接受一个最小的 ConfigReader 读口,见 settings.go)。
//
// 它把 Windows 桌面端 CCGSL 的云存档数据面逐条移植到 Linux 面板:
//
//	| 能力 | 桌面权威实现 |
//	|---|---|
//	| 选择引擎(13 条内置排除 / 8 开关 / 0→5 优先级) | core/CCGSLBackupFilter.cpp:200-437 |
//	| level-name 缺口补判 | core/CCGSLCloudBackup.cpp:135-160 |
//	| 两棵树收集(server + serverconfig/<name>) | core/CCGSLCloudBackup.cpp:713-731 |
//	| 分卷规划(T=floor(0.9·partBytes) / 0.98 单文件边) | core/CCGSLCloudParts.cpp:494-720 |
//	| 逐卷 staging(payload/ + owner.json 在 staging 根) | core/CCGSLCloudParts.cpp:760-905 |
//	| 确定性 zip(固定 DOS 时间 0x210000 / 按相对路径排序 / UTF-8 名) | core/CCGSLZipUtils.cpp:452-700 |
//	| 包内清单(无墙钟 / 2 空格缩进 / 字面键名) | core/CCGSLBackupManifest.cpp:24-85 |
//	| 凭据剥离 + fail-closed 闸门 | core/CCGSLBackupFilter.cpp:521-1260 |
//	| sha256 + md5 一趟遍历 | core/CCGSLCloudUpload.cpp(fileSha256AndMd5) |
//
// Linux 侧的布局(见 C1 侦察报告 §2.2):
//
//	<data>/Servers/<name>/                      ← tree="server"(注意大写 S)
//	<data>/serverconfig/<name>/                 ← tree="serverconfig"(兄弟目录)
//
// 两条硬契约(测试逐条钉住,谁改谁负责):
//
//  1. **确定性**:同一份输入两次打包必须逐字节相同。清单里没有任何墙钟字段,
//     条目头里的 DOS 时间恒为 1980-01-01 00:00:00,条目按相对路径的字节序排序。
//     桌面端为此付过真实代价(第 12/14/15 次构建:owner.json 的 createdAtMs、
//     文件系统枚举顺序、minizip 的 time(NULL) 各制造过一次"同输入不同字节",
//     后果是续传的 size_mismatch 与秒传/去重全部失效)。
//  2. **凭据纪律**:凭据形状的值在收集期被改写进**副本**(源文件一个字节都不动),
//     打好的包再过一遍 fail-closed 形状闸门;命中即拒绝上传(前缀 credential_blocked:)。
//
// 传输切片新增(权威 = 侦察报告 B2 §4/§6 与桌面端 CCGSLCloudUpload.cpp / CCGSLCloudBackupParts.cpp):
//
//	| 能力 | 落点 |
//	|---|---|
//	| 续传元数据 v2(单卷)/ v3(多卷,含首次声明三键) | resume.go |
//	| 上传流水线(init → 逐片 PUT → complete;单卷与多卷) | upload.go |
//	| 进度 / 取消 / 每服务器串行 | upload.go(Uploader + ServerLocks) |
//	| 预检(配额 / 服务端低水位 / 本地磁盘,fail-closed) | preflight.go |
//	| 清单分页 / 改名 / 删除 / 放弃 / 保留策略 / 本地历史 | lifecycle.go |
//	| 崩溃残留回收(白名单 + owner.json + 6h/24h + pid 启动时刻) | sweep.go |
//	| 自动备份配置对象(定时器属后续切片) | settings.go |
//
// 恢复 + 下载切片新增(权威 = 侦察报告 B1 §3/§5.3 与桌面端 CCGSLRestoreFlow.* /
// CCGSLCloudUploadPhases.cpp:119-820):
//
//	| 能力 | 落点 |
//	|---|---|
//	| 下载状态机(Range 续传 / 200-206-416 / 重试退避 / 每日额度 / 409 ambiguous_part / 逐卷 sha 校验) | download.go |
//	| 九阶段状态机(唯一入口 RunRestore + EnterRestoreStep)+ 两条硬约束 + 取消语义 | restore.go / restoreflow.go |
//	| 恢复落点判定 planRestoreLanding(单卷带前缀 / 多卷只有末段 —— 已知缺陷的修法) | landing.go |
//	| 合并语义(只覆盖同名、**从不删除**)+ 清单 vs 包内条目逐条核对 | restoreapply.go / restore.go |
//	| 每服务器配置白名单投影(17 条)+ 三层补齐(保持默认 / 自动补齐 / 用户重映射) | configwhitelist.go / configapply.go |
//
// ⚠ 白名单**表本身**(17 行键名)住在 internal/server(configwhitelist.go —— 那是面板
// 存每服务器配置的地方);本包只提供规则类型、判定、投影与三层计划的实现。
//
// 日程 + 每服务器选择切片新增(权威 = 侦察报告 B1 §6 与桌面端
// core/CCGSLCloudScheduler.cpp / core/CCGSLBackupFilter.cpp / CCGSLBackupContentStore.h):
//
//	| 能力 | 落点 |
//	|---|---|
//	| 自动备份定时器(interval 优先 / 每日一次 / 不可重入 / skipped 原因 / 成功后 keepCount 轮转) | autobackup.go |
//	| 每服务器「备份内容选择」(extra_data.backup_content 的读/判/写 + 权威排序) | content.go |
//	| 可续传清单(「继续上传」按钮的唯一计算) | resume.go(ListResumableUploads) |
//
// 自动备份"什么时候该跑"的算账在本包(时钟可注入);"跑一台 + 成功后轮转"由面板注入
// (internal/api/cloudsave_routes.go 里才有 coreyun 客户端与流水线)⇒ 定时器本身仍然
// 一行网络代码都没有。每服务器选择的**落盘**走面板既有的每服配置路径
// (internal/server/configwhitelist.go 的 SetBackupContent),本包只给形状与判定。
//
// 本包不写任何用户配置、不碰 ~/.config/ccgsl;凭证只在**同一进程内**由 api 层传入。
package cloudsave
