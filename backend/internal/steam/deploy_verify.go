// 部署产物校验与 SteamCMD 运行环境自检。
//
// 部署产物的判据:
//   - appmanifest_<appid>.acf 不存在 → 部署失败(steamcmd 可能 0 退出但没下载);
//   - 安装目录里除 steamcmd 自产文件外没有任何内容 → 部署失败(0 mounted depots)。
//
// Linux 专有的一条:SteamCMD 本体是 i386 程序,缺 32 位运行库时 `steamcmd.sh` 会以
// `cannot execute: required file not found` + exit 127 立刻失败 —— 「文件存在」不代表能跑。
package steam

import (
	"context"
	"debug/pe"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// linuxLoaderPaths 是 32 位 ELF 加载器的常见位置(Debian/Ubuntu 装 lib32gcc-s1 后出现)。
var linuxLoaderPaths = []string{"/lib/ld-linux.so.2", "/lib32/ld-linux.so.2", "/usr/lib32/ld-linux.so.2"}

// verifyInstallArtifacts 校验 app_update 是否真的把服务端装下来了。
// 返回 nil 表示产物齐全;否则返回给用户看的中文原因。
func verifyInstallArtifacts(dir, appid string) error {
	acf := filepath.Join(dir, "steamapps", "appmanifest_"+appid+".acf")
	if st, err := os.Stat(acf); err != nil || st.IsDir() {
		return fmt.Errorf("部署未完成:SteamCMD 已退出但没有生成 %s。"+
			"请检查 AppID 是否正确、该游戏是否支持匿名下载,或查看上方部署日志", acf)
	}
	if !installHasGameFiles(dir) {
		return fmt.Errorf(emptyInstallHint, appid)
	}
	return nil
}

// Some cards need a game-specific artifact to distinguish a server install from an
// unrelated branch, a base SDK, or a directory without the launch executable.
func verifyGameVariant(dir string, game Game, branch string) error {
	hasFile := func(relativePath string) bool {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(relativePath)))
		return err == nil && info.Mode().IsRegular() && info.Size() > 0
	}
	switch {
	case game.Key == "egg-rising-world-java" && game.AppID == "339010":
		if !hasFile("server.jar") {
			return fmt.Errorf("Rising World Java Legacy 缺少 server.jar，请使用 Steam 的 java 分支部署")
		}
	case game.Key == "egg-open-fortress" && game.AppID == "244310":
		if !hasFile("open_fortress/gameinfo.txt") ||
			(!hasFile("open_fortress/bin/server.so") && !hasFile("open_fortress/bin/server_srv.so")) {
			return fmt.Errorf("Steam 已下载 Source SDK，但缺少 Open Fortress 独立服务端内容，请按游戏官方指南安装至此服务器目录")
		}
	case game.Key == "egg-risk-of-rain-2" && game.AppID == "1180760" && game.WindowsInstall:
		const executable = "Risk of Rain 2.exe"
		if !hasWindowsExecutable(filepath.Join(dir, executable)) {
			return fmt.Errorf("Risk of Rain 2 部署未完成：SteamCMD 已退出，但安装目录缺少有效的 Windows 启动程序 %s。请检查部署日志及当前 Steam 分支与下载权限", executable)
		}
	case game.AppID == deadMatterAppID && deadMatterProtonTarget(game.Program, game.Args) == deadMatterExecutable:
		if !hasWindowsExecutable(filepath.Join(dir, deadMatterExecutable)) {
			if branch != "" && branch != "public" && hasWindowsExecutable(filepath.Join(dir, deadMatterOldPath)) {
				return nil
			}
			return deadMatterExecutableError()
		}
	}
	return nil
}

