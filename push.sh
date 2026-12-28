#!/usr/bin/env bash
set -Eeuo pipefail
cd "$(dirname -- "${BASH_SOURCE[0]}")"
repo='https://github.com/lifujie25/CaddyGo.git'
if [[ "${1:-}" == '--release' ]]; then shift; fi
message="${*:-chore: update CaddyGo}"
if [[ "$(git remote get-url origin)" != "$repo" ]]; then
  echo "origin 不是目标仓库 $repo，请先核对远程地址。" >&2
  exit 1
fi

# Synchronize changes committed by the cloud release preparation, including go.mod.
git fetch origin main --tags
git merge --ff-only origin/main
version="$(cat VERSION)"
tag="go-v$version"
if ! git show-ref --tags --verify --quiet "refs/tags/$tag"; then
  if [[ "$(git rev-parse HEAD)" != "$(git rev-parse origin/main)" ]]; then
    # Retry a previous committed source push without consuming another version.
    git push origin HEAD:refs/heads/main
    echo "已重试推送 ${tag} 的源码，云端将继续准备发布。"
    exit 0
  fi
  echo "等待 GitHub 完成上次版本 ${tag} 的标签准备。"
  for attempt in {1..36}; do
    sleep 5
    git fetch origin main --tags --quiet
    if git show-ref --tags --verify --quiet "refs/tags/$tag"; then break; fi
  done
  if ! git show-ref --tags --verify --quiet "refs/tags/$tag"; then
    echo "上次版本的云端准备仍未完成，请查看 GitHub Actions 状态。" >&2
    exit 1
  fi
  git merge --ff-only origin/main
fi

# Local checks use the committed dependency versions. The cloud checks for Caddy updates.
bash scripts/check.sh
version="$(python3 scripts/bump_version.py "$message")"
tag="go-v$version"
python3 scripts/release.py --tag "$tag" --check
if git show-ref --tags --verify --quiet "refs/tags/$tag"; then
  echo "版本 $tag 已存在，请核对当前分支和 VERSION。" >&2
  exit 1
fi
git add -u
git add -- '*.go' go.mod go.sum frontend internal scripts tests deploy docs .github Dockerfile .dockerignore push.sh
python3 scripts/check_private_files.py
git diff --cached --check
git commit -m "$message ($version) [publish]"
if [[ -n "$(git status --porcelain --untracked-files=all)" ]]; then
  echo '有未纳入发布的文件，请核对后再推送。' >&2
  git status --short
  exit 1
fi
git push origin HEAD:refs/heads/main
echo "已推送 ${tag} 的源码，GitHub Actions 将检查 Caddy 内核、创建标签并发布单文件及 Docker 镜像。"
