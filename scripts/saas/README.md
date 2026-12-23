# XMesh SaaS 发行与部署

`xmesh-saas` 是独立的 Agent 客户端，包含 connector。下文以发行版本 `v0.1.0-saas.27` 为例，Git 标签用 `saas-v0.1.0-saas.27`。每次更改附件都要增加独立版本号。以下命令从仓库根目录运行，`rtk` 是开发机的命令前缀，普通终端可省略。`release.py` 需要 Python 3.11+ 和支持 `ssh-keygen -Y` 的 OpenSSH。

## 给控制台生成一条命令安装

运营方先将完整发行附件置于 `$DIST`，从已审核的配置中取得 `$TRUSTED_PUB`。将 `--server` 替换为平台对外的 HTTPS 源。脚本会验证清单签名和全部附件，然后分别输出一行 Bash/Zsh 和一行 PowerShell。向用户展示对应的一行即可。

```sh
version='v0.1.0-saas.27'
rtk python3 scripts/saas/release.py commands --public-key "$TRUSTED_PUB" --version "$version" --input "$DIST" --server https://mesh.example.com
```

- 普通安装会查找当前用户的经典版节点，显示服务、独占程序和保留范围。用户确认后安装 SaaS 并迁移，管理连接在线后卸载旧服务和独占程序。多节点机器可给安装脚本增加 `--source "状态目录"` 或 `-Source "状态目录"`。恢复用 `rollback --server https://mesh.example.com`。详见[接管和回退](../../docs/saas.md#从经典版切换到-saas)。
- 若需保留完整旧安装，生成命令时追加 `--switch`。安装器分别使用 `--switch` 和 `-SwitchNode`，要求存在可切换的旧节点，停用旧服务并开启 SaaS 登录启动。
- 手动迁移入口在生成命令时追加 `--migrate`。先停止原节点，运行后由客户端发现来源并确认工作区和授权。多来源时先安装，再用 `connect --server https://mesh.example.com --migrate --source <原状态目录>`。后续连接省略迁移参数。
- 自建发行源需为 `commands`、`build` 和 `package` 指定相同的 `--root https://downloads.example.com/releases`。默认根目录为 `https://github.com/tzf1003/xmesh/releases/download`。
- 首次安装的信任来自已审核的控制台或企业设备管理系统。单行命令固定版本、HTTPS 地址和对应脚本的 SHA-256，脚本内置批准的 Ed25519 公钥。Unix 安装器先验签，再核验对应架构的客户端。Windows 安装器用脚本内固定的 SHA-256 核验对应架构的程序，由核验后的程序在安装前验签原始清单并校验名称、大小和摘要。普通安装由验签后的临时客户端运行 `install` 完成预检，接管确认后才写入安装目录。新设备安装后由持久客户端执行 `connect`。终端输入留给配对确认。只在受信任入口分发命令，避免将下载站上的摘要直接作为信任依据。
- macOS 需 Bash、curl、OpenSSL、OpenSSH 和支持 `plutil -extract` 的系统。Linux 需 Bash、curl、OpenSSL、OpenSSH 和 Python 3。Windows 需 PowerShell 5.1+ 和允许执行已审核脚本的组织策略。Pi 工作进程需要本机 Node.js ≥ 22.19，见 [Pi 运行说明](../../packages/saas-pi/README.md)。
- 安装路径为 `$HOME/.local/bin/xmesh-saas` 和 `%LOCALAPPDATA%\Programs\xmesh-saas\xmesh-saas.exe`。脚本直接使用完整路径启动。按需将对应目录加入用户 PATH。接管时原配置与回退备份留在本机私有目录。新工作区默认只读，所属账号可在控制台切换访问权限。兼容参数 `--readonly` 或 `-ReadOnly` 可在启动时恢复只读。`--no-launch` 或 `-NoLaunch` 仅安装。
- 通过 `commands --background` 生成带登录自启的安装命令，或向安装器传入 `--background` 或 `-Background`。首次配对后 Agent 使用当前用户的登录服务常驻，MCP 授权由设备管理员单独确认。前台模式和免安装命令适合临时会话。

### 离线附件安装

在可信工作站执行 `verify` 后通过受管介质传送已核验的目录，或使用独立渠道核对安装脚本 SHA-256。下面使用发行目录中已写入公钥与版本的脚本。安装阶段读取本地附件，启动后仍需连接平台。

```sh
rtk python3 scripts/saas/release.py verify --public-key "$TRUSTED_PUB" --version "$version" --input "$DIST"
rtk bash "$DIST/install-saas.sh" --offline "$DIST" --version "$version" --server https://mesh.example.com
```

```powershell
& "$DIST\install-saas.ps1" -Offline $DIST -Version 'v0.1.0-saas.27' -Server 'https://mesh.example.com'
```

## 用本地构建文件发版

### 信任与密钥

公钥是 OpenSSH Ed25519 单行 `.pub`。企业可管理自己的发行密钥，SaaS 官方镜像使用运营方带外发布的公钥。密钥管理员在隔离签名机生成密钥，保管私钥并通过独立渠道公布公钥指纹。示例路径位于源码及发行目录之外。

```sh
rtk ssh-keygen -t ed25519 -f "$SIGN_KEY" -C 'xmesh-saas release'
rtk ssh-keygen -lf "$SIGN_KEY.pub" -E sha256
```

构建和部署人员比对批准的指纹后，将公钥存入受管配置，例如 `TRUSTED_PUB=/etc/xmesh/saas-publisher.pub`。使用 `rtk ssh-keygen -lf "$TRUSTED_PUB" -E sha256` 复核。客户端和安装器只嵌入公钥，签名机使用 `$SIGN_KEY`。验签器拒绝从发行目录读取信任配置。安装记录绑定公钥指纹，轮换需先通过可信管理渠道核验并安排重新部署。HTTPS 证书与发行签名分别管理。企业自签 HTTPS 时，向终端和反代部署受信 CA 并校验证书域名，保留客户端的证书验证。

### 构建与封装

使用 `go.mod` 对应的 Go 版本和 Node.js ≥ 22.19。`$WORK` 为本次发行的专用空目录。下面的命令生成全平台附件。单机联调只选本机 `--target`，并在 `package` 上追加 `--partial`。Linux 目标同时生成同版本服务端。需要签署已有构建文件时，从 `package` 开始，核对原始文件名及编译参数与 `build` 一致。

```sh
version='v0.1.0-saas.27'
DIST="$WORK/saas-$version"
rtk npm ci --prefix packages/saas-pi
rtk npm run build --prefix packages/saas-pi
rtk env XMESH_PI_REQUIRE_BUNDLE=1 go test -count=1 -run TestEmbeddedPi ./internal/saaspi
rtk go list -deps ./cmd/xmesh-saas ./cmd/xmesh-server | rtk python3 scripts/saas/release.py check-deps
for target in darwin-arm64 darwin-amd64 linux-arm64 linux-amd64 windows-arm64 windows-amd64; do
  rtk python3 scripts/saas/release.py build --target "$target" --version "$version" --public-key "$TRUSTED_PUB" --out "$WORK/raw" || exit 1
done
rtk python3 scripts/saas/release.py package --version "$version" --public-key "$TRUSTED_PUB" --sign-key "$SIGN_KEY" --input "$WORK/raw" --out "$DIST"
rtk python3 scripts/saas/release.py verify --version "$version" --public-key "$TRUSTED_PUB" --input "$DIST"
```

同一源码的各平台可复用生成的 `internal/saaspi/assets/worker.cjs.gz`。构建器核对每份客户端内嵌的 worker 字节、Go 主包、平台、版本、公钥和分发根。客户端注入 `main.version`、`internal/saasupdate.publisherKey`（OpenSSH 公钥第二列）和 `internal/saasupdate.channelRoot`，服务端注入 `main.buildVersion`。Linux 编译关闭 cgo。制品检查要求客户端包含 QUIC 与 go-keyring，两个命令的运行时依赖均应与 Tailscale、WireGuard 和 gVisor 隔离。

### GitHub 独立预发布

也可在受控构建机用上文的 `package` 和 `verify` 完成离线签名，创建同名 Git 标签后把已验证的整套附件发布为 GitHub 预发布，使用 `--prerelease --latest=false`。仓库未设置发行公钥变量时自动构建和发布工作流会跳过，避免与离线签名重复发布。

使用 GitHub Actions 签名时，在仓库变量 `XMESH_SAAS_PUBLISHER_KEY` 预置整行已审核公钥。将独立非交互签名用的 OpenSSH 私钥存入 `saas-release` 受保护环境的 `XMESH_SAAS_SIGNING_KEY`，限制标签来源和审批人。先保护 `saas-v*` 标签并审核对应提交。工作流只接收规范 `saas-vMAJOR.MINOR.PATCH-saas.N` 标签，在每个构建任务内先生成 Pi，再检查依赖、交叉编译、测试并汇总签名。发布使用已存在的标签和 `--prerelease --latest=false`。经典发布及安装通道沿用原契约。

## 两种分发目录

### 安装和更新源

完整目录为 `<root>/saas-v0.1.0-saas.27/`。`saas-manifest.json` 为 UTF-8 原文，`saas-manifest.json.sig` 是 OpenSSH SSHSIG 签名，命名空间 `xmesh-saas-update`，签名算法 Ed25519，消息预哈希 SHA-512。保留原始字节与换行。清单包含 `schema_version=1`、`product=xmesh-saas`、`channel=saas`、`version`、`tag` 和下表三个映射。每个值含 `name`、字节数 `size` 和小写十六进制 `sha256`。

| 字段 | 键 | 同目录附件 |
|---|---|---|
| `clients` | `darwin`、`linux`、`windows` 分别搭配 `-amd64` 或 `-arm64` | `xmesh-saas-v0.1.0-saas.27-<target>`，Windows 加 `.exe` |
| `servers` | `linux-amd64`、`linux-arm64` | `xmesh-server-v0.1.0-saas.27-<target>.tar.gz`，包含同名目录下的 `xmesh-server` |
| `installers` | `install-saas.sh`、`install-saas.ps1` | 与键同名，控制台使用验签后各自的 `sha256` |

GitHub 自动发现按数字比较 SaaS 预发布版本，忽略草稿，最多扫描 10 页，每页 100 项。遇到 GitHub 列表接口限流时，客户端读取同一仓库的公开发布订阅，按 SaaS 标签选择候选版本。订阅只提供版本号，清单与附件仍从固定发行地址下载，并按内置公钥验签。订阅只包含近期版本，必要时使用 `--version` 指定已发布版本。

自建更新源先发布完整版本目录，再将当前 `saas-manifest.json` 和 `.sig` 同步到 `<root>/` 供自动发现。建议以目录切换方式同步两份文件。指定 `--version` 时直接访问版本目录。

### hostportal 免安装下载

```sh
XMESH_SAAS_DIR="$WORK/portal-$version"
rtk python3 scripts/saas/release.py export-portal --version "$version" --public-key "$TRUSTED_PUB" --input "$DIST" --out "$XMESH_SAAS_DIR"
rtk env XMESH_SAAS_PORTAL_TEST_DIR="$XMESH_SAAS_DIR" go test -count=1 ./scripts/saas
```

`--out` 指向新目录，完成验签、全部附件校验和复制复核后一次性生成。从 v0.1.0-saas.16 开始，先将服务端升级到支持 `takeover` 字段的版本，再挂载新目录，也可同时切换服务端和目录。旧版服务端会拒绝含该字段的下载清单，回退时请一并恢复原目录。将该目录只读挂载给 `xmesh-server --saas-client-dir <目录>`，切换版本后重启服务。对外提供 `/saas/manifest.json`，形如 `{"version":"v0.1.0-saas.27","sha256":{"darwin-arm64":"<64位小写十六进制>"}}`。文件路径为 `/saas/v0.1.0-saas.27/xmesh-saas-<target>[.exe]`。若两份安装器都支持自动切换，导出目录还包含同版本的安装器，清单的 `installers` 记录 `install-saas.sh` 和 `install-saas.ps1` 的 SHA-256。控制台核对摘要后在当前用户目录持久安装。同目录下的 `saas-manifest.json` 及 `.sig` 是签名清单原文与独立签名，摘要在 `verification` 中。安装器支持接管时，导出清单还会标记 `takeover: true`，控制台将「安装 SaaS」作为默认选项。安装脚本优先从平台的同版本目录下载清单、签名与客户端。下载失败时尝试内置发行源，验签或摘要校验失败时终止安装。旧下载目录继续提供临时运行和手动迁移。

### 保留已分发的安装命令

`v0.1.0-saas.23` 起，官方导出清单包含 `github_fallback: true`。请同时升级服务端与下载目录，回退时恢复原配套版本。控制台命令在平台下载失败后从同一 GitHub 标签重试，两个来源使用同一个脚本摘要。自建发行源沿用平台的下载地址。

将仍在使用的已发布版本分别验签并导出到当前下载目录的 `archive/<版本号>`。例如，保留已有的 `v0.1.0-saas.16` 安装命令时，`OLD_DIST` 指向该版本的完整签名发行包。

```sh
old='v0.1.0-saas.16'
rtk python3 scripts/saas/release.py export-portal --version "$old" --public-key "$TRUSTED_PUB" --input "$OLD_DIST" --out "$XMESH_SAAS_DIR/archive/$old"
```

也可以把维护好的归档目录单独只读挂载到 `/saas/archive`。每个版本目录内都有独立的 `manifest.json` 和同名资源子目录。服务启动时按清单验证文件并保持打开，最多保留 32 个归档版本。目录名须与清单一致且与当前版本不同。归档缺件、摘要不符或超过上限时启动检查会失败。升级前在隔离环境中用上文的 `TestPortalExport` 检查整个目录，将上一个版本加入归档，核对新旧脚本和签名文件的下载结果。撤回版本时从只读挂载中移出对应目录并重启服务。

## 自建服务端与 Compose

`server-context` 核验完整发行包，抽取受签名保护的 Linux 二进制，并复制本仓库的 Dockerfile。镜像由 `scratch` 和对应架构的 `xmesh-server` 组成。`compose.yml` 还需要上一步的下载目录。使用绝对路径，预先准备状态目录、TLS 文件和宿主机 CA 包。新状态目录由容器 UID/GID `65532:65532` 持有，权限 `0700`。专用 TLS 目录内只放 `fullchain.pem`、`key.pem`，仅授权服务账号读取，私钥权限建议 `0400`。宿主机 CA 文件默认 `/etc/ssl/certs/ca-certificates.crt`，可用 `XMESH_CA_BUNDLE` 指定。公网开放前通过部署系统安全注入 `XMESH_SIGNUP_CODE`，留空时允许自助注册。

```sh
export XMESH_SAAS_VERSION="$version" XMESH_SAAS_DIR
export XMESH_SERVER_CONTEXT="$WORK/image-$version"
export XMESH_ISSUER=https://mesh.example.com
export XMESH_STATE_DIR=/srv/xmesh-saas/state XMESH_TLS_DIR=/srv/xmesh-saas/tls
rtk python3 scripts/saas/release.py server-context --version "$version" --public-key "$TRUSTED_PUB" --input "$DIST" --out "$XMESH_SERVER_CONTEXT"
rtk docker compose -f scripts/saas/compose.yml config --quiet
rtk docker compose -f scripts/saas/compose.yml build server
rtk docker compose -f scripts/saas/compose.yml run --rm --no-deps server version
rtk docker compose -f scripts/saas/compose.yml up -d --no-build server
rtk curl -qfsS https://mesh.example.com/healthz
```

示例仅将 TCP 9443 映射到宿主机环回地址，默认启用 `--device-websocket`，同时提供 WebSocket 与 HTTPS 兼容通道。反代保留真实 Host，使用平台域名作为回源 TLS SNI 并验证证书，为 `GET /v1/device-transport` 透传 WebSocket Upgrade 和 `Sec-WebSocket-Protocol`，允许长连接。`POST /v1/device-poll` 需透传 `Authorization`、`Content-Type`、`X-Xmesh-Poll`、`X-Xmesh-Seq`、`X-Xmesh-Ack` 和原始二进制请求体。关闭缓存、缓冲和内容改写，日志中排除授权头与正文。默认 OAuth 上限为 `devices:read sys:* fs:read:*`，按需调整。仅状态目录可持久写入。具体约束见[自建服务说明](../../docs/hosted.md)。

升级服务端前停机备份完整状态和证书，保留旧镜像及只读下载目录。用新版本生成新的两份目录，核对 `version` 后再切换。单实例持有状态目录。启动失败时，确认状态格式兼容后恢复上一镜像和下载目录，保留最新授权与撤销记录。

## 客户端更新与恢复

将 `export-portal` 生成的完整目录以只读方式挂载到 `--saas-client-dir`。该目录的版本就是「设备总览」的更新目标。切换目录前请核对已发布的签名附件和正在执行的任务。新版本可通过已登记平台获取发行包，旧 Agent 仍需访问其编译时指定的发布源。批量操作及健康检查见[在云端更新 Agent](../../docs/saas.md#在云端更新-agent)。

```sh
rtk xmesh-saas update --check
rtk xmesh-saas update --version v0.1.0-saas.27
rtk xmesh-saas update --offline "$DIST"
rtk xmesh-saas update --base-url https://downloads.example.com/releases
```

`update` 默认从编译时配置的来源查找新版。`--check` 仅验清单和版本。更新器使用本机平台的附件，在目标旁的私有 `.xmesh-saas-update` 目录加锁，校验字节、Go 主包、平台和 `version` 输出后替换，再运行版本探测。已安装版本为下限，同版须同摘要。失败时保留原文件或从已核验备份恢复。中断后用相同版本安装命令重试，保留 `installed.json` 和临时备份。若文件与记录不符，先核对发布公钥、路径和文件摘要，隔离冲突文件后用原可信版本修复。已运行进程在下次启动时使用新版本，按原配置重启 Agent 和已启用的 connector。
