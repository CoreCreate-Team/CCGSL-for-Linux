package api

// restart.go 实现「在网页里点一下就重启」(设置页「重启应用」、更新完成后的「立即重启生效」)。
//
// 自更新只把**新二进制**换到规范安装路径上,内核持的仍是旧 inode 的映像,所以必须重启才能生效;
// 而"重启"不必由运维在终端里敲 systemctl restart —— 进程可以自己重执行(syscall.Exec / execve):
//
//	execve(2) 会重新从磁盘读取该路径 → 自然加载更新后的新二进制;
//	PID 不变 → systemd(Type=simple)不认为服务掉过,也不会触发依赖抖动与 RestartSec 等待。
//
// 更进一步:把监听 socket 通过 CCGSL_RESTART_FD 交接给新映像(见 RestartListener),
// execve 前不关监听 → 端口全程不断开,停机时间接近 0。
//
// 交接**只在"目标映像与本进程正在运行的映像是同一份构建"时发生**(内容 sha256 相同,
// 见 restart_image.go):把 fd 交给一个不认这套协议的旧映像,对方会忽略它又去 bind 同一个
// 端口 → EADDRINUSE → 起来就退(有 systemd 时靠 RestartSec 才捞回来)。这个判据必须是
// 不可伪造的字节级比较 —— "目标里有没有 CCGSL_RESTART_FD 字符串"只是启发式,append 4 字节
// 就能骗过去,不能作为授权依据。
//
// 重启目标的判定与「更新后未重启就不能再更新」用的是同一份判据(updater.RestartTarget,
// 它内部就是 updater 的 pendingRestartExe):进程以 <规范路径>.old 身份在跑时,重启 exec 的是
// 规范路径上的**新**二进制;重启后 os.Executable() 回到规范路径,那条防护自然解除。
//
// 策略优先级(逐级降级,任何一级失败都要把可读原因回给界面/写进状态,绝不静默消失):
//
//	① re-exec        : syscall.Exec(规范路径) —— PID 不变、systemd 无感知;配合监听交接停机≈0。
//	② systemd-exit   : 由 systemd 托管且单元的 Restart= 策略允许时,退出(非 0,让 on-failure
//	                   也生效)由 systemd 拉起;代价是 RestartSec 的等待(本仓库生成的单元是 5s)。
//	③ spawn          : 没有 systemd(裸进程)时,派生子进程(setsid 脱离会话)并确认它真的起来了,
//	                   父进程才退出 —— 不允许留下"父进程退了、子进程没起来"的服务。
//
// 兜底策略只在上一级**运行期真的失败**时才尝试;能提前判定不可能成功的(目标不存在/
// 不可执行)直接对请求回 400 与可读原因,不会先回 200 再把服务弄丢。

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/auth"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/updater"
)

const (
	// restartFDEnv 是「上一代进程交接过来的监听 socket fd」的环境变量名。
	// 取值是 fd 号(不假定一定是 3:re-exec 路径上是 dup 出来的任意 fd)。
	restartFDEnv = "CCGSL_RESTART_FD"
	// restartFromEnv 记录交接方(上一代进程)PID,只用于日志与界面上的一句证据。
	restartFromEnv = "CCGSL_RESTART_FROM_PID"
	// restartReadyEnv 是裸进程兜底(spawn)路径的就绪管道写端 fd:
	// 子进程开始服务后写一行 "ready",父进程据此确认新进程真的起来了再退出。
	restartReadyEnv = "CCGSL_RESTART_READY_FD"

	// restartDelayDefault 是「先回 200、再动手」之间的延迟:让响应先发完,
	// 前端才能显示"正在重启"而不是看到连接被重置。
	restartDelayDefault = 400 * time.Millisecond
	// restartSpawnTimeout 是 spawn 路径等待子进程就绪的上限。
	restartSpawnTimeout = 3 * time.Second
	restartIdle         = "idle"      // 本次进程还没有重启记录
	restartScheduled    = "scheduled" // 已回 200,正在执行重启
	restartFailed       = "failed"    // 重启没成功(进程仍在服务,原因见 error)
)

