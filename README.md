# CCGSL for Linux

CCGSL for Linux 是运行在 Linux 上的游戏开服和管理工具。服务器上运行一个集成 Web 界面的 Go 程序，用户通过浏览器创建服务器、查看控制台和管理存档。界面使用 Vue 3 和 [WinUIonWeb](https://github.com/Furry-Xiyi/WinUIonWeb)。

## 主要功能

| 功能 | 说明 |
| --- | --- |
| Minecraft | 创建 Java 版和基岩版服务器，支持 Vanilla、Paper、Fabric、Forge、NeoForge 等核心，提供 Java 下载、现有服务端导入和整合包安装。 |
| 游戏服务器 | 使用 SteamCMD 安装和管理专用服务器，支持自定义 App ID，以及 tModLoader 独立安装和 CryoFall 的实例级 .NET 运行时。游戏所需的 Steam 许可、系统库和硬件因游戏而异。 |
| 日常管理 | 启停服务器、查看实时控制台和资源占用、编辑配置文件、管理下载和计划任务。也可托管已有宿主机启动脚本。 |
| 下载与扩展 | 从创云镜像或 FastMirror 获取核心，通过 Modrinth、CurseForge、Hangar 等来源查找对应的模组和插件。 |
| 备份与恢复 | 支持本地备份、CCGSL 云存档上传和恢复。跨平台恢复后，按目标 Linux 服务器的运行环境核对核心、Java 和启动参数。 |
| AI 和 MCP | 支持 AI 开服助手、OpenAI 兼容接口及 MCP HTTP、stdio 接入。Web 界面中的 AI 写操作需要确认。 |

## 下载 v1.5.6

[GitHub](https://github.com/CoreCreate-Team/CCGSL-for-Linux) 是主仓库，[Gitee](https://gitee.com/shanghai-xinchuang-and-network/ccgsl-for-linux) 提供源码镜像和发行版。两个仓库均可公开访问。

从 [Gitee v1.5.6](https://gitee.com/shanghai-xinchuang-and-network/ccgsl-for-linux/releases/tag/v1.5.6) 或 [GitHub v1.5.6](https://github.com/CoreCreate-Team/CCGSL-for-Linux/releases/tag/v1.5.6) 下载以下文件，并将它们放在 Debian 服务器的同一目录。发行包适用于 Linux x86-64（`uname -m` 显示 `x86_64`）。ARM64 可从源码构建，游戏和运行时是否支持 ARM64 取决于对应上游。

- `ccgsl-linux-1.5.6.tar.gz`
- `ccgsl-linux-1.5.6.tar.gz.sha256`

校验发行包，成功时会显示 `ccgsl-linux-1.5.6.tar.gz: OK`。

```bash
sha256sum -c ccgsl-linux-1.5.6.tar.gz.sha256
```

## 在 Debian 或 Ubuntu 上安装

系统服务安装需要正在运行的 systemd 和 sudo 权限。

### 一条命令安装 v1.5.6

在已安装 `curl` 的 Linux x86-64 服务器上复制整个命令块执行一次。命令优先从 Gitee 获取 v1.5.6 的安装脚本和发行清单，获取失败时使用 GitHub 上的同一标签。安装器从 Gitee 下载发行包，校验 SHA-256 后开始安装。整个过程无需登录。

```bash
(
  set -e
  gitee_release=https://gitee.com/shanghai-xinchuang-and-network/ccgsl-for-linux/raw/v1.5.6
  github_release=https://raw.githubusercontent.com/CoreCreate-Team/CCGSL-for-Linux/v1.5.6
  work_dir=$(mktemp -d "${CCGSL_TMPDIR:-/var/tmp}/ccgsl-release.XXXXXX")
  trap 'rm -f -- "$work_dir/ccgsl-install.sh" "$work_dir/release.json"; rmdir -- "$work_dir"' EXIT
  fetch_release_file() {
    curl -fsSL --connect-timeout 8 --max-time 20 "$gitee_release/$1" -o "$2" ||
      curl -fsSL --connect-timeout 8 --max-time 30 "$github_release/$1" -o "$2"
  }
  fetch_release_file ccgsl-install.sh "$work_dir/ccgsl-install.sh"
  fetch_release_file releases/latest.json "$work_dir/release.json"
  sudo env CCGSL_TMPDIR="$work_dir" bash "$work_dir/ccgsl-install.sh" --version 1.5.6 \
    --manifest "$work_dir/release.json" \
    --host 127.0.0.1 --port 8080 --no-mirror
)
```

### 从已下载的发行包安装

把 [v1.5.6 安装脚本](https://github.com/CoreCreate-Team/CCGSL-for-Linux/blob/v1.5.6/ccgsl-install.sh) 放到发行包所在目录后执行。

```bash
sha256sum -c ccgsl-linux-1.5.6.tar.gz.sha256 &&
  sudo bash ccgsl-install.sh --binary ./ccgsl-linux-1.5.6.tar.gz \
    --sha256 "$(awk 'NR == 1 { print $1 }' ccgsl-linux-1.5.6.tar.gz.sha256)" \
    --host 127.0.0.1 --port 8080 --no-mirror
```

安装脚本将程序放在 `/opt/ccgsl/ccgsl-linux`，以系统用户 `ccgsl` 启动并启用 `ccgsl.service`。默认数据目录为 `/opt/ccgsl/data`。示例绑定回环地址，并保留系统现有软件源。x86-64 主机如需补装 SteamCMD 依赖，可在首次安装时加上 `--with-steam-libs`。

```bash
sudo systemctl status ccgsl.service --no-pager
curl -fsS http://127.0.0.1:8080/api/health
sudo journalctl -u ccgsl.service -n 100 --no-pager
```

如需在自己的电脑上访问，在电脑上执行 `ssh -N -L 8080:127.0.0.1:8080 用户名@服务器地址`，再打开 [http://127.0.0.1:8080](http://127.0.0.1:8080)。首次进入时按页面提示创建面板管理员。需要通过域名访问时，可在 HTTPS 反向代理后保留上述回环监听。

## 直接运行 Go 程序

仅启动已构建的程序时无需安装 Go 或 Node.js，也不需要 systemd。请用普通用户执行：

```bash
sha256sum -c ccgsl-linux-1.5.6.tar.gz.sha256 &&
  tar -xzf ccgsl-linux-1.5.6.tar.gz &&
  ./ccgsl-linux --host 127.0.0.1 --port 8720 --data "$HOME/ccgsl-data"
```

程序在前台运行，按 `Ctrl+C` 停止。浏览器使用 [http://127.0.0.1:8720](http://127.0.0.1:8720)，远程访问时将上面的 SSH 转发命令中的两个 `8080` 都换成 `8720`。更多启动参数可用 `./ccgsl-linux --help` 查看。需要作为 MCP stdio 子进程启动时，使用 `./ccgsl-linux --mcp-stdio --data "$HOME/ccgsl-data"`。

## 升级和卸载

- **systemd 部署升级**。备份数据目录，用新发行包和对应校验文件重跑安装命令并加上 `--force`。保留之前的端口、监听地址、安装目录和数据目录参数。升级结束后检查服务状态及 `/api/health`。
- **独立程序升级**。先停止旧进程，再用已校验的新版程序替换原二进制，启动时沿用同一个 `--data` 路径。
- **卸载 systemd 部署**。用 [卸载脚本](ccgsl-uninstall.sh) 执行 `sudo bash ccgsl-uninstall.sh`。默认保留数据和系统用户。安装时修改过单元名、目录或用户的，请把相同参数传给卸载脚本。

### 程序内更新源

从 v1.5.6 起，程序默认从 [Gitee Linux 发行版](https://gitee.com/shanghai-xinchuang-and-network/ccgsl-for-linux/releases) 检查和下载更新。公开发行版可直接检查和下载。每个版本需要在发行清单或同名 `.sha256` 附件中提供摘要。

对于私有 Gitee 仓库，请为程序单独配置仅有该仓库读取权限的凭据。把凭据保存到运行用户可读的 `0600` 文件，用 `CCGSL_GITEE_UPDATE_TOKEN_FILE` 指向该文件的绝对路径。systemd 安装可通过 `sudo systemctl edit ccgsl.service` 在 `[Service]` 下设置该环境变量，再重启服务。设置页面只显示更新源地址。

从旧版升级时，可下载最新发行包，再按上面的方式就地升级。

## 从源码构建

需要 Go 1.24 或更高版本，以及 Node.js 22.12 或更高版本。使用以下命令构建：

```bash
git clone https://github.com/CoreCreate-Team/CCGSL-for-Linux.git &&
  cd CCGSL-for-Linux &&
  (cd frontend && npm ci && npm run build) &&
  mkdir -p backend/ui bin &&
  cp -R frontend/dist/. backend/ui/ &&
  (cd backend && GOTOOLCHAIN=local CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' -o ../bin/ccgsl-linux .)
```

Go 编译会嵌入 `backend/ui/`，因此必须在编译前端并复制产物之后执行。编译结果位于 `bin/ccgsl-linux`，可按「直接运行 Go 程序」一节启动。

| 目录 | 内容 |
| --- | --- |
| [`backend/`](backend/) | Go 服务、HTTP API、控制台事件流、游戏进程管理、MCP 和云存档。 |
| [`frontend/`](frontend/) | Vue 3、Vite、WinUIonWeb 组件和面板页面。 |
| [`releases/`](releases/) | 版本、发行包地址和 SHA-256 摘要。 |

## 许可证

本项目采用 [GNU GPL v3](LICENSE)。第三方组件的许可证见各组件随附文件。
