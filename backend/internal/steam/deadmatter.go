package steam

import (
	"fmt"
	"path/filepath"
	"strings"
)

const (
	deadMatterAppID      = "2584780"
	deadMatterExecutable = "DeadMatterServer.exe"
	deadMatterOldPath    = "DeadMatter/Binaries/Win64/DeadMatterServer-Win64-Test.exe"
)

// deadMatterProtonTarget recognizes the stock Proton command without touching
// custom launchers or executables.
func deadMatterProtonTarget(program string, args []string) string {
	if launcherOf(program) != "proton" || len(args) < 2 || args[0] != "run" {
		return ""
	}
	return strings.TrimPrefix(args[1], "./")
}

func deadMatterExecutableError() error {
	return fmt.Errorf("Dead Matter 部署未完成：服务器目录缺少有效的 Windows 启动程序 %s，请重新部署", deadMatterExecutable)
}

func checkDeadMatterLaunch(dir string, plan *LaunchPlan) {
	target := deadMatterProtonTarget(plan.Program, plan.Args)
	if target != deadMatterOldPath && target != deadMatterExecutable {
		return
	}
	if target == deadMatterOldPath && hasWindowsExecutable(filepath.Join(dir, target)) {
		return // An older branch can still provide its original executable.
	}
	newTarget := deadMatterExecutable
	if !hasWindowsExecutable(filepath.Join(dir, newTarget)) {
		if target == deadMatterExecutable && hasWindowsExecutable(filepath.Join(dir, deadMatterOldPath)) {
			newTarget = deadMatterOldPath
		} else {
			plan.NeedRedeploy = true
			plan.Reason = deadMatterExecutableError().Error()
			plan.Notes = append(plan.Notes, plan.Reason)
			return
		}
	}
	if target == newTarget {
		return
	}
	plan.Args[1] = "./" + newTarget
	plan.ArgsChanged = true
	plan.Notes = append(plan.Notes, "Dead Matter 已按已安装版本选用启动程序 "+newTarget)
}