// 进程身份:re-exec 后 PID 不变,所以 PID 不能当"是否重启过"的判据,instanceID 才是。
var (
	instanceID       = newInstanceID()
	instanceBootAt   = time.Now()
	restartedFromPID = strings.TrimSpace(os.Getenv(restartFromEnv))

	// 监听 socket 的交接状态(由 main 通过 RestartListener 注入)。
	listenerMu        sync.Mutex
	restartLn         net.Listener
	listenerInherited bool
	// handoffFD 是当前为交接准备的 dup fd(见 restart_sys_unix.go 的 handoffListenerFD);
	// handoffFile 是同一枚 fd 的 os.File 包装,必须保引用 —— 否则 GC 的 finalizer 可能在
	// fork/exec 之前把它关掉,交接就白做了。
	handoffFD   int
	handoffFile *os.File
)

// 单测注入点。
var (
	// restartDelay 是「先回 200 再动手」的延迟,单测里调小。
	restartDelay = restartDelayDefault
	// restartReadyGrace 是子进程开始 Serve 后回报就绪前的短暂等待(单测里调小)。
	restartReadyGrace = 200 * time.Millisecond
	// restartTargetFn 决定重启目标(默认走 updater 的判据)。
	restartTargetFn = updater.RestartTarget
	// execImageFn / spawnImageFn / systemdRestartFn 是三条策略的注入点。
	execImageFn      = execImage
	spawnImageFn     = spawnDetached
	systemdRestartFn = systemdRestartUnit
	// restartFallbacksFn 是降级链的注入点(单测需要与环境无关的固定链)。
	restartFallbacksFn = restartFallbacks
	// exitFn 是"退出进程"的注入点(systemd-exit 策略)。
	exitFn = os.Exit
	// runningServerNames 列出正在运行的服务器名(测试可替换)。
	runningServerNames = func(h *Handler) []string {
		if h == nil || h.svc == nil {
			return nil
		}
		names := []string{}
		for _, s := range h.svc.List() {
			if s.Running {
				names = append(names, s.Name)
			}
		}
		return names
	}
)

// newInstanceID 生成一个进程映像标识(随机 8 字节十六进制;取不到随机数就退回时间戳)。
func newInstanceID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 16)
}

// ---------- 监听 socket 的交接 ----------

