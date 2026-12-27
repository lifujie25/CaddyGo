# Caddy Manager Go

一个轻量的 Caddy 反向代理管理面板，适合个人服务器和小型 VPS。

开发中的 Go 版将管理面板、Caddy 核心、三个 DNS 验证模块及 DDNS 全部编译到同一个可执行文件。无需单独安装 Caddy。

当前版本：`0.0.1`

维护者执行 `bash push.sh "发布说明"` 时自动递增版本（逢十进位），推送对应 Git Tag，并由 GitHub Actions 发布二进制及 Docker 镜像。

开发中的变更见 [更新记录](CHANGELOG.md)，本地改动不代表已发布新版本。

自用或小范围维护按“本地开发 → 必要的本地检查 → 保存到 GitHub”进行，相关改动可以一起保存，需要给使用者更新时再发布版本。日常可直接使用 `main`，较大修改需要隔离时再建分支，不强制 PR 或多人审批。完整 Linux 安装检查按改动范围运行。

## 项目文档

- [本地开发说明](docs/DEVELOPMENT.md)：目录用途、启动、测试和每次修改的流程。
- [发布、备份与恢复](docs/OPERATIONS.md)：版本管理、备份范围和恢复步骤。
- [正式发版流程](docs/RELEASING.md)：从版本准备、自动检查到发布包及安装升级。
- [本地清理计划](docs/CLEANUP.md)：检查频率、文件保留规则和空间增长处理。
- [开发约定](AGENTS.md)：维护项目时遵循的规则。
- [修改记录模板](docs/templates/CHANGE.md)：记录需求、完成条件、验证和交付状态。

## 功能

- 独立创建和命名监听端口，在其下添加多个域名子规则；端口和子规则支持分别启停，修改端口可同步移动其全部规则
- 监听端口支持手动公网 IPv4 / IPv6 TCP 检测，通过 ipify 获取出口 IP 并发送 IP 与端口给 Globalping 外部节点（报告可能公开），显示可达性及检测时间
- 开启 HTTPS 后自动处理标准 HTTP 端口与 TLS 端口上的 HTTP 重定向
- 配置域名、上游地址和上游协议
- 创建可复用的 IPv4/IPv6 黑白名单，支持 IP 地址及 CIDR 网段，绑定监听端口与反代、重定向子规则；双层限制同时生效
- 自动封禁可按请求频率、HTTP 方法、路径前缀、响应状态码及 User-Agent 关键字计数，达到阈值返回 429，支持查看及提前解封
- 独立重定向页面，与反代共用监听端口，支持 301、302、307、308 状态码及保留原路径与查询参数
- 按站点选择普通自动 HTTPS 或 DNS-01 验证，支持泛域名证书
- 独立证书支持 Let’s Encrypt 与 ZeroSSL（ZeroSSL 使用邮箱自动申请 EAB 凭据）
- 独立申请泛域名和单域名证书、查看签发机构及有效期、下载证书和私钥，匹配现有独立证书或启用的泛域名证书时自动复用，覆盖的子域无需再次申请；其余域名自动申请和续期
- Cloudflare、阿里云 AliDNS、腾讯云 DNSPod API 凭据接入
- DDNS 单任务支持同时更新 IPv4 A 与 IPv6 AAAA，显示各自公网 IP、检查时间及状态，支持独立启停、5 分钟定时检查、手动检查及从反代子规则关联或创建任务
- 站点备注
- Caddy 配置校验、应用和失败回滚
- 证书申请中、正常、即将续期和异常状态提示
- 修改同一域名的上游或备注时复用现有证书
- 配置导入、导出和备份
- 首次设置管理员账号和密码
- LiquidGlass-Vue 液态玻璃界面，桌面和移动端适配，密集列表使用轻量渲染
- Favicon、PWA 和 Apple 主屏图标

## 一键安装

目标环境为 Debian 12 / Ubuntu 24.04 + systemd；其他发行版需另行验证。默认安装最新正式 Release，不安装 `main` 的开发源码。请使用 root 执行：

```bash
caddy_installer="$(mktemp)" && curl -fL https://github.com/lifujie25/CaddyManager-go/releases/latest/download/install.sh -o "$caddy_installer" && bash "$caddy_installer" && rm -f "$caddy_installer"
```

