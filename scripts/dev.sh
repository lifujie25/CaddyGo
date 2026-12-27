#!/usr/bin/env bash
set -Eeuo pipefail

PROJECT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
# Always override inherited server settings; this launcher is local-only.
export CADDY_MANAGER_HOST=127.0.0.1
export CADDY_MANAGER_PORT="${CADDY_MANAGER_DEV_PORT:-17080}"
export CADDY_MANAGER_DATA="$PROJECT_DIR/.local/data"
export CADDY_MANAGER_LEGACY_DATA="$CADDY_MANAGER_DATA"
export CADDY_MANAGER_SKIP_CADDY=0
export CADDY_MANAGER_PREVIEW=1
export CADDY_MANAGER_REAL_CERTIFICATES="${CADDY_MANAGER_DEV_REAL_CERTIFICATES:-1}"
export CADDY_MANAGER_REAL_DDNS="${CADDY_MANAGER_DEV_REAL_DDNS:-1}"
export CADDY_MANAGER_CERT_STORAGE="$CADDY_MANAGER_DATA/certificates"
umask 077
cd "$PROJECT_DIR"
printf '本地面板：http://127.0.0.1:%s\n测试数据：%s\n内置代理使用回环监听。独立证书真实申请开关：%s，真实 DDNS 开关：%s；按 Ctrl+C 停止。\n' \
  "$CADDY_MANAGER_PORT" "$CADDY_MANAGER_DATA" "$CADDY_MANAGER_REAL_CERTIFICATES" "$CADDY_MANAGER_REAL_DDNS"
export CGO_ENABLED=0
mkdir -p "$CADDY_MANAGER_DATA"
if [[ -d "$CADDY_MANAGER_DATA/preview-certificates" && ! -e "$CADDY_MANAGER_CERT_STORAGE" ]]; then
  mv "$CADDY_MANAGER_DATA/preview-certificates" "$CADDY_MANAGER_CERT_STORAGE"
fi
go build -trimpath -ldflags="-s -w" -o "$CADDY_MANAGER_DATA/caddy-manager" .
exec "$CADDY_MANAGER_DATA/caddy-manager"