// RestartListener 返回主服务的监听器:若上一代进程交接了监听 socket(重启路径),
// 直接复用它 —— 端口全程不断开;否则自己监听 addr。
//
// main 必须在监听之前调用它,并用返回的监听器去 Serve(不要再用 http.ListenAndServe,
// 否则交接过来的 socket 会被丢掉,新进程还会去抢同一个端口)。
func RestartListener(addr string) (net.Listener, error) {
	if fdText := strings.TrimSpace(os.Getenv(restartFDEnv)); fdText != "" {
		fd, err := strconv.Atoi(fdText)
		if err == nil && fd > 0 {
			// 只认一次:交接来的 fd 属于"这一次启动",用掉就从进程环境里去掉,
			// 免得后面 spawn 的新进程拿着一枚已经关掉的 fd。
			_ = os.Unsetenv(restartFDEnv)
			if f := os.NewFile(uintptr(fd), "ccgsl-listener"); f != nil {
				if ln, ferr := net.FileListener(f); ferr == nil {
					// net.FileListener 会 dup 一份(fd 归它所有),原 fd 可以关掉。
					_ = f.Close()
					if restartedFromPID != "" {
						log.Printf("[restart] 已沿用上一代进程(pid %s)交接的监听 socket,端口未中断", restartedFromPID)
					}
					return trackRestartListener(ln, true), nil
				} else {
					log.Printf("[restart] 交接来的监听 socket(fd %d)无法恢复(%v),改为自行监听 %s", fd, ferr, addr)
				}
			}
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if restartedFromPID != "" {
		log.Printf("[restart] 未能沿用交接的监听 socket,已自行监听 %s", addr)
	}
	return trackRestartListener(ln, false), nil
}

// trackRestartListener 记住监听器(供下一次重启交接),并记录本次是否复用了交接来的 socket。
func trackRestartListener(ln net.Listener, inherited bool) net.Listener {
	listenerMu.Lock()
	restartLn = ln
	listenerInherited = inherited
	listenerMu.Unlock()
	return ln
}

// NotifyRestartReady 通知上一代进程「新进程已经开始服务」(只有 spawn 兜底路径需要)。
// 由 main 在开始 Serve 之后调用;没有 CCGSL_RESTART_READY_FD 时什么也不做。
func NotifyRestartReady() {
	fdText := strings.TrimSpace(os.Getenv(restartReadyEnv))
	if fdText == "" {
		return
	}
	fd, err := strconv.Atoi(fdText)
	if err != nil || fd <= 0 {
		return
	}
	_ = os.Unsetenv(restartReadyEnv)
	go func() {
		// Serve 已经起来了:稍等一下再回报,避免"刚 accept 就被上一代判成功"。
		time.Sleep(restartReadyGrace)
		f := os.NewFile(uintptr(fd), "ccgsl-restart-ready")
		if f == nil {
			return
		}
		_, _ = f.Write([]byte("ready\n"))
		_ = f.Close()
	}()
}

// detectHandoffSupport 判断目标可执行文件是不是"与本进程同一份构建"(交接授权判据)。
//
// 判据本身在 restart_image.go(handoffVerdictFor,内容 sha256 逐字节比较)。这里只留一层
// 便于日志与单测的薄封装:返回 (是否允许交接, 可读理由)。
//
// 为什么必须保守 —— 把监听 fd 交给一个不认识这套协议的旧映像,对方会忽略这个 fd、又去 bind
// 同一个端口:端口已被自己继承的 fd 占着 → EADDRINUSE → 起来就退。有 systemd 时靠 Restart=
// 还能捞回来(代价是 RestartSec 那几秒),裸进程场景就直接留下一具尸体。
// 宁可退化成"端口断几十毫秒但一定起得来"。
func detectHandoffSupport(path string) (bool, string) {
	v := handoffVerdictFor(path)
	return v.Allow, v.Reason
}

// restartArgv 是 exec 新映像时用的完整参数(argv[0] 取规范路径:
// /proc/<pid>/cmdline 因此指向规范安装路径,排查"到底在跑哪个文件"时一眼可见)。
func restartArgv(target string) []string {
	return append([]string{target}, os.Args[1:]...)
}

// restartEnv 构造新映像的环境变量:去掉交接相关的旧值,再按本次交接的 fd 写入。
// fd<=0 表示不交接监听 socket(退化路径:靠 execve 关闭 CLOEXEC 的监听 fd,端口断开约 1 秒)。
func restartEnv(fd int) []string {
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, restartFDEnv+"=") || strings.HasPrefix(kv, restartFromEnv+"=") {
			continue
		}
		env = append(env, kv)
	}
	if fd > 0 {
		env = append(env, restartFDEnv+"="+strconv.Itoa(fd))
	}
	env = append(env, restartFromEnv+"="+strconv.Itoa(os.Getpid()))
	return env
}

// ---------- 能力探测(重启会怎么做) ----------

// restartPlanView 描述「这一次重启会怎么做」,同时用于:
//   - POST 的 200 响应(前端展示策略与告警);
//   - 前置判定:OK=false 时不回 200,直接把 Message 作为可读错误回给界面。
type restartPlanView struct {
	OK        bool     `json:"ok"`
	Strategy  string   `json:"strategy"` // 首选策略:reexec
	Fallbacks []string `json:"fallbacks,omitempty"`
	Target    string   `json:"target"`  // 重启时 exec 的可执行文件路径(规范路径)
	Pending   bool     `json:"pending"` // 当前进程是否为"更新前的 .old 备份"
	Handoff   bool     `json:"handoff"` // 是否能交接监听 socket(端口不断开)
	Mode      string   `json:"mode"`    // system-service | user-service | standalone
	Unit      string   `json:"unit,omitempty"`
	Message   string   `json:"message"`
	Warnings  []string `json:"warnings,omitempty"`
	// SameBuild 是交接主判据的结果:目标映像与本进程正在运行的映像内容 sha256 是否相同
	// (见 restart_image.go)。为 true 才能交接监听 socket。
	SameBuild bool `json:"same_build"`
	// HandoffReason 是交接判定的可读理由(允许与拒绝都写;界面据此如实说明停机代价)。
	HandoffReason string `json:"handoff_reason,omitempty"`
}

