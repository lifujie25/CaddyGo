# 使用说明

[返回项目首页](../README.md)

## 一键安装

目标环境为 Debian 12 / Ubuntu 24.04 + systemd；其他发行版需另行验证。默认安装最新正式 Release，不安装 `main` 的开发源码。请使用 root 执行：

```bash
curl -fsSL https://github.com/lifujie25/CaddyGo/releases/latest/download/install.sh | bash
```

固定安装指定版本（以下以 `go-v0.0.1` 为例，使用前确认该版本已在发布页提供附件）：

```bash
caddy_installer="$(mktemp)" && curl -fL https://github.com/lifujie25/CaddyGo/releases/latest/download/install.sh -o "$caddy_installer" && CADDYGO_VERSION=go-v0.0.1 bash "$caddy_installer" && rm -f "$caddy_installer"
```

旧 Flask 版本的源代码由历史 Git 标签保留，迁移测试直接读取对应标签。没有可用正式 Release、缺包或校验失败时，入口会明确报错停止，不会回退安装开发源码。新版本通过正式发布检查后，默认安装入口自动使用最新发布版本。

安装脚本会：

1. 下载正式发布包并核对 SHA256，安装对应 Linux 架构的CaddyGo 程序（历史版本仍使用 Flask）；
2. 备份已有 Caddyfile 和 systemd drop-in；
3. 安装单一 CaddyGo 服务；
4. 内置代理引擎使用面板生成的 Caddyfile；
5. 校验并启动单一服务，启用开机自启和异常自动重启；
6. 写入安装版本、来源提交和安装检查状态。

面板默认监听 `127.0.0.1:7080`。首次访问时设置管理员账号和密码。需要从其他设备访问时，建议通过 HTTPS 域名、Tailscale 或 SSH 隧道进入面板。

若由反向代理终止 HTTPS，请显式设置 `CADDYGO_SECURE_COOKIE=1`。代理与面板在同一主机且共享网络时，设置 `CADDYGO_HOST=127.0.0.1`；代理在另一台主机时，将面板绑定到受限的 LAN 接口，并通过防火墙仅允许代理访问面板端口。启用 Secure Cookie 后，不能通过普通 HTTP（如 `http://服务器IP:7080`）使用登录会话，请从 HTTPS 入口访问。面板不会根据代理来源地址或 `X-Forwarded-Proto` 自动启用 Secure Cookie。

## DNS 验证与 DDNS（Go 版）

普通域名默认使用 Caddy 自动 HTTPS，需要满足 HTTP-01 或 TLS-ALPN-01 的域名解析和公网端口验证条件。DNS-01 通过修改 TXT 记录完成验证，支持泛域名，并可在内网或 CGNAT 场景申请公开可信证书。代理访问仍取决于实际网络连通性。

「公网检测」通过 Globalping 外部节点验证公网出口 IP 对应的 TCP 端口。至少一个节点连接成功显示已开放，全部节点均未连接成功显示未开放，检测服务异常或节点缺少结果时面板会单独提示。也可在检测窗口打开站长工具，手动检测域名和端口。

| DNS 服务商 | 所需凭据（环境变量） | 证书验证与 DDNS |
| --- | --- | --- |
| Cloudflare | `CF_API_TOKEN` | DNS-01、A、AAAA |
| 阿里云 AliDNS | `ALIYUN_ACCESS_KEY_ID`、`ALIYUN_ACCESS_KEY_SECRET` | DNS-01、A、AAAA |
| 腾讯云 DNSPod | `TENCENTCLOUD_SECRET_ID`、`TENCENTCLOUD_SECRET_KEY` | DNS-01、A、AAAA |
| DNSPod.CN | `DNSPOD_TOKEN`，格式 `ID,Token` | DNS-01、A、AAAA |

