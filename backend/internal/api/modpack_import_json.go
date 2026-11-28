package api

// modpack_import_json.go —— `POST /api/modpack/import` 的 JSON 请求体兼容 + 导入前校验。
//
// 兼容点:api.go 的 modpackImport 只从**表单**里取值(zip 上传 / zip_path / server_name),
// 而新建页「客户端整合包智能开服」(ConfigurePage.vue startConvert)用 apiPost 发的是 JSON:
//
//	{"path": "<服务器上的 .mrpack/.zip 路径>", "name": "<服务器名>"}
//
// 两边约定不一致,用户在界面上填好路径点「开始转换」只会得到「缺少 zip 上传或 zip_path」。
// 这里用 routes_features.go 已有的 featureWrapper,在 mux 外层把 JSON 请求体改写成 handler
// 认识的表单编码(multipart / 表单请求原样透传),接口路径对前端不变。
// 同一个 pattern 不能再注册一次(Go 1.22 ServeMux 会 panic),所以走中间件而不改 handler。
//
// 导入前校验放在同一层(只读、零写入):文件不存在、压缩包损坏、不是整合包(缺
// modrinth.index.json / manifest.json)、清单缺 MC 版本或加载器、CurseForge 包没配
// API Key —— 同步回 400 + 可读中文。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/java"
	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/modpack"
)

// modpackImportJSONBodyLimit JSON 请求体上限(只是一条路径+一个名字,1MB 足够)。
const modpackImportJSONBodyLimit = 1 << 20

// modpackImportJSONAlias 把 JSON 形式的导入请求改写为表单编码,并做导入前校验。
func modpackImportJSONAlias(h *Handler, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h == nil || h.cfg == nil || r.Method != http.MethodPost || r.URL.Path != "/api/modpack/import" {
			next.ServeHTTP(w, r)
			return
		}
		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		if !strings.HasPrefix(ct, "application/json") {
			// multipart 上传 / 表单 / 查询串:原样交给 api.go 的 handler。
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, modpackImportJSONBodyLimit+1))
		_ = r.Body.Close()
		if err != nil {
			writeErr(w, 400, "请求体读取失败: "+err.Error())
			return
		}
		if len(body) > modpackImportJSONBodyLimit {
			writeErr(w, 413, "请求体过大")
			return
		}
		var p struct {
			// 前端 ConfigurePage.vue 用的键。
			Path string `json:"path"`
			Name string `json:"name"`
			// 与 multipart 分支同名的键也接受,便于脚本/其他调用方统一。
			ZipPath    string `json:"zip_path"`
			ServerName string `json:"server_name"`
		}
		if len(strings.TrimSpace(string(body))) > 0 && json.Unmarshal(body, &p) != nil {
			writeErr(w, 400, "请求体解析失败(需要 JSON: {\"path\": ..., \"name\": ...})")
			return
		}
		zipPath := firstNonEmpty(p.Path, p.ZipPath)
		name := firstNonEmpty(p.Name, p.ServerName)

		// 导入前校验:只读,给出可读中文原因(见文件头)。
		info, err := modpack.Preflight(zipPath, h.cfg.Str("ModpackConverter", "CurseForgeApiKey", ""))
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		// 转换要用 Java(Forge/NeoForge 安装器),生成的服务器记录也带这个路径 ——
		// 详见 ensureUsableJavaPath 的注释。
		if err := ensureUsableJavaPath(h, info.MCVersion); err != nil {
			writeErr(w, 400, err.Error())
			return
		}

		form := url.Values{}
		form.Set("zip_path", zipPath)
		if name != "" {
			form.Set("server_name", name)
		}
		encoded := form.Encode()
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.ContentLength = int64(len(encoded))
		r.Body = io.NopCloser(strings.NewReader(encoded))
		// ParseForm 只解析一次:清掉可能存在的旧缓存。
		r.Form = nil
		r.PostForm = nil
		r.MultipartForm = nil
		next.ServeHTTP(w, r)
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// ensureUsableJavaPath 保证「整合包转换 / 整合包服务器启动」用得上 Java。
//
// 背景:modpackImport 里 javaPath 取自配置 `Software.javaPath`,而这个键全仓库没有
// 任何地方写入 —— 转换出的服务器记录永远是 `java_path: "java"`,只能靠 PATH 上的 java,
// 只用「Java 下载」页装了 JDK 的机器上会得到「未检测到可用的 Java」。
// 注:server.Manager.javaUsable 的兜底只扫 `<data>/JDK`,而安装器解压到 `<data>/Java`。
//
// 这里在导入前把「Java 路径」补齐,并按整合包声明的 MC 版本核对主版本:
//   - 现有值可用且主版本够 → 一个字不动(用户自己指定的优先);
//   - 否则按 java.MinMajorForMcVersion(MC 版本)选一个够用的 Java
//     (java.PickForMajor:同 major 优先,再退到刚好够用的更高版本);
//   - 一个够用的都没有 → 回可读中文错误(而不是让用户转完 400MB 再看到
//     `UnsupportedClassVersionError`)。
func ensureUsableJavaPath(h *Handler, mcVersion string) error {
	if h == nil || h.cfg == nil {
		return nil
	}
	need := java.MinMajorForMcVersion(mcVersion)
	if need <= 8 {
		need = 8
	}
	dets := java.Detect(h.cfg.Dir)
	cur := strings.TrimSpace(h.cfg.Str("Software", "javaPath", ""))
	if cur != "" && javaPathUsable(cur) {
		// 现有路径可用:它在检测列表里就按它的主版本判,不在列表里(用户自填的
		// 自定义路径)则一律尊重用户 —— 检测不到版本不等于版本不够。
		if major, known := javaMajorOf(dets, cur); !known || major >= need {
			return nil
		}
	}
	if path := java.PickForMajor(dets, need); path != "" {
		if path != cur {
			h.cfg.Set("Software", "javaPath", path)
		}
		return nil
	}
	// 一个够用的都没有时分两种情况:
	//   - 本机**一个 Java 都没有** → 放行:转换本身只下载文件(Fabric 分支不需要 Java),
	//     启动时 server 包的 preflight 会给「未检测到可用的 Java,请先到「Java 下载」页安装」;
	//   - 有 Java 但主版本不够 → 拦住:否则服务器会在 FabricLoader 阶段抛
	//     UnsupportedClassVersionError,而模组已经白下几百 MB。
	if len(dets) == 0 {
		return nil
	}
	var parts []string
	for _, d := range dets {
		parts = append(parts, fmt.Sprintf("Java %d", d.Major))
	}
	return fmt.Errorf("该整合包需要 Java %d 或更高版本(Minecraft %s),当前只检测到 %s;"+
		"请先到「Java 下载」页安装 Java %d 再导入,否则转换出来的服务器启动时会直接崩"+
		"(UnsupportedClassVersionError)",
		need, mcVersion, strings.Join(parts, "、"), need)
}

// javaMajorOf 在检测结果里找指定路径的主版本。
func javaMajorOf(dets []java.Detection, path string) (int, bool) {
	for _, d := range dets {
		if d.Path == path {
			return d.Major, true
		}
	}
	return 0, false
}

// javaPathUsable 判断配置里的 Java 路径是否真的指向一个可执行文件
// (裸命令名走 PATH 查找)。
func javaPathUsable(p string) bool {
	if strings.ContainsAny(p, `/\`) {
		st, err := os.Stat(p)
		return err == nil && !st.IsDir()
	}
	_, err := exec.LookPath(p)
	return err == nil
}
