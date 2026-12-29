#!/bin/sh
set -eu

if [ "$(id -u)" -ne 0 ]; then
    exec /usr/local/bin/caddygo "$@"
fi

data_dir=${CADDYGO_DATA-${CADDY_MANAGER_DATA-}}
if [ "${CADDYGO_CONTAINER:-}" = 1 ] && [ -z "$data_dir" ]; then
    data_dir=/data
fi

# A bind mount hides the prepared /data from the image. Only take ownership
# of an empty directory, leaving populated mounts and their contents alone.
case "$data_dir" in
    /data|/data/)
        if ! su -s /bin/sh -c '[ -w /data ] && [ -x /data ]' caddy; then
            if ! entry=$(find /data -mindepth 1 -maxdepth 1 -print -quit) ||
                [ -n "$entry" ] || ! chmod 0700 /data || ! chown caddy:caddy /data; then
                echo 'CaddyGo: /data 不可写，且无法自动初始化。请确认挂载可写；已有数据目录需允许 UID/GID 65532 访问。' >&2
                exit 1
            fi
        fi
        ;;
esac

exec su -s /bin/sh -c 'exec /usr/local/bin/caddygo "$@"' caddy -- caddygo "$@"
