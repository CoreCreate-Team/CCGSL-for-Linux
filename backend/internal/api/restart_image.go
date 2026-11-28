package api

// restart_image.go —— 「目标映像与本进程是不是同一份构建」的判据:监听 socket 交接的**唯一**授权依据。
//
// 为什么需要这一层:重启时会通过环境变量 CCGSL_RESTART_FD 把一个已清掉 FD_CLOEXEC 的监听
// socket 交给新映像(见 restart.go / restart_sys_unix.go)。交错了对象的代价不是"重启失败"
// 这么轻——不认这套协议的旧映像会**忽略**这个 fd,又去 bind 同一个端口:
//
//	监听 fd 还握在自己手里 → EADDRINUSE → 旧映像起来就退
//   · systemd 托管:靠 Restart= 还能捞回来,但要等 RestartSec(约 3 秒不可用);
//	  · 裸进程:直接留下一具尸体(服务再也不回来)。
//
// 所以"能不能交接"必须由**不可伪造**的判据决定,而不是"目标映像里有没有某个字符串"。
//
// 旧判据(字符串启发式)为什么不够:协议的环境变量名是编译进 .rodata 的字面量,谁都能往
// 任何一个二进制的尾部 append 4 字节 CCGSL_RESTART_FD(ELF 尾部填充,不影响执行),把
// "目标不认识协议"的自检骗过去 —— 于是这条自检在**攻击者能写目标文件**时形同虚设。
//
// 现在的判据(字节级相等):
//
//	目标文件内容的 sha256 == 本进程**正在运行的映像**内容的 sha256
//
//   - "当前运行映像"取 /proc/self/exe:它打开的是本进程正在执行的那个 inode,即使规范路径
//     上的文件已被更新/删除,读到的也是"本进程正在跑的那份字节"(这正是要比较的东西);
//   - 内容完全相同 ⇒ 目标就是"我们自己" ⇒ 它**必然**认识交接协议(协议就是我们这段代码);
//     且 append 任何一个字节都会改变 sha256,伪造在计算上不可行;
//   - 目标读不出来 / 自身映像读不出来 / 两者不同 → 一律**不交接**(保守路径:端口断几十
//     毫秒,但新映像一定能起来)。读取失败**绝不**升级成错误或 panic:重启照常进行。
//
// 字符串标记(CCGSL_RESTART_FD 字面量)保留为**次要信号**,只用于解释结论:
//   - 它只能让判定更保守(sha 相同但读不到字面量 → 仍然拒绝,视为内部一致性问题);
//   - 它**永远不会**在没有 sha 相等的情况下授权交接。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"runtime"
)

const (
	// procSelfExe 是 Linux 上"当前进程正在执行的映像"的读取路径。
	procSelfExe = "/proc/self/exe"
	// imageScanChunk 是扫描映像时一次读入的字节数(判据只要求"读得准",不追求分块优化)。
	imageScanChunk = 128 * 1024
	// digestShow 是展示摘要时保留的十六进制前缀长度(只为了让人眼看得出"不同")。
	digestShow = 12
)

// selfImagePathFn 返回"当前运行映像"的读取路径(单测注入点:模拟自身映像不可读)。
var selfImagePathFn = runningImagePath

