package mcp

// 本文件是 mcp 工具与「任务中心后台任务注册表」之间的**消费者侧接口**。
//
// mcp 包不能 import api(api → ai → mcp 已经是一条依赖边,反向再加一条就成为环),
// 所以这里只声明 mcp 需要的消费者侧接口,由 api.Handler 实现、main.go 注入。
//
// 语义:**同步返回不变** —— RunTask 会等任务进入终态才返回,模型拿到的仍然是
// 「这一步做完后的结果」,同时用户在任务中心能看到进度、能取消。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/backup"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/bedrock"
)

// ErrTaskBusy 表示同 ID 的任务已经在运行(调用方应提示「稍后重试 / 到任务中心查看」)。
var ErrTaskBusy = errors.New("已有同名任务正在运行")

// 与 api 层共享的任务 ID 前缀:同一个 ID 才能让任务中心与「管理服务器」页的
// 后台任务徽标把 AI 发起的操作和 Web 端按钮发起的操作认成同一件事。
const (
	backupTaskPrefix        = "backup"
	bedrockCreateTaskPrefix = "bedrock-create"
)

// TaskProgress 是任务进度上报口(由 api 侧的任务句柄实现,见 api/task_runner.go)。
type TaskProgress interface {
	// Detail 更新阶段文案(不改进度)。
	Detail(msg string)
	// Progress 更新进度百分比(v<0 表示不确定态)。
	Progress(pct float64)
	// Bytes 按字节数更新进度与文案(total<=0 时只显示已处理字节,保持不确定态)。
	Bytes(msg string, received, total int64)
}

// TaskRunner 是任务注册表的消费者侧接口(api.Handler 实现,main 注入)。
type TaskRunner interface {
	// RunTask 登记一条后台任务(任务中心可见、可取消)并**等它进入终态**后返回,
	// 从而保持 MCP 工具「同步给出结果」的老语义。fn 拿到可取消的 ctx 与进度上报口,
	// 返回 (结束文案, 错误):err==nil 记为 done,ctx 被取消记为 cancelled,其余记为 failed。
	// 同 ID 任务已在运行时返回 ErrTaskBusy。
	RunTask(id, kind, title, server, detail string,
		fn func(ctx context.Context, p TaskProgress) (string, error)) (string, error)
}

// SetTaskRunner 注入任务注册表(见文件头的接线说明);传 nil 则退化为同步直跑。
func (s *Server) SetTaskRunner(r TaskRunner) { s.tasks = r }

// taskRunner 返回已注入的任务注册表(nil = 未接线,调用方退化为同步直跑)。
func (s *Server) taskRunner() TaskRunner { return s.tasks }

// taskID 生成按服务器区分的任务 ID(与 api 侧 taskKey 同一约定:
// backup-<服务器名> / bedrock-create-<服务器名>);两边必须一致,否则前端与
// 「管理服务器」页的徽标会把同一次操作看成两件事。
func taskID(prefix, server string) string {
	if server == "" {
		return prefix
	}
	return prefix + "-" + server
}

type nopProgress struct{}

func (nopProgress) Detail(string)              {}
func (nopProgress) Progress(float64)           {}
func (nopProgress) Bytes(string, int64, int64) {}

