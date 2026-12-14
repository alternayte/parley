#!/usr/bin/env bash
# SCN-LOAD-006 (NFR-009): the widget's initial JavaScript is at most 120 KB gzip, and the dashboard's initial route
# (the script, its preloaded chunks and its styles from index.html) is at most 500 KB gzip.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
reports="${PARLEY_REPORTS:-tmp/reports}"
mkdir -p "$reports"
report="$reports/bundle-size.jsonl"

bun run --cwd sdk/client build >/dev/null
bun run --cwd sdk/widget build >/dev/null
bun run --cwd web/dashboard build >/dev/null

gz() { gzip -9 -c "$1" | wc -c | tr -d ' '; }

widget=$(gz sdk/widget/dist/parley-widget.js)

dist=internal/app/ui/dist
dashboard=0
for f in $(grep -oE '(src|href)="/[^"]+\.(js|css)"' "$dist/index.html" | sed -E 's/^(src|href)="\///; s/"$//' | sort -u); do
  dashboard=$((dashboard + $(gz "$dist/$f")))
done

pass=true
if [ "$widget" -gt $((120 * 1024)) ] || [ "$dashboard" -gt $((500 * 1024)) ] || [ "$dashboard" -eq 0 ]; then pass=false; fi
echo "{\"scn\":\"SCN-LOAD-006\",\"pass\":$pass,\"widget_gzip_bytes\":$widget,\"dashboard_gzip_bytes\":$dashboard}" | tee "$report"
[ "$pass" = true ]
