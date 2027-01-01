#!/usr/bin/env python3
"""Run real systemd/Caddy acceptance in disposable Docker containers."""

import argparse
from collections import deque
import json
from pathlib import Path
import subprocess
import tempfile
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]


def report_failure(log, start, result_path):
    log.flush()
    try:
        details = result_path.read_text(errors='replace')
    except OSError:
        print('Scenario JSON unavailable.', flush=True)
    else:
        print(details, flush=True)

    # Report only fixed markers: raw compiler output and tracebacks can contain secrets.
    markers = (
        b'fatal error', b'newosproc', b'errno=11', b'killed',
        b'resource temporarily unavailable', b'cannot allocate memory',
        b'compile:', b'syntax error', b'undefined:',
        b'traceback (most recent call last)', b'calledprocesserror',
        b'assertionerror', b'timeoutexpired',
    )
    seen = set()
    tail = deque(maxlen=8)
    try:
        with Path(log.name).open('rb') as source:
            source.seek(start)
            for line in source:
                text = line.lower()
                matches = [marker.decode('ascii') for marker in markers if marker in text]
                seen.update(matches)
                tail.append(', '.join(matches) or ('[other output]' if line.strip() else '[blank]'))
    except OSError:
        print('Exercise log summary unavailable.', flush=True)
        return
    print('Exercise log markers: ' + (', '.join(sorted(seen)) or '(none matched)'), flush=True)
    print('Last exercise log lines (classified):\n' + ('\n'.join(tail) or '(no output)'), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base', choices=('debian:bookworm-slim', 'ubuntu:24.04'), default='debian:bookworm-slim')
    parser.add_argument('--scenario', choices=('fresh', 'upgrade', 'all'), default='all')
    parser.add_argument('--package', type=Path, help='Optional actual Release archive to install')
    args = parser.parse_args()
    run_id = uuid.uuid4().hex[:10]
    builder = f'caddy-manager-qa-{run_id}'
    image = f'caddy-manager-qa:{run_id}'
    output = ROOT / '.local' / 'linux-tests' / f'{args.base.replace(":", "-")}-{run_id}'
    output.mkdir(parents=True)
    print(f'Linux acceptance: {args.base}; logs: {output}', flush=True)
    with (output / 'run.log').open('w') as log, tempfile.TemporaryDirectory(prefix='caddy-manager-linux-') as scratch:
        scratch = Path(scratch)
        def run(*cmd, check=True, capture=False):
            result = subprocess.run(cmd, cwd=ROOT, text=True, stdout=subprocess.PIPE if capture else log,
                                    stderr=subprocess.STDOUT, check=False)
            if check and result.returncode:
                raise RuntimeError(f'Command failed ({result.returncode}): {cmd[0:3]}; inspect {output / "run.log"}')
            return result.stdout.strip() if capture else result.returncode
        candidate = scratch / 'candidate.tar'
        if args.package:
            candidate.write_bytes(args.package.resolve().read_bytes())
        else:
            with candidate.open('wb') as archive:
                subprocess.run(['git', 'archive', 'HEAD'], cwd=ROOT, stdout=archive, check=True)
        legacy = scratch / 'legacy.tar'
        with legacy.open('wb') as archive:
            subprocess.run(['git', 'archive', 'v1.0.0'], cwd=ROOT, stdout=archive, check=True)
        container = None
        created_builder = False
        try:
            run('docker', 'buildx', 'create', '--name', builder, '--driver', 'docker-container')
            created_builder = True
            print('Preparing isolated Linux image...', flush=True)
            run('docker', 'buildx', 'build', '--builder', builder, '--load', '--build-arg', f'BASE={args.base}',
                '-t', image, '-f', str(ROOT / 'tests/integration/Dockerfile'), str(scratch))
            for scenario in ('fresh', 'upgrade') if args.scenario == 'all' else (args.scenario,):
                container = f'{builder}-{scenario}'
                print(f'Checking {scenario} installation...', flush=True)
                run('docker', 'run', '-d', '--name', container, '--privileged', '--cgroupns=private',
                    '--memory=768m', '--cpus=1', '--pids-limit=256',
                    '--tmpfs', '/run', '--tmpfs', '/run/lock', '--tmpfs', '/tmp', image)
                for _ in range(60):
                    state = run('docker', 'exec', container, 'systemctl', 'is-system-running', check=False, capture=True)
                    if state in ('running', 'degraded'):
                        break
                    if run('docker', 'inspect', '--format', '{{.State.Running}}', container, capture=True) != 'true':
                        raise RuntimeError('Temporary systemd container exited before startup.')
                    time.sleep(0.5)
                else:
                    raise RuntimeError('Temporary systemd container did not become ready.')
                run('docker', 'exec', container, 'mkdir', '-p', '/candidate', '/legacy', '/qa')
                run('docker', 'cp', str(candidate), f'{container}:/qa/candidate.tar')
                run('docker', 'cp', str(legacy), f'{container}:/qa/legacy.tar')
                extract = ['docker', 'exec', container, 'tar', '-xf', '/qa/candidate.tar', '-C', '/candidate']
                if args.package:
                    extract += ['--strip-components=1']
                run(*extract)
                run('docker', 'exec', container, 'tar', '-xf', '/qa/legacy.tar', '-C', '/legacy')
                run('docker', 'cp', str(ROOT / 'tests/integration/exercise.py'), f'{container}:/qa/exercise.py')
                exercise = ['docker', 'exec']
                if args.package is None:
                    exercise += ['--env', 'GOMAXPROCS=1', '--env', 'GOFLAGS=-p=1']
                exercise += [container, 'python3', '/qa/exercise.py', '--scenario', scenario]
                result_path = output / f'{scenario}.json'
                log_start = log.tell()
                try:
                    result = run(*exercise, check=False)
                    try:
                        copy_status = run('docker', 'cp', f'{container}:/qa/result.json', str(result_path), check=False)
                    except OSError:
                        if not result:
                            raise
                        copy_status = None
                    if result:
                        raise RuntimeError(f'{scenario} acceptance failed; inspect {output / "run.log"}')
                    if copy_status:
                        raise RuntimeError(f'{scenario} result copy failed ({copy_status}); inspect {output / "run.log"}')
                    print(result_path.read_text(), flush=True)
                except (RuntimeError, OSError, UnicodeError):
                    try:
                        report_failure(log, log_start, result_path)
                    except (OSError, UnicodeError):
                        pass  # Diagnostics must not replace the acceptance failure.
                    raise
                run('docker', 'rm', '-f', container)
                container = None
        finally:
            def best_effort(*cmd):
                try:
                    run(*cmd, check=False)
                except OSError:
                    try:
                        print('Warning: a best-effort Docker command could not run.', flush=True)
                    except OSError:
                        pass  # Warning output must not interrupt cleanup.

            if container:
                best_effort('docker', 'logs', container)
                best_effort('docker', 'exec', container, 'journalctl', '--no-pager', '-n', '100', '-u', 'caddy', '-u', 'caddy-manager')
                best_effort('docker', 'rm', '-f', container)
            best_effort('docker', 'image', 'rm', image)
            if created_builder:
                best_effort('docker', 'buildx', 'rm', '--force', builder)
    print('Completed; temporary containers, image and dedicated build cache removed.', flush=True)


if __name__ == '__main__':
    main()
