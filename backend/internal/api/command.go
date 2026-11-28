package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
)

func (h *Handler) sendCommand(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Command string `json:"command"`
		Mode    string `json:"mode"` // auto / rcon / traditional
	}
	_ = json.NewDecoder(r.Body).Decode(&p)
	if err := h.svc.SendMode(r.PathValue("name"), p.Command, p.Mode); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// genRunScript 生成服务器启动脚本(start.sh / start.bat)。
//
// 默认是**预览**(dry_run):只把脚本内容返回给前端展示,不落盘(与 Windows 版语义
// 对齐 —— 桌面版这个功能只把脚本显示在只读框里,并不写文件)。
//
// **写盘必须显式传 dry_run=false**(前端「保存到服务器」按钮),缺省、空 body 或
// 非 JSON body 一律按预览处理。
// 或者 body 不是 JSON)一律按预览处理,写盘必须显式传 dry_run=false
// (前端「保存到服务器」按钮):不加这层默认,curl / 旧前端 / MCP 之类绕过 UI 的
// 调用会静默覆盖用户服务器目录里的 start.sh。
// 响应:
//
//	预览:{ok, dry_run:true, sh, bat, start.sh, start.bat}
//	落盘:{ok, dry_run:false, sh, bat, start.sh, start.bat}
//
// 两种模式都返回 sh/bat 正文,前端弹窗因此不必再回读文件。
//
// 脚本正文按服务器类型分四支:基岩版 / Steam 游戏服 / **Forge·NeoForge 直启**
// (server.ForgeFamilyScripts,记录类型或服目录里的 libraries/**/unix_args.txt 命中即走,
// 生成的脚本不依赖安装器附带的 run.sh)/ 其余 Java 核心。
//
// 核心文件名缺失时返回可读中文错误(见 genRunScriptCoreMissingMsg)。
func (h *Handler) genRunScript(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rec, ok := h.svc.Get(name)
	if !ok {
		writeErr(w, 404, "服务器不存在: "+name)
		return
	}
	preview := dryRunRequested(r)
	if !preview {
		_, release, err := h.svc.AcquireDirectoryOperation(name, "生成启动脚本")
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		defer release()
	}
	dir := h.svc.Dir(name)
	java := rec.JavaPath
	if java == "" {
		java = "java"
	}
	core := strings.TrimSpace(rec.CoreFile)
	// 核心文件名为空时生成的脚本是 `-jar  nogui`(jar 名为空),所以先校验再生成。
	// BDS 例外:server.buildCmd 对基岩版有缺省可执行名 bedrock_server。
	if core == "" && !strings.EqualFold(rec.Type, "bedrock") {
		writeErr(w, 400, genRunScriptCoreMissingMsg(rec.Type))
		return
	}
	var sh, bat string
	switch {
	case strings.EqualFold(rec.Type, "bedrock"):
		bin := core
		if bin == "" {
			bin = "bedrock_server"
		}
		sh = "#!/bin/sh\ncd \"$(dirname \"$0\")\"\nexport LD_LIBRARY_PATH=.:$LD_LIBRARY_PATH\nexec ./" + bin + "\n"
		bat = "@echo off\r\ncd /d %~dp0\r\nset LD_LIBRARY_PATH=.;%LD_LIBRARY_PATH%\r\nbedrock_server.exe\r\n"
	case strings.EqualFold(rec.Type, "steam"):
		bin := core
		if !strings.ContainsAny(bin, "/\\") {
			bin = "./" + bin
		}
		argv := make([]string, 1, 1+len(rec.Args))
		argv[0] = shellQuote(bin)
		for _, arg := range rec.Args {
			argv = append(argv, shellQuote(arg))
		}
		sh = "#!/bin/sh\ncd \"$(dirname \"$0\")\" || exit 1\nexec " + strings.Join(argv, " ") + " \"$@\"\n"
		bat = "@echo off\r\ncd /d %~dp0\r\n" + core + " " + strings.Join(rec.Args, " ") + " %*\r\n"
	case server.IsForgeFamilyServer(rec, dir):
		// Forge/NeoForge(整合包转换产物 / 创云镜像预装包):核心名可能恰好是安装器写的
		// run.sh,但 CCGSL 起这类服走的是 `java @libraries/**/unix_args.txt nogui`
		// (manager.buildCmd 的 Java 分支)。生成的脚本必须与此等效,见 server/runscript.go。
		sh, bat = server.ForgeFamilyScripts(rec, dir)
	default:
		mem := ""
		if rec.MaxMemMB > 0 {
			mem = fmt.Sprintf(" -Xms%dM -Xmx%dM", rec.MinMemMB, rec.MaxMemMB)
		}
		sh = "#!/bin/sh\ncd \"$(dirname \"$0\")\"\nexec " + java + mem + " -jar " + core + " nogui\n"
		bat = "@echo off\r\ncd /d %~dp0\r\n" + java + mem + " -jar " + core + " nogui\r\n"
	}
	shPath := filepath.Join(dir, "start.sh")
	batPath := filepath.Join(dir, "start.bat")
	if preview {
		writeJSON(w, map[string]any{"ok": true, "dry_run": true, "sh": sh, "bat": bat,
			"start.sh": shPath, "start.bat": batPath})
		return
	}
	// 脚本启动型服务器(core_file_name 就是用户自带的 start.sh/start.bat):写盘等于覆盖
	// 用户的启动脚本,后端也必须拒绝(curl/MCP 等直连接口绕不过这条)。
	// 例外:Forge/NeoForge 服 —— 见 runScriptBlockedByOwnScript。
	if runScriptBlockedByOwnScript(rec, dir) {
		writeErr(w, 400, "该服务器使用自带的启动脚本「"+rec.CoreFile+"」启动,生成脚本会覆盖它并导致服务器无法启动;"+
			"请改用「编辑配置文件」直接修改该启动脚本(只做预览、不写盘的 dry_run 不受影响)。")
		return
	}
	if err := writeGeneratedScript(dir, "start.sh", sh, 0o755); err != nil {
		writeErr(w, 500, "写入失败: "+err.Error())
		return
	}
	if err := writeGeneratedScript(dir, "start.bat", bat, 0o644); err != nil {
		writeErr(w, 500, "写入失败: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "dry_run": false, "sh": sh, "bat": bat,
		"start.sh": shPath, "start.bat": batPath})
}

