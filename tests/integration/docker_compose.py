"""Test the published image in a disposable GitHub-hosted Docker environment."""
import argparse
import http.client
import http.cookiejar
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile
import time
import urllib.request

ROOT = Path(__file__).resolve().parents[2]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--image', required=True)
    parser.add_argument('--version', required=True)
    parser.add_argument('--platform', default='linux/amd64', choices=('linux/amd64', 'linux/arm64'))
    args = parser.parse_args()
    password = secrets.token_urlsafe(24)
    account = {'username': 'composeqa', 'password': password}
    project = 'caddy-compose-qa-' + secrets.token_hex(4)
    env = os.environ.copy()
    env.pop('CADDY_MANAGER_SETUP_TOKEN', None)
    client = None

    def new_client():
        return urllib.request.build_opener(urllib.request.ProxyHandler({}),
            urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def api(path, method='GET', data=None):
        payload = json.dumps(data).encode() if data is not None else None
        request = urllib.request.Request('http://127.0.0.1:7080/api/' + path,
            data=payload, method=method, headers={'Content-Type': 'application/json'})
        with client.open(request, timeout=8) as response:
            return json.load(response)

    def wait_ready(setup_required):
        for _ in range(60):
            try:
                if api('auth/status')['setupRequired'] == setup_required:
                    return
            except (OSError, ValueError):
                pass
            time.sleep(0.5)
        raise RuntimeError('管理面板未就绪')

    def check_redirect():
        connection = http.client.HTTPConnection('127.0.0.1', 80, timeout=5)
        try:
            connection.request('GET', '/test?q=1', headers={'Host': 'compose.example.test'})
            response = connection.getresponse()
            assert response.status == 302, response.status
            assert response.getheader('Location') == 'https://target.example.test/base/test?q=1'
        finally:
            connection.close()

    with tempfile.TemporaryDirectory(prefix='caddy-compose-') as tmp:
        override = Path(tmp) / 'override.yaml'
        override.write_text(json.dumps({'services': {'caddy-manager-go': {'image': args.image, 'platform': args.platform}}}))
        command = ['docker', 'compose', '-p', project, '-f', str(ROOT / 'compose.yaml'), '-f', str(override)]

        def compose(*arguments, check=True):
            subprocess.run(command + list(arguments), cwd=ROOT, env=env, check=check, timeout=240)

        succeeded = False
        try:
            compose('config', '--quiet')
            compose('pull')
            compose('up', '-d')
            client = new_client()
            wait_ready(True)
            machine = subprocess.check_output(command + ['exec', '-T', 'caddy-manager-go', 'uname', '-m'],
                cwd=ROOT, env=env, text=True, timeout=30).strip()
            expected_machine = {'linux/amd64': 'x86_64', 'linux/arm64': 'aarch64'}[args.platform]
            assert machine == expected_machine, machine
            print(f'PASS: running container architecture is {machine}', flush=True)
            status = api('auth/status')
            assert not status['setupTokenRequired']
            assert status['version'] == args.version, status
            api('auth/setup', 'POST', {**account, 'confirmPassword': password})
            print('PASS: public image starts and initializes without a setup token', flush=True)
            api('sites', 'POST', {'domain': 'compose.example.test', 'listenScheme': 'http',
                'listenPort': 80, 'kind': 'redirect', 'redirectUrl': 'https://target.example.test/base',
                'redirectCode': 302, 'preserveUri': True, 'enabled': True})
            check_redirect()
            print('PASS: published web port serves configured redirect', flush=True)
            compose('restart')
            client = new_client()
            wait_ready(False)
            api('auth/login', 'POST', account)
            assert any(site['domain'] == 'compose.example.test' for site in api('sites'))
            check_redirect()
            print('PASS: Compose restart preserves account, SQLite rules and actual routing', flush=True)
            succeeded = True
        finally:
            if not succeeded:
                compose('logs', '--tail=100', check=False)
            compose('down', '-v', check=False)


if __name__ == '__main__':
    main()
