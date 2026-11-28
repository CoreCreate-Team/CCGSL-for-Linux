// Package coreyun 实现 CCGSL Linux 版的「CoreYun 通行证」身份基础层:
// 浏览器 PKCE 登录、令牌生命周期和每用户 AI 凭据。
//
// 权威契约:
//   - 侦察报告 B2《云存档 WIRE PROTOCOL》§4(19 条端点表)、§5(登录)、§5.5(回环回调 B1–B12)、
//     §5.6(AI 凭据)、§3(通用约定)、§6(传输机制)、§9(parity checklist)。
//   - 侦察报告 B1 §10(凭据落盘 / 认证流程 / 服务端能力白名单)。
//   - 桌面端权威实现(只读参照,HEAD d77b7d1):core/CCGSLCloudConfig.{h,cpp}、
//     CCGSLLoopbackAuth.{h,cpp}、CCGSLBrowserLogin.{h,cpp}、CCGSLAuthClient.{h,cpp}、
//     CCGSLAIAccount.{h,cpp}、CCGSLCloudAccount.{h,cpp}。
//
// 本包只做**身份与凭据**:不含云存档的上传/下载状态机(那是后续批次),但把 19 条端点里
// 与本层相关的客户端封装、状态码宽容集合与错误映射一次做完,供云存档批次直接复用。
//
// # 两个域(桌面端 §17 归属表;归属写在调用点,不用任何 URL 形态启发式)
//
//	A = account  域:登录页、/api/v1/auth/*、/api/v1/me、备份清单/详情/改名/删除、/health、AI 凭据
//	T = transfer 域:**只做字节**:POST /backups、PUT …/content、…/complete、parts/**
//
// 生产域名(部署级常量,与桌面端 core/CCGSLCloudConfig.h:49-50 字面一致):
//
//	https://account.coreyun.net   (account)
//	https://saves.coreyun.net     (transfer)
//
// Resolve 按顺序使用进程内覆盖、CCGSL_CLOUD_* 环境变量、Cloud 配置和官方域名。
//
// Linux 保留运行时端点覆盖，兼容本地联调及部署设置。
//
// # 凭据落盘与安全口径(诚实声明:这是**安全降级**,不是等价)
//
// 桌面端用 DPAPI(CryptProtectData,当前用户作用域)加密整块 AccountState 后写
// dataPath("CCGSL/cloud_account.bin") / ai_account.bin:换用户/换机器都解不开。
// Linux **没有等价物**。本包的替代方案是:
//
//	<数据目录>/coreyun/cloud_account.json   0600,token 明文(靠 inode 权限保护)
//	<数据目录>/coreyun/ai_account.json      0600,virtualKey 明文(同上)
//
// ⇒ 文件权限 0600 只能挡住"其它普通用户",挡不住 root、同 uid 的其它进程、
//
//	整个目录/机器镜像的离线读取、以及备份/快照泄露。安全强度**弱于** DPAPI。
//
// 本包**故意不做**"自己造一层加密":没有可信密钥来源时,密钥只能和密文放在同一台机器
// (同目录、同 uid、同一份备份)上 ⇒ 那只是安全剧场,还会多出一份"以为已经加密"的错觉。
// 真正的加固路径是把密钥交给内核/桌面密钥环(如 Secret Service / TPM),那是独立的
// 产品决策,不在本批次;本包把这件事**写在这里**,而不是假装等价。
//
// # 秘密纪律(逐条)
//
//   - token / virtualKey / 授权码 code / PKCE verifier **绝不**进日志(日志只写:相对路径、
//     状态码、耗时、错误码、端口、布尔量、百分比;见 logCall 与各调用点)。
//   - token / virtualKey **绝不**进 HTTP 响应:api 层只暴露非秘密状态(是否已登录、
//     打码手机号、到期时间、配额数字、模型名、基址)。见 StatusView。
//   - 秘密**绝不**进 URL:token 只进 Authorization 头;verifier 只在兑换请求体里。
//   - 秘密**绝不**进 CCGSL_Config.json(该文件 0644,且 MCP 可整份读取)。
//
// # 两条完成登录的路径(回环回调 / 粘贴回调地址)
//
// ① **回环回调**(移植自桌面端,见 loopback.go 的 B1–B12):系统浏览器 + 本机 127.0.0.1 上的
// 临时端口监听。它成立的前提是"浏览器跑在面板主机上"。
//
// ② **粘贴回调地址/授权码**(方案 C,见 paste.go 与 Service.CompleteLoginWithPaste):
// 面板是 WEB 应用,运维的浏览器通常在**另一台**机器上,而 redirect_uri 是写死的
// `http://127.0.0.1:<本次端口>/callback`(登录服务只认这个形状:
// ccgsl-cloudsave/internal/passport/authorization.go:165-206)⇒ 登录成功后浏览器会导航到
// **用户自己电脑**的回环地址,那里没有监听者 = 回调一个字节都到不了面板。
// 但授权码就在地址栏里:把它(或整条地址)粘回来,面板用**自己记下的** redirect_uri 原文 +
// 内存里的 PKCE verifier 走**同一条**兑换即可完成登录 —— **服务端零改动**。
//
//	回环等待超时**不再**丢掉会话(旧行为在超时点清零 verifier):会话转入
//	`phase=paste_available`,并有一段自己的截止时间(`Cloud.pasteLoginTimeoutSec` /
//	`CCGSL_CLOUD_PASTE_TIMEOUT_SEC`,默认 300s)。授权码本身 TTL ≤ 60s
//	(authorization.go:36),界面必须照实说清"要尽快粘"。
//
// PKCE verifier / state 的内存驻留上界 = `LoginTimeout + PasteTimeout`(两个时限都在会话
// 开始时一次算好):默认 180s + 300s = **480s(8 分钟)**;配置夹取的下界 1s + 30s = 31s,
// 上界 900s + 1800s = **2700s(45 分钟)** —— 这是"面板愿意拿着秘密等多久"的硬上界,
// 会话一旦收尾(成功 / 失败 / 取消 / 窗口到点)立刻覆写清零(见 zeroSession)。
//
// 两条路径共享同一条纪律:state 常数时间比对;每次登录最多一次**成功**兑换(绝不自动重试 ——
// 失败后会话留活,重粘同一个码只会再发一次请求(仍受尝试次数上限约束),而服务端的码
// "先消耗再校验",不可能换来第二张令牌);code/verifier 用完即弃;`redirect_uri` 永远是
// 会话里那条原文,绝不取自用户输入。
package coreyun
