package cloudsave

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

const (
	CloudInitEntryName = "CCGSL-CLOUD-INIT.json"
	CloudInitMaxBytes  = 32 << 10
	CloudInitVersion   = 3
	CloudInitKind      = "ccgsl.cloud.init"
	UploadSmart        = "smart"
	UploadFull         = "full"
	UploadCustom       = "custom"
)

func IsCloudInitEntry(name string) bool { return strings.EqualFold(name, CloudInitEntryName) }

func ValidUploadMode(mode string) bool {
	return mode == UploadSmart || mode == UploadFull || mode == UploadCustom
}

func CloudRuntimeType(s string) string {
	switch strings.ToLower(s) {
	case "minecraft", "mojang":
		return "vanilla"
	default:
		return strings.ToLower(s)
	}
}

func (p CloudInit) RuntimePatch(javaPath string) map[string]any {
	args := append([]string{}, p.Launch.JVMOptions...)
	patch := map[string]any{
		"server_type": CloudRuntimeType(p.ServerType), "mc_version": p.MinecraftVersion,
		"core_file_name": p.CoreFileName, "java_path": javaPath, "args": args,
	}
	if r := p.Runtime; r != nil {
		scale := 1
		if r.MemoryUnit == "G" {
			scale = 1024
		}
		if r.MinMemory != nil {
			patch["min_memory"] = *r.MinMemory * scale
		}
		if r.MaxMemory != nil {
			patch["max_memory"] = *r.MaxMemory * scale
		}
		if r.MemoryUnit != "" {
			patch["memory_unit"] = r.MemoryUnit
		}
		if r.InputEncoding != "" {
			patch["input_encoding"] = r.InputEncoding
		}
		if r.OutputEncoding != "" {
			patch["output_decoding"] = r.OutputEncoding
		}
	}
	return patch
}

// SmartRuntimeError only checks the recipe. Installed artifacts and the
// trustworthy catalog are checked separately when preparing the environment.
func (p CloudInit) SmartRuntimeError() error {
	if !p.CaptureComplete {
		return errors.New("环境清单采集不完整，请使用手动恢复，或重新备份")
	}
	switch strings.ToLower(p.ServerType) {
	case "minecraft", "mojang", "vanilla", "paper", "purpur", "spigot", "pufferfish",
		"leaves", "leaf", "folia", "canvas", "forge", "neoforge", "fabric", "quilt",
		"mohist", "arclight", "aspaper":
	default:
		return errors.New("这个服务器核心需手动配置环境")
	}
	if p.MinecraftVersion == "" || p.JavaMajor < 8 || p.JavaMajor > 30 ||
		!strings.HasSuffix(strings.ToLower(p.CoreFileName), ".jar") || strings.HasPrefix(p.CoreFileName, ".") ||
		!cloudInitHash.MatchString(p.CoreSHA256) || p.CoreBytes <= 0 || p.CoreBytes > 8<<30 {
		return errors.New("缺少可核验的核心或 Java 信息，请使用手动恢复，或改用全量或自定义备份")
	}
	if p.CoreArtifactKind != "runtime-jar" && (p.SourceArtifactFile == "" ||
		!cloudInitHash.MatchString(p.SourceArtifactSHA) || p.SourceArtifactSize <= 0 || p.SourceArtifactSize > 8<<30) {
		return errors.New("缺少核心安装来源的校验信息，请手动配置环境")
	}
	return nil
}