固定安装指定版本（以下以 `go-v0.0.1` 为例，使用前确认该版本已在发布页提供附件）：

```bash
caddy_installer="$(mktemp)" && curl -fL https://github.com/lifujie25/CaddyManager-go/releases/download/go-v0.0.1/install.sh -o "$caddy_installer" && CADDY_MANAGER_VERSION=go-v0.0.1 bash "$caddy_installer" && rm -f "$caddy_installer"
```

旧 Flask 版本的源代码保留用于历史数据迁移测试。没有可用正式 Release、缺包或校验失败时，入口会明确报错停止，不会回退安装开发源码。日常推送开发代码不改变默认安装版本，指定版本仍通过对应正式附件安装。

安装脚本会：

1. 下载正式发布包并核对 SHA256，安装对应 Linux 架构的内置 Caddy Go 程序（历史版本仍使用 Flask）；
2. 备份已有 Caddyfile 和 systemd drop-in；
3. 安装单一 caddy-manager 服务；
4. 内置代理引擎使用面板生成的 Caddyfile；
5. 校验并启动单一服务，启用开机自启和异常自动重启；
6. 写入安装版本、来源提交和安装检查状态。

面板默认监听 `127.0.0.1:7080`。首次访问时设置管理员账号和密码。需要从其他设备访问时，建议通过 HTTPS 域名、Tailscale 或 SSH 隧道进入面板。

## DNS 验证与 DDNS（Go 版）

普通域名默认使用 Caddy 自动 HTTPS，需要满足 HTTP-01 或 TLS-ALPN-01 的域名解析和公网端口验证条件。DNS-01 通过修改 TXT 记录完成验证，支持泛域名，并可在内网或 CGNAT 场景申请公开可信证书。代理访问仍取决于实际网络连通性。

| DNS 服务商 | 所需凭据（环境变量） | 证书验证与 DDNS |
| --- | --- | --- |
| Cloudflare | `CF_API_TOKEN` | DNS-01、A、AAAA |
| 阿里云 AliDNS | `ALIYUN_ACCESS_KEY_ID`、`ALIYUN_ACCESS_KEY_SECRET` | DNS-01、A、AAAA |
| 腾讯云 DNSPod | `TENCENTCLOUD_SECRET_ID`、`TENCENTCLOUD_SECRET_KEY` | DNS-01、A、AAAA |

每个服务商使用一组凭据。Cloudflare 使用限于目标 Zone、含 Zone Read 和 DNS Edit 的 API Token。阿里云使用具有所需 DNS 查询和记录修改权限的 RAM 子账号 AccessKey。腾讯云使用具有所需 DNSPod 查询和修改权限的 CAM 子账号 API 密钥。

若启用 Cloudflare 橙云或其他上级代理，请将实际代理出口的官方 IP 网段填入 `CADDY_MANAGER_TRUSTED_PROXIES` 并重启。直接访问时无需配置；仅信任所配置代理添加的 `X-Forwarded-For`。

Go 版已经内置 Caddy 与三个 DNS 插件，安装或运行面板即可使用，无需另外编译代理引擎。

在面板「DNS 服务商」页填写对应 API 凭据，凭据保存在权限为 0600 的 SQLite 数据库中，同时供 DNS-01 和 DDNS 使用。未配置时申请证书和添加 DDNS 会提示先填写。也可通过原环境变量方式设置凭据；环境变量变更后重启服务：

```bash
sudo systemctl restart caddy-manager
```

服务商页面仅显示凭据配置状态，不回显密钥。在「证书管理」选择申请证书可直接填写 `*.example.com`，并可同时申请根域名证书；无需创建反代站点。泛域名覆盖一级子域名，根域名需要另一张证书。DDNS 只需填写完整记录域名（如 `home.example.com`）并选择 A、AAAA 或同时选择两种类型，解析区域默认按公共后缀规则推断，也可在高级设置手动填写委托子域。任务会通过 HTTPS 公网 IP 服务获取对应协议的出口地址，查询现有记录，仅在值变化时写入，或在记录不存在时创建。同域名的反代规则共享 DDNS 任务，在子规则编辑器可分别启停 IPv4（A）与 IPv6（AAAA），并同步到动态 DNS 列表。请为每个任务分配唯一记录，DNSPod 使用默认线路。多个同名同类型记录出现时任务会报告失败。DDNS 的删除操作仅移除定时任务，DNS 记录需在服务商侧维护。

