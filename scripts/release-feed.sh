#!/usr/bin/env bash
# Writes the release feed that `parley upgrade check` reads (releases.json) to standard output: every version tag up
# to and including <tag>, oldest first. Each release lists the migration files that it adds to the previous release
# and its breaking changes, which come from the list items under "## <tag>" / "### Breaking" in docs/upgrading.md.
# When <tag> does not exist yet (a dry run), HEAD stands for it.
#
#   scripts/release-feed.sh v1.0.0 > releases.json
set -euo pipefail
tag="${1:?usage: scripts/release-feed.sh <tag>}"
cd "$(git rev-parse --show-toplevel)"
python3 - "$tag" <<'PY'
import json, re, subprocess, sys

tag = sys.argv[1]
semver = re.compile(r"^v(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.]+))?$")

def key(t):
    m = semver.match(t)
    pre = m.group(4)
    # A release sorts after its pre-releases; pre-release parts compare as numbers where they are numbers.
    parts = [(0, int(p), "") if p.isdigit() else (1, 0, p) for p in pre.split(".")] if pre else []
    return (int(m.group(1)), int(m.group(2)), int(m.group(3)), 0 if pre else 1, parts)

def git(*args):
    return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout

if not semver.match(tag):
    sys.exit(f"release-feed: {tag} is not a version tag")
tags = [t for t in git("tag", "--list", "v*").split() if semver.match(t)]
refs = {t: t for t in tags}
if tag not in refs:
    refs[tag] = "HEAD"
versions = sorted((t for t in refs if key(t) <= key(tag)), key=key)

def migrations(ref):
    files = git("ls-tree", "-r", "--name-only", ref).split("\n")
    return {f.rsplit("/", 1)[1] for f in files if re.search(r"/migrations/[^/]+\.up\.sql$", f)}

notes = {}
try:
    text = git("show", f"{refs[tag]}:docs/upgrading.md")
except subprocess.CalledProcessError:
    text = ""
for section in re.split(r"^## ", text, flags=re.M)[1:]:
    head, _, body = section.partition("\n")
    breaking = re.search(r"^### Breaking\n(.*?)(?=^#|\Z)", body, flags=re.M | re.S)
    items = re.findall(r"^- (.+(?:\n  .+)*)", breaking.group(1), flags=re.M) if breaking else []
    notes[head.strip()] = [" ".join(i.split()) for i in items]

releases, before = [], set()
for v in versions:
    now = migrations(refs[v])
    date = git("log", "-1", "--format=%cs", refs[v]).strip()
    releases.append({"version": v, "date": date, "migrations": sorted(now - before), "breaking": notes.get(v, []),
                     "notes": f"https://github.com/alternayte/parley/releases/tag/{v}"})
    before = now
json.dump({"releases": releases}, sys.stdout, indent=2)
print()
PY
