#!/usr/bin/env bash
set -Eeuo pipefail

PROJECT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$PROJECT_DIR"

python3 scripts/check_private_files.py

CGO_ENABLED=0 go vet ./...
if [[ "$(uname -s)" == Darwin ]]; then
  CGO_ENABLED=0 go test ./...
else
  go test -race ./...
fi
python3 -m unittest discover -s tests -p 'test_release.py' -v
if command -v node >/dev/null; then
  node --check internal/caddygo/public/app.js
  node --check internal/caddygo/public/sw.js
  node --check frontend/glass.js
  node --check internal/caddygo/public/liquid-glass/glass.js
fi
for script in install.sh push.sh scripts/*.sh; do
  bash -n "$script"
done
git diff --check
git diff --cached --check