凭据由服务器管理员管理。如果公网出口使用代理、多 WAN 或内网 NAT，请确认检测到的地址适用于要公布的记录。实际 DDNS 可达性取决于运营商、端口转发和防火墙。

## Docker 容器

Docker Hub 镜像由 GitHub Actions 构建，支持 Linux AMD64 / ARM64，并使用正式 Release 中已经验证的二进制。容器默认以 UID/GID 65532 运行，工作数据存储在 `/data`，命名卷可直接用于升级保留数据。

推荐直接使用仓库提供的 [compose.yaml](compose.yaml)：

```bash
curl -fLO https://raw.githubusercontent.com/lifujie25/CaddyManager-go/main/compose.yaml
docker compose up -d
```

首次访问 `http://服务器IP:7080` 时直接设置管理员账号和密码。首次配置完成前请仅在可信网络开放管理面板，也可自行设置可选的 `CADDY_MANAGER_SETUP_TOKEN`。

`7080` 为管理面板端口。Compose 中的 `80`（HTTP、自动 HTTPS 跳转及 HTTP-01 验证）、`443`（HTTPS）、`443/udp`（HTTP/3，可选）为反代监听端口示例，请根据面板中实际使用的监听端口增删或修改。自定义监听端口可添加对应映射，例如 `"8899:8899"`。

容器会自动重启，升级时使用同一数据卷。绑定宿主机目录时，该目录需允许 UID 65532 写入。

```bash
docker compose pull
docker compose up -d
```

## 单文件运行和升级

正式发布附件提供 Linux AMD64 与 ARM64 单文件可执行程序。下载对应架构后赋予执行权限，在独立可写目录内运行：

```bash
chmod +x caddy-manager
./caddy-manager
```

面板默认监听 127.0.0.1:7080，代理监听端口在控制台管理。Linux 上监听 80/443 需要相应绑定权限。更换程序前停止服务，替换可执行文件后重启，同目录的 SQLite 数据库和证书无需替换。

## 从源码安装（开发或恢复）

这个入口安装当前目录中的源码，不会自动选择正式版本。运行前核对当前提交及本地改动；源码安装会记录为 `git` 或 `directory` 来源。

```bash
git clone https://github.com/lifujie25/CaddyManager-go.git
cd CaddyManager-go
sudo ./scripts/install.sh
# Go 开发版源码安装需要 Go 1.27.5 或更新版本
```

## 数据和配置

应用默认使用二进制文件所在目录。例如将程序置于 `/opt/caddy-manager/`：

```text
/opt/caddy-manager/
├── caddy-manager
├── caddy-manager.db     # SQLite 数据库
└── certificates/       # Caddy 证书、私钥及 ACME 账户
```

数据库包含 `administrator`、`listeners`、`sites`、`ddns_jobs`、`certificate_requests` 和 `dns_credentials` 独立表。首次启动自动迁移旧 JSON 数据。旧文件同目录时归档到受限目录，位于其他目录时保留原始迁移材料。代理配置在内存中生成，更新程序时只需替换二进制并重启。

环境文件默认位于 `/etc/caddy-manager.env`，包含可选的 DNS API 凭据及初始化令牌。账号密码以哈希形式保存在 SQLite 的 administrator 表。常用环境变量如下：

下表为安装脚本提供的默认配置；本地开发使用下文的独立启动入口。

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `CADDY_MANAGER_HOST` | `127.0.0.1` | 面板监听地址 |
| `CADDY_MANAGER_PORT` | `7080` | 面板监听端口 |
| `CADDY_MANAGER_DATA` | 程序所在目录 | 面板数据目录 |
| `CADDY_MANAGER_CERT_STORAGE` | 数据目录/certificates | 内置引擎证书存储 |
| `CADDY_MANAGER_SECURE_COOKIE` | `0` | 面板经 HTTPS 访问时设置为 1 |
| `CADDY_MANAGER_SETUP_TOKEN` | 空 | 可选，设置后首次配置需输入该令牌 |
| `CADDY_MANAGER_TRUSTED_PROXIES` | 空 | 上级代理的可信 IP/CIDR（逗号或空格分隔），用于真实客户端 IP 访问控制 |

