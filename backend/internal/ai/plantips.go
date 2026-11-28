package ai

import (
	"fmt"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/java"
)

// 三条原则:
//  1. **优先给模型能自己调用的工具**(带参数示例),让下一句对话就能修好,
//     而不是把用户赶到页面上手动操作;
//  2. 说清对象:哪台服务器 / 哪个版本 / 哪个插件;
//  3. 匹配不到已知原因时也要给出具体的排查工具(读日志/看状态),不写空话。
func planFailureTips(failures []string, p *Plan) []string {
	tips := make([]string, 0, len(failures)+1)
	seen := map[string]bool{}
	add := func(t string) {
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		tips = append(tips, t)
	}
	for _, f := range failures {
		// 失败原文进入用户文案前先过安全渲染:结构化值不会变成 `[x y]` / `map[…]`(N2)。
		// 字符串输入只被压成一行,内容不变。
		f = failureText(f)
		switch {
		case isAddonFailure(f):
			name := failureSubject(f, p)
			add(fmt.Sprintf("插件/模组没装上(%s)。下一步:直接对我说「给 %s 重新装 %s」,我会调用 "+
				"ccgsl.install_addon(server_name=%q, query=%q) 按名字自动解析最匹配的项目再装;"+
				"要指定项目时先说「搜一下 %s」,我用 ccgsl.search_addons(query=%q, mc_version=%q, loader=%q) 拿到 id 后按 id 装。",
				name, p.ServerName, name, p.ServerName, name, name, name, p.MCVersion, p.Loader))
		case containsAny(f, "Java", "java", "major", "JDK", "jdk"):
			need := javaNeedHint(p.MCVersion)
			add(fmt.Sprintf("Java 环境没就绪。下一步:对我说「给服务器装 Java %d」,我会调用 "+
				"ccgsl.install_java(major=%d)(1.20.5 及以上用 21、1.18~1.20.4 用 17、1.16.5 及以下用 8);"+
				"想先确认版本就调 ccgsl.check_java(mc_version=%q)。", need, need, p.MCVersion))
		case containsAny(f, "核心", "core", "Core"):
			add(fmt.Sprintf("核心没装好。下一步:对我说「给 %s 装 %s 核心」,我会调用 "+
				"ccgsl.install_core(server_name=%q, loader=%q, mc_version=%q) 重新下载安装"+
				"(核心镜像不通时换一个源再试即可)。", p.ServerName, p.Loader, p.ServerName, p.Loader, p.MCVersion))
		case containsAny(f, "内存", "memory"):
			add(fmt.Sprintf("内存参数没写进去。下一步:对我说「把 %s 的内存改成 %dMB」,我会调用 "+
				"ccgsl.update_server(server_name=%q, min_memory_mb=…, max_memory_mb=%d)。",
				p.ServerName, p.MemoryMB, p.ServerName, p.MemoryMB))
		case containsAny(f, "不存在", "已存在", "重名", "同名"):
			if containsAny(f, "不存在") {
				add(fmt.Sprintf("目标服务器不在列表里(名字必须完全一致,大小写敏感)。下一步:先用 "+
					"ccgsl.list_servers 列出名字,再把我这条要求重发一次;要新开一台就直接说「建一台叫 %s 的服务器」。",
					p.ServerName))
			} else {
				add("服务器名字撞了。下一步:用 ccgsl.list_servers 看现有服务器;要重开就换一个名字" +
					"(例如 " + p.ServerName + "2),或让我先删掉半成品(ccgsl.delete_server,会先征求你同意)。")
			}
		case containsAny(f, "端口", "port", "already in use", "address already"):
			add(fmt.Sprintf("端口被占用。下一步:对我说「把 %s 的端口改成 25566」,我会调用 "+
				"ccgsl.update_server_settings(server_name=%q, settings={\"server-port\": 25566}, restart=true)。",
				p.ServerName, p.ServerName))
		case containsAny(f, "不可达", "超时", "timeout", "HTTP 5", "连接被", "unreachable"):
			add("上游接口不可达/超时:等一会儿直接说「再试一次」,我会重跑失败的那一步;" +
				"如果是长期不通,在「设置」里勾选 MCIM 镜像加速,下载与搜索会自动改走国内镜像(ccgsl.install_core / ccgsl.search_addons 都支持)。")
		default:
			add(fmt.Sprintf("「%s」这一步失败了。下一步:把这段报错原文发我,我会先 "+
				"ccgsl.read_server_log(server_name=%q) 与 ccgsl.analyze_server_log(server_name=%q) 读日志定位,再决定换工具还是补参数重试;"+
				"也可以直接说「再试一次」,我按同样的顺序重跑并自动换用替代工具。",
				shortenFailure(f), p.ServerName, p.ServerName))
		}
	}
	if len(tips) > 1 {
		add("上面这些都能由我直接执行:你只要说一句「按你说的继续」,我就会自己调工具把失败的步骤补上并继续启动服务器。")
	}
	return tips
}

// failureLine 拼一条「对象 + 原因」的失败明细,是 planrun 流水线唯一的失败拼装入口。
//
// 原因走 failureText 的安全渲染(结构化 error 不会变成 `[x y]` / `map[…]`);渲染不出
// 内容时给一句可读兜底,避免出现「服务器配置失败: 」这种半截话(N2)。
func failureLine(prefix string, v any) string {
	if s := failureText(v); s != "" {
		return prefix + s
	}
	return prefix + "工具没有返回具体原因"
}

func isAddonFailure(f string) bool {
	return containsAny(f, "缺少 id", "无可用文件", "未找到匹配项目", "没能在上游找到",
		"插件", "模组", "addon", "install_addon", "解析成", "附加包", "可用的文件")
}

// 取出的这一段会原样出现在给用户看的提示里,所以先过 failureText(压行 + 安全渲染)。
func failureSubject(f string, p *Plan) string {
	f = failureText(f)
	for _, a := range p.Addons {
		if strings.HasPrefix(f, a.Name+":") || strings.HasPrefix(f, a.Name+"(") {
			return a.Name
		}
	}
	if i := strings.Index(f, ":"); i > 0 && i < 40 {
		return strings.TrimSpace(f[:i])
	}
	return "插件/模组"
}

// 先过 failureText(结构化值不会变成 `[x y]` / `map[…]`),再按**字符**截断 —— 中文/多字节字符不能被切成半个。
func shortenFailure(f string) string {
	s := failureText(f)
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func javaNeedHint(mcVersion string) int {
	if n := java.MinMajorForMcVersion(mcVersion); n > 0 {
		return n
	}
	return 21
}
