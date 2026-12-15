#!/usr/bin/env bash
# SCN-UX-008: builds every example. The Bun examples run their typecheck, the Next.js example runs next build, and the
# ASP.NET Core example runs dotnet build in the .NET SDK container that scripts/gen-dotnet.sh pins.
# It prints one JSON line per example to the report file and exits non-zero when one fails.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
reports="${PARLEY_REPORTS:-tmp/reports}"
mkdir -p "$reports"
report="$reports/examples.jsonl"
: > "$report"

image="$(grep -o 'mcr.microsoft.com/dotnet/sdk:[^"]*' scripts/gen-dotnet.sh)"

status=0
run() {
  local name="$1"
  shift
  echo "== $name"
  if "$@"; then
    echo "{\"scn\":\"SCN-UX-008\",\"example\":\"$name\",\"pass\":true}" >> "$report"
  else
    echo "{\"scn\":\"SCN-UX-008\",\"example\":\"$name\",\"pass\":false}" >> "$report"
    status=1
  fi
}

# The examples resolve @parley/* through the package dist folders, so the SDK packages build first.
sdk() {
  bun run --cwd sdk/client build &&
    bun run --cwd sdk/server build &&
    bun run --cwd sdk/widget build &&
    bun run --cwd sdk/react build
}

dotnet_build() {
  docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e DOTNET_NOLOGO=1 \
    -v "$PWD:/repo" -w /repo/examples/aspnet "$image" dotnet build
}

bun install --frozen-lockfile
if ! sdk; then
  for name in plain-html vue react nextjs; do
    echo "{\"scn\":\"SCN-UX-008\",\"example\":\"$name\",\"pass\":false}" >> "$report"
  done
  status=1
else
  # The plain HTML example has no build step and no typecheck script: the check is that its server bundles.
  out="$(mktemp -d)"
  run plain-html bun build examples/plain-html/serve.ts --target bun --outdir "$out" --external tailwindcss
  rm -rf "$out"
  run vue bun run --cwd examples/vue typecheck
  run react bun run --cwd examples/react typecheck
  run nextjs bun run --cwd examples/nextjs build
fi
run aspnet dotnet_build

cat "$report"
exit $status
