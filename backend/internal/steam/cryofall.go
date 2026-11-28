package steam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	cryofallAppID   = "1061710"
	cryofallDLL     = "Binaries/Server/CryoFall_Server.dll"
	cryofallConfig  = "Binaries/Server/CryoFall_Server.runtimeconfig.json"
	cryofallRelHost = ".ccgsl-runtime/dotnet6/runtime/dotnet"
)

// The official CryoFall dedicated server requires .NET 6 x64. The archive pin
// is the Microsoft release metadata's Linux x64 checksum. File pins check the
// published host and runtime on each managed launch, including later reuse.
var cryofallDotnet = privateDotnetAsset{
	dirName:       "dotnet6",
	url:           "https://builds.dotnet.microsoft.com/dotnet/Runtime/6.0.36/dotnet-runtime-6.0.36-linux-x64.tar.gz",
	sha512:        "afb6018fcabec468ccd7ae2f1131d8c9de7f4de7645b8f0c223efbbdbfdc515fb0642a399ebfe372c02044416c4cae463c9c802cd156b9da4181efff0e33ee94",
	bytes:         30710677,
	expandedBytes: 70718540,
	files: []privateDotnetFile{
		{"dotnet", "6206ebc1d4b6fb5d73311bc7571c654451550e446daf39fe7cfd3cd84bd6da36"},
		{"host/fxr/6.0.36/libhostfxr.so", "1e572800a8674404c47dd0de376c4eb87c972a6222d4548b2cf68642b52073f4"},
		{"shared/Microsoft.NETCore.App/6.0.36/libcoreclr.so", "a7b36af700df8034bec7101e365a471e471a0010e5b41caec4d252c88bd13839"},
		{"shared/Microsoft.NETCore.App/6.0.36/libhostpolicy.so", "0cd64e69730bbbe6f024e53068cd4a7b7b2b113e657beafe10780acd4ca57a5d"},
		{"shared/Microsoft.NETCore.App/6.0.36/System.Private.CoreLib.dll", "ea13c7eca6fbc6e2a554917784bc6ec70165f6dda803a258def7c7a9cd294f81"},
	},
}

func cryofallRuntimeParent(serverDir string) string {
	return filepath.Join(serverDir, ".ccgsl-runtime")
}

func prepareCryofallRuntime(ctx context.Context, dir string, progress func(float64)) error {
	if err := cryofallPlatformError(); err != nil {
		return err
	}
	if err := validateCryofallAssembly(dir); err != nil {
		return err
	}
	return preparePrivateDotnet(ctx, cryofallRuntimeParent(dir), cryofallDotnet, progress)
}

func cryofallStockDefinition(game Game) bool {
	return game.AppID == cryofallAppID && game.Key == "egg-cryofall" && game.EggFile == "egg-cryofall.json" &&
		!game.WindowsInstall && cryofallStockLaunch(game.Program, ResolveArgs(game, nil))
}

func cryofallStockLaunch(program string, args []string) bool {
	return strings.TrimPrefix(program, "./") == "dotnet" && len(args) == 2 &&
		strings.TrimPrefix(args[0], "./") == cryofallDLL && (args[1] == "loadOrNew" || args[1] == "load")
}

func cryofallManagedRecord(program string, args []string) bool {
	return strings.TrimPrefix(program, "./") == cryofallRelHost && len(args) == 2 &&
		args[0] == cryofallDLL && (args[1] == "loadOrNew" || args[1] == "load")
}

func cryofallPlatformError() error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errors.New("CryoFall 的官方独立服务端需要 Linux x86_64，当前平台不能部署此运行环境")
	}
	return nil
}

