#!/usr/bin/env bash
# Regenerates internal/webui/static/css/styles.css from the Tailwind
# classes used in internal/webui/templates and internal/webui/static/js.
# Run after changing UI markup; the compiled output is committed since
# go:embed needs it present at `go build` time and there is no Node/npm in
# the runtime build path (spec §9.1, S-61).
set -euo pipefail
cd "$(dirname "$0")/.."

bin="./bin/tailwindcss"
if [ ! -x "$bin" ]; then
  echo "bin/tailwindcss not found — run scripts/download-tailwindcli.sh (or make tools) first" >&2
  exit 1
fi

"$bin" -i internal/webui/static/css/input.css -o internal/webui/static/css/styles.css --minify
