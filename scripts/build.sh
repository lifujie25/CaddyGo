#!/usr/bin/env bash
set -Eeuo pipefail
project_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
output="${1:-$project_dir/.local/data/caddy-manager}"
mkdir -p "$(dirname "$output")"
cd "$project_dir"
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$output" .
