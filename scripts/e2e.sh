#!/usr/bin/env bash
# Layers E and S: starts a fresh Compose stack with the fakes (deploy/compose.fakes.yaml) on ports 18080 and 18090,
# runs the quickstart check on the fresh stack (SCN-OPS-001), then the Playwright specs.
# The image must exist (just image). Set PARLEY_E2E_KEEP=1 to leave the stack running afterwards.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

export PARLEY_E2E_PROJECT="${PARLEY_E2E_PROJECT:-parley-e2e}"
export PARLEY_PORT=18080 PARLEY_2_PORT=18090 PARLEY_PUBLIC_URL=http://localhost:18080 PARLEY_FAKES_PORT=19100 PARLEY_MAILPIT_PORT=18025
export PARLEY_E2E_URL=http://localhost:18080 PARLEY_E2E_URL_2=http://localhost:18090
reports="${PARLEY_REPORTS:-tmp/reports}"
mkdir -p "$reports"
export PARLEY_E2E_REPORT="$PWD/$reports/e2e.json"

dc() { docker compose -p "$PARLEY_E2E_PROJECT" -f deploy/compose.yaml -f deploy/compose.fakes.yaml "$@"; }
status=0
if [[ "${PARLEY_E2E_REUSE:-}" != 1 ]]; then
  dc down -v --remove-orphans >/dev/null 2>&1 || true
  dc up -d --no-build --wait
  # The quickstart runs before any spec, so it checks a clean install.
  smoke="$reports/smoke.jsonl"
  if PARLEY_URL=http://localhost:18080 \
    PARLEY_CLI="docker compose -p $PARLEY_E2E_PROJECT -f deploy/compose.yaml -f deploy/compose.fakes.yaml exec -T parley sh /etc/parley/env.sh" \
    sh deploy/quickstart.sh; then
    echo '{"scn":"SCN-OPS-001","pass":true}' > "$smoke"
  else
    echo '{"scn":"SCN-OPS-001","pass":false}' > "$smoke"
    status=1
  fi
fi
if [[ $status == 0 ]]; then
  (cd tests/e2e && bunx playwright install chromium >/dev/null && bunx playwright test "$@") || status=$?
fi
if [[ "${PARLEY_E2E_KEEP:-}" != 1 ]]; then dc down -v --remove-orphans >/dev/null 2>&1 || true; fi
exit $status