// runningImagePath 返回当前运行映像的读取路径。
// Linux 上是 /proc/self/exe;其它平台退回 os.Executable()(非 Unix 平台本来也不交接)。
func runningImagePath() string {
	if runtime.GOOS == "linux" {
		return procSelfExe
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return procSelfExe
}

// imageFacts 是一次读取里能得到的映像事实:内容 sha256 与是否出现协议字面量。
type imageFacts struct {
	Path   string // 读取路径(回报错误时用)
	SHA256 string // 内容摘要(十六进制小写);读取失败时为空
	Marker bool   // 是否出现 CCGSL_RESTART_FD 字面量(次要信号,不用于授权)
	Size   int64  // 读到的字节数(只用于日志/展示)
}

// handoffVerdict 是「能不能把这个监听 socket 交给目标映像」的判定结果。
//
// 只有 Allow 为 true 才允许交接;Reason 是给人看的可读理由(允许与拒绝都要能解释清楚,
// 并且要暴露在 GET /api/system/restart/status 的 plan 里)。
type handoffVerdict struct {
	Allow         bool   // 唯一结论:允许交接
	Same          bool   // 主判据:目标与当前运行映像内容 sha256 完全相同
	MarkerPresent bool   // 次要信号:目标里出现 CCGSL_RESTART_FD 字面量(可被 append 伪造)
	Reason        string // 可读理由(展示在 plan.message / plan.handoff_reason 与 warnings)
}

// handoffVerdictFor 判定 target 能否安全接管本进程的监听 socket。
//
// 主判据是"目标与本进程正在运行的映像内容 sha256 完全相同"(见本文件顶部注释)。
// 任何读取失败都按"不相同"处理(保守),而不是返回错误 —— 调用方必须能在读取失败时
// 继续完成重启。
func handoffVerdictFor(target string) handoffVerdict {
	selfPath := selfImagePathFn()
	self, selfErr := readImageFacts(selfPath)
	if selfErr != nil {
		return handoffVerdict{Reason: fmt.Sprintf(
			"无法读取当前运行映像(%s 读取失败:%v),因此无法证明目标与当前是同一构建 —— "+
				"保守起见不交接监听 socket:重启期间端口会短暂断开(实测约 20~30 毫秒)。",
			selfPath, selfErr)}
	}
	tgt, tgtErr := readImageFacts(target)
	if tgtErr != nil {
		return handoffVerdict{Reason: fmt.Sprintf(
			"无法读取重启目标映像(%s 读取失败:%v),因此无法证明目标与当前是同一构建 —— "+
				"保守起见不交接监听 socket:重启期间端口会短暂断开(实测约 20~30 毫秒)。",
			target, tgtErr)}
	}

	v := handoffVerdict{
		Same:          self.SHA256 == tgt.SHA256,
		MarkerPresent: tgt.Marker,
	}
	switch {
	case v.Same && !tgt.Marker:
		// 内容完全相同却读不到协议字面量:只可能是读取被截断/被换过。违反"宁可保守"的
		// 前提时宁可拒绝,也不去猜。
		v.Reason = fmt.Sprintf(
			"目标与当前运行映像的内容 sha256 相同(%s…)却读不到 %s 协议字面量,判据自相矛盾 —— "+
				"保守起见不交接监听 socket:重启期间端口会短暂断开(实测约 20~30 毫秒)。",
			shortDigest(self.SHA256), restartFDEnv)
	case v.Same:
		v.Allow = true
		v.Reason = fmt.Sprintf(
			"目标与当前为同一构建(内容 sha256 完全一致 %s…),可安全交接监听 socket:端口不断开。",
			shortDigest(self.SHA256))
	case v.MarkerPresent:
		// 这正是"append 字面量"的攻击形状:字面量在,但字节不同 —— 授权依据只有字节相等。
		v.Reason = fmt.Sprintf(
			"目标映像与当前运行的映像是不同构建:内容 sha256 不一致(当前 %s…,目标 %s…;目标带 %s "+
				"字面量,但字符串标记可以靠往文件尾部 append 伪造,不作为授权依据)—— "+
				"保守起见不交接监听 socket:重启期间端口会短暂断开(实测约 20~30 毫秒)。",
			shortDigest(self.SHA256), shortDigest(tgt.SHA256), restartFDEnv)
	default:
		v.Reason = fmt.Sprintf(
			"目标映像与当前运行的映像是不同构建:内容 sha256 不一致(当前 %s…,目标 %s…,目标大小 %d 字节)"+
				" —— 保守起见不交接监听 socket:重启期间端口会短暂断开(实测约 20~30 毫秒)。",
			shortDigest(self.SHA256), shortDigest(tgt.SHA256), tgt.Size)
	}
	return v
}

// readImageFacts 读一个文件,一次读取里同时得到内容 sha256 与"是否出现协议字面量"。
//
// 读取错误原样返回(调用方按保守策略处理);只读得一部分也算错误 —— 半个映像的摘要没有意义。
func readImageFacts(path string) (imageFacts, error) {
	facts := imageFacts{Path: path}
	f, err := os.Open(path)
	if err != nil {
		return facts, err
	}
	defer f.Close()

	sum := sha256.New()
	needle := []byte(restartFDEnv)
	buf := make([]byte, imageScanChunk)
	// tail 保留上一块末尾 len(needle)-1 字节:协议字面量可能正好跨在两个块之间。
	var tail []byte
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			facts.Size += int64(n)
			_, _ = sum.Write(buf[:n])
			if !facts.Marker {
				window := make([]byte, 0, len(tail)+n)
				window = append(window, tail...)
				window = append(window, buf[:n]...)
				if bytes.Contains(window, needle) {
					facts.Marker = true
				}
				keep := len(needle) - 1
				if keep < 0 {
					keep = 0
				}
				if len(window) > keep {
					window = window[len(window)-keep:]
				}
				tail = append([]byte(nil), window...)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return facts, rerr
		}
	}
	facts.SHA256 = hex.EncodeToString(sum.Sum(nil))
	return facts, nil
}

// shortDigest 把摘要截短成给人看的前缀(空摘要返回 "?")。
func shortDigest(sum string) string {
	if len(sum) > digestShow {
		return sum[:digestShow]
	}
	if sum == "" {
		return "?"
	}
	return sum
}
