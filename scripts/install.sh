#!/usr/bin/env bash
set -Eeuo pipefail

APP_DIR="${APP_DIR:-/opt/caddy-manager}"
LEGACY_DATA_DIR="${CADDYGO_DATA:-${CADDY_MANAGER_DATA:-/var/lib/caddy-manager}}"
DATA_DIR="$APP_DIR"
ENV_FILE="${CADDYGO_ENV_FILE:-${CADDY_MANAGER_ENV_FILE:-/etc/caddy-manager.env}}"
SERVICE_NAME="caddy-manager.service"
CADDY_DROPIN_DIR="/etc/systemd/system/caddy.service.d"
CADDY_DROPIN="$CADDY_DROPIN_DIR/caddy-manager.conf"
BACKUP_ROOT="/var/backups/caddy-manager"
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
SOURCE_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
metadata_written=0
previous_service_active=0
legacy_service_active=0
record_failure() {
  local result="${1:-$?}"
  trap - ERR
  set +e
  if [[ "$metadata_written" == 1 ]]; then
    python3 "$SOURCE_DIR/scripts/install_metadata.py" "$SOURCE_DIR" \
      --output "$backup_dir/install-info.failed.json" --status failed
    systemctl stop "$SERVICE_NAME"
    if [[ -f "$backup_dir/caddy-manager.service.before-manager" ]]; then
      echo "新版本启动失败，正在恢复原版本及数据库。" >&2
      if [[ -f "$backup_dir/caddy-manager.before-manager" ]]; then
        rollback_binary="$(mktemp "$APP_DIR/.caddy-manager-rollback-XXXXXX")"
        install -m 755 "$backup_dir/caddy-manager.before-manager" "$rollback_binary" && mv -T "$rollback_binary" "$APP_DIR/caddy-manager"
      fi
      if [[ -f "$backup_dir/caddy-manager.db.before-manager" ]]; then
        rollback_db="$(mktemp "$APP_DIR/.caddy-manager-db-rollback-XXXXXX")"
        install -o caddy -g caddy -m 600 "$backup_dir/caddy-manager.db.before-manager" "$rollback_db" && mv -T "$rollback_db" "$APP_DIR/caddy-manager.db"
      elif [[ -f "$APP_DIR/caddy-manager.db" && ! -L "$APP_DIR/caddy-manager.db" ]]; then
        mv -T "$APP_DIR/caddy-manager.db" "$backup_dir/caddy-manager.db.failed"
      fi
      for pair in "VERSION.before-manager:VERSION" "install-info.before-manager.json:install-info.json"; do
        if [[ -f "$backup_dir/${pair%%:*}" ]]; then
          rollback_file="$(mktemp "$APP_DIR/.caddy-manager-rollback-XXXXXX")"
          install -m 644 "$backup_dir/${pair%%:*}" "$rollback_file" && mv -T "$rollback_file" "$APP_DIR/${pair#*:}"
        fi
      done
      [[ ! -f "$backup_dir/caddy-manager.env.before-manager" ]] || cp -a "$backup_dir/caddy-manager.env.before-manager" "$ENV_FILE"
      cp -a "$backup_dir/caddy-manager.service.before-manager" "/etc/systemd/system/$SERVICE_NAME"
      if [[ -f "$backup_dir/caddy-manager.conf.retired" ]]; then
        mkdir -p "$CADDY_DROPIN_DIR"
        cp -a "$backup_dir/caddy-manager.conf.retired" "$CADDY_DROPIN"
      fi
      systemctl daemon-reload
      [[ "$legacy_service_active" != 1 ]] || systemctl enable --now caddy.service
      [[ "$previous_service_active" != 1 ]] || systemctl start "$SERVICE_NAME"
    else
      python3 "$SOURCE_DIR/scripts/install_metadata.py" "$SOURCE_DIR" --output "$APP_DIR/install-info.json" --status failed
      systemctl disable "$SERVICE_NAME"
    fi
    echo "安装失败。备份与失败记录：$backup_dir" >&2
  elif [[ "$previous_service_active" == 1 ]]; then
    systemctl start "$SERVICE_NAME"
  fi
  exit "$result"
}
trap record_failure ERR

if [[ "${EUID}" -ne 0 ]]; then
  echo "请使用 root 运行：sudo ./scripts/install.sh" >&2
  exit 1
fi
if ! command -v apt-get >/dev/null 2>&1 || ! command -v systemctl >/dev/null 2>&1; then
  echo "当前脚本需要 Debian/Ubuntu 的 apt-get 和 systemd。" >&2
  exit 1
