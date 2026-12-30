#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

DATA_DIR="${CADDYGO_DATA:-${CADDY_MANAGER_DATA:-/opt/caddy-manager}}"
ENV_FILE="${CADDYGO_ENV_FILE:-${CADDY_MANAGER_ENV_FILE:-/etc/caddy-manager.env}}"
CERT_STORAGE="${CADDYGO_CERT_STORAGE:-${CADDY_MANAGER_CERT_STORAGE:-$DATA_DIR/certificates}}"
BACKUP_DIR="${CADDYGO_BACKUP_DIR:-${CADDY_MANAGER_BACKUP_DIR:-/var/backups/caddy-manager}}"
timestamp="$(date +%Y%m%d-%H%M%S)"
archive="$BACKUP_DIR/caddygo-$timestamp.tar.gz"

if [[ "${EUID}" -ne 0 ]]; then
  echo "请使用 root 运行。" >&2
  exit 1
fi
mkdir -p "$BACKUP_DIR"
if systemctl is-active --quiet caddy-manager.service; then
  echo "请先停止 CaddyGo 服务以获得一致的数据库及证书备份。" >&2
  exit 1
fi
paths=("${DATA_DIR#/}/caddy-manager.db" "${CERT_STORAGE#/}" "${ENV_FILE#/}")
if [[ -f "$DATA_DIR/caddygo-settings.json" && ! -L "$DATA_DIR/caddygo-settings.json" ]]; then
  paths+=("${DATA_DIR#/}/caddygo-settings.json")
fi
tar -czf "$archive" -C / "${paths[@]}"
echo "$archive"