// CloudInit is a data-only, platform-neutral recipe. No field can name an
// executable path, arbitrary download source, shell command or environment.
type CloudInit struct {
	Kind               string            `json:"kind"`
	Version            int               `json:"version"`
	UploadMode         string            `json:"uploadMode"`
	ServerType         string            `json:"serverType"`
	MinecraftVersion   string            `json:"minecraftVersion"`
	CoreVersion        string            `json:"coreVersion"`
	CoreBuild          string            `json:"coreBuild"`
	CoreFileName       string            `json:"coreFileName"`
	CoreSHA256         string            `json:"coreSha256"`
	CoreBytes          int64             `json:"coreBytes"`
	CoreArtifactKind   string            `json:"coreArtifactKind"`
	SourceArtifactFile string            `json:"sourceArtifactFileName"`
	SourceArtifactSHA  string            `json:"sourceArtifactSha256"`
	SourceArtifactSize int64             `json:"sourceArtifactBytes"`
	JavaMajor          int               `json:"javaMajor"`
	JavaVersion        string            `json:"javaVersion,omitempty"`
	CreatedByVersion   string            `json:"createdByVersion,omitempty"`
	CaptureComplete    bool              `json:"captureComplete"`
	Runtime            *CloudInitRuntime `json:"runtime,omitempty"`
	Launch             CloudInitLaunch   `json:"launch"`
}

type CloudInitRuntime struct {
	MinMemory      *int   `json:"minMemory,omitempty"`
	MaxMemory      *int   `json:"maxMemory,omitempty"`
	MemoryUnit     string `json:"memoryUnit,omitempty"`
	InputEncoding  string `json:"inputEncoding,omitempty"`
	OutputEncoding string `json:"outputEncoding,omitempty"`
}

type CloudInitLaunch struct {
	Kind       string   `json:"kind"`
	JVMOptions []string `json:"jvmOptions"`
}

func CloudLaunchKind(coreType string) string {
	switch strings.ToLower(coreType) {
	case "forge", "neoforge":
		return "forge-args"
	case "fabric":
		return "fabric"
	default:
		return "jar"
	}
}

var (
	cloudInitToken = regexp.MustCompile(`^[A-Za-z0-9._+\-]*$`)
	cloudInitBuild = regexp.MustCompile(`^#[0-9]{1,12}(?:-[A-Za-z0-9][A-Za-z0-9._+\-]{0,63})?$`)
	cloudInitHash  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	cloudJavaToken = regexp.MustCompile(`^([0-9]{1,3})(?:\.([0-9]{1,5})){0,3}(?:_[0-9]{1,5})?(?:-(?:ea|internal))?(?:\+[0-9]{1,5}(?:\.[0-9]{1,5}){0,2})?(?:-(?:LTS|ea|internal|b[0-9]{1,5}|[0-9]{1,5}))?$`)
	cloudAppToken  = regexp.MustCompile(`^([0-9]{1,4}\.){3}[0-9]{1,4}$`)
	cloudStackArg  = regexp.MustCompile(`^-Xss([0-9]{1,7})([mMgGkK])$`)
	cloudGCArg     = regexp.MustCompile(`^-XX:(?:MaxGCPauseMillis|ParallelGCThreads|ConcGCThreads|G1NewSizePercent|G1MaxNewSizePercent|G1ReservePercent|G1HeapWastePercent|G1MixedGCCountTarget|InitiatingHeapOccupancyPercent|G1MixedGCLiveThresholdPercent|G1RSetUpdatingPauseTimePercent|SurvivorRatio|MaxTenuringThreshold|G1ConcRefinementThreads|G1HeapRegionSize|ReservedCodeCacheSize|NonNMethodCodeHeapSize|ProfiledCodeHeapSize|NonProfiledCodeHeapSize)=([0-9]{1,7})([mMkK]?)$`)
)

func CloudJavaMajor(version string) int {
	if len(version) > 64 || !cloudJavaToken.MatchString(version) {
		return 0
	}
	num := strings.Split(strings.FieldsFunc(version, func(r rune) bool { return r == '+' || r == '-' || r == '_' })[0], ".")
	n, _ := strconv.Atoi(num[0])
	if n == 1 && len(num) > 1 {
		n, _ = strconv.Atoi(num[1])
	}
	if n < 2 || n > 99 {
		return 0
	}
	return n
}

