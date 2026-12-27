#!/usr/bin/env bash
set -Eeuo pipefail
cd "$(dirname -- "${BASH_SOURCE[0]}")"
repo='https://github.com/lifujie25/CaddyManager-go.git'
if [[ "${1:-}" == '--release' ]]; then shift; fi
message="${*:-chore: update Caddy Manager Go}"
if [[ "$(git remote get-url origin)" != "$repo" ]]; then
  echo "origin 不是目标仓库 $repo，请先核对远程地址。" >&2
  exit 1
fi
# Retry an interrupted push of the exact same committed tag without another increment.
version="$(cat VERSION)"
tag="go-v$version"
if [[ -z "$(git status --porcelain --untracked-files=all)" ]] && git show-ref --tags --verify --quiet "refs/tags/$tag" && [[ "$(git rev-parse "$tag^{commit}")" == "$(git rev-parse HEAD)" ]]; then
  if ! git ls-remote --exit-code --tags origin "refs/tags/$tag" >/dev/null; then
    git push origin HEAD:refs/heads/main
    git push origin "refs/tags/$tag"
    echo "已重试发布 $tag"
    exit 0
  fi
fi
# All local checks pass before incrementing the published version.
bash scripts/check.sh
version="$(python3 scripts/bump_version.py "$message")"
tag="go-v$version"
python3 scripts/release.py --tag "$tag" --check
if git show-ref --tags --verify --quiet "refs/tags/$tag"; then
  echo "版本 $tag 已存在，请核对当前分支和 VERSION。" >&2
  exit 1
fi
# Stage known source paths; runtime data and credentials are ignored.
git add -u
git add -- '*.go' go.mod go.sum frontend public scripts tests deploy docs .github Dockerfile .dockerignore push.sh
git diff --cached --check
git commit -m "$message ($version)"
if [[ -n "$(git status --porcelain --untracked-files=all)" ]]; then
  echo '有未纳入发布的文件，请核对后再推送。' >&2
  git status --short
  exit 1
fi
git tag -a "$tag" -m "Caddy Manager Go $version"
git push origin HEAD:refs/heads/main
git push origin "refs/tags/$tag"
echo "已推送 ${tag}，GitHub Actions 将验证并发布二进制及 Docker Hub 镜像。"
