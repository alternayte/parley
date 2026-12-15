#!/usr/bin/env bash
# SCN-UX-008: runs the Compose quickstart page word for word on a fresh stack. The stack uses its own project name
# and ports, so it does not touch a stack that runs on 8080. It needs the image ghcr.io/alternayte/parley:latest
# (just image), which the page's `docker compose up` uses.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
root="$PWD"
reports="${PARLEY_REPORTS:-tmp/reports}"
mkdir -p "$reports" tmp
report="$reports/docs-quickstart.jsonl"
work="$(cd "$(mktemp -d tmp/docs.XXXXXX)" && pwd)"
export COMPOSE_PROJECT_NAME=parley-docs PARLEY_PORT=38180 PARLEY_2_PORT=38190 PARLEY_PUBLIC_URL=http://localhost:38180
export PARLEY_URL=http://localhost:38180
cleanup() {
  (cd "$work/parley/deploy" 2>/dev/null && docker compose down -v --remove-orphans >/dev/null 2>&1) || true
  rm -rf "$work"
}
trap cleanup EXIT
if (cd "$work" && "$root/scripts/run-doc.sh" "$root/site/src/content/docs/quickstart/compose.md"); then
  echo '{"scn":"SCN-UX-008","quickstart":"compose","pass":true}' > "$report"
else
  echo '{"scn":"SCN-UX-008","quickstart":"compose","pass":false}' > "$report"
  cat "$report"
  exit 1
fi
cat "$report"
