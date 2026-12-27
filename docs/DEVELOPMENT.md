# 本地开发说明

## 运行与构建

Go 1.27.5 或更高补丁版本为开发及构建基线。前端使用 HTML、CSS、JavaScript 及 LiquidGlass-Vue，由 Go 嵌入二进制。预构建的 `public/liquid-glass/` 资源随源码分发，日常 Go 编译、源码安装和发布无需 Node.js。仅更新组件库或 `frontend/glass.js` 时，需要 Node.js 22.12+ 和 npm：

```bash
cd frontend
npm ci
npm run build
cd ..
```

将重新生成的 `public/liquid-glass/`（包含第三方许可证）与前端源码一起保存；升级组件库时核对 `main.go` 中的内联样式 CSP 哈希，避免放开全局内联脚本或样式。

- `main.go` 服务、路由、数据持久化。
- `auth.go` 登录、初始化、密码兼容、会话管理。
- `store.go` SQLite 表结构、原子持久化、旧 JSON 迁移。
- `sites.go` 反向代理站点、Caddyfile 生成、重载及证书状态。
- `ddns.go` DNS 提供商、DDNS 任务和公网 IP 检测。
- `public/` 静态前端。
- `scripts/` 本地启动、统一检查、Linux 安装、构建内置代理的单一二进制及发布工具。
- 原版 Flask 源码用于对照历史行为，生产服务和开发入口运行 Go。

```bash
go version
bash scripts/dev.sh
```

本地面板位于 <http://127.0.0.1:17080>。开发二进制、SQLite 和本地证书均保存在 `.local/data`，与生产数据隔离。开发入口启动内置代理引擎，仅在回环地址绑定代理端口。默认启用真实 DDNS 定时及手动更新，只执行已启用任务；可设置 `CADDY_MANAGER_DEV_REAL_DDNS=0` 停止真实更新。默认独立证书和明确选择 DNS 验证的 HTTPS 规则使用真实 ACME；普通自动 HTTP/TLS 规则使用本地 CA。设置 `CADDY_MANAGER_DEV_REAL_CERTIFICATES=0` 可切换为完全本地 CA。公网端口检测仅在用户点击后发起。自动化测试仍可使用 CADDY_MANAGER_SKIP_CADDY=1 完全跳过引擎。

端口可通过 `CADDY_MANAGER_DEV_PORT` 修改。停止程序后再备份或更换开发数据。

构建单个可执行文件：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o .local/data/caddy-manager .
```

生产环境配置与内置 DNS 模块见 [README](../README.md)。

## 统一检查

```bash
bash scripts/check.sh
```

包含 Go vet、带竞态检测的测试、发布工具的 Python 3 标准库测试、可选 JavaScript 语法及 Shell 语法检查。测试使用临时数据和 DNS/Caddy 模拟。生产密钥不得作为测试材料。

涉及安装、升级、备份、系统服务或实际 Caddy 的修改，应在隔离 Linux 容器中进一步验证，需要 Docker 和 Buildx：

```bash
python3 scripts/check_linux.py --base debian:bookworm-slim
python3 scripts/check_linux.py --base ubuntu:24.04
```

该工具使用已提交的 HEAD，升级起点为历史版本 v1.0.0。测试涵盖本地 CA 证书、反向代理、服务重启、备份恢复及卸载。在正式发布前还需验证实际下载的附件并演练程序版本回滚。真实云服务 API 写入和公网 ACME 申请、续期需要有权限的测试域名及限定范围的凭据。

发布按 [正式发版流程](RELEASING.md) 执行，普通开发变更不触发正式发布。