// restartPlanNow 采集"这次重启会怎么做"。
//
// handoff 为 true 表示调用方希望交接监听 socket;真的能不能交接由本函数判定
// (没有监听器、监听类型不支持交接时降级为"先断开端口再 exec",并给出一句告警)。
func restartPlanNow(handoff bool) restartPlanView {
	self := detectSelfUnit()
	p := restartPlanView{Strategy: "reexec", Handoff: handoff, Unit: self.Unit}
	switch {
	case self.Managed && self.Scope == scopeSystem:
		p.Mode = "system-service"
	case self.Managed && self.Scope == scopeUser:
		p.Mode = "user-service"
	default:
		p.Mode = "standalone"
	}
	p.Fallbacks = restartFallbacksFn(self)

	target, pending, err := restartTargetFn()
	if err != nil {
		p.OK, p.Strategy = false, "none"
		p.Message = "无法确定重启目标:" + err.Error() +
			"。请确认程序文件仍然存在(更新/替换可能异常结束),再重试。"
		return p
	}
	p.Target, p.Pending = target, pending
	if err := checkExecutable(target); err != nil {
		// 能提前判定不可能成功:回可读错误,而不是"先回 200 再说"。
		p.OK, p.Strategy = false, "none"
		p.Message = "重启不可能成功:目标可执行文件 " + target + " 不存在或不可执行(" + err.Error() +
			")。请先恢复/授权该文件(例如 chmod +x),再重试。"
		return p
	}
	if handoff {
		switch ln := currentRestartListener(); {
		case ln == nil:
			p.Handoff = false
			p.HandoffReason = "本进程没有可交接的监听 socket(不是主服务)。"
			p.Warnings = append(p.Warnings, "本进程没有可交接的监听 socket(不是主服务),重启期间端口会短暂断开。")
		case !supportsHandoff(ln):
			p.Handoff = false
			p.HandoffReason = "监听类型不支持交接。"
			p.Warnings = append(p.Warnings, "监听类型不支持交接,重启期间端口会短暂断开(约 1 秒)。")
		default:
			// 交接授权只看"目标与本进程运行映像是否同一构建"(内容 sha256 逐字节比较,
			// 见 restart_image.go)。判据结果与理由如实暴露在 plan 里。
			allowed, reason := detectHandoffSupport(target)
			if !allowed && pending {
				// 更新后的重启:本进程跑的是更新前的旧程序,目标路径上已经是新一轮的构建,
				// 两者必然不是同一份字节 —— 说清楚这是"保守取舍",不是判据出错。
				reason += "(当前进程仍在运行更新前的程序,重启目标上是新一轮更新的构建,两者必然不是同一份字节。)"
			}
			p.SameBuild, p.HandoffReason = allowed, reason
			if !allowed {
				// 不是同一构建(目标可能是更早的发行版,也可能被人往尾部 append 了协议字面量):
				// 把 fd 交过去,对方会忽略它又去 bind 同一个端口 → EADDRINUSE,起来就退。
				// 宁可不交接:端口断几十毫秒,但新映像**一定能起来**。
				p.Handoff = false
				p.Warnings = append(p.Warnings, reason)
			}
		}
	}

	msg := "准备重启:进程将自我重执行(syscall.Exec)加载 " + target
	if pending {
		msg = "准备重启:当前进程仍在运行更新前的程序(" + target + ".old),重启会切到规范安装路径上的新版本 " + target
	}
	switch {
	case p.Mode == "system-service":
		msg += ";由系统服务 " + self.Unit + " 托管,PID 不变、systemd 不会认为服务掉过。"
	case p.Mode == "user-service":
		msg += ";由用户单元 " + self.Unit + " 托管,PID 不变。"
	default:
		msg += ";当前是裸进程(没有 systemd 托管),PID 不会变。"
	}
	if p.Handoff {
		msg += "监听 socket 会交接给新映像,端口不断开,停机时间接近 0。"
	} else {
		// 不交接时的代价:端口断开约 20~30 毫秒(execve 关掉 CLOEXEC 的监听 fd、新映像
		// 自己重新 bind),1 秒只是保守预期。
		msg += "监听 socket 不交接(或无法交接),重启期间端口会短暂断开(实测约 20~30 毫秒;机器负载高时更长)。"
	}
	p.OK, p.Message = true, msg
	return p
}