func CloudSafeJVMOption(value string) bool {
	switch value {
	case "-XX:+UseG1GC", "-XX:+UseZGC", "-XX:+UseParallelGC", "-XX:+UseSerialGC",
		"-XX:+UnlockExperimentalVMOptions", "-XX:+UnlockDiagnosticVMOptions", "-XX:+AlwaysPreTouch",
		"-XX:+DisableExplicitGC", "-XX:+ParallelRefProcEnabled", "-XX:+UseStringDeduplication",
		"-XX:+PerfDisableSharedMem", "-XX:-UseBiasedLocking", "-XX:+ExplicitGCInvokesConcurrent",
		"-XX:+UseNUMA", "-XX:+ZGenerational", "-XX:+UseLargePages", "-XX:+UseTransparentHugePages",
		"-Dfile.encoding=UTF-8", "-Dfile.encoding=GB18030", "-Dsun.jnu.encoding=UTF-8",
		"-Dterminal.jline=false", "-Dterminal.ansi=true", "-Daikars.new.flags=true":
		return true
	}
	if m := cloudStackArg.FindStringSubmatch(value); m != nil {
		n, _ := strconv.Atoi(m[1])
		switch strings.ToLower(m[2]) {
		case "g":
			n *= 1024
		case "k":
			n = (n + 1023) / 1024
		}
		return n > 0 && n <= 1<<20
	}
	if m := cloudGCArg.FindStringSubmatch(value); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n <= 1<<20
	}
	return false
}

func cloudSafeToken(s string, max int) bool {
	return len(s) <= max && s != "." && s != ".." && cloudInitToken.MatchString(s)
}

func cloudSafeFile(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 240 || s == "." || s == ".." || strings.ContainsAny(s, `/\:"<>|?*`) ||
		strings.HasSuffix(s, ".") || strings.HasSuffix(s, " ") {
		return false
	}
	for _, c := range s {
		if c < 32 || c == 127 {
			return false
		}
	}
	stem, _, _ := strings.Cut(strings.ToLower(s), ".")
	switch stem {
	case "con", "prn", "aux", "nul":
		return false
	}
	return !(len(stem) == 4 && (strings.HasPrefix(stem, "com") || strings.HasPrefix(stem, "lpt")) && stem[3] >= '1' && stem[3] <= '9')
}

func (p CloudInit) validate() error {
	if p.Kind != CloudInitKind || p.Version < 1 || p.Version > 3 || !ValidUploadMode(p.UploadMode) {
		return errors.New("环境清单格式、版本或上传模式无效")
	}
	if !cloudSafeToken(p.ServerType, 48) || !cloudSafeToken(p.MinecraftVersion, 128) ||
		!cloudSafeToken(p.CoreVersion, 128) || (!cloudSafeToken(p.CoreBuild, 128) && !cloudInitBuild.MatchString(p.CoreBuild)) ||
		!cloudSafeFile(p.CoreFileName) || !cloudSafeFile(p.SourceArtifactFile) {
		return errors.New("环境清单核心标识或文件名无效")
	}
	for _, v := range []string{p.MinecraftVersion, p.CoreVersion, p.CoreBuild} {
		switch strings.ToLower(v) {
		case "latest", "recommended", "stable", "current":
			return errors.New("环境清单需要精确版本")
		}
	}
	switch p.CoreArtifactKind {
	case "runtime-jar", "installer", "generated-launcher", "preinstalled":
	default:
		return errors.New("环境清单核心来源类型无效")
	}
	if (p.CoreSHA256 != "" && !cloudInitHash.MatchString(p.CoreSHA256)) ||
		(p.SourceArtifactSHA != "" && !cloudInitHash.MatchString(p.SourceArtifactSHA)) ||
		p.CoreBytes < 0 || p.CoreBytes > 64<<30 || p.SourceArtifactSize < 0 || p.SourceArtifactSize > 64<<30 {
		return errors.New("环境清单核心校验或大小无效")
	}
	if p.JavaMajor < 0 || p.JavaMajor > 99 || (p.JavaVersion != "" &&
		(p.JavaMajor == 0 || CloudJavaMajor(p.JavaVersion) != p.JavaMajor)) ||
		(p.CreatedByVersion != "" && !cloudAppToken.MatchString(p.CreatedByVersion)) {
		return errors.New("环境清单 Java 或客户端版本无效")
	}
	if r := p.Runtime; r != nil {
		if (r.MemoryUnit != "" && r.MemoryUnit != "M" && r.MemoryUnit != "G") ||
			(r.MemoryUnit == "" && (r.MinMemory != nil || r.MaxMemory != nil)) {
			return errors.New("环境清单内存单位无效")
		}
		limit := 1 << 20
		if r.MemoryUnit == "G" {
			limit /= 1024
		}
		for _, n := range []*int{r.MinMemory, r.MaxMemory} {
			if n != nil && (*n < 0 || *n > limit) {
				return errors.New("环境清单内存大小无效")
			}
		}
		if r.MinMemory != nil && r.MaxMemory != nil && *r.MinMemory > *r.MaxMemory {
			return errors.New("环境清单内存范围无效")
		}
		if !cloudInitEncoding(r.InputEncoding, true) || !cloudInitEncoding(r.OutputEncoding, false) {
			return errors.New("环境清单字符编码无效")
		}
	}
	if p.Launch.Kind != CloudLaunchKind(p.ServerType) || len(p.Launch.JVMOptions) > 64 {
		return errors.New("环境清单启动方式无效")
	}
	for _, arg := range p.Launch.JVMOptions {
		if !CloudSafeJVMOption(arg) {
			return errors.New("环境清单包含不安全的 JVM 选项")
		}
	}
	return nil
}

