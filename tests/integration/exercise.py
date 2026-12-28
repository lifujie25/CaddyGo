"""Destructive acceptance checks, restricted to the disposable test image."""

import argparse
import hashlib
import http.cookiejar
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import sqlite3
import ssl
import subprocess
import tarfile
import threading
import time
import urllib.request

APP = Path('/opt/caddy-manager')
DATA = APP
LEGACY_DATA = Path('/var/lib/caddy-manager')
ENV = Path('/etc/caddy-manager.env')
checks = []
client = None


def run(*cmd):
    try:
        return subprocess.check_output(cmd, text=True, stderr=subprocess.STDOUT).strip()
    except subprocess.CalledProcessError as exc:
        print(exc.output, flush=True)
        raise


def new_client():
    global client
    client = urllib.request.build_opener(urllib.request.ProxyHandler({}),
                urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))


def api(path, method='GET', data=None):
    body = json.dumps(data).encode() if data is not None else None
    request = urllib.request.Request('http://127.0.0.1:7080/api/' + path, data=body, method=method,
                                     headers={'Content-Type': 'application/json'})
    with client.open(request, timeout=10) as response:
        return json.load(response)


def eventually(function, timeout=40):
    end = time.monotonic() + timeout
    error = None
    while time.monotonic() < end:
        try:
            result = function()
            if result:
                return result
        except (OSError, ValueError, AssertionError, subprocess.CalledProcessError) as exc:
            error = exc
        time.sleep(0.3)
    raise AssertionError(f'Condition did not become true: {error}')


def passed(name):
    checks.append(name)
    print('PASS:', name, flush=True)


def install(source):
    output = run('bash', str(source / 'scripts/install.sh'))
    print(output, flush=True)
    new_client()
    eventually(lambda: api('auth/status'))


def snapshot():
    if (APP / 'caddy-manager.db').exists():
        with sqlite3.connect(APP / 'caddy-manager.db') as db:
            account = db.execute("SELECT username,salt,password_hash,algorithm FROM administrator").fetchone()
            sites = db.execute("SELECT id,domain,upstream,upstream_protocol,enabled,note,dns_provider,listen_port,listen_scheme FROM sites ORDER BY position").fetchall()
        return account, sites
    account = json.loads((LEGACY_DATA / 'auth.json').read_text())
    sites = json.loads((LEGACY_DATA / 'sites.json').read_text())
    return (account['username'],account['salt'],account['hash'],account.get('algorithm','')), [
        (site['id'],site['domain'],site['upstream'],site.get('upstreamProtocol','http'),
         int(site.get('enabled',True)),site.get('note',''),site.get('dnsProvider',''),
         site.get('listenPort',443),site.get('listenScheme','https')) for site in sites
    ]


def https_request(ca):
    context = ssl.create_default_context(cafile=str(ca))
    with socket.create_connection(('127.0.0.1', 443), timeout=5) as raw:
        with context.wrap_socket(raw, server_hostname='qa.localhost') as secure:
            certificate = hashlib.sha256(secure.getpeercert(binary_form=True)).hexdigest()
            secure.sendall(b'GET / HTTP/1.1\r\nHost: qa.localhost\r\nConnection: close\r\n\r\n')
            content = b''
            while True:
                chunk = secure.recv(8192)
                if not chunk:
                    break
                content += chunk
            assert b'qa upstream response' in content
            return certificate