func validateCryofallAssembly(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	assembly, err := openPlainDotnetFile(root, cryofallDLL)
	if err != nil {
		return err
	}
	info, err := assembly.Stat()
	assembly.Close()
	if err != nil || info.Size() == 0 {
		return errors.New("CryoFall 服务端程序集缺失或为空")
	}
	config, err := openPlainDotnetFile(root, cryofallConfig)
	if err != nil {
		return err
	}
	defer config.Close()
	data, err := io.ReadAll(io.LimitReader(config, 65537))
	var parsed struct {
		RuntimeOptions struct {
			TFM       string `json:"tfm"`
			Framework struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"framework"`
		} `json:"runtimeOptions"`
	}
	if err != nil || len(data) > 65536 || json.Unmarshal(data, &parsed) != nil ||
		parsed.RuntimeOptions.TFM != "net6.0" || parsed.RuntimeOptions.Framework.Name != "Microsoft.NETCore.App" ||
		parsed.RuntimeOptions.Framework.Version != "6.0.0" {
		return errors.New("CryoFall 服务端未声明受支持的 .NET 6.0 运行时，请核对服务端版本")
	}
	return nil
}

func resolveCryofallPrivateLaunch(dir string, plan LaunchPlan, program string, args []string) LaunchPlan {
	// Already adopted records keep using the private host even if the catalog
	// later changes. A previously working system/custom host is left alone.
	adopted := cryofallManagedRecord(program, args)
	parent := cryofallRuntimeParent(dir)
	if !adopted {
		if _, err := os.Lstat(filepath.Join(parent, cryofallDotnet.dirName)); os.IsNotExist(err) && programUsable(dir, program) {
			plan.MissingDeps, plan.DepsHint = missingLauncherDeps(plan.Program, false, plan.Args)
			return plan
		}
	}
	err := cryofallPlatformError()
	if err == nil {
		err = validateCryofallAssembly(dir)
	}
	if err == nil {
		err = privateDotnetReady(parent, cryofallDotnet)
	}
	if err != nil {
		plan.NeedRedeploy = true
		plan.Reason = fmt.Sprintf("CryoFall 私有 .NET 环境不可用，请在「Steam 游戏」重新部署: %v", err)
		return plan
	}
	plan.Program = cryofallRelHost
	plan.Args = []string{cryofallDLL, args[1]}
	plan.ProgramChanged = !sameProgram(plan.Program, program)
	plan.ArgsChanged = !sameArgs(plan.Args, args)
	plan.Notes = append(plan.Notes, "已校验 CryoFall 私有 .NET 6.0.36 运行时")
	return plan
}

// CryofallPrivateCommand transforms only an adopted stock record. The server
// manager resolves the program against the deployment root before setting cwd.
func CryofallPrivateCommand(dir, appid, program string, args, env []string) (string, []string, []string, bool) {
	if appid != cryofallAppID || !cryofallManagedRecord(program, args) {
		return "", nil, nil, false
	}
	hostDir := filepath.Dir(privateDotnetProgram(cryofallRuntimeParent(dir), cryofallDotnet))
	// CryoFall starts its separate compiler by the bare command "dotnet".
	// Keep the verified host first in both runtime lookup and PATH.
	privateEnv := make([]string, 0, len(env)+5)
	var inheritedPath string
	for _, assignment := range env {
		key, value, _ := strings.Cut(assignment, "=")
		switch key {
		case "DOTNET_ROOT", "DOTNET_ROOT_X64", "DOTNET_MULTILEVEL_LOOKUP", "DOTNET_ROLL_FORWARD":
		case "PATH":
			inheritedPath = value
		default:
			privateEnv = append(privateEnv, assignment)
		}
	}
	if inheritedPath == "" {
		inheritedPath = "/usr/bin:/bin"
	}
	privateEnv = append(privateEnv, "DOTNET_ROOT="+hostDir, "DOTNET_ROOT_X64="+hostDir, "DOTNET_MULTILEVEL_LOOKUP=0", "DOTNET_ROLL_FORWARD=LatestPatch")
	privateEnv = append(privateEnv, "PATH="+hostDir+string(os.PathListSeparator)+inheritedPath)
	return filepath.Join(dir, filepath.Dir(cryofallDLL)), []string{filepath.Base(cryofallDLL), args[1]}, privateEnv, true
}