func cloudInitEncoding(s string, input bool) bool {
	switch s {
	case "", "utf-8", "GB18030", "ansi", "utf-16le", "utf-16be":
		return true
	case "follow":
		return input
	default:
		return false
	}
}

// ParseCloudInit validates every key and JSON value before the typed decode.
// In particular duplicate, case-variant, null and unknown fields are rejected.
func ParseCloudInit(data []byte) (CloudInit, error) {
	var p CloudInit
	invalid := errors.New("环境清单 JSON 字段无效")
	if len(data) == 0 || len(data) > CloudInitMaxBytes {
		return p, errors.New("环境清单为空或过大")
	}
	keys := map[string]string{
		"kind": "string", "version": "number", "uploadMode": "string", "serverType": "string",
		"minecraftVersion": "string", "coreVersion": "string", "coreBuild": "string", "coreFileName": "string",
		"coreSha256": "string", "coreBytes": "number", "javaMajor": "number", "coreArtifactKind": "string",
		"sourceArtifactFileName": "string", "sourceArtifactSha256": "string", "sourceArtifactBytes": "number",
		"javaVersion": "string", "createdByVersion": "string", "captureComplete": "bool",
		"runtime": "object", "launch": "object",
	}
	fields, err := cloudInitObject(data, keys)
	if err != nil {
		return p, err
	}
	for _, key := range []string{"kind", "version", "uploadMode", "serverType", "minecraftVersion",
		"coreVersion", "coreBuild", "coreFileName", "coreSha256", "coreBytes", "javaMajor"} {
		if fields[key] == nil {
			return p, invalid
		}
	}
	if raw := fields["runtime"]; raw != nil {
		r, err := cloudInitObject(raw, map[string]string{"minMemory": "number", "maxMemory": "number",
			"memoryUnit": "string", "inputEncoding": "string", "outputEncoding": "string"})
		if err != nil {
			return p, err
		}
		for _, key := range []string{"memoryUnit", "inputEncoding", "outputEncoding"} {
			if bytes.Equal(r[key], []byte(`""`)) {
				return p, invalid
			}
		}
	}
	if raw := fields["launch"]; raw != nil {
		l, err := cloudInitObject(raw, map[string]string{"kind": "string", "jvmOptions": "array"})
		if err != nil || len(l) != 2 {
			return p, invalid
		}
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return CloudInit{}, invalid
	}
	if fields["coreArtifactKind"] == nil {
		p.CoreArtifactKind = "runtime-jar"
	}
	if p.Version == 1 && (fields["runtime"] != nil || fields["javaVersion"] != nil || fields["createdByVersion"] != nil) {
		return CloudInit{}, invalid
	}
	if p.Version < 3 {
		if fields["launch"] != nil || fields["captureComplete"] != nil {
			return CloudInit{}, invalid
		}
		p.CaptureComplete = true
		p.Launch = CloudInitLaunch{Kind: CloudLaunchKind(p.ServerType), JVMOptions: []string{}}
	} else if fields["captureComplete"] == nil || fields["launch"] == nil {
		return CloudInit{}, invalid
	}
	if err := p.validate(); err != nil {
		return CloudInit{}, err
	}
	return p, nil
}

