#!/usr/bin/env python3
"""Reject accidentally staged runtime data and private material before publication."""

import re
from contextlib import closing
import sqlite3
import subprocess
from pathlib import Path, PurePosixPath

PRIVATE_DIRS = {'.local', 'data', 'certificates', 'backups', 'backup', 'dist'}
PRIVATE_NAMES = {'auth.json', 'sites.json', 'ddns.json', 'install-info.json',
                 'caddygo-config.json', 'caddygo-sites.json', 'caddygo-settings.json'}
CONFIG_BACKUP = re.compile(rb'"format"\s*:\s*"caddygo-config"')
DATABASE_SUFFIX = re.compile(r'\.(?:db|sqlite|sqlite3)(?:-.*)?$', re.I)
PRIVATE_KEY = re.compile(rb'^-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----', re.M)
TOKEN = re.compile(rb'(?<![A-Za-z0-9_])(?:ghp_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{70,}|dckr_pat_[A-Za-z0-9_-]{20,}|cf(?:ut|at)_[A-Za-z0-9_-]{32,256}|LTAI[A-Za-z0-9]{16,20}|AKID[A-Za-z0-9]{20,36})(?![A-Za-z0-9_])')


def private_path(name):
    path = PurePosixPath(name.lower())
    return (bool(PRIVATE_DIRS.intersection(path.parts[:-1])) or
            path.name in PRIVATE_NAMES or (path.name.startswith('caddygo-config-') and path.suffix == '.json') or bool(DATABASE_SUFFIX.search(path.name)) or
            path.suffix in ('.key', '.pem', '.p12', '.pfx') or
            (('.env' in path.name) and not path.name.endswith('.env.example')))


def local_secrets():
    """Compare staged content to known local credentials without printing them."""
    secrets = set()
    for path in (Path('.local/data/caddy-manager.db'), Path('caddy-manager.db')):
        if not path.is_file():
            continue
        try:
            with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=ro', uri=True, timeout=1)) as db:
                for query in ('SELECT key_id, secret FROM dns_credentials',
                              'SELECT password_hash FROM administrator'):
                    try:
                        for row in db.execute(query):
                            secrets.update(value.encode() for value in row
                                           if isinstance(value, str) and len(value) >= 16)
                    except sqlite3.Error:
                        continue  # Earlier schema may not contain every table.
        except sqlite3.Error:
            continue  # File-path and format checks still apply.
    return secrets


def main():
    secrets = local_secrets()
    entries = subprocess.check_output(['git', 'ls-files', '--stage', '-z']).split(b'\0')
    rejected = []
    for entry in entries:
        if not entry:
            continue
        metadata, raw_path = entry.split(b'\t', 1)
        path = raw_path.decode('utf-8', errors='replace')
        if private_path(path):
            rejected.append(path)
            continue
        oid = metadata.split()[1].decode()
        blob = subprocess.check_output(['git', 'cat-file', 'blob', oid])
        if (blob.startswith(b'SQLite format 3\0') or PRIVATE_KEY.search(blob)
                or TOKEN.search(blob)
                or (blob.lstrip().startswith(b'{') and CONFIG_BACKUP.search(blob))
                or any(secret in blob for secret in secrets)):
            rejected.append(path)
    if rejected:
        print('检测到可能属于私人运行数据或凭据的 Git 文件，已停止发布：')
        for path in sorted(set(rejected)):
            print(f'- {path}')
        return 1
    print('Git 私有数据检查通过。')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