// restartFallbacks 返回首选策略失败后还能尝试的降级动作(按顺序)。
//
// 有一条硬规矩:由 systemd 托管时**只**在 systemd 内部重启(等待 Restart= 拉起或 root 直接
// systemctl restart)。这时绝不能落回 spawn —— 那会留下一个 systemd 看不见的野进程占着端口,
// 单元却是 dead,运维按服务状态排查会彻底找不着北。
func restartFallbacks(self selfUnit) []string {
	if !self.Managed {
		return []string{"spawn"}
	}
	out := []string{}
	if systemdRunning() {
		if policy := unitRestartPolicy(self); restartPolicyRestarts(policy) {
			out = append(out, "systemd-exit")
		}
		if isRoot() {
			out = append(out, "systemctl-restart")
		}
	}
	return out
}

// unitRestartPolicy 读单元的 Restart= 策略(读不到回空串)。
func unitRestartPolicy(self selfUnit) string {
	if !systemdRunning() || self.Unit == "" {
		return ""
	}
	out, err := runSystemctl(self.Scope, "show", "-p", "Restart", "--value", self.Unit)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// restartPolicyRestarts 判断 Restart= 策略是否会在进程退出后把它拉起来。
//
// 注意 on-failure / on-abnormal 只对"非 0 退出/异常退出"生效,所以走 systemd-exit 时
// 我们**故意**用非 0 退出码 —— 否则进程退出后单元就停在 dead 上,服务再也不会回来。
// on-success / no 都不会重启,必须排除。
func restartPolicyRestarts(policy string) bool {
	switch strings.TrimSpace(policy) {
	case "always", "on-failure", "on-abnormal", "on-abort", "on-watchdog":
		return true
	}
	return false
}

// ---------- 接口 ----------

// restartSystem 处理 POST /api/system/restart:先回 200,再由应用自己完成重启。
//
// 契约(前端据此显示,不允许"点了没反应"):
//   - 需要**管理员会话**:未登录 401(Gate 已拦),非管理员 403;
//   - 有服务器正在运行 → 默认拒绝(与 /api/update/apply 同一套前置检查),
//     显式 force:true 才继续,并且会**先优雅停止**这些服务器再重启
//     (re-exec 换掉映像后,子进程会变成新进程看不见的孤儿,端口却还占着 —— 那才是真的坑);
//   - 能提前判定重启不可能成功(目标不可执行等)→ 直接回 400 + 可读原因,不假装成功;
//   - 正常路径回 200(带策略、目标路径、停机预期),延迟 restartDelay 后执行重启;
//     执行期失败会写进 GET /api/system/restart/status,进程继续服务(不会"退了没起来")。
func (h *Handler) restartSystem(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.UserFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未登录或会话已过期")
		return
	}
	if u.Role != "admin" {
		writeErr(w, http.StatusForbidden, "需要管理员权限")
		return
	}

	// 空 body 也允许(等价于默认参数)。
	var body struct {
		Force   bool  `json:"force"`
		Handoff *bool `json:"handoff"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "请求体解析失败")
		return
	}
	handoff := true
	if body.Handoff != nil {
		handoff = *body.Handoff
	}

	if names := runningServerNames(h); len(names) > 0 && !body.Force {
		writeErr(w, http.StatusBadRequest, "有服务器正在运行("+strings.Join(names, "、")+
			"),重启会中断它们。请先停止所有服务器再重启;如果确实要现在重启,请确认后重试"+
			"(会先停止这些服务器,再重启 CCGSL)。")
		return
	}
	updateState.Lock()
	updating := updateState.Status == "running"
	updateState.Unlock()
	if updating {
		writeErr(w, http.StatusBadRequest, "正在更新中,等更新完成后重启才能生效")
		return
	}
	restartState.Lock()
	busy := restartState.last.State == restartScheduled &&
		time.Since(time.Unix(restartState.last.At, 0)) < 30*time.Second
	restartState.Unlock()
	if busy {
		writeErr(w, http.StatusBadRequest, "重启已经在进行中,请稍候")
		return
	}

	plan := restartPlanNow(handoff)
	if !plan.OK {
		writeErr(w, http.StatusBadRequest, plan.Message)
		return
	}

	fromInstance := instanceID
	restartState.Lock()
	restartState.last = restartRecord{State: restartScheduled, Strategy: plan.Strategy,
		Target: plan.Target, Pending: plan.Pending, Handoff: plan.Handoff, At: time.Now().Unix(),
		FromPID: os.Getpid(), FromInstance: fromInstance, Message: plan.Message}
	restartState.Unlock()

	resp := map[string]any{
		"ok": true, "state": restartScheduled, "message": plan.Message,
		"strategy": plan.Strategy, "fallbacks": plan.Fallbacks,
		"target": plan.Target, "pending_restart": plan.Pending, "handoff": plan.Handoff,
		"same_build": plan.SameBuild, "handoff_reason": plan.HandoffReason,
		"delay_ms": restartDelay.Milliseconds(), "warnings": plan.Warnings,
		"from_pid": os.Getpid(), "from_instance": fromInstance,
	}
	writeJSON(w, resp)
	// 显式 Flush:确保 200 真的发到浏览器之后才动手(见 restartDelay 的注释)。
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	log.Printf("[restart] 已受理重启请求(策略 %s → %v,目标 %s,交接 %v),%s 后执行",
		plan.Strategy, plan.Fallbacks, plan.Target, plan.Handoff, restartDelay)

	go func() {
		time.Sleep(restartDelay)
		h.performRestart(plan, body.Force)
	}()
}

// performRestart 按优先级执行重启;只有真的换掉映像/退出才不返回。
// 全部策略失败时:写状态(前端能读到可读原因)+ 记日志,进程继续服务。
func (h *Handler) performRestart(plan restartPlanView, force bool) {
	rec := restartRecord{State: restartFailed, Strategy: plan.Strategy, Target: plan.Target,
		Pending: plan.Pending, Handoff: plan.Handoff, At: time.Now().Unix(),
		FromPID: os.Getpid(), FromInstance: instanceID}
	finish := func(msg string, err error) {
		rec.Message = msg
		if err != nil {
			rec.Error = err.Error()
		}
		restartState.Lock()
		restartState.last = rec
		restartState.Unlock()
		log.Printf("[restart] 重启未能完成:%s(已尝试:%v)", msg, rec.Steps)
	}

	// 显式强制的场景:先把正在运行的服务器停掉,避免换映像后留下无人跟踪的孤儿进程。
	if force {
		if names := runningServerNames(h); len(names) > 0 {
			h.svc.Shutdown()
			rec.Steps = append(rec.Steps, "已先停止正在运行的服务器:"+strings.Join(names, "、"))
		}
	}

	// 策略 ①:自我重执行(execve)。PID 不变、systemd 无感知;交接监听 socket 时端口不断开。
	fd := 0
	if plan.Handoff {
		// 交接前**复核判据**:plan 是几百毫秒前算的,目标文件可能在这之后被换掉。
		// 授权只认"此刻目标与本进程运行映像是否同一份字节"(见 restart_image.go);
		// 复核不通过不是错误 —— 照样重启,只是退化到"端口断几十毫秒"的保守路径。
		if v := handoffVerdictFor(plan.Target); !v.Allow {
			rec.Steps = append(rec.Steps, "监听 socket 交接复核未通过("+v.Reason+"),改为不交接")
			log.Printf("[restart] 监听 socket 交接复核未通过:%s", v.Reason)
		} else if nfd, err := handoffListenerFD(); err != nil {
			rec.Steps = append(rec.Steps, "监听 socket 交接失败("+err.Error()+"),改为不交接")
			log.Printf("[restart] 监听 socket 交接失败(%v):重启期间端口会短暂断开", err)
		} else {
			fd = nfd
		}
	}
	if err := execImageFn(plan.Target, restartArgv(plan.Target), restartEnv(fd)); err != nil {
		rec.Steps = append(rec.Steps, "re-exec 失败:"+err.Error())
	} else {
		return // 不可达:execve 成功就不会回到这里
	}

	// 策略 ②:交给 systemd 拉起。
	for _, fb := range plan.Fallbacks {
		switch fb {
		case "systemd-exit":
			msg, err := systemdRestartFn(detectSelfUnit(), "")
			if err != nil {
				rec.Steps = append(rec.Steps, "systemd-exit 失败:"+err.Error())
				continue
			}
			if msg != "" {
				rec.Steps = append(rec.Steps, msg)
			}
			return // 即将退出:由 systemd 拉起新映像
		case "systemctl-restart":
			msg, err := systemdRestartFn(detectSelfUnit(), "restart")
			if err != nil {
				rec.Steps = append(rec.Steps, "systemctl restart 失败:"+err.Error())
				continue
			}
			if msg != "" {
				rec.Steps = append(rec.Steps, msg)
			}
			return // systemd 会结束本进程并重新拉起
		case "spawn":
			if err := spawnImageFn(plan.Target, restartArgv(plan.Target)); err != nil {
				rec.Steps = append(rec.Steps, "spawn 失败:"+err.Error())
				continue
			}
			return // 子进程已确认就绪:本进程退出
		}
	}

	finish("重启没有成功,服务仍在以旧进程运行。已尝试:"+strings.Join(rec.Steps, ";"), nil)
}

// restartStatus 处理 GET /api/system/restart/status:只读,回上一次重启的结果与当前能力。
//
// 前端在"点了重启但服务又用**同一个实例**回来了"时读它,把失败原因显示出来 ——
// 没有这条信息,用户只会看到"重启似乎没生效"。
func (h *Handler) restartStatus(w http.ResponseWriter, r *http.Request) {
	restartState.Lock()
	last := restartState.last
	restartState.Unlock()
	writeJSON(w, map[string]any{
		"state": last.State, "strategy": last.Strategy, "target": last.Target,
		"pending_restart": last.Pending, "handoff": last.Handoff,
		"message": last.Message, "error": last.Error, "steps": last.Steps,
		"at": last.At, "from_pid": last.FromPID, "from_instance": last.FromInstance,
		"instance_id": instanceID, "pid": os.Getpid(),
		"started_at":         instanceBootAt.Unix(),
		"listener_inherited": listenerInherited, "restarted_from": restartedFromPID,
		"plan": restartPlanNow(true),
	})
}

// restartRecord 是上一次重启的结果(前端只读它来给出可读失败原因)。
type restartRecord struct {
	State        string   `json:"state"`
	Strategy     string   `json:"strategy"`
	Target       string   `json:"target"`
	Pending      bool     `json:"pending_restart"`
	Handoff      bool     `json:"handoff"`
	Message      string   `json:"message"`
	Error        string   `json:"error,omitempty"`
	Steps        []string `json:"steps,omitempty"`
	At           int64    `json:"at,omitempty"`
	FromPID      int      `json:"from_pid,omitempty"`
	FromInstance string   `json:"from_instance,omitempty"`
}

var restartState = struct {
	sync.Mutex
	last restartRecord
}{last: restartRecord{State: restartIdle, Message: "本次进程还没有重启记录。"}}

// systemdRestartUnit 走 systemd 重启:mode 为 "" 时退出进程由 Restart= 拉起,
// 为 "restart" 时执行 systemctl restart <unit>。
//
// 返回 (说明, 错误);成功时不返回(进程即将被 systemd 结束)。
func systemdRestartUnit(self selfUnit, mode string) (string, error) {
	if !systemdRunning() {
		return "", errors.New("这台机器没有运行 systemd")
	}
	if !self.Managed || self.Unit == "" {
		return "", errors.New("本进程不由 systemd 托管")
	}
	if mode == "restart" {
		out, err := runSystemctl(self.Scope, "restart", self.Unit)
		if err != nil {
			return "", errors.New("systemctl restart " + self.Unit + " 失败: " + firstLine(out))
		}
		return "已执行 systemctl restart " + self.Unit, nil
	}
	policy := unitRestartPolicy(self)
	if !restartPolicyRestarts(policy) {
		return "", errors.New("单元 " + self.Unit + " 的 Restart=" + policyOrNone(policy) + " 不会在退出后拉起服务")
	}
	log.Printf("[restart] 退出本进程(退出码 1,让 Restart=%s 生效),由 systemd 拉起新映像", policy)
	// 非 0 退出码:on-failure / on-abnormal 只对非 0 退出生效;用 0 退出会让单元停在 dead 上。
	exitFn(1)
	return "", errors.New("os.Exit 未生效")
}

// policyOrNone 把空的 Restart 策略显示成 none(读不到单元属性时)。
func policyOrNone(policy string) string {
	if strings.TrimSpace(policy) == "" {
		return "none"
	}
	return policy
}

// spawnHandoffFD 决定 spawn 兜底路径要不要把监听 socket 交给子进程(0 = 不交接)。
//
// 判据与 re-exec 路径**完全同一条**(见 restart_image.go):只有"目标与本进程正在运行的映像
// 是同一份字节"才交接。裸进程场景下父进程必须先确认子进程起来了才退出,而子进程在父进程
// 还占着端口时**必须**靠继承来的 fd 才能服务 —— 所以把 fd 交给一个陌生映像是纯粹的害处:
// 对方会忽略这枚 fd、又去 bind 同一个端口 → 起来就退,而父进程可能正好把它当成"起来了"。
func spawnHandoffFD(target string) int {
	if v := handoffVerdictFor(target); !v.Allow {
		log.Printf("[restart] spawn 兜底不交接监听 socket(子进程将自行监听):%s", v.Reason)
		return 0
	}
	fd, err := handoffListenerFD()
	if err != nil {
		log.Printf("[restart] spawn 兜底取不到可交接的监听 socket(%v):子进程将自行监听", err)
		return 0
	}
	return fd
}

// spawnDetached 派生一个脱离会话的子进程(setsid),并确认它真的起来了再让父进程退出。
//
// 监听 socket 通过 ExtraFiles 交给子进程(子进程里是 fd 3),就绪确认走一根管道:
// 支持该协议的二进制会写 "ready";不支持的旧二进制则退回"子进程是否还活着"的判定。
func spawnDetached(target string, argv []string) error {
	cmd := exec.Command(target, argv[1:]...)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	// 新会话:父进程退出、终端关闭都不会把子进程带走。
	cmd.SysProcAttr = detachSysProcAttr()

	// 监听 socket 走 ExtraFiles:第 i 项在子进程里是 fd 3+i,所以环境变量要按实际下标算。
	// fd 的**授权判据与 re-exec 路径同一条**(目标与本进程同一构建,见 restart_image.go):
	// 交给一个不认这套协议的映像,它会忽略这枚 fd 又去 bind(端口还在父进程手里)→ 起来就退,
	// 而父进程可能正好把它当成"起来了"而退出 —— 裸进程场景就留下一具尸体。
	env := restartEnv(0)
	if fd := spawnHandoffFD(target); fd > 0 {
		f := os.NewFile(uintptr(fd), "ccgsl-listener")
		handoffFile = f // 保引用:这一枚 fd 在 Start 之前不能被 GC 关掉
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
		env = restartEnv(3 + len(cmd.ExtraFiles) - 1)
	}
	readyR, readyW, err := os.Pipe()
	if err == nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, readyW)
		env = append(env, restartReadyEnv+"="+strconv.Itoa(3+len(cmd.ExtraFiles)-1))
		defer func() {
			_ = readyW.Close()
			_ = readyR.Close()
		}()
	}
	cmd.Env = env

	if err := cmd.Start(); err != nil {
		return err
	}
	ready := false
	if readyR != nil {
		_ = readyR.SetReadDeadline(time.Now().Add(restartSpawnTimeout))
		buf := make([]byte, 16)
		if n, _ := readyR.Read(buf); n > 0 && strings.HasPrefix(strings.TrimSpace(string(buf[:n])), "ready") {
			ready = true
		}
	}
	if !ready && processAlive(cmd.Process) {
		// 老二进制不会写就绪信号:只要它活过了等待窗口,就按"起来了"处理(交给用户日志排查)。
		log.Printf("[restart] 子进程未回报就绪信号,但进程仍存活(pid %d):按已启动处理", cmd.Process.Pid)
		ready = true
	}
	if !ready {
		werr := cmd.Wait() // 子进程已经不在了:取退出原因当可读错误
		return fmt.Errorf("子进程 %s 启动后立即退出(%v);请检查端口是否被占用与程序日志", target, werr)
	}
	log.Printf("[restart] 已派生子进程(pid %d)接管服务,本进程退出", cmd.Process.Pid)
	if err := cmd.Process.Release(); err != nil {
		return err
	}
	exitFn(0)
	return errors.New("os.Exit 未生效")
}