不要把 `caddy-manager.db`、旧版 JSON、备份文件、环境文件或私钥提交到 Git 仓库。

## 维护

升级前先备份并核对恢复范围，再运行所选正式版本的安装命令。已有服务器不会因为 GitHub 出现新版本而自动升级。

新安装流程会保存版本记录，默认位置如下：

```bash
cat /opt/caddy-manager/VERSION
cat /opt/caddy-manager/install-info.json
```

记录中的 `ready` 表示安装脚本的服务检查完成；`installing` 或 `failed` 表示未完成。真实域名和 HTTPS 仍需检查。旧安装若没有这些文件，需要通过原部署记录核对，不能据此猜测版本。

内置引擎和面板使用同一个 systemd 服务。异常退出时等待 3 秒自动重启。

查看服务状态：

```bash
sudo systemctl status caddy-manager
```

在停止服务的维护窗口备份数据库、证书和环境配置：

```bash
sudo /opt/caddy-manager/scripts/backup.sh
```

卸载面板并保留数据目录与凭据环境文件：

```bash
sudo /opt/caddy-manager/scripts/uninstall.sh
```

历史管理器升级时，会先备份配置，停用其托管的独立 Caddy 服务，复用已有证书存储。独立安装的新版本无需 Caddy 服务。

## 开发和测试

安装 Go 1.27.5 或更高补丁版本。开发和运行面板无需安装 Flask、Waitress 或 Node.js。统一检查的发布工具测试使用 Python 3 标准库。

```bash
go version
go mod download
```

本地启动：

```bash
bash scripts/dev.sh
```

打开 <http://127.0.0.1:17080>。测试数据保存在 `.local/data/`，此入口启动内置引擎，仅监听本机回环地址，独立证书及 DNS-01 规则使用真实 ACME，DDNS 按已启用任务真实执行，按 `Ctrl+C` 停止。端口占用时可设置 `CADDY_MANAGER_DEV_PORT=17081`。

运行统一检查：

```bash
bash scripts/check.sh
```

详细流程及验证范围见 [本地开发说明](docs/DEVELOPMENT.md)。

## 安全提示

- 内置代理引擎默认关闭 Caddy Admin API，配置通过进程内接口加载。
- 面板建议只监听本机，或通过 HTTPS、Tailscale、VPN 和 SSH 隧道访问。
- 不要提交管理员密码、访问令牌、私钥和生产环境备份。
- 应用配置前执行 Caddy 配置校验，重载失败恢复前一份配置。数据库和证书文件限制文件权限。
- HTTPS 反代面板时设置 `CADDY_MANAGER_SECURE_COOKIE=1`。首次配置前仅在可信网络开放管理面板，可选设置初始化令牌。
- 升级须备份账号、站点、DDNS、环境和 Caddy 自身的证书存储。旧版 JSON 账号、站点和 DDNS 数据自动迁移到 SQLite，降级到 Flask 前恢复旧版匹配的备份。
- [安全审查及验证范围](SECURITY.md)。

## 许可证

[MIT License](LICENSE)

本地开发可使用 `CADDY_MANAGER_DEV_REAL_CERTIFICATES=1 bash scripts/dev.sh` 启用独立证书及已选择 DNS 验证的 HTTPS 规则的真实 DNS-01 签发（开发入口默认启用）。代理仍限制回环监听，DDNS 默认真实执行。需模拟测试时设置 `CADDY_MANAGER_DEV_REAL_DDNS=0`。如需模拟签发，设置 `CADDY_MANAGER_DEV_REAL_CERTIFICATES=0` 使用本地 CA。正式版本默认使用公开 ACME CA。

自动封禁按直接连接 IP 和名单规则计数，同一名单在多个监听端口或子规则之间共享状态。首次匹配访问开启固定时长窗口，达到阈值后封禁，设置响应状态码时在对应响应完成后计数。自动封禁状态保存在内存中，进程重启或更改自动封禁条件后重新计数。使用 CDN 或前置反代时，直接连接地址可能为代理节点。
