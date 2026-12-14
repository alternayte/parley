#!/usr/bin/env bash
# Layer S: starts a fresh Compose stack from the built image and runs the quickstart check (SCN-OPS-001).
# It prints one JSON line per check to the report file.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
reports="${PARLEY_REPORTS:-tmp/reports}"
mkdir -p "$reports"
report="$reports/smoke.jsonl"
: > "$report"

export COMPOSE_PROJECT_NAME=parley-smoke PARLEY_PORT=28080 PARLEY_2_PORT=28090 PARLEY_PUBLIC_URL=http://localhost:28080
dc() { docker compose -f deploy/compose.yaml "$@"; }
dc down -v --remove-orphans >/dev/null 2>&1 || true
trap 'dc down -v --remove-orphans >/dev/null 2>&1 || true' EXIT

status=0
if dc up -d --no-build --wait && PARLEY_URL=http://localhost:28080 sh deploy/quickstart.sh; then
  echo '{"scn":"SCN-OPS-001","pass":true}' >> "$report"
else
  echo '{"scn":"SCN-OPS-001","pass":false}' >> "$report"
  status=1
fi
cat "$report"
exit $status
