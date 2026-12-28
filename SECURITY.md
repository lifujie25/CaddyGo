# Security policy

Please do not publish passwords, API tokens, private keys, `auth.json`, site data, or server backups in issues or pull requests.

The management panel changes Caddy's reverse-proxy configuration. Keep the panel behind HTTPS or a private network, and never expose Caddy's Admin API on port 2019.

Before the first administrator account is configured, restrict access to the management panel to a trusted network. Optionally set `CADDYGO_SETUP_TOKEN` to require a secret during initial setup.

For a suspected vulnerability, contact the maintainer privately before opening a public issue.

## Go 版安全审查

| 原版源码中的风险 | Go 版处理 |
| --- | --- |
| 登录 API 缺少速率限制 | 单个直接连接客户端每分钟最多 8 次失败尝试，并设全局预算与会话数量上限 |
| 历史 auth.json 损坏时退回初始化状态 | 数据库读取、旧数据迁移、格式或哈希异常时停止启动 |
| Cookie 缺少 Secure 属性 | HTTPS 部署可启用 Secure Cookie，保留 HttpOnly 和 SameSite=Strict |
| API 异常与 Caddy 命令输出直接返回客户端 | API 采用简化错误信息，DNS 凭据和命令输出不返回前端 |
| 配置回滚与站点持久化分别处理，存在失配风险 | 校验、重载、持久化事务化，启动时以已保存站点同步 Caddy |
| 证书状态可能长期停留，重试产生多个线程 | 单一后台循环定期更新证书状态 |
| Caddy systemd 启动参数曾启用 --environ | 新安装移除此选项，配置中只使用凭据环境占位符 |

新增防护包括请求体限额、跨站 JSON 请求限制、Origin 校验、CSP、反外部框架嵌套、安全响应头、严格域名与上游校验、SQLite 事务和私有数据库权限、DDNS 基于固定 HTTPS 地址检测出口公网 IP，以及原子文件替换。

管理员密码使用 Argon2id（19 MiB、2 次迭代、1 个并发度）加盐哈希，旧 scrypt/PBKDF2 哈希在成功登录后自动升级。完整配置导入导出、证书私钥下载和管理员修改均需再次验证当前密码。

DNS API 密钥可在面板配置，保存于权限 0600 的 SQLite 数据库中，或由服务器环境文件提供。管理页面只显示配置状态。完整数据库备份可能含有 DNS API 密钥，请按机密数据保存。证书与私钥下载需要有效管理员会话及当前密码验证。云服务商凭据应限于使用的域名与必要操作。环境文件会进入完整备份，备份必须由管理员妥善保存。云 API 失败由面板显示状态，详细权限及错误可通过相应云控制台检查。Cloudflare 的 Caddy 模块在部分格式错误中会输出令牌值，替换凭据前核对格式，并限制 Caddy 服务日志的访问。

默认管理地址为 127.0.0.1，内置 Caddy Admin API 已关闭，代理配置通过 Go 进程内加载。拥有服务运行用户权限的进程可以访问同用户的数据。因此本服务的信任边界是服务器管理员及 Caddy 运行用户。管理员能够配置任意已授权的上游内网地址。

公开 HTTPS 的实际签发、自动续期及 DNS API 操作需要真实域名和授权凭据验收。安全审查不等同于渗透测试。

### 本地依赖扫描

Go 版已升级 Smallstep 和 JOSE 依赖，移除了 go-jose/v3（GO-2026-6810 至 GO-2026-6813）。使用 Go 1.27.5 对候选源码和二进制执行 govulncheck，两项均未报告已知漏洞。前端运行时依赖 npm audit 检查无报告。仍需随上游安全数据库变化持续检查。

发布前检查 Git 暂存内容，包括 SQLite 文件签名、私钥、常见令牌格式和本地数据库中的真实凭据值。检测过程不会回显密钥。

访问控制支持显式可信代理网段，使用 Caddy 的严格客户端 IP 解析。默认不信任外部转发头。安装元数据采用独占随机临时文件原子替换；升级前备份旧二进制、数据库及证书，并检查真实 HTTP 就绪状态。
