#!/usr/bin/env bash
# Fails on placeholder markers and on private words in tracked files and unpushed commit messages.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

fail=0
generated() {
  # Generated files carry the standard Go/TS header or live in generated folders.
  grep -l -m1 -E '^// Code generated .* DO NOT EDIT\.$|@generated|This file is auto-generated' "$@" 2>/dev/null || true
}

mapfile -t files < <(git ls-files -co --exclude-standard | grep -v -E '^scripts/forbid-words\.txt$|(^|/)(node_modules|dist|gen|generated)/|\.(png|jpg|jpeg|gif|pdf|docx|zip|ico|woff2?)$' || true)
mapfile -t gen < <(generated "${files[@]}")
declare -A skip=()
for g in "${gen[@]}"; do skip["$g"]=1; done
scan=()
for f in "${files[@]}"; do [[ -f "$f" && -z "${skip[$f]:-}" ]] && scan+=("$f"); done

while IFS= read -r word; do
  [[ -z "$word" ]] && continue
  if [[ "$word" =~ ^[A-Z]+$ ]]; then flags=(-n -w -F); else flags=(-n -F); fi
  if out=$(grep "${flags[@]}" -- "$word" "${scan[@]}" 2>/dev/null); then
    echo "forbid: '$word' found:"; echo "$out" | head -20; fail=1
  fi
done < scripts/forbid-words.txt

private=.build/private-words.txt
if [[ -f "$private" ]]; then
  if git rev-parse --verify -q '@{u}' >/dev/null; then range='@{u}..HEAD'
  elif last=$(git describe --tags --abbrev=0 2>/dev/null); then range="$last..HEAD"
  else range='HEAD'; fi
  msgs=$(git log --format=%B "$range" 2>/dev/null || true)
  while IFS= read -r word; do
    [[ -z "$word" || "$word" == \#* ]] && continue
    if out=$(grep -n -w -F -- "$word" "${scan[@]}" 2>/dev/null); then
      echo "forbid: a private word was found in tracked files:"; echo "$out" | cut -d: -f1,2 | head -20; fail=1
    fi
    if grep -q -w -F -- "$word" <<<"$msgs"; then
      echo "forbid: a private word was found in an unpushed commit message."; fail=1
    fi
  done < "$private"
fi

exit $fail