func mbText(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// backupResult 描述一次备份的**两个落点**(产品决定 2026-09-24):
//   - archive:数据目录 Backups/ 里的正本 —— 面板的备份列表(GET /api/backups →
//     backup.List)只扫这个目录,正本必须留在那里,否则用户会以为备份"消失了";
//   - dest:交付给调用方的路径(没给 dest 时与 archive 相同);
//   - delivery:dest 是怎么拿到的 —— "none"(没给 dest)/"same"(dest 就是正本)/
//     "hardlink"(同文件系统硬链接,不额外占空间)/"copy"(硬链接不可用时的复制回退)。
type backupResult struct {
	archive  string
	dest     string
	delivery string
}

// linkFile 是硬链接实现(os.Link)。声明成变量是为了让单测能注入「链接不可用」
// (跨文件系统 / 目标文件系统不支持硬链接)的失败,而不必在 CI 里准备第二个文件系统。
var linkFile = os.Link

// 返回值里 archive 是备份文件的绝对路径(与改动前 backup.Create/CreateSaves 一致)。
// 有注册表时**等备份跑完**才返回 —— MCP 的同步返回语义不变;没有注册表(单测)时
// 直接同步跑,行为与改动前逐字节一致。
//
// destPath 是桌面契约 backup_server / backup_server_saves 的 dest 参数(目标 zip 路径):
//   - 空:与改动前完全一致,落 <dataDir>/Backups/<名字-时间戳>.zip;
//   - 给了文件路径:照常打包到 Backups/(进度/取消语义都不变),**正本留在 Backups/**
//     (面板仍能看到这次备份),再往 dest 交付一份:同文件系统用硬链接,链接不可用
//     (跨文件系统/目标不支持硬链接/同名文件已存在)时退化为复制 —— 任何一种情况下
//     都不再删正本。给了目录时按目录 + 自动文件名落地。
func (s *Server) backupWithTask(ctx context.Context, name string, saves bool, destPath string) (backupResult, error) {
	serverDir, release, err := s.svc.AcquireDirectoryOperation(name, "AI 备份服务器")
	if err != nil {
		return backupResult{}, err
	}
	defer release()
	if strings.TrimSpace(destPath) != "" {
		_, releaseDestination, err := s.svc.AcquireDirectoryPathOperation(destPath, "交付备份文件")
		if err != nil {
			return backupResult{}, err
		}
		defer releaseDestination()
	}
	at := time.Now()
	title := "备份服务器 " + name
	if saves {
		// api 层「备份存档」的标题用词,保持一致(存档备份在任务中心看起来是同一类任务)。
		title = "备份存档 " + name
	}
	var res backupResult
	run := func(ctx context.Context, p TaskProgress) (string, error) {
		prog := func(done, total int64, _ string) {
			if total > 0 {
				p.Progress(float64(done) * 100 / float64(total))
				p.Detail(fmt.Sprintf("正在打包 %s / %s", mbText(done), mbText(total)))
				return
			}
			p.Detail(fmt.Sprintf("正在打包 %s", mbText(done)))
		}
		var err error
		var archive string
		if saves {
			// 与桌面版一致:存档备份 = 整包备份的另一份命名(«…-saves-…zip»),
			// 不改成只打世界目录 —— 那会改变这条工具产物的大小与内容。
			archive, err = backup.CreateAt(ctx, serverDir, s.cfg.Dir, name+"-saves", at, prog)
		} else {
			archive, err = backup.CreateAt(ctx, serverDir, s.cfg.Dir, name, at, prog)
		}
		if err != nil {
			return "", err
		}
		res = backupResult{archive: archive, dest: archive, delivery: "none"}
		if strings.TrimSpace(destPath) != "" {
			delivered, mode, derr := deliverBackup(archive, destPath)
			if derr != nil {
				return "", derr
			}
			res.dest, res.delivery = delivered, mode
		}
		return "已备份: " + filepath.Base(res.dest), nil
	}
	if r := s.taskRunner(); r != nil {
		if _, err := r.RunTask(taskID(backupTaskPrefix, name), "backup", title, name,
			"正在扫描服务器目录…", run); err != nil {
			return backupResult{}, err
		}
		return res, nil
	}
	if _, err := run(ctx, nopProgress{}); err != nil {
		return backupResult{}, err
	}
	return res, nil
}

// deliverBackup 把刚打好的备份**再交付一份**到 dest(桌面 dest 语义:目标 zip 的路径),
// 而 produced(数据目录 Backups/ 里的正本)**原样保留** —— 面板的备份列表扫的就是
// Backups/,移动/删除正本会让用户在界面上看不到这次备份。
//
// dest 若是已存在的目录(或以分隔符结尾),按目录 + 原文件名落地。
// 交付方式:同文件系统用 os.Link(硬链接,瞬时、不额外占空间);链接失败
// (EXDEV 跨文件系统、目标文件系统不支持硬链接、同名文件已存在……)退化为复制。
// 返回 (交付路径, "same"|"hardlink"|"copy", error)。
func deliverBackup(produced, dest string) (string, string, error) {
	target := filepath.Clean(strings.TrimSpace(dest))
	if target == "" {
		return produced, "none", nil
	}
	if st, err := os.Stat(target); err == nil && st.IsDir() {
		target = filepath.Join(target, filepath.Base(produced))
	}
	if target == filepath.Clean(produced) {
		return produced, "same", nil // 调用方点名的就是正本自己:无需二次交付
	}
	if dir := filepath.Dir(target); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", "", fmt.Errorf("无法创建目标目录 %s: %w", dir, err)
		}
	}
	// 硬链接失败不是错误:跨文件系统、目标文件系统不支持硬链接(如部分网络盘/FAT)、
	// 同名文件已存在都会失败 —— 这些情况一律回退到复制,正本始终留在 Backups/。
	if err := linkFile(produced, target); err == nil {
		return target, "hardlink", nil
	}
	if err := copyFile(produced, target); err != nil {
		return "", "", fmt.Errorf("把备份交付到 %s 失败: %w(正本仍在 %s)", target, err, produced)
	}
	return target, "copy", nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

// prepareBedrockServer 下载 Mojang BDS 压缩包并解压成服务器目录,同时把这次建服
// 登记进任务中心(kind=install,id=bedrock-create-<服务器名>,与 Web 端建基岩版服
// 同一个 ID)。返回时目录已就绪(老语义不变),过程在任务中心可见、可取消。
func (s *Server) prepareBedrockServer(ctx context.Context, name, version, source string) (map[string]any, error) {
	var out map[string]any
	run := func(ctx context.Context, p TaskProgress) (string, error) {
		res, err := bedrock.PrepareServerDirWithProgress(ctx, s.cfg.Dir, s.svc.Dir(name), version, source,
			func(received, total int64) { p.Bytes("正在下载…", received, total) },
			func(msg string) { p.Detail(msg) })
		if err != nil {
			return "", err
		}
		out = res
		return fmt.Sprintf("基岩版服务端已就绪(%v)", res["bedrock_version"]), nil
	}
	if r := s.taskRunner(); r != nil {
		if _, err := r.RunTask(taskID(bedrockCreateTaskPrefix, name), "install",
			"创建基岩版服务器 "+name, name, "正在准备基岩版服务端…", run); err != nil {
			return nil, err
		}
		return out, nil
	}
	if _, err := run(ctx, nopProgress{}); err != nil {
		return nil, err
	}
	return out, nil
}
