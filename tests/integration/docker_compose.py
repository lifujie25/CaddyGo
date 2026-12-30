"""Test a CaddyGo image in a disposable Docker environment."""
import argparse
from contextlib import ExitStack
import http.client
import http.cookiejar
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time
import urllib.request

ROOT = Path(__file__).resolve().parents[2]


def available_ports(count):
    with ExitStack() as stack:
        sockets = [stack.enter_context(socket.socket()) for _ in range(count)]
        for listener in sockets:
            listener.bind(('127.0.0.1', 0))
        return [listener.getsockname()[1] for listener in sockets]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--image', required=True)
    parser.add_argument('--version', required=True)
    parser.add_argument('--platform', default='linux/amd64', choices=('linux/amd64', 'linux/arm64'))
    parser.add_argument('--local-image', action='store_true', help='Use an already built image')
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
        test_dir = Path(tmp)
        data_dir = test_dir / 'data'
        data_dir.mkdir(mode=0o700)
        # Validate the distributed Compose file and run it with unused local ports.
        original = ['docker', 'compose', '-p', project, '-f', str(ROOT / 'compose.yaml')]
        config = json.loads(subprocess.check_output(original + ['config', '--format', 'json'],
            cwd=ROOT, env=env, text=True, timeout=30))
        service = config['services']['caddygo']
        assert service['network_mode'] == 'host' and not service.get('ports')
        assert service['environment']['CADDYGO_PORT'] == '7080', service['environment']
        [data_mount] = service['volumes']
        assert data_mount['type'] == 'bind' and data_mount['target'] == '/data'
        assert Path(data_mount['source']) == ROOT / 'data', data_mount
        assert not config.get('volumes')
        data_mount['source'] = str(data_dir)
        service.update(image=args.image, platform=args.platform, container_name=project)
        panel_port, proxy_port, saved_port, new_default_port = available_ports(4)
        service['environment'].update(CADDYGO_HOST='127.0.0.1', CADDYGO_PORT=str(panel_port))
        test_config = test_dir / 'compose.json'
        test_config.write_text(json.dumps(config))
        command = ['docker', 'compose', '-p', project, '-f', str(test_config)]

        def compose(*arguments, check=True):
            subprocess.run(command + list(arguments), cwd=ROOT, env=env, check=check, timeout=240)

        succeeded = False
        started = False
        try:
            compose('config', '--quiet')
            if not args.local_image:
                compose('pull')
            started = True
            compose('up', '-d', '--pull', 'never')
            client = new_client()
            wait_ready(True)
            process_status = subprocess.check_output(
                command + ['exec', '-T', 'caddygo', 'cat', '/proc/1/status'],
                cwd=ROOT, env=env, text=True, timeout=30)
            ids = {line.split(':', 1)[0]: line.split()[1:]
                   for line in process_status.splitlines() if line.startswith(('Uid:', 'Gid:'))}
            assert ids == {'Uid': ['65532'] * 4, 'Gid': ['65532'] * 4}, ids
            print('PASS: fresh bind mount initializes and CaddyGo runs unprivileged', flush=True)
            machine = subprocess.check_output(command + ['exec', '-T', 'caddygo', 'uname', '-m'],
                cwd=ROOT, env=env, text=True, timeout=30).strip()
            expected_machine = {'linux/amd64': 'x86_64', 'linux/arm64': 'aarch64'}[args.platform]
            assert machine == expected_machine, machine
            print(f'PASS: running container architecture is {machine}', flush=True)
            status = api('auth/status')
            assert not status['setupTokenRequired']
            assert status['version'] == args.version, status
            api('auth/setup', 'POST', {**account, 'confirmPassword': password})
            settings = api('settings')
            assert settings['currentPort'] == settings['configuredPort'] == settings['defaultPort'] == panel_port, settings
            print('PASS: panel uses the Compose port over the host network', flush=True)
            engine = api('status')
            assert engine['embedded'] and engine['caddyVersion'].startswith('v2.'), engine
            print(f"PASS: image initializes with embedded Caddy {engine['caddyVersion']}", flush=True)
            api('sites', 'POST', {'domain': 'compose.example.test', 'listenScheme': 'http',
                'listenPort': proxy_port, 'kind': 'redirect', 'redirectUrl': 'https://target.example.test/base',
                'redirectCode': 302, 'preserveUri': True, 'enabled': True})
            check_redirect()
            print('PASS: direct host listener serves configured redirect', flush=True)
            settings = api('settings', 'PUT', {'panelPort': saved_port})
            assert settings['restartRequired'] and settings['configuredPort'] == saved_port, settings
            compose('restart')
            panel_port = saved_port
            client = new_client()
            wait_ready(False)
            api('auth/login', 'POST', account)
            settings = api('settings')
            assert settings['currentPort'] == panel_port and not settings['restartRequired'], settings
            print('PASS: panel port saved in the app takes effect after restart', flush=True)

            service['environment']['CADDYGO_PORT'] = str(new_default_port)
            test_config.write_text(json.dumps(config))
            compose('up', '-d', '--pull', 'never')
            panel_port = new_default_port
            client = new_client()
            wait_ready(False)
            api('auth/login', 'POST', account)
            settings = api('settings')
            assert settings['currentPort'] == settings['defaultPort'] == panel_port and not settings['restartRequired'], settings
            assert any(site['domain'] == 'compose.example.test' for site in api('sites'))
            check_redirect()
            print('PASS: changed Compose port is applied and bind-mounted data survives recreation', flush=True)
            succeeded = True
        finally:
            if not succeeded:
                compose('logs', '--tail=100', check=False)
            if started:
                # The container UID owns the private data. Empty only the test
                # directory inside its user namespace before host-side cleanup.
                compose('stop', check=False)
                compose('run', '--rm', '--no-deps', '--user', '0:0', '--entrypoint', 'sh',
                    'caddygo', '-ec', 'find /data -mindepth 1 -delete; chmod 755 /data', check=False)
            compose('down', check=False)


if __name__ == '__main__':
    main()