// hasWindowsExecutable recognizes a bounded Windows image header without
// loading the file's sections or symbol tables.
func hasWindowsExecutable(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	var dos [64]byte
	if _, err := file.ReadAt(dos[:], 0); err != nil || string(dos[:2]) != "MZ" {
		return false
	}
	peOffset := int64(binary.LittleEndian.Uint32(dos[60:]))
	var header [24]byte // Signature plus the 20-byte COFF file header.
	if peOffset < int64(len(dos)) || peOffset > info.Size()-int64(len(header)) {
		return false
	}
	if _, err := file.ReadAt(header[:], peOffset); err != nil || string(header[:4]) != "PE\x00\x00" {
		return false
	}
	machine := binary.LittleEndian.Uint16(header[4:])
	sections := int64(binary.LittleEndian.Uint16(header[6:]))
	optionalSize := int64(binary.LittleEndian.Uint16(header[20:]))
	flags := binary.LittleEndian.Uint16(header[22:])
	if sections < 1 || sections > 96 || optionalSize < 96 ||
		flags&pe.IMAGE_FILE_EXECUTABLE_IMAGE == 0 || flags&pe.IMAGE_FILE_DLL != 0 {
		return false
	}
	optionalOffset := peOffset + int64(len(header))
	const sectionSize = 40
	if sectionTableEnd := optionalOffset + optionalSize + sections*sectionSize; sectionTableEnd >= info.Size() {
		return false
	}
	var optionalPrefix [20]byte // The magic value and entry point fit in this prefix.
	if _, err := file.ReadAt(optionalPrefix[:], optionalOffset); err != nil {
		return false
	}
	magic := binary.LittleEndian.Uint16(optionalPrefix[:])
	x86 := machine == pe.IMAGE_FILE_MACHINE_I386 && magic == 0x10b
	x64 := machine == pe.IMAGE_FILE_MACHINE_AMD64 && magic == 0x20b && optionalSize >= 112
	return (x86 || x64) && binary.LittleEndian.Uint32(optionalPrefix[16:]) != 0
}

// emptyInstallHint 是「steamcmd 报告成功、但一个 depot 都没挂载」时给用户的说明。
// 三种原因(需要拥有游戏的账号 / Linux 服务端不在 public 分支 / 只有 Windows 服务端)
// 无法只从退出码或日志分辨(steamcmd 都是成功退出),所以如实并列并给出对应做法。
const emptyInstallHint = "AppID %s 下载内容为空:steamcmd 报告成功,但一个 depot 都没被挂载(0 mounted depots)。\n" +
	"可能原因与对应做法:\n" +
	"  ① 该 AppID 需要**拥有它的 Steam 账号** —— 匿名登录拿不到许可(泰拉瑞亚 105600 就是这种:它其实是「游戏本体包」)。\n" +
	"     做法:在服务器上执行 `<SteamCMD 目录>/steamcmd.sh +login <你的 Steam 账号>` 手动登录一次(需输入密码与 Steam Guard 验证码),再重新部署。\n" +
	"  ② 该 AppID 的 Linux 服务端**不在 public 分支发布** —— 需要换分支部署(恐龙岛 412680 必须在 evrima 分支:public 分支下一个字节都不下,换分支后下到 1416MB)。\n" +
	"     做法:部署时指定分支(选择该游戏的官方分支,如 evrima / experimental)。\n" +
	"  ③ 该游戏**只有 Windows 服务端** —— 需要用 Windows depot + wine/proton 启动。\n" +
	"     做法:确认系统已装 wine/proton 后,在部署时选择「安装 Windows 服务端」。"

// installHasGameFiles 判断安装目录里是否有真实游戏产物
// (steamcmd 自产的 steamapps/ 与 installscript.vdf 不算)。
func installHasGameFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		switch e.Name() {
		case "steamapps", "installscript.vdf":
			continue
		}
		return true
	}
	return false
}

// steamCmdRuntimeHint 给出「SteamCMD 跑不起来」的可执行修复命令。
func steamCmdRuntimeHint() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	return "\n在服务器上执行以下命令安装 32 位运行库后重试:\n" +
		"  dpkg --add-architecture i386 && apt-get update && apt-get install -y lib32gcc-s1\n" +
		"(Debian/Ubuntu;CentOS/RHEL 对应 glibc.i686 与 libstdc++.i686)"
}

// steamCmdRuntimeReady 检查 SteamCMD 的运行依赖是否就绪。
// Linux 上 SteamCMD 的 linux32/steamcmd 是 i386 ELF,需要 /lib/ld-linux.so.2;
// 缺少时直接给出可行动的提示,而不是等部署时报 exit status 127。
func (m *Manager) steamCmdRuntimeReady() error {
	if runtime.GOOS != "linux" {
		return nil
	}
	bin := filepath.Join(m.SteamCmdDir(), "linux32", "steamcmd")
	if _, err := os.Stat(bin); err != nil {
		return nil // 没有真实 SteamCMD 本体(替身脚本/未安装):不做这层校验
	}
	for _, loader := range linuxLoaderPaths {
		if _, err := os.Stat(loader); err == nil {
			return nil // 有 32 位加载器
		}
	}
	return fmt.Errorf("SteamCMD 无法运行:系统缺少 32 位运行库"+
		"(SteamCMD 本体是 i386 程序,需要 /lib/ld-linux.so.2)。%s", steamCmdRuntimeHint())
}

