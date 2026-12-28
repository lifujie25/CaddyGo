# 开发与发布

## 本地开发

Go 1.27.5 或更高补丁版本为开发基线。面板和内置 Caddy 在同一进程运行。根目录 `main.go` 是启动入口，`internal/caddygo/` 包含面板、内置代理、测试及随二进制嵌入的 `public/` 网页。仅修改前端组件时才需要 Node.js 22.12+ 和 npm。

```bash
go version
bash scripts/dev.sh
bash scripts/check.sh
```

开发面板只监听回环地址，默认端口为 17080。端口可用 `CADDYGO_DEV_PORT` 修改，开发数据库和证书保存在 `.local/data/`。开发入口默认启用真实 DNS-01 证书申请和 DDNS。用 `CADDYGO_DEV_REAL_CERTIFICATES=0 CADDYGO_DEV_REAL_DDNS=0 bash scripts/dev.sh` 可以切到本地 CA 并暂停真实 DNS 更新。普通开发 HTTPS 规则默认使用本地 CA。

从仓库根目录构建可执行文件：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o .local/data/caddygo .
```

前端组件由 `frontend/` 构建，生成物与许可证都提交到 `internal/caddygo/public/liquid-glass/`：

```bash
npm --prefix frontend ci
npm --prefix frontend run build
```

升级组件库时核对 `internal/caddygo/app.go` 中的内联样式 CSP 哈希。统一检查包含 Go vet、带竞态检测的测试、Python 发布测试以及 JavaScript 和 Shell 语法检查。

涉及安装、升级、备份、系统服务或实际 Caddy 的变更需要隔离容器验证。以下命令使用已提交的 HEAD 和历史迁移标签 `v1.0.0`，需要 Docker Buildx：

```bash
python3 scripts/check_linux.py --base debian:bookworm-slim
python3 scripts/check_linux.py --base ubuntu:24.04
```

真实云服务 API 写入及公网证书申请、续期需要授权测试域名和最小权限凭据。生产部署和配置请见[使用说明](USAGE.md)。

## 发版流程

```text
修改 → bash push.sh "发布说明" → 同步、检查、版本递增、推送源码
→ GitHub Actions 检查 Caddy 稳定版、更新依赖、验证并创建标签
→ GitHub Release 发布单文件 → 构建并验证 Docker Hub 镜像
```

CaddyGo 从 `0.0.1` 开始独立编号，采用十进制进位，例如 `0.0.9 → 0.1.0`、`0.9.9 → 1.0.0`。新标签使用 `go-vX.Y.Z`，历史 `vX.Y.Z` 标签继续保留。每个新版本的 Git 标签指向对应提交，Release 提供独立下载附件，Docker Hub 提供同名镜像标签及 `latest`。

## 发布入口

```bash
bash push.sh "发布说明"
```

脚本同步云端、检查源码、递增 `VERSION`、更新 README 和 CHANGELOG，并提交源码。GitHub Actions 会检查 Caddy 版本，必要时更新 `go.mod`、`go.sum`，验证通过后创建指向最终代码的 Git 标签。已有发布附件和标签保留。GitHub Actions 完成验收后发布，无需本地 Docker 登录或构建。

`Release` 工作流会：

1. 确认标签代码已经包含在远端 `main` 的历史中，标签、VERSION、README 和 CHANGELOG 对应。
2. 在 Go 1.27.5 或更高补丁版本以及 Python 3 环境中运行统一检查，并在隔离 Debian 12、Ubuntu 24.04 容器中验证真实安装、旧版本升级和恢复。
3. 从干净的标签提交打包，拒绝标签与当前提交不一致、缺少说明、存在更高版本等情况。
4. 先创建不可公开安装的 Release 草稿并上传全部附件，成功后才公开并标为最新版本。这个草稿步骤由工作流自动完成，不需要额外点击发布。

工作流在仓库内串行发布，避免多个版本同时更新最新版本。发布检查失败时不会公开新 Release；上传中断可能留下草稿，修复环境问题后可重跑。已经正式发布的版本不会被重跑覆盖；代码需要改动时另发新版本。

## 本机推送与 Docker Hub 发布

在仓库内保存改动后运行 `bash push.sh "发布说明"`。本机仅同步、检查、Git 提交及源码推送。GitHub Actions 在 Linux 验收预编译安装包，公开对应 Release 后再将多架构镜像推送到 `lifj25/caddygo`。仓库 Actions Secret `DOCKERHUB_TOKEN` 必须是有写权限的访问令牌，可用 Repository variable `DOCKERHUB_USERNAME` 覆盖默认命名空间 `lifj25`。无令牌时 Docker 发布步骤失败，GitHub Release 仍可下载；补充 Secret 后重新运行失败的 Docker job，或在 Actions 的 Docker Hub 工作流输入已发布标签手动重试。

## Caddy 内核自动更新

每次执行 `push.sh` 触发的源码推送都会在 GitHub Actions 中先检查 Caddy 官方稳定发布，然后检查代码及创建标签。每日也会自动检测新版本。检测到较新 v2 版本后在云端更新 `go.mod` 和 `go.sum`。手动推送沿用已递增的 CaddyGo 版本号；每日检查发现更新时自动递增版本。通过检查后推送最终标签并触发完整 Release 与 Docker Hub 发布流程。日常检查没有新内核时无需发版；测试失败时保留原正式版本。系统设置会显示二进制内实际编译的 Caddy 内核版本。

## 发布附件

| 附件 | 内容 |
| --- | --- |
| `caddygo.tar.gz` | 对应提交中纳入 Git 的源码与 Linux 双架构二进制，另带 `release.json` 记录完整提交号和标签 |
| `caddy-manager.tar.gz` | 旧版安装入口的兼容包，与 `caddygo.tar.gz` 内容一致 |
| `install.sh` | 同一提交的正式安装入口 |
| `caddygo-linux-amd64` / `caddygo-linux-arm64` | 可直接运行的单文件程序 |
| `SHA256SUMS` | 安装包、入口脚本及二进制的 SHA256 校验值 |

GitHub 自带的 “Source code” 下载和上述安装包不同，自动生成的源码包没有 `release.json`，不用于新安装入口。

本地也可从干净的已打标签提交生成同样附件：

```bash
python3 scripts/release.py --tag go-v0.0.7
```

输出在 `dist/`，不会提交到 Git。相同提交和工具链重复打包应得到相同校验值。打包只读取 Git 已跟踪内容，因此应在提交前确认没有误纳入凭据或数据；忽略的 `.venv/`、`.local/` 和 `dist/` 不会进入包。

## 发布后的附件验收

现有工作流在发布前验证标签源码。正式 Release 公开后，还需验证实际下载的附件；完成这些步骤后再将本次发版标记为验收完成。复用现有下载、元数据和 Linux 检查能力，无需另建发布系统，也不增加日常推送的检查范围。

1. 从默认最新入口和本次固定版本入口分别下载发布附件，核对 SHA256、包内版本及提交身份。两个入口应取得本次发布的同一组附件；如果另一个新版本已成为最新，先核实原因。
2. 对实际下载的包运行两种发行版的 `--package` 检查，覆盖新安装、旧版升级、账号/站点/环境/本地证书保留、服务重启、备份数据恢复和卸载保留数据。
3. 在隔离环境另做程序版本回滚演练，按下文核对；现有 `--package` 检查不包含这一步。

以下命令在仓库目录运行，以已公开的本次标签 `go-v0.0.7` 为例；替换为实际发布标签。仅用于下载和一次性容器验证，不在宿主机执行安装脚本：

```bash
(
  set -euo pipefail
  caddy_release_tag=go-v0.0.7
  caddy_release_repo=https://github.com/lifujie25/CaddyGo
  caddy_release_dir="$(mktemp -d)"
  trap 'rm -rf -- "$caddy_release_dir"' EXIT

  for caddy_selection in latest "$caddy_release_tag"; do
    mkdir "$caddy_release_dir/$caddy_selection"
    if [ "$caddy_selection" = latest ]; then
      caddy_download_url="$caddy_release_repo/releases/latest/download"
    else
      caddy_download_url="$caddy_release_repo/releases/download/$caddy_selection"
    fi
    for caddy_asset in install.sh caddygo.tar.gz caddy-manager.tar.gz caddygo-linux-amd64 caddygo-linux-arm64 SHA256SUMS; do
      curl -fLsS --retry 2 "$caddy_download_url/$caddy_asset" \
        -o "$caddy_release_dir/$caddy_selection/$caddy_asset"
    done
    (
      cd "$caddy_release_dir/$caddy_selection"
      if command -v sha256sum >/dev/null 2>&1; then
        sha256sum -c SHA256SUMS
      else
        shasum -a 256 -c SHA256SUMS
      fi
    )
  done
  cmp "$caddy_release_dir/latest/SHA256SUMS" "$caddy_release_dir/$caddy_release_tag/SHA256SUMS"
  tar -xzf "$caddy_release_dir/$caddy_release_tag/caddygo.tar.gz" -C "$caddy_release_dir"
  python3 - "$caddy_release_dir/caddy-manager" "$caddy_release_tag" <<'PY'
import subprocess
import sys
from pathlib import Path
from scripts.install_metadata import source_info

info = source_info(Path(sys.argv[1]))
commit = subprocess.check_output(['git', 'rev-parse', sys.argv[2] + '^{commit}'], text=True).strip()
if info['tag'] != sys.argv[2] or info['commit'] != commit:
    raise SystemExit('发布包版本或提交身份不一致，已停止验收。')
print(f"发布包身份正确：{info['tag']} ({info['commit']})")
PY
  python3 scripts/check_linux.py --base debian:bookworm-slim \
    --package "$caddy_release_dir/$caddy_release_tag/caddygo.tar.gz"
  python3 scripts/check_linux.py --base ubuntu:24.04 \
    --package "$caddy_release_dir/$caddy_release_tag/caddygo.tar.gz"
)
```

程序版本回滚演练使用一次性 Debian/Ubuntu 环境和测试账号、站点。在升级前保存旧程序、配套数据、环境文件、服务与 Caddy 覆盖配置及实际证书存储，安装本次下载的包，再按 [恢复面板数据和程序](USAGE.md#恢复面板数据和程序) 恢复升级前状态。验证旧版本和原账号可用、站点/备注/启停状态及配置完整、代理和本地 HTTPS 正常，记录旧、新版本、恢复范围和结果。涉及数据格式变化时，还需覆盖本次迁移与恢复路径。安装脚本会在新版本启动失败时尝试还原先前安装。发布后需要回退版本时，仍须演练恢复旧程序和配套数据。

将下载校验结果、环境、版本及安装/升级/回滚结论保存到仓库旁 `本地资料/截图与验证/`。日志默认仍在 `.local/linux-tests/`，需保留的结果再复制过去；临时下载由上面的命令收尾。尚未完成的项目明确记为“未验证”，不能用源码检查或下载成功代替安装与回滚验收。公共 DNS、ACME 申请/续期和真实服务器验收仍按部署范围另行记录。

## 安装和升级使用什么版本

- 默认安装入口下载 `releases/latest/download/` 的正式附件。
- 设置 `CADDYGO_VERSION=go-vX.Y.Z` 固定已公开的正式版本，不会因主分支变化而安装其他代码。
- 版本不存在、附件不全、校验失败或版本不一致时停止；没有回退 `main` 的路径。
- `CADDYGO_REPO` 可指定另一个提供同格式正式附件的仓库地址。该配置意味着信任这个来源；SHA256 用于校验下载内容，不是独立的发行者签名。
- 根目录入口即使在源码目录中运行，也会下载正式包。开发或恢复需要安装当前源码时，明确运行 `scripts/install.sh`；记录会区分 Git 源码、无 Git 目录和正式包。
- 升级是主动操作，先按 [备份与恢复说明](USAGE.md#备份与恢复) 完成相应备份，随后运行所选版本安装命令。GitHub 发版不会直接修改已安装服务器。

默认安装记录位于 `/opt/caddy-manager/install-info.json`：

| 字段 | 含义 |
| --- | --- |
| `version` / `tag` / `commit` | 源码版本、正式包标签和完整提交号；未知值明确为空 |
| `source` | `release`、`git` 或 `directory` |
| `dirty` | 源码工作区是否有未提交改动；不适用时为空 |
| `status` | `installing`、`ready` 或 `failed` |
| `recorded_at` | 该状态的 UTC 记录时间 |

`ready` 表示安装脚本完成服务检查，不代表公网域名和 HTTPS 已验收。中断或失败需查看状态和服务日志。这个版本记录不能代替程序、配置、数据及证书的完整备份。
