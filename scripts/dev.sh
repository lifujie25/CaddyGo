#!/usr/bin/env bash
set -Eeuo pipefail

PROJECT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
# Always override inherited server settings; this launcher is local-only.
export CADDYGO_HOST=127.0.0.1
export CADDYGO_PORT="${CADDYGO_DEV_PORT:-${CADDY_MANAGER_DEV_PORT:-17080}}"
export CADDYGO_DATA="$PROJECT_DIR/.local/data"
export CADDYGO_LEGACY_DATA="$CADDYGO_DATA"
export CADDYGO_SKIP_CADDY=0
export CADDYGO_PREVIEW=1
export CADDYGO_REAL_CERTIFICATES="${CADDYGO_DEV_REAL_CERTIFICATES:-${CADDY_MANAGER_DEV_REAL_CERTIFICATES:-1}}"
export CADDYGO_REAL_DDNS="${CADDYGO_DEV_REAL_DDNS:-${CADDY_MANAGER_DEV_REAL_DDNS:-1}}"
export CADDYGO_CERT_STORAGE="$CADDYGO_DATA/certificates"
umask 077
cd "$PROJECT_DIR"
printf '本地面板：http://127.0.0.1:%s\n测试数据：%s\n内置代理使用回环监听。独立证书真实申请开关：%s，真实 DDNS 开关：%s；按 Ctrl+C 停止。\n' \
  "$CADDYGO_PORT" "$CADDYGO_DATA" "$CADDYGO_REAL_CERTIFICATES" "$CADDYGO_REAL_DDNS"
export CGO_ENABLED=0
mkdir -p "$CADDYGO_DATA"
if [[ -d "$CADDYGO_DATA/preview-certificates" && ! -e "$CADDYGO_CERT_STORAGE" ]]; then
  mv "$CADDYGO_DATA/preview-certificates" "$CADDYGO_CERT_STORAGE"
fi
go build -trimpath -ldflags="-s -w" -o "$CADDYGO_DATA/caddygo" .
exec "$CADDYGO_DATA/caddygo"