class Upstream(BaseHTTPRequestHandler):
    def do_GET(self):
        body = b'qa upstream response'
        self.send_response(200)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--scenario', choices=('fresh', 'upgrade'), required=True)
    args = parser.parse_args()
    assert os.geteuid() == 0 and Path('/.dockerenv').exists()
    assert Path('/etc/caddy-manager-integration-only').is_file()
    assert Path('/proc/1/comm').read_text().strip() == 'systemd'
    assert not DATA.exists(), 'Test image already contains panel data.'
    server = ThreadingHTTPServer(('127.0.0.1', 18081), Upstream)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    succeeded = False
    try:
        install(Path('/legacy' if args.scenario == 'upgrade' else '/candidate'))
        assert api('auth/status')['setupRequired']
        passed('new installation starts under systemd')
        password = secrets.token_urlsafe(24)
        credentials = dict(username='qatest', password=password)
        api('auth/setup', 'POST', {**credentials, 'confirmPassword': password})
        site = api('sites', 'POST', dict(domain='qa.localhost', upstream='127.0.0.1:18081',
                                        enabled=True, note='preserve during upgrade'))
        ca = eventually(lambda: next((p for directory in (DATA, Path('/var/lib/caddy')) for p in directory.rglob('pki/authorities/local/root.crt')), None))
        leaf = eventually(lambda: https_request(ca))
        root_certificate = ca.read_bytes()
        shutil.copyfile(ca, '/usr/local/share/ca-certificates/caddy-manager-qa.crt')
        run('update-ca-certificates')
        # Go caches the platform root pool after first use. Restart to read the new CA.
        if (APP / 'caddy-manager').exists():
            run('systemctl', 'restart', 'caddy-manager')
            new_client()
            eventually(lambda: api('auth/status'))
            api('auth/login', 'POST', credentials)
        api(f'sites/{site["id"]}/certificate', 'POST')
        eventually(lambda: api('sites')[0]['certificate']['state'] == 'active')
        passed('real Caddy reverse proxy and trusted local HTTPS certificate work')
        preserved = snapshot()
        ENV.write_text(ENV.read_text() + '\nCADDY_MANAGER_QA_PRESERVE=yes\n')
        environment = ENV.read_bytes()
        install(Path('/candidate'))
        # Migration preserves the old hash until the original password is verified.
        assert snapshot() == preserved
        api('auth/login', 'POST', credentials)
        migrated = snapshot()
        assert migrated[1] == preserved[1]
        assert migrated[0][0] == preserved[0][0]
        if preserved[0][3] != 'argon2id':
            assert migrated[0][3] == 'argon2id'
            assert migrated[0][1] != preserved[0][1]
            assert migrated[0][2] != preserved[0][2]
            passed('legacy password login upgrades the persisted hash to Argon2id')
        else:
            assert migrated == preserved
        preserved = migrated
        assert 'CADDY_MANAGER_QA_PRESERVE=yes' in ENV.read_text()
        environment = ENV.read_bytes()
        assert api('status')['embedded']
        assert api('status')['caddyVersion'].startswith('v2.')
        assert run('systemctl', 'is-active', 'caddygo.service') == 'active'
        assert ca.read_bytes() == root_certificate
        assert eventually(lambda: https_request(ca)) == leaf
        assert (DATA / 'caddy-manager.db').stat().st_mode & 0o777 == 0o600
        info = json.loads((APP / 'install-info.json').read_text())
        assert info['status'] == 'ready'
        assert info['version'] == Path('/candidate/VERSION').read_text().strip()
        assert info['source'] == ('release' if Path('/candidate/release.json').exists() else 'directory')
        passed('upgrade/reinstall preserves account, sites, config, environment and certificate bytes')

        for service in ('caddy-manager',):
            assert run('systemctl', 'is-enabled', service) == 'enabled'
            assert run('systemctl', 'show', '--property=Restart', '--value', service) == 'on-failure'
            old_pid = run('systemctl', 'show', '--property=MainPID', '--value', service)
            run('systemctl', 'kill', '--kill-who=main', '--signal=SIGKILL', service)
            def restarted():
                current = run('systemctl', 'show', '--property=MainPID', '--value', service)
                return current not in ('0', old_pid) and run('systemctl', 'is-active', service) == 'active'
            eventually(restarted)
        new_client()
        eventually(lambda: api('auth/status'))
        api('auth/login', 'POST', credentials)
        assert snapshot() == preserved
        assert eventually(lambda: https_request(ca)) == leaf
        passed('single embedded manager service restarts after a simulated crash and retains data')

        run('systemctl', 'stop', 'caddy-manager')
        archive = Path(run('bash', str(APP / 'scripts/backup.sh')).splitlines()[-1])
        assert archive.stat().st_mode & 0o777 == 0o600
        with tarfile.open(archive) as saved:
            names = saved.getnames()
            assert 'opt/caddy-manager/caddy-manager.db' in names
            assert 'etc/caddy-manager.env' in names
        (DATA / 'caddy-manager.db').unlink()
        shutil.rmtree(DATA / 'certificates')
        ENV.unlink()
        run('tar', '-xzf', str(archive), '-C', '/')
        run('systemctl', 'start', 'caddy-manager')
        new_client()
        eventually(lambda: api('auth/status'))
        api('auth/login', 'POST', credentials)
        assert snapshot() == preserved
        assert ENV.read_bytes() == environment
        assert eventually(lambda: https_request(ca)) == leaf
        passed('real backup archive restores account, sites, environment and proxy operation')

        run('bash', str(APP / 'scripts/uninstall.sh'))
        assert snapshot() == preserved
        assert ENV.read_bytes() == environment
        assert not Path('/etc/systemd/system/caddy-manager.service').exists()
        assert not Path('/etc/systemd/system/caddygo.service').is_symlink()
        legacy_active = subprocess.run(['systemctl','is-active','--quiet','caddy'],check=False).returncode == 0
        assert legacy_active == (args.scenario == 'upgrade')
        passed('uninstall keeps data and restores legacy service only on migration')
        succeeded = True
    finally:
        server.shutdown()
        result = dict(scenario=args.scenario, success=succeeded, checks=checks,
                      os=Path('/etc/os-release').read_text(),
                      scope='isolated container; local CA HTTPS, not public ACME issuance')
        Path('/qa/result.json').write_text(json.dumps(result, ensure_ascii=False, indent=2) + '\n')


if __name__ == '__main__':
    main()