func cloudInitObject(data []byte, keys map[string]string) (map[string]json.RawMessage, error) {
	errShape := errors.New("环境清单包含未知、重复或类型无效的字段")
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, errShape
	}
	out := make(map[string]json.RawMessage)
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || keys[key] == "" || out[key] != nil {
			return nil, errShape
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil || !cloudInitJSONType(raw, keys[key]) {
			return nil, errShape
		}
		out[key] = raw
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return nil, errShape
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errShape
	}
	return out, nil
}

func cloudInitJSONType(raw []byte, kind string) bool {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return false
	}
	switch kind {
	case "string":
		return raw[0] == '"'
	case "object":
		return raw[0] == '{'
	case "array":
		return raw[0] == '['
	case "bool":
		return raw[0] == 't' || raw[0] == 'f'
	default:
		_, err := strconv.ParseInt(string(raw), 10, 64)
		return err == nil
	}
}

func BuildCloudInit(p CloudInit) ([]byte, error) {
	p.Kind, p.Version = CloudInitKind, CloudInitVersion
	p.Launch.Kind = CloudLaunchKind(p.ServerType)
	if p.Launch.JVMOptions == nil {
		p.Launch.JVMOptions = []string{}
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil || len(data)+1 > CloudInitMaxBytes {
		return nil, errors.New("环境清单编码失败或过大")
	}
	return append(data, '\n'), nil
}

// ReadCloudInit accepts one regular, bounded root entry in volume 1. It is
// called after volume and file-manifest verification; a malformed recipe does
// not make the ordinary data payload ineligible for manual recovery.
func ReadCloudInit(zips []string, indexes []int) (*CloudInit, error) {
	if len(zips) != len(indexes) {
		return nil, errors.New("环境清单分卷序号不完整")
	}
	var result *CloudInit
	for i, name := range zips {
		zr, err := zip.OpenReader(name)
		if err != nil {
			return nil, errors.New("无法读取环境清单所在的分卷")
		}
		err = func() error {
			defer zr.Close()
			for _, entry := range zr.File {
				if !IsCloudInitEntry(NormalizeZipRelPath(entry.Name)) {
					continue
				}
				if result != nil || indexes[i] != 1 || !IsCloudInitEntry(entry.Name) ||
					!entry.Mode().IsRegular() || entry.UncompressedSize64 > CloudInitMaxBytes {
					return errors.New("环境清单重复、过大或不在首卷根目录")
				}
				r, err := entry.Open()
				if err != nil {
					return errors.New("无法打开环境清单")
				}
				data, err := io.ReadAll(io.LimitReader(r, CloudInitMaxBytes+1))
				r.Close()
				if err != nil || uint64(len(data)) != entry.UncompressedSize64 {
					return errors.New("环境清单读取失败")
				}
				p, err := ParseCloudInit(data)
				if err != nil {
					return err
				}
				result = &p
			}
			return nil
		}()
		if err != nil {
			return nil, fmt.Errorf("分卷 %d: %w", indexes[i], err)
		}
	}
	return result, nil
}