// errorText 安全地取 error 文本。
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimSpace(err.Error())
}

// steamClientSDKSources 返回可用的 steamclient.so 来源(按可靠性排序)。
//
// 64 位游戏加载 ~/.steam/sdk64/steamclient.so;32 位的对应 sdk32。
func steamClientSDKSources(dataDir, serverDir, rel string) []string {
	return []string{
		filepath.Join(dataDir, "SteamCMD", filepath.FromSlash(rel)),
		filepath.Join(serverDir, filepath.FromSlash(rel)),
	}
}

// EnsureSteamClientSDK 保证 ~/.steam/sdk64/steamclient.so(以及 32 位的 sdk32)就绪。
//
// Palworld/幸福工厂这类 UE 专服启动时要加载 Steam API,缺 steamclient.so 会刷
// `[S_API] Sys_LoadModule failed to load ... <HOME>/.steam/sdk64/steamclient.so`,
// 且服务器只能直连、无法被 Steam 大厅/好友列表发现(Palworld 官方 PalServer.sh
// 做的就是「从安装目录 linux64/ 拷到 ~/.steam/sdk64/」)。
//
// 幂等:目标已存在且非空时直接返回空串;返回非空说明表示「本次补拷了什么」。
func EnsureSteamClientSDK(dataDir, serverDir string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("无法确定 HOME 目录,跳过 steamclient.so 补拷: %v", err)
	}
	notes := []string{}
	for _, pair := range [][2]string{
		{"linux64/steamclient.so", ".steam/sdk64/steamclient.so"},
		{"linux32/steamclient.so", ".steam/sdk32/steamclient.so"},
	} {
		dst := filepath.Join(home, filepath.FromSlash(pair[1]))
		if st, serr := os.Stat(dst); serr == nil && !st.IsDir() && st.Size() > 0 {
			continue // 已就绪
		}
		src := ""
		for _, cand := range steamClientSDKSources(dataDir, serverDir, pair[0]) {
			if st, serr := os.Stat(cand); serr == nil && !st.IsDir() && st.Size() > 0 {
				src = cand
				break
			}
		}
		if src == "" {
			continue // 两个来源都没有:交给上层的依赖提示,不制造假错误
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return strings.Join(notes, ";"), err
		}
		if _, err := copyFile(src, dst); err != nil {
			return strings.Join(notes, ";"), err
		}
		notes = append(notes, fmt.Sprintf("已补拷 %s → %s", src, dst))
	}
	return strings.Join(notes, ";"), nil
}

// copySteamClientSDK 把 linux64/linux32 的 steamclient.so 复制到 ~/.steam/sdk64|sdk32
// (兼容安装 SteamCMD 时的旧调用点,实际逻辑见 EnsureSteamClientSDK)。
func (m *Manager) copySteamClientSDK(dir string) {
	_, _ = EnsureSteamClientSDK(m.dataDir, dir)
}

// warmUpSteamCmd 跑一次 `steamcmd.sh +quit` 让自更新落地,并判定是否成功;
// 输出写进安装任务的进度回调(下载自更新包时会报字节进度)。
func (m *Manager) warmUpSteamCmd(ctx context.Context, progress InstallProgress) bool {
	ctx, cancel := context.WithTimeout(ctx, steamCmdWarmUpTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "./steamcmd.sh", "+quit")
	cmd.Dir = m.SteamCmdDir()
	setProcessGroup(cmd)
	// Wait for the real exit status, even on timeout. A helper holding inherited
	// output descriptors cannot leave the warm-up stuck after the main process exits.
	cmd.WaitDelay = 2 * time.Second
	out := &logRing{}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		return false
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			// steamcmd.sh 自更新时会以 MAGIC_RESTART_EXITCODE(42) 退出并 exec 自身,
			// 走到这里说明整条链路已经跑完一轮。
			txt := strings.ToLower(out.String())
			if strings.Contains(txt, "steam needs to be online") ||
				strings.Contains(txt, "fatal error") {
				return false
			}
			return err == nil && ctx.Err() == nil
		case <-tick.C:
			// 自更新包很大,给一点进度反馈
			if progress != nil {
				progress(0, -1)
			}
		case <-ctx.Done():
			// CommandContext cancels the process group. Do not release the install
			// task's directory reservation before the process has been reaped.
			<-done
			return false
		}
	}
}

const steamCmdWarmUpTimeout = 120 * time.Second
