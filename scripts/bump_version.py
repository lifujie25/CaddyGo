#!/usr/bin/env python3
"""Advance the decimal release version and prepare its release notes."""
from datetime import date
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parents[1]


def next_version(version):
    match = re.fullmatch(r'(0|[1-9][0-9]*)\.([0-9])\.([0-9])', version)
    if not match:
        raise ValueError('版本必须为 X.Y.Z，Y 和 Z 为 0 到 9')
    major, minor, patch = map(int, match.groups())
    minor_carry, patch = divmod(patch + 1, 10)
    major_carry, minor = divmod(minor + minor_carry, 10)
    return f'{major + major_carry}.{minor}.{patch}'


def bump(message):
    version_file = ROOT / 'VERSION'
    readme_file = ROOT / 'README.md'
    changelog_file = ROOT / 'CHANGELOG.md'
    version = version_file.read_text().strip()
    new_version = next_version(version)
    readme = readme_file.read_text()
    old_line = f'当前版本：`{version}`'
    if old_line not in readme:
        raise ValueError('README 版本与 VERSION 不一致')
    changelog = changelog_file.read_text()
    header = f'## {new_version} — {date.today().isoformat()}'
    pending = re.search(r'^## 未归入新版本\n(.*?)(?=^## |\Z)', changelog, re.M | re.S)
    notes = pending.group(1).strip() if pending else ''
    section = f'{header}\n\n{notes or "- " + message.strip()}\n\n'
    if pending:
        changelog = changelog[:pending.start()] + section + changelog[pending.end():]
    else:
        first_section = changelog.index('## ')
        changelog = changelog[:first_section] + section + changelog[first_section:]
    version_file.write_text(new_version + '\n')
    readme_file.write_text(readme.replace(old_line, f'当前版本：`{new_version}`', 1))
    changelog_file.write_text(changelog)
    return new_version


if __name__ == '__main__':
    print(bump(sys.argv[1] if len(sys.argv) > 1 else '更新 Caddy Manager Go'))
