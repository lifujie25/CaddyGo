<img src="public/icon-192.png" alt="CaddyGo" width="76" align="right">

# CaddyGo

轻量级 Caddy 反向代理管理面板，适合 NAS、家庭服务器和 VPS。Go 单文件运行，内置 Caddy 和 DNS 插件，支持桌面及移动端液态玻璃界面。

当前版本：`0.0.9` · [最新版本下载](https://github.com/lifujie25/CaddyGo/releases/latest) · [Docker Hub](https://hub.docker.com/r/lifj25/caddygo)

## 主要功能

- **反向代理** 同一监听端口支持多个域名子规则、独立启停和自动 HTTPS 跳转。
- **内置内核** 自动检查 Caddy 稳定版本，验证通过后自动发布新版本。
- **证书管理** Let’s Encrypt / ZeroSSL 自动申请、续期，支持泛域名证书及证书复用。
- **动态 DNS** 支持 IPv4 / IPv6 公网 IP 检测和自动更新。
- **DNS 服务商** 支持 Cloudflare、阿里云、腾讯云 DNSPod。
- **访问控制** 支持 IP 黑白名单、访问频率限制和自动封禁。
- **重定向与检测** 网址跳转、公网端口连通性检测。
- **数据管理** SQLite 保存配置，支持管理员账号修改、完整配置导入和导出。

## 一键安装 / 升级

支持 Debian 12、Ubuntu 24.04。请使用 root 执行以下命令。

```bash
curl -fsSL https://github.com/lifujie25/CaddyGo/releases/latest/download/install.sh | bash
```

自动安装最新正式版本并启用开机自启。升级时执行同一条命令，保留数据库及证书。默认管理地址为 `http://127.0.0.1:7080`，首次访问设置管理员账号和密码。远程访问方式见[使用说明](docs/USAGE.md)。

## Docker 部署

支持 Linux AMD64 / ARM64。新安装下载 [compose.yaml](compose.yaml)，创建数据目录并启动。

```bash
curl -fLO https://raw.githubusercontent.com/lifujie25/CaddyGo/main/compose.yaml
sudo install -d -m 700 -o 65532 -g 65532 ./data
docker compose up -d
```

访问 `http://服务器IP:7080`，首次设置管理员账号和密码。反代端口根据实际监听端口增删或修改，Linux 也支持 [Host 网络模式](docs/USAGE.md#linux-host-网络模式)。首次配置完成前，请仅在可信网络开放管理面板。

示例中的 `./data:/data` 将 Compose 文件旁的 `data` 目录挂载到容器的 `/data`。也可把左侧换成宿主机绝对路径。

更新镜像时，在同一目录运行：

```bash
docker compose pull && docker compose up -d
```

## 单文件运行

从 [最新版本](https://github.com/lifujie25/CaddyGo/releases/latest) 下载对应架构的二进制文件，重命名为 `caddygo` 并运行。

```bash
chmod +x caddygo
./caddygo
```

数据库 `caddy-manager.db` 和证书目录 `certificates/` 默认与程序同目录。

## 更多说明

- [使用说明](docs/USAGE.md)（DNS、环境变量、Host 模式及管理维护）
- [备份与恢复](docs/OPERATIONS.md)
- [开发及发布](docs/DEVELOPMENT.md) · [发布流程](docs/RELEASING.md)
- [版本记录](CHANGELOG.md) · [安全说明](SECURITY.md)

## 许可证

[MIT License](LICENSE)