fi

timestamp="$(date +%Y%m%d-%H%M%S)"
umask 077
mkdir -p "$BACKUP_ROOT" "$APP_DIR"
backup_dir="$(mktemp -d "$BACKUP_ROOT/$timestamp-XXXXXX")"
if [[ -f "$ENV_FILE" ]]; then
  previous_data="$(sed -n 's/^CADDYGO_DATA=//p' "$ENV_FILE" | tail -n 1)"
  [[ -n "$previous_data" ]] || previous_data="$(sed -n 's/^CADDY_MANAGER_DATA=//p' "$ENV_FILE" | tail -n 1)"
  [[ -z "$previous_data" ]] || LEGACY_DATA_DIR="$previous_data"
  previous_certificates="$(sed -n 's/^CADDYGO_CERT_STORAGE=//p' "$ENV_FILE" | tail -n 1)"
  [[ -n "$previous_certificates" ]] || previous_certificates="$(sed -n 's/^CADDY_MANAGER_CERT_STORAGE=//p' "$ENV_FILE" | tail -n 1)"
else
  previous_certificates=""
fi
if [[ -z "$previous_certificates" ]]; then
  if [[ -d /var/lib/caddy/.local/share/caddy ]]; then
    previous_certificates=/var/lib/caddy/.local/share/caddy
  else
    previous_certificates="$LEGACY_DATA_DIR/certificates"
  fi
fi

echo "[1/7] 安装系统依赖"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq ca-certificates python3
if ! id caddy >/dev/null 2>&1; then
  useradd --system --user-group --home-dir /var/lib/caddy --shell /usr/sbin/nologin caddy
  install -d -m 700 -o caddy -g caddy /var/lib/caddy
fi
# Use a release binary when available; source installation needs Go 1.27.5+.
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "不支持的 CPU 架构，需手动构建 Go 程序。" >&2; exit 1 ;;
esac
build_dir="$(mktemp -d)"
trap 'rm -rf "$build_dir"' EXIT
manager_bin="$SOURCE_DIR/bin/caddy-manager-linux-$arch"
if [[ ! -x "$manager_bin" ]]; then
  command -v go >/dev/null || { echo "源码安装需要 Go 1.27.5+，请先安装 Go 或使用正式预编译发布包。" >&2; exit 1; }
  (cd "$SOURCE_DIR" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags='-s -w' -o "$build_dir/caddy-manager" .)
  manager_bin="$build_dir/caddy-manager"
fi
# Migrate only a Caddy service owned by the historical manager installer.
legacy_managed=0
if [[ -f "$CADDY_DROPIN" ]]; then
  legacy_managed=1
elif systemctl is-active --quiet caddy.service; then
  echo "检测到独立 Caddy 服务正在运行，请先确认监听端口归属。" >&2
  exit 1
fi
python3 "$SOURCE_DIR/scripts/install_metadata.py" "$SOURCE_DIR"

echo "[2/7] 备份现有配置"
[[ -f /etc/caddy/Caddyfile ]] && cp -a /etc/caddy/Caddyfile "$backup_dir/Caddyfile.before-manager"
[[ -f "$CADDY_DROPIN" ]] && cp -a "$CADDY_DROPIN" "$backup_dir/caddy-manager.conf.before-manager"
[[ -f "$ENV_FILE" ]] && cp -a "$ENV_FILE" "$backup_dir/caddy-manager.env.before-manager"
[[ -f "$APP_DIR/VERSION" ]] && cp -a "$APP_DIR/VERSION" "$backup_dir/VERSION.before-manager"
[[ -f "$APP_DIR/install-info.json" ]] && cp -a "$APP_DIR/install-info.json" "$backup_dir/install-info.before-manager.json"
backup_marker="$(mktemp "$APP_DIR/.backup-marker-XXXXXX")"
printf '%s\n' "$backup_dir" > "$backup_marker"
mv -T "$backup_marker" "$DATA_DIR/.last-install-backup"
[[ ! -f /etc/systemd/system/$SERVICE_NAME ]] || cp -a "/etc/systemd/system/$SERVICE_NAME" "$backup_dir/caddy-manager.service.before-manager"

# Stop existing writers before copying the database or replacing the executable.
if systemctl is-active --quiet "$SERVICE_NAME"; then
  previous_service_active=1
  systemctl stop "$SERVICE_NAME"
fi
if [[ "$legacy_managed" == 1 ]] && systemctl is-active --quiet caddy.service; then
  legacy_service_active=1