每个服务商使用一组凭据。Cloudflare 使用限于目标 Zone、含 Zone Read 和 DNS Edit 的 API Token。阿里云使用具有所需 DNS 查询和记录修改权限的 RAM 子账号 AccessKey。腾讯云使用具有所需 DNSPod 查询和修改权限的 CAM 子账号 API 密钥。在 DNSPod.CN 创建 API Token 后，选择面板中的「DNSPod.CN」填写对应的 ID 和 Token。

若启用 Cloudflare 橙云或其他上级代理，请将实际代理出口的官方 IP 网段填入 `CADDYGO_TRUSTED_PROXIES` 并重启。直接访问时无需配置；仅信任所配置代理添加的 `X-Forwarded-For`。

Go 版已经内置 Caddy 与 DNS 插件，安装或运行面板即可使用。

在面板「DNS 服务商」页填写对应 API 凭据，凭据保存在权限为 0600 的 SQLite 数据库中，同时供 DNS-01 和 DDNS 使用。服务商下拉框只列出已配置凭据的服务商。没有任何凭据时，新增 DDNS 或申请独立证书会引导到「DNS 服务商」页，保存凭据后可继续原操作。普通 HTTPS 仍可使用自动 HTTP / TLS 验证。也可通过原环境变量方式设置凭据，变更后重启服务：

```bash
sudo systemctl restart caddygo
```

服务商页面仅显示凭据配置状态，不回显密钥。在「证书管理」选择申请证书可直接填写 `*.example.com`，并可同时申请根域名证书；无需创建反代站点。泛域名覆盖一级子域名，根域名需要另一张证书。DDNS 只需填写完整记录域名（如 `home.example.com`）并选择 A、AAAA 或同时选择两种类型，解析区域默认按公共后缀规则推断，也可在高级设置手动填写委托子域。任务会通过 HTTPS 公网 IP 服务获取对应协议的出口地址，查询现有记录，仅在值变化时写入，或在记录不存在时创建。同域名的反代规则共享 DDNS 任务，在子规则编辑器可分别启停 IPv4（A）与 IPv6（AAAA），并同步到动态 DNS 列表。请为每个任务分配唯一记录，DNSPod 使用默认线路。多个同名同类型记录出现时任务会报告失败。DDNS 的删除操作仅移除定时任务，DNS 记录需在服务商侧维护。

