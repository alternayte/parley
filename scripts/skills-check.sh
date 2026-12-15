#!/usr/bin/env bash
# SCN-AGT-008: runs the commands of every skill in skills/ with no agent, on one fresh Compose stack. parley-install
# runs first in an empty folder (it clones the checkout at HEAD and starts the stack); each other skill then runs word
# for word (scripts/run-doc.sh) in the deploy folder of that clone. The script sets the values that a skill's block
# "Your values" asks the user for. It needs the image ghcr.io/alternayte/parley:latest (just image) and jq.
#
#   scripts/skills-check.sh                      every skill
#   scripts/skills-check.sh parley-policies      parley-install, then the named skills
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
root="$PWD"
reports="${PARLEY_REPORTS:-tmp/reports}"
mkdir -p "$reports" tmp
report="$reports/skills.jsonl"
: > "$report"
work="$(cd "$(mktemp -d tmp/skills.XXXXXX)" && pwd)"
export COMPOSE_PROJECT_NAME=parley-skills PARLEY_PORT=38280 PARLEY_2_PORT=38290 PARLEY_PUBLIC_URL=http://localhost:38280
export PARLEY_WEBHOOK_URL=https://hooks.invalid/parley PARLEY_ORIGIN=http://localhost:5173
# parley upgrade check reads the feed of the latest tag from the data volume, not from GitHub.
export PARLEY_RELEASE_FEED=/data/releases.json
export PARLEY_URL=http://localhost:38280 PARLEY_ADMIN_EMAIL=agent@example.com PARLEY_ADMIN_PASSWORD="skills check password"
cleanup() {
  # SKILLS_KEEP=1 keeps the stack and the folder to look at a failure.
  if [ -n "${SKILLS_KEEP:-}" ]; then echo "skills-check: kept $work (project $COMPOSE_PROJECT_NAME)" >&2; return; fi
  (cd "$work/parley/deploy" 2>/dev/null && docker compose down -v --remove-orphans >/dev/null 2>&1) || true
  rm -rf "$work"
}
trap cleanup EXIT

skills=("$@")
[ ${#skills[@]} -gt 0 ] || skills=(parley-integrate parley-policies parley-migrate-from-stream parley-operate)
for s in "${skills[@]}"; do [ -f "skills/$s/SKILL.md" ] || { echo "skills-check: no skill $s" >&2; exit 2; }; done

run() { # skill folder
  echo "skills-check: $1" >&2
  if (cd "$2" && "$root/scripts/run-doc.sh" "$root/skills/$1/SKILL.md"); then
    echo "{\"scn\":\"SCN-AGT-008\",\"skill\":\"$1\",\"pass\":true}" >> "$report"
  else
    echo "{\"scn\":\"SCN-AGT-008\",\"skill\":\"$1\",\"pass\":false}" >> "$report"
    cat "$report"
    exit 1
  fi
}

run parley-install "$work"
scripts/release-feed.sh "$(git describe --tags --abbrev=0)" > "$work/releases.json"
(cd "$work/parley/deploy" && docker compose cp "$work/releases.json" parley:/data/releases.json >/dev/null)
# The access token that parley-install shows the user how to make; each later skill gets it as a value.
PARLEY_TOKEN=$(cd "$work/parley/deploy" && docker compose exec -T parley sh /etc/parley/env.sh token access \
  --name skills-check --scopes read,write,admin,records,audit --days 1)
export PARLEY_TOKEN
for s in "${skills[@]}"; do run "$s" "$work/parley/deploy"; done
cat "$report"
