#!/usr/bin/env bash
# Build the Tailwind CSS bundle used by the web UI.
# Requires the standalone tailwindcss CLI on $PATH. See:
#   https://tailwindcss.com/blog/standalone-cli
set -euo pipefail

VERSION="${TAILWIND_VERSION:-3.4.13}"
OUT="web/static/css/app.css"

if ! command -v tailwindcss >/dev/null 2>&1; then
  echo "tailwindcss not found on PATH." >&2
  echo "Install: https://tailwindcss.com/blog/standalone-cli" >&2
  echo "Or run 'docker compose build' to do the CSS build inside Docker." >&2
  exit 1
fi

tailwindcss \
  -c tailwind.config.js \
  -i web/static/src/input.css \
  -o "$OUT" \
  --minify

echo "wrote $OUT"
