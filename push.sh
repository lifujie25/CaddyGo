#!/usr/bin/env bash
set -Eeuo pipefail
cd "$(dirname -- "${BASH_SOURCE[0]}")"
repo='https://github.com/lifujie25/CaddyManager-go.git'
release=0
if [[ "${1:-}" == '--release' ]]; then
  release=1
  shift
fi
message="${*:-chore: update Caddy Manager Go}"
if [[ "$(git remote get-url origin)" != "$repo" ]]; then
  echo "origin 不是目标仓库 $repo，请先核对远程地址。" >&2
  exit 1
fi
bash scripts/check.sh
if [[ "$release" == 1 ]]; then
  version="$(cat VERSION)"
  python3 scripts/release.py --tag "v$version" --check
  if git show-ref --tags --verify --quiet "refs/tags/v$version"; then
    echo "版本 v$version 已存在；更新 VERSION 并填写 CHANGELOG 后再发布。" >&2
    exit 1
  fi
fi
# Stage known source paths; runtime databases, tokens, certs and local build output are excluded by .gitignore.
git add -u
git add -- '*.go' go.mod go.sum frontend public scripts tests deploy docs .github Dockerfile .dockerignore push.sh
if ! git diff --cached --quiet; then
  git diff --cached --check
  git commit -m "$message"
fi
if [[ -n "$(git status --porcelain --untracked-files=all)" ]]; then
  echo '有未纳入发布的文件，请核对后再推送。' >&2
  git status --short
  exit 1
fi
git push origin HEAD:refs/heads/main
if [[ "$release" == 1 ]]; then
  # Historical tag is used only as the fixture for migration acceptance.
  if ! git ls-remote --exit-code --tags origin refs/tags/v1.0.0 >/dev/null; then
    git push origin refs/tags/v1.0.0
  fi
  git tag -a "v$version" -m "Caddy Manager Go $version"
  git push origin "refs/tags/v$version"
  echo 'GitHub Actions 将验证和发布安装包、二进制及 Docker Hub 镜像。'
fi