fi
[[ ! -f "$APP_DIR/caddy-manager" || -L "$APP_DIR/caddy-manager" ]] || cp -a "$APP_DIR/caddy-manager" "$backup_dir/caddy-manager.before-manager"
[[ ! -f "$APP_DIR/caddy-manager.db" || -L "$APP_DIR/caddy-manager.db" ]] || cp -a "$APP_DIR/caddy-manager.db" "$backup_dir/caddy-manager.db.before-manager"
[[ ! -f "$APP_DIR/caddygo-settings.json" || -L "$APP_DIR/caddygo-settings.json" ]] || cp -a "$APP_DIR/caddygo-settings.json" "$backup_dir/caddygo-settings.json.before-manager"
if [[ -d "$APP_DIR/certificates" && ! -L "$APP_DIR/certificates" ]]; then
  cp -a "$APP_DIR/certificates" "$backup_dir/certificates.before-manager"
fi

echo "[3/7] 安装面板文件"
metadata_written=1
python3 "$SOURCE_DIR/scripts/install_metadata.py" "$SOURCE_DIR" \
  --output "$APP_DIR/install-info.json" --status installing
if [[ "$SOURCE_DIR" != "$APP_DIR" ]]; then
  mkdir -p "$APP_DIR"
  version_tmp="$(mktemp "$APP_DIR/.version-XXXXXX")"
  install -m 644 "$SOURCE_DIR/VERSION" "$version_tmp"
  mv -T "$version_tmp" "$APP_DIR/VERSION"
  mkdir -p "$APP_DIR/scripts"
  cp -a "$SOURCE_DIR/scripts/backup.sh" "$SOURCE_DIR/scripts/uninstall.sh" "$SOURCE_DIR/scripts/install_metadata.py" "$APP_DIR/scripts/"
fi
# Atomic executable replacement, preserving database and certificates.
new_binary="$(mktemp "$APP_DIR/.caddy-manager-new-XXXXXX")"
install -m 755 "$manager_bin" "$new_binary"
mv -T "$new_binary" "$APP_DIR/caddy-manager"
chown root:caddy "$APP_DIR"
chmod 1770 "$APP_DIR"

echo "[4/7] 准备同目录运行数据"
if [[ "$legacy_managed" == 1 ]]; then
  systemctl disable --now caddy.service
  mv "$CADDY_DROPIN" "$backup_dir/caddy-manager.conf.retired"
  touch "$DATA_DIR/.legacy-caddy-managed"
fi
storage="$APP_DIR/certificates"
if [[ ! -e "$storage" ]]; then
  install -d -m 700 -o caddy -g caddy "$storage"
  if [[ "$previous_certificates" != "$storage" && -d "$previous_certificates" ]]; then
    cp -a "$previous_certificates"/. "$storage"/
    chown -R caddy:caddy "$storage"
  fi
fi
if [[ ! -f "$APP_DIR/caddy-manager.db" && "$LEGACY_DATA_DIR" != "$APP_DIR" && -f "$LEGACY_DATA_DIR/caddy-manager.db" ]]; then
  install -o caddy -g caddy -m 600 "$LEGACY_DATA_DIR/caddy-manager.db" "$APP_DIR/caddy-manager.db"
fi
if [[ ! -d "$LEGACY_DATA_DIR" ]]; then
  LEGACY_DATA_DIR="$APP_DIR"
fi

echo "[5/7] 写入运行设置"
if [[ ! -f "$ENV_FILE" ]]; then
  cat > "$ENV_FILE" <<EOF
CADDYGO_HOST=127.0.0.1
CADDYGO_PORT=7080
EOF
fi
sed -i '/^CADDYGO_DATA=/d; /^CADDYGO_CERT_STORAGE=/d; /^CADDYGO_LEGACY_DATA=/d; /^CADDY_MANAGER_DATA=/d; /^CADDY_MANAGER_CERT_STORAGE=/d; /^CADDY_MANAGER_LEGACY_DATA=/d; /^CADDYFILE=/d; /^CADDY_BIN=/d; /^CADDY_ADMIN_URL=/d' "$ENV_FILE"
printf 'CADDYGO_DATA=%s\nCADDYGO_CERT_STORAGE=%s\nCADDYGO_LEGACY_DATA=%s\n' "$APP_DIR" "$storage" "$LEGACY_DATA_DIR" >> "$ENV_FILE"
chmod 600 "$ENV_FILE"
python3 - "$SOURCE_DIR/deploy/caddygo.service" "/etc/systemd/system/$SERVICE_NAME" "$APP_DIR" "$ENV_FILE" <<'PYUNIT'
import json
from pathlib import Path
import sys
source, target, app, env = sys.argv[1:]
unit = Path(source).read_text()
def unit_path(value):
    if not Path(value).is_absolute() or any(ord(c) < 32 or ord(c) == 127 for c in value):
        raise SystemExit('安装和环境路径必须是绝对路径，且不能包含控制字符')
    return value.replace('%', '%%')