func writeGeneratedScript(dir, name, content string, mode os.FileMode) error {
	f, err := openServerFile(dir, name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, err = f.Write([]byte(content))
	if err == nil {
		err = f.Chmod(mode)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// genRunScriptCoreMissingMsg 是「核心文件名缺失,无法生成启动脚本」的用户可读原因。
// 按服务器类型给出可行动的下一步(前端 ServerWindowPage.vue 用同一个中文文案)。
func genRunScriptCoreMissingMsg(typ string) string {
	switch {
	case strings.EqualFold(typ, "steam"):
		return "该服务器还没有部署完成(缺少启动程序),请先到「Steam 游戏服」页部署服务端,再生成启动脚本"
	case strings.EqualFold(typ, "custom"), strings.EqualFold(typ, "external"):
		return "未设置启动程序/脚本,请到「服务器设置」里指定启动命令"
	default:
		return "该服务器还没有核心文件,请先在「核心下载」安装或指定核心"
	}
}

// dryRunRequested 判断本次是否只是预览(不写盘)。
// 支持 query(dry_run=1/true/0/false)与请求体({"dry_run":true/false})两种写法,
// 便于 curl/前端各自方便。
//
// **缺省为 true(只预览)**:只有显式 dry_run=false(query 或 body)才落盘,
// 避免任何绕过 UI 的调用把用户服务器目录里的 start.sh 覆盖掉。
func dryRunRequested(r *http.Request) bool {
	if v := strings.TrimSpace(r.URL.Query().Get("dry_run")); v != "" {
		return !isFalseValue(v)
	}
	if r.Body == nil {
		return true
	}
	var body struct {
		DryRun *bool `json:"dry_run"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body) != nil {
		return true // 空 body / 非 JSON:按安全默认(只预览)处理
	}
	if body.DryRun == nil {
		return true // 老调用方的 {}:同样只预览
	}
	return *body.DryRun
}

// isFalseValue 解析显式「要写盘」的写法(0/false/no/off)。
func isFalseValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "no", "off":
		return true
	}
	return false
}

// scriptLaunchedServer 判断服务器的 core_file_name 是否指向用户自带的启动脚本
// (与前端 ServerWindowPage.vue 的 scriptLaunched 判定保持一致)。
func scriptLaunchedServer(rec server.Record) bool {
	if strings.EqualFold(rec.Type, "custom") {
		return true
	}
	core := strings.ToLower(strings.TrimSpace(rec.CoreFile))
	return strings.HasSuffix(core, ".sh") || strings.HasSuffix(core, ".bat") || strings.HasSuffix(core, ".cmd")
}

// runScriptBlockedByOwnScript 判断「生成启动脚本」这次落盘是否被"自带启动脚本保护"挡住。
//
// 保护的本意:core_file_name 指向**用户自己的**启动脚本时,写 start.sh 会把它覆盖成
// `java -jar start.sh nogui` 这种废脚本,之后服务器再也起不来(导入文件夹 / 自定义命令
// 两类,以及核心名以 .sh/.bat/.cmd 结尾的 java 服)。
//
// 例外(本次修的用户可见限制):Forge/NeoForge 服的核心名恰好是安装器顺手写的 run.sh,
// 但那不是用户的启动脚本 —— 生成的是 **start.sh**(不覆盖 run.sh),而且 CCGSL 起这类服
// 根本不走 run.sh(走 `java @unix_args.txt nogui`,见 manager.buildCmd)。判据是记录类型
// 与服务器目录实际产物,不是核心文件名:详见 server.IsForgeFamilyServer。
func runScriptBlockedByOwnScript(rec server.Record, dir string) bool {
	if server.IsForgeFamilyServer(rec, dir) {
		return false
	}
	return scriptLaunchedServer(rec)
}