「DNS 服务商」卡片使用随程序分发的本地品牌标志，仅用于识别对应服务商，不表示赞助或官方合作。商标归属及素材来源：Cloudflare（Cloudflare, Inc.，[favicon.ico](https://www.cloudflare.com/favicon.ico)）、阿里云（Alibaba Cloud，[favicon.ico](https://img.alicdn.com/tfs/TB1_ZXuNcfpK1RjSZFOXXa6nFXa-32-32.ico)）、腾讯云（Tencent Cloud，[favicon.ico](https://cloudcache.tencent-cloud.com/qcloud/favicon.ico?t=201902181234)）、DNSPod（DNSPod / 腾讯云，[dnspod.ico](https://cloudcache.tencent-cloud.com/open_proj/proj_qcloud_v2/tc-console/dnspod/gateway/css/img/dnspod.ico)）。

在「动态 DNS → 取址设置」可分别选择 IPv4、IPv6 的优先查询源。IPv4 支持 IPW、DNSPod、AWS Check IP、3322 和 ipify，IPv6 支持 IPW、DNSPod 和 ipify。优先源不可用时自动尝试备用接口，对应地址族全部失败时保留该类型的 DNS 记录。「运行记录」显示本次进程启动后的最近 50 条结果，包含地址、来源和失败原因。

要直接发布 NAS 网卡上的公网 IPv6，可在「取址设置」填写网卡名，并可按 IPv6 前缀筛选地址。留空时沿用 `CADDYGO_DDNS_IPV6_INTERFACE`。官方 Docker Compose 使用 Host 网络，可直接读取宿主机网卡。HTTPS 查询需要 IPv6 出站路由。发布 AAAA 前请确认目标服务和防火墙允许公网 IPv6 入站。

凭据由服务器管理员管理。如果公网出口使用代理、多 WAN 或内网 NAT，请确认检测到的地址适用于要公布的记录。实际 DDNS 可达性取决于运营商、端口转发和防火墙。

## 自动封禁

自动封禁按直接连接 IP 和名单规则计数，同一名单在多个监听端口或子规则之间共享状态。首次匹配访问开启固定时长窗口，达到阈值后封禁，设置响应状态码时在对应响应完成后计数。自动封禁状态保存在内存中，进程重启或更改自动封禁条件后重新计数。使用 CDN 或前置反代时，直接连接地址可能为代理节点。

## Docker 容器

Docker Hub 镜像由 GitHub Actions 构建，支持 Linux AMD64 / ARM64，并使用正式 Release 中已经验证的二进制。数据库和证书保存在容器内的 `/data`。镜像启动时自动为不可写的空数据目录设置权限，随后 CaddyGo 以 UID/GID 65532 运行。

镜像默认设置 `XDG_DATA_HOME=/data`，Caddy 实例元数据保存在 `/data/caddy/instance.uuid`，证书存储仍为 `/data/certificates`。如显式覆盖 `XDG_DATA_HOME`，请确保所选目录可由 UID/GID 65532 写入；已有数据不会自动迁移。

官方 Docker 部署使用 Linux Host 网络。管理面板和反代直接监听宿主机端口，IPv6 取址可以读取 NAS 的网卡。用仓库提供的 [compose.yaml](../compose.yaml) 启动：

```bash
curl -fLO https://raw.githubusercontent.com/lifujie25/CaddyGo/main/compose.yaml
docker compose up -d
```

示例用 `./data:/data` 把 Compose 文件旁的目录挂载到容器。使用 NAS 上的目录时，将服务 `volumes` 下的左侧换成绝对路径即可：

```yaml
volumes:
  - /vol1/1000/docker/caddygo:/data
```

升级继续挂载原数据目录。已有数据的目录权限由管理员维护。若挂载是只读的、文件系统禁止改变属主，或手动指定了容器运行用户，请确保实际运行 CaddyGo 的用户可写入数据目录。

首次访问 `http://服务器IP:7080` 时直接设置管理员账号和密码。首次配置完成前请仅在可信网络开放管理面板，也可自行设置可选的 `CADDYGO_SETUP_TOKEN`。

需要自定义管理端口时，直接在 `compose.yaml` 中改 `CADDYGO_PORT`。以下为 NAS 示例：

```yaml
services:
  caddygo:
    image: lifj25/caddygo:latest
    network_mode: host
    restart: unless-stopped
    environment:
      CADDYGO_PORT: "17080"
    volumes:
      - /vol1/1000/docker/caddygo:/data
```

执行 `docker compose up -d` 后，可通过 `http://服务器IP:17080` 访问。面板的「系统设置 → 运行设置」会自动显示部署端口，也可在这里保存新端口，在重启容器后启用。以后修改 Compose 的 `CADDYGO_PORT` 并重新创建容器时，新部署端口优先。如果用 Lucky 等反向代理，记得同步更新上游端口。

在「反向代理 → 添加监听端口」中选择协议并手动填写端口号。切换协议时会保留已输入的端口。CaddyGo 以 UID 65532 运行，监听 80、443 等特权端口时，宿主机需允许该进程绑定这些端口。确保所用端口未被 NAS 的其他服务占用。

子规则继承所属监听端口。例如在 HTTPS 8888 下填写域名 `home.example.com`，访问地址为 `https://home.example.com:8888`，访问 `http://home.example.com:8888` 会跳转到同一端口的 HTTPS。普通浏览器省略端口时按协议使用 80 或 443。DNS-01 可用于自定义端口的证书签发和续期。

「重定向」可选择已有监听端口，也可手动填写新端口，界面会显示完整来源地址。需要从 HTTP 80 跳到 HTTPS 443 时，可单独配置 HTTP 80 的重定向规则。

更新镜像时，在同一 Compose 目录运行以下命令，继续使用原数据目录。

```bash
docker compose pull
docker compose up -d
```

## 单文件运行和升级

正式发布附件提供 Linux AMD64 与 ARM64 单文件可执行程序。下载对应架构后赋予执行权限，在独立可写目录内运行：

```bash
chmod +x caddygo
./caddygo
```

面板默认监听 127.0.0.1:7080，代理监听端口在控制台管理。Linux 上监听 80/443 需要相应绑定权限。更换程序前停止服务，替换可执行文件后重启，同目录的 SQLite 数据库和证书无需替换。

## 从源码安装（开发或恢复）

这个入口安装当前目录中的源码，不会自动选择正式版本。运行前核对当前提交及本地改动；源码安装会记录为 `git` 或 `directory` 来源。

```bash
git clone https://github.com/lifujie25/CaddyGo.git
cd CaddyGo
sudo ./scripts/install.sh
# Go 开发版源码安装需要 Go 1.27.5 或更新版本
```

## 数据和配置

应用默认使用二进制文件所在目录。为兼容升级，已有安装目录和 `caddy-manager.db` 继续使用。系统服务可通过 `systemctl status caddygo` 管理；CaddyGo 优先读取 `CADDYGO_*` 环境变量，兼容旧版 `CADDY_MANAGER_*`。例如一键安装的默认目录 `/opt/caddy-manager/`：

```text
/opt/caddy-manager/
├── caddy-manager
├── caddy-manager.db     # SQLite 数据库
├── caddygo-settings.json # 保存后的面板端口及取址设置
└── certificates/       # Caddy 证书、私钥及 ACME 账户
```

数据库包含 `administrator`、`listeners`、`sites`、`ddns_jobs`、`certificate_requests` 和 `dns_credentials` 独立表。首次启动自动迁移旧 JSON 数据。旧文件同目录时归档到受限目录，位于其他目录时保留原始迁移材料。代理配置在内存中生成，更新程序时只需替换二进制并重启。

环境文件默认位于 `/etc/caddy-manager.env`，包含可选的 DNS API 凭据及初始化令牌。账号密码以哈希形式保存在 SQLite 的 administrator 表。常用环境变量如下：

下表为安装脚本提供的默认配置；本地开发使用下文的独立启动入口。

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `CADDYGO_HOST` | `127.0.0.1` | 面板监听地址 |
| `CADDYGO_PORT` | `7080` | 面板初始监听端口，也在已保存端口无法绑定时用于恢复访问 |
| `CADDYGO_DATA` | 程序所在目录 | 面板数据目录 |
| `CADDYGO_CERT_STORAGE` | 数据目录/certificates | 内置引擎证书存储 |
| `CADDYGO_SECURE_COOKIE` | `0` | 面板经 HTTPS 访问时设置为 1 |
| `CADDYGO_SETUP_TOKEN` | 空 | 可选，设置后首次配置需输入该令牌 |
| `CADDYGO_TRUSTED_PROXIES` | 空 | 上级代理的可信 IP/CIDR（逗号或空格分隔），用于真实客户端 IP 访问控制 |

不要把 `caddy-manager.db`、`caddygo-settings.json`、旧版 JSON、备份文件、环境文件或私钥提交到 Git 仓库。

## 修改管理员账号和密码

登录后打开「系统设置」，点击「修改账号密码」。验证当前密码后可以单独修改账号、密码或同时修改两者。保存成功后当前会话自动刷新，其他已有登录会话失效。旧密码哈希在成功登录后自动升级为 Argon2id；降级到旧版程序时应恢复升级前的匹配数据库备份。

## 配置导入与导出

在「系统设置」中导出完整管理配置 JSON，包含管理员账号及密码哈希、监听端口、代理与重定向、证书申请及续期配置、DNS API 凭据、DDNS 和黑白名单。导入时会校验并覆盖现有管理配置，立即应用；导入失败保留原配置。旧版路由规则 JSON 也可导入。

完整配置导入、导出及证书私钥下载需验证当前管理员密码。配置文件包含敏感凭据，请妥善保管。证书私钥、ACME 账户文件以及部署环境变量需要使用下方维护备份方式保存。

## 维护

一键安装的服务名、版本记录和环境文件分别是 `caddygo`、`/opt/caddy-manager/install-info.json` 和 `/etc/caddy-manager.env`。查看服务状态可用 `sudo systemctl status caddygo`。卸载面板并保留数据和环境文件可用 `sudo /opt/caddy-manager/scripts/uninstall.sh`。

内置代理与面板共用服务。维护时停止服务会中断代理，请先安排维护窗口。安装记录的 `ready` 只表示服务通过了启动检查，公网域名和 HTTPS 仍需另行验收。

## 备份与恢复

| 方式 | 保存的内容 |
| --- | --- |
| 面板导出配置 | 账号及密码哈希、规则、证书申请配置、DDNS 任务、IP 名单和数据库中的 DNS 凭据 |
| `scripts/backup.sh` | SQLite、运行设置、证书及 ACME 账户文件、环境文件 |
| 安装脚本的自动备份 | 升级前存在的程序、SQLite、运行设置、证书目录、版本记录、环境及服务配置 |

面板 JSON 导出包含敏感凭据，不能代替证书及环境文件备份。命令行备份也不包含程序和 systemd 服务文件，整机恢复时请另行保存。

默认安装可在维护窗口备份：

```bash
sudo systemctl stop caddygo
sudo /opt/caddy-manager/scripts/backup.sh
sudo systemctl start caddygo
```

备份默认位于 `/var/backups/caddy-manager/`。备份脚本不解析环境文件。数据、证书或环境文件有自定义路径时，请向脚本传入实际的 `CADDYGO_DATA`、`CADDYGO_CERT_STORAGE`、`CADDYGO_ENV_FILE` 及需要的 `CADDYGO_BACKUP_DIR`。用 `tar -tzf` 检查归档内容，并在独立目录核对数据库和证书。

旧式站点数组仍可由面板导入。它会替换站点列表，保留相同域名和端口的规则 ID，且不会改管理员账号。完整配置导入另见[配置导入与导出](#配置导入与导出)。

### 恢复面板数据和程序

1. 保存当前程序、数据和配置，把选定归档解压到临时目录，核对版本及恢复范围。
2. 停止服务，保留当前数据目录，恢复匹配的程序、SQLite、运行设置、证书目录和环境及服务配置。默认以 `caddy` 运行，保持数据库、运行设置及环境文件权限为 `0600`。
3. 修改 systemd 文件后运行 `sudo systemctl daemon-reload`，启动服务并核对登录、站点、代理和 HTTPS。

升级脚本在新版本启动失败时会尝试恢复原安装。发布后需要回退时，按以上步骤使用升级前配套备份；卸载工具不能用于回滚。维护和验收流程见[开发与发布](RELEASING.md)。

## 安全提示

- 内置代理引擎默认关闭 Caddy Admin API，配置通过进程内接口加载。
- 面板建议只监听本机，或通过 HTTPS、Tailscale、VPN 和 SSH 隧道访问。
- 不要提交管理员密码、访问令牌、私钥和生产环境备份。
- 应用配置前执行 Caddy 配置校验，重载失败恢复前一份配置。数据库和证书文件限制文件权限。
- HTTPS 反代面板时设置 `CADDYGO_SECURE_COOKIE=1`。首次配置前仅在可信网络开放管理面板，可选设置初始化令牌。
- 升级须备份账号、站点、DDNS、环境和 Caddy 自身的证书存储。旧版 JSON 账号、站点和 DDNS 数据自动迁移到 SQLite，降级到 Flask 前恢复旧版匹配的备份。
- [安全审查及验证范围](../SECURITY.md)。

## 在一个监听端口下批量添加反代

进入「反向代理」，在目标监听旁点「批量导入」。每行填写域名、带协议和端口的上游、可选 on/off（省略时开启）、备注（有备注时须写状态）。例如：

```text
nas.example.org http://127.0.0.1:8123 off 家庭存储
app.example.org https://localhost:9443 on 应用
```

可下载当前端口模板并导入 UTF-8 JSON。示例只适用于已有的 HTTPS 8899 监听。

```json
{"listenPort":8899,"listenScheme":"https","rules":[
  {"domain":"nas.example.org","upstream":"127.0.0.1:8123","upstreamProtocol":"http","enabled":false,"note":"家庭存储"}
]}
```

可选 dnsProvider 填已配置的 DNS 服务商标识。不会新增 DDNS 任务。检查预览后确认，已存在的同端口域名（包括停用的规则）或批内冲突会阻止整批写入。最多 1 MB，合计最多 500 个站点。实际端口绑定与 Caddy 加载在确认时执行。失败时检查报错，若提示代理回滚失败应立即核对内核状态。

### Lucky 旧版规则转换

参考 [Web 服务说明](https://www.lucky666.cn/docs/modules/web/) 和公开旧版的 [配置序列化](https://github.com/gdy666/lucky/blob/4f2ab33c6e17082e07f234443cdd5c1ad2f24a73/config/config.go)、[反代字段](https://github.com/gdy666/lucky/blob/4f2ab33c6e17082e07f234443cdd5c1ad2f24a73/config/reverseproxy.go)。仅验证过合成样本。请勿上传完整备份、凭据或证书。仅在本地提取一个监听组，保留如下字段：

```json
{"ReverseProxyRuleList":[{"ListenPort":8899,"EnableTLS":true,"Enable":true,"ProxyList":[
  {"Domains":["nas.example.org","home.example.org"],"Locations":["http://localhost:8123"],"Enable":false,"Remark":"示例"}
]}]}
```

浏览器拆分域名，以父子 Enable 同时为真决定启用。ListenPort 和 EnableTLS 必须与目标监听匹配，上游须明确协议和端口。未验证新版备份容器。其他格式请按上述模板逐项转换。默认代理、绑定地址、同端口双协议、多上游、路径、认证、过滤和自定义请求头等无法自动迁移。依赖这些设置的服务应先以停用状态导入，复核并补齐保护后再启用。

## 访问分析

在「总览 → 访问分析 → 统计设置」选择全部站点或指定站点，保存后开始采集。默认关闭，关闭后不再接收新请求日志，隐藏图表，历史文件及汇总按保留策略清理。选择全部时新增站点也会参与，指定站点按规则 ID 生效。统计设置和记录仅存于本地，不随配置导出。

- 首页按域名、实际端口和时间联动。24 小时按 UTC 小时分组，7 天和 30 天按 UTC 日分组，均含当前未结束的区间。历史不足时趋势的空时段显示为零。泛域名按配置的规则合并。请求量含爬虫，访问来源仅统计有效 Referer 主机。HTTP 状态码可通过排行和日志查看，统计接口仍提供 4xx 和 5xx 请求数。
- 「安全拦截」统计筛选范围内内置 Caddy 站点因 IP 或 UA 黑白名单、访问频率或自动封禁规则、BasicAuth 认证拒绝而拦截的请求。上游返回的 401、403、429 等状态码、已返回的响应触发自动封禁的那次请求、管理面板认证和站点路由前的拒绝均不计入。所选范围没有携带安全判定的记录时显示「未统计」，新旧记录混合时显示已确认的数量并标注「部分统计」。历史记录不会按状态码补算。
- 「当前封禁 IP」在访问分析开启时显示全局实时自动封禁数量，包含未采集统计的站点。跨策略按 IP 去重，仅计入尚未到期的自动封禁，手动黑名单规则不计入。
- 访问趋势用面积图显示请求数、估算访客或出站流量。悬停、点按图表，或聚焦后按左右方向键，查看各时段的 UTC 时间和数值。Home 和 End 可跳到首尾时段。缺失的数值显示为「—」，趋势线在对应位置断开。
- 排行默认显示热门域名及请求数。热门路径按历史记录中的域名、方法和路径分别汇总；泛域名规则标注「泛域名汇总」，不会推测实际子域名，也不会用保留时间更短的日志重建历史排行。域名计数为精确值，热门路径与来源采用有界近似排行。
- 「查看日志」沿用当前时间、域名和端口筛选，并可按精确状态码过滤。弹窗显示保留的脱敏日志，包括时间、域名、端口、状态码、方法、路径和耗时，泛域名标注「泛域名汇总」。每次查询固定时间范围，分批发现文件并记录各段的读取范围。每批按文件名倒序读取，批次之间按目录遍历顺序继续，记录可能跨页交错。继续加载会替换当前页。达到单次扫描预算时可以继续扫描，即使本页没有匹配记录。发现文件期间遇到轮转或清理等目录变动时，停止发现新批次并提示缺失。已发现的文件无法完整读取时，续页也会保留缺失提示。续页过期或日志响应无效时可刷新重新查询。关闭弹窗会取消读取。
- 访客按 Caddy 客户端 IP 的带密钥摘要估算，跨时段合并去重。共享 IP、代理和地址变化会影响结果，请正确设置可信代理。耗时为 Caddy 处理时间，P95 显示按 2 的幂分桶的上限。
- 访问分析默认关闭，仅分析开启后产生的新流量。页面展示地理数据时保留 [DB-IP](https://db-ip.com)（CC BY 4.0）及 MaxMind 的可点击署名；城市定位为估算，ASN 表示 AS 归属而非精确 ISP。
- 只保存脱敏后的 JSON 行，日志接口也只返回允许列出的字段，不返回请求头、响应头、查询串、原始 IP、正文或访客摘要。路径仍可能含有个人信息，避免在路径中放令牌。保护好数据目录和数据库。代理错误日志默认过滤请求对象。
- 后台最多排队 256 条，每条原始日志上限 64 KiB，满载跳过并计数。正常约 3 秒或累计 256 KiB 后批量写入，异常退出可能丢失尚未刷盘的数据。SQLite 中按小时聚合，读取进度和汇总在同一事务提交。重启从已提交位置续读，压缩文件不再重放。
- 数据目录下 access-logs 按 UTC 日期或约 1 MiB 轮转，旧段 gzip 压缩，默认保留 7 天、总量 64 MiB，可选 1–90 天、4–4096 MiB。后台定期清理，轮转时可短暂超过容量。容量只约束日志文件，SQLite 汇总另按天删除，数据库页可能保留供后续复用。升级到本功能后数据库版本为 8，回退旧程序前请恢复升级前的匹配数据库备份。

## GeoIP（可选）

在「系统设置 → GeoIP 数据库」分别选择 Country、ASN、City，每种库可独立开关。总览的「GeoIP 设置」可以直接跳到这里。默认全部关闭，发布包和镜像不含 MMDB；只有用户主动启用时才按需下载。启用后仅在访问分析处理新记录时本地查询，历史数据不补算。国家、城市和 ASN 在排行下拉框查看。城市仅为估算，不代表用户精确位置，ASN 表示 AS 归属而非精确 ISP。

- **默认免账号下载（DB-IP Lite）**：点击「开启并下载（DB-IP 免账号）」即授权从 [DB-IP Lite 官方来源](https://db-ip.com/db/lite.php) 下载对应库，无需注册或凭据。只访问固定 `https://download.db-ip.com/free/dbip-<country|asn|city>-lite-YYYY-MM.mmdb.gz`（UTC 年月），拒绝重定向和任意用户 URL。按检查只有新月份才下载；月初当月尚未发布时，仅在固定 404 下有限回退上个月，其他网络异常不隐藏。下载为单个 gzip 压缩的 MMDB（压缩上限 96 MiB、解压上限 192 MiB），校验完整文件、库种、构建时间和查询字段后替换；失败、取消或文件被占用时保留旧库。DB-IP Lite 依据 [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/) 提供，使用成果页面展示 [DB-IP](https://db-ip.com) 官网署名链接；定位为估算，ASN 为 AS 归属而非精确 ISP。DB-IP 不适用 MaxMind 的 29 天清理规则。
- **MaxMind 高级可选项**：界面明确标注的「MaxMind 更新（需凭据）」保留原有自动模式，读取服务端环境变量 `CADDYGO_MAXMIND_ACCOUNT_ID`、`CADDYGO_MAXMIND_LICENSE_KEY`，请用受保护的环境文件或部署系统的密钥管理功能注入，不写入仓库、命令行或浏览器。面板不提供凭据读取接口。已有本地/自动 MaxMind 设置继续按原方式工作。遵守[官方更新说明](https://dev.maxmind.com/geoip/updating-databases/)及[使用限制](https://dev.maxmind.com/geoip/geolite2-free-geolocation-data/)，避免反复触发下载；This product includes GeoLite2 data created by MaxMind, available from [MaxMind](https://www.maxmind.com/)（仅在使用时）。
- **本地上传**：支持对应库种的合法 DB-IP Lite 或 MaxMind GeoLite2 / GeoIP2 MMDB，最大 192 MiB，按库种拒绝损坏或错库文件。请自行确认许可并定期更新。仅在可信 HTTPS 或本机面板上传。
- 文件保存在数据目录 geoip 下，通过私有临时文件原子替换并重新打开。内存映射，最多缓存 4096 个 IP 的查询结果。关闭取消更新、停止查询并清空缓存，清理按钮删除对应库及其版本记录。作为保守策略，运行中按构建日期满 29 天清理 GeoLite2，包含已关闭的库。若服务长期停机，请自行按许可清理旧文件及备份。
- 测试可设置 `CADDYGO_TEST_COUNTRY_FIXTURE` 指向 [MaxMind 公开测试库](https://github.com/maxmind/MaxMind-DB/tree/main/test-data) GeoIP2-Country-Test.mmdb，再执行检查。测试文件不随项目分发。

## 反代子规则访问保护

在「反向代理 → 子规则 → 访问保护」中设置。默认关闭，原有端口、上游请求头和登录方式保持原样。

- BasicAuth 使用 Caddy 原生认证，仅允许在 HTTPS 反代启用。账号限 1–64 个字母、数字、点、下划线或短横线；密码为 10–72 字节，保存为 bcrypt 哈希。编辑时密码留空保留原哈希，关闭则删除。开启认证后禁止将所在监听改为 HTTP。管理面板也应通过可信 HTTPS 或本地回环使用。
- **兼容性**：浏览器用 Authorization 请求头完成认证，认证后删除该头再反代。上游依赖 Bearer、Basic 或其他 Authorization 登录时请勿开启。未启用的子规则不改动该头。浏览器可能缓存认证会话。
- UA 关键词每行一个，最多 32 行，每行 1–80 个字符，按不区分大小写的字面子串匹配，任一关键词命中即匹配。允许模式未命中返回 403，拒绝模式命中返回 403。UA 可以伪造。先执行 IP 规则，再执行 UA 筛选，通过后才进入现有限频、自动封禁及 BasicAuth，UA 拒绝本身不计入封禁。
- 配置保护的规则使用完整配置备份格式 2，防止旧版本忽略保护字段。完整备份需校验管理员密码并包含认证哈希，请妥善保管。仍兼容读取旧版完整备份。启用 BasicAuth 时禁止旧版站点数组导出和覆盖恢复。

CrowdSec 未集成，不增加外部容器。未来可选接入方案见 [开发记录](DEVELOPMENT-PROGRESS.md)。