# WorkingDirectory and EnvironmentFile accept a single literal path, while
# ExecStart uses systemd command-line word parsing and needs quoting.
unit = unit.replace('WorkingDirectory=/opt/caddy-manager', 'WorkingDirectory=' + unit_path(app))
unit = unit.replace('ExecStart=/opt/caddy-manager/caddy-manager', 'ExecStart=' + json.dumps(unit_path(str(Path(app) / 'caddy-manager')), ensure_ascii=False))
unit = unit.replace('EnvironmentFile=/etc/caddy-manager.env', 'EnvironmentFile=' + unit_path(env))
Path(target).write_text(unit)
PYUNIT

echo "[6/7] 启动单进程服务"
systemctl daemon-reload
systemctl enable "$SERVICE_NAME"
systemctl restart "$SERVICE_NAME"

echo "[7/7] 检查结果"
for service in "$SERVICE_NAME"; do
  systemctl is-enabled --quiet "$service"
  systemctl is-active --quiet "$service"
  case "$(systemctl show --property=Restart --value "$service")" in
    on-failure|always) ;;
    *) echo "错误：$service 的异常自动重启策略未生效，请检查 systemd 覆盖配置。" >&2; record_failure 1; exit 1 ;;
  esac
done
# systemd Type=simple is active before Go has necessarily bound its socket.
# Poll the actual panel response instead of treating process creation as success.
python3 - "$ENV_FILE" "$APP_DIR/caddygo-settings.json" <<'PYREADY'
import json
import os
from pathlib import Path
import shlex
import stat
import sys
import time
import urllib.request
settings = {}
for line in Path(sys.argv[1]).read_text().splitlines():
    if '=' not in line or line.lstrip().startswith('#'):
        continue
    key, value = line.split('=', 1)
    if key.strip() in ('CADDYGO_HOST', 'CADDYGO_PORT', 'CADDY_MANAGER_HOST', 'CADDY_MANAGER_PORT'):
        parts = shlex.split(value)
        if parts:
            settings[key.strip()] = parts[0]
host = settings.get('CADDYGO_HOST', settings.get('CADDY_MANAGER_HOST', '127.0.0.1'))
if host in ('', '0.0.0.0', '::'):
    host = '::1' if host == '::' else '127.0.0.1'
if ':' in host:
    host = '[' + host + ']'
fallback = int(settings.get('CADDYGO_PORT', settings.get('CADDY_MANAGER_PORT', '7080')))
preferred = fallback
try:
    with os.fdopen(os.open(sys.argv[2], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), 'rb') as runtime:
        if stat.S_ISREG(os.fstat(runtime.fileno()).st_mode):
            runtime_settings = json.loads(runtime.read(4096))
            port = runtime_settings.get('panelPort')
            if type(port) is int and 1 <= port <= 65535 and runtime_settings.get('panelPortDefault', '') in ('', str(fallback)):
                preferred = port
except (AttributeError, OSError, ValueError):
    pass
ports = list(dict.fromkeys((preferred, fallback)))
client = urllib.request.build_opener(urllib.request.ProxyHandler({}))
for _ in range(40):
    for port in ports:
        try:
            with client.open(f'http://{host}:{port}/api/auth/status', timeout=1) as response:
                state = json.load(response)
                if isinstance(state.get('setupRequired'), bool) and isinstance(state.get('authenticated'), bool):
                    print(f'管理面板：http://{host}:{port}')
                    sys.exit(0)
        except (OSError, ValueError):
            pass
    time.sleep(0.5)
raise SystemExit('管理面板未通过 HTTP 就绪检查')
PYREADY
systemctl is-active --quiet "$SERVICE_NAME"
python3 "$SOURCE_DIR/scripts/install_metadata.py" "$SOURCE_DIR" \
  --output "$APP_DIR/install-info.json" --status ready
metadata_written=0
echo "CaddyGo 安装完成。首次访问面板时设置管理员账号和密码。"
echo "安装版本：$(cat "$APP_DIR/VERSION")；来源与检查状态：$APP_DIR/install-info.json"
echo "内置代理引擎与面板共用一个服务，已启用开机自启和异常自动重启。"
echo "备份目录：$backup_dir"
