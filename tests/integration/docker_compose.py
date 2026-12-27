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
    env.pop('CADDYGO_SETUP_TOKEN', None)
    client = None
    panel_port = None
    proxy_port = None

    def new_client():
        return urllib.request.build_opener(urllib.request.ProxyHandler({}),
            urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def api(path, method='GET', data=None):
        payload = json.dumps(data).encode() if data is not None else None
        request = urllib.request.Request(f'http://127.0.0.1:{panel_port}/api/' + path,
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
        connection = http.client.HTTPConnection('127.0.0.1', proxy_port, timeout=5)
        try:
            connection.request('GET', '/test?q=1', headers={'Host': 'compose.example.test'})
            response = connection.getresponse()
            assert response.status == 302, response.status
            assert response.getheader('Location') == 'https://target.example.test/base/test?q=1'
        finally:
            connection.close()

    with tempfile.TemporaryDirectory(prefix='caddy-compose-') as tmp:
        # Validate the actual distributed Compose file, then use ephemeral loopback
        # host ports so other services on shared CI runners cannot block the test.
        original = ['docker', 'compose', '-p', project, '-f', str(ROOT / 'compose.yaml')]
        config = json.loads(subprocess.check_output(original + ['config', '--format', 'json'],
            cwd=ROOT, env=env, text=True, timeout=30))
        service = config['services']['caddygo']
        assert {(p['target'], p.get('protocol', 'tcp')) for p in service['ports']} == {
            (7080, 'tcp'), (80, 'tcp'), (443, 'tcp'), (443, 'udp')}
        service.update(image=args.image, platform=args.platform)
        for mapping in service['ports']:
            mapping['host_ip'] = '127.0.0.1'
            mapping.pop('published', None)
        test_config = Path(tmp) / 'compose.json'
        test_config.write_text(json.dumps(config))
        command = ['docker', 'compose', '-p', project, '-f', str(test_config)]

        def published_port(target):
            address = subprocess.check_output(command + ['port', 'caddygo', str(target)],
                cwd=ROOT, env=env, text=True, timeout=30).strip()
            return int(address.rsplit(':', 1)[1])

        def compose(*arguments, check=True):
            subprocess.run(command + list(arguments), cwd=ROOT, env=env, check=check, timeout=240)

        succeeded = False
        try:
            compose('config', '--quiet')
            compose('pull')
            compose('up', '-d')
            panel_port = published_port(7080)
            proxy_port = published_port(80)
            client = new_client()
            wait_ready(True)
            machine = subprocess.check_output(command + ['exec', '-T', 'caddygo', 'uname', '-m'],
                cwd=ROOT, env=env, text=True, timeout=30).strip()
            expected_machine = {'linux/amd64': 'x86_64', 'linux/arm64': 'aarch64'}[args.platform]
            assert machine == expected_machine, machine
            print(f'PASS: running container architecture is {machine}', flush=True)
            status = api('auth/status')
            assert not status['setupTokenRequired']
            assert status['version'] == args.version, status
            api('auth/setup', 'POST', {**account, 'confirmPassword': password})
            engine = api('status')
            assert engine['embedded'] and engine['caddyVersion'].startswith('v2.'), engine
            print(f"PASS: public image initializes with embedded Caddy {engine['caddyVersion']}", flush=True)
            api('sites', 'POST', {'domain': 'compose.example.test', 'listenScheme': 'http',
                'listenPort': 80, 'kind': 'redirect', 'redirectUrl': 'https://target.example.test/base',
                'redirectCode': 302, 'preserveUri': True, 'enabled': True})
            check_redirect()
            print('PASS: published web port serves configured redirect', flush=True)
            compose('restart')
            # Docker may assign different ephemeral host ports after restart.
            panel_port = published_port(7080)
            proxy_port = published_port(80)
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
