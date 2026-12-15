#!/usr/bin/env bash
# Runs the commands of a docs page word for word (SCN-UX-008): every ```sh block of the page, in order, in one bash
# session in the current folder. A block whose fence has title="Your values" holds values that the reader sets; the
# caller sets them in the environment instead, and the block does not run. The one change to the text: the clone of
# the public repository clones the local checkout at HEAD, so CI tests the commit under test.
#
#   scripts/run-doc.sh site/src/content/docs/quickstart/compose.md
set -euo pipefail
page="$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"
root="$(git -C "$(dirname "$0")" rev-parse --show-toplevel)"
script="$(mktemp)"
trap 'rm -f "$script"' EXIT
python3 - "$page" "$root" > "$script" <<'PY'
import re, sys
page, root = sys.argv[1], sys.argv[2]
text = open(page).read()
print("set -euo pipefail")
print("trap 'echo \"run-doc: this command failed: $BASH_COMMAND\" >&2' ERR")
for meta, body in re.findall(r"^```sh([^\n]*)\n(.*?)^```", text, flags=re.S | re.M):
    if 'title="Your values"' in meta:
        continue
    body = body.replace("git clone https://github.com/alternayte/parley.git", f"git clone --quiet {root} parley")
    print(body)
PY
echo "run-doc: running $(grep -c '' "$script") lines of $1" >&2
bash "$script"
