#!/usr/bin/env bash
# Release of one tag (SCN-OPS-008, SCN-LOAD-001). It builds from a clean worktree of the tag:
# - the images parley (community) and parley-ee (build tag ee) for linux/amd64 and linux/arm64, with SBOM and
#   provenance attestations, signed with cosign;
# - the npm packages of sdk/ and the NuGet package Parley.Server.Sdk, with the tag version.
# It checks the amd64 image size (300 MB or less) and the binary size (60 MB or less).
#
#   scripts/release.sh v1.0.0-rc.1            dry run: a local registry and a throwaway cosign key; nothing leaves
#                                             this machine
#   scripts/release.sh v1.0.0-rc.1 --push     real release (GitHub Actions): pushes to $PARLEY_REGISTRY
#                                             (default ghcr.io/alternayte) and signs keyless; publishes the npm
#                                             packages when NPM_TOKEN is set and the NuGet package when
#                                             NUGET_API_KEY is set
#
# One JSON line per check goes to $PARLEY_REPORTS/release.jsonl.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
root="$PWD"

tag="${1:?usage: scripts/release.sh <tag> [--push]}"
mode="${2:---dry-run}"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || { echo "release: $tag is not a version tag such as v1.0.0 or v1.0.0-rc.1" >&2; exit 2; }
[[ "$mode" == --dry-run || "$mode" == --push ]] || { echo "release: the second argument is --push or nothing" >&2; exit 2; }
version="${tag#v}"
reports="$root/${PARLEY_REPORTS:-tmp/reports}"
mkdir -p "$reports"
report="$reports/release.jsonl"
: > "$report"
cosign_image="ghcr.io/sigstore/cosign/cosign:v2.4.1"
dotnet_image="mcr.microsoft.com/dotnet/sdk:10.0@sha256:90e7fd8e883c907d946b623372587fbca8c4f89e10823881f38409610c907fde"

work="$(mktemp -d "$root/tmp/release.XXXXXX")"
src="$work/src"
out="$work/out"
mkdir -p "$out"
registry_ctr=""
builder="parley-release"
cleanup() {
  git -C "$root" worktree remove --force "$src" >/dev/null 2>&1 || true
  [[ -n "$registry_ctr" ]] && docker rm -f "$registry_ctr" >/dev/null 2>&1 || true
  [[ "$mode" == --dry-run ]] && docker buildx rm "$builder" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

# The release builds exactly the committed tree: a worktree at the tag, or at HEAD in a dry run of a tag that does
# not exist yet.
ref="$tag"
git rev-parse -q --verify "refs/tags/$tag" >/dev/null || { [[ "$mode" == --dry-run ]] && ref=HEAD; }
git worktree add --detach "$src" "$ref" >/dev/null

if [[ "$mode" == --dry-run ]]; then
  # A dry run needs no credentials: an empty Docker configuration keeps a desktop credential helper out of it.
  if [[ -z "${DOCKER_HOST:-}" && -S "$HOME/.docker/run/docker.sock" ]]; then export DOCKER_HOST="unix://$HOME/.docker/run/docker.sock"; fi
  export DOCKER_CONFIG="$work/docker"
  mkdir -p "$DOCKER_CONFIG"
  echo '{}' > "$DOCKER_CONFIG/config.json"
  # Without a credsStore the CLI on macOS uses docker-credential-osxkeychain; this stub answers "not found", so every
  # pull is anonymous and no keychain prompt can block the run.
  mkdir -p "$work/bin"
  printf '#!/bin/sh\ncase "$1" in get) echo "credentials not found in native keychain"; exit 1;; list) echo "{}";; esac\n' > "$work/bin/docker-credential-osxkeychain"
  chmod +x "$work/bin/docker-credential-osxkeychain"
  export PATH="$work/bin:$PATH"
  port=5555
  registry_ctr="parley-release-registry"
  docker rm -f "$registry_ctr" >/dev/null 2>&1 || true
  docker run -d --name "$registry_ctr" -p "127.0.0.1:$port:5000" registry:2 >/dev/null
  registry="localhost:$port/alternayte"
  cat > "$work/buildkitd.toml" <<EOF
[registry."localhost:$port"]
  http = true
  insecure = true
EOF
  docker buildx rm "$builder" >/dev/null 2>&1 || true
  docker buildx create --name "$builder" --driver docker-container --driver-opt network=host \
    --buildkitd-config "$work/buildkitd.toml" >/dev/null
else
  registry="${PARLEY_REGISTRY:-ghcr.io/alternayte}"
  docker buildx inspect "$builder" >/dev/null 2>&1 || docker buildx create --name "$builder" --driver docker-container >/dev/null
fi

check() { # scn pass [extra json]
  echo "{\"scn\":\"$1\",\"pass\":$2${3:+,$3}}" | tee -a "$report"
}

# Images.
# A real release uses the cosign binary of the runner (the workflow installs it): it reads the registry login as
# docker does, credential helpers included, which a container cannot. The dry run uses the cosign image.
cosign() {
  if [[ "$mode" != --dry-run ]] && command -v cosign >/dev/null; then
    COSIGN_YES=true command cosign "$@"
    return
  fi
  docker run --rm --network host -e COSIGN_PASSWORD -e COSIGN_YES=true \
    -e SIGSTORE_ID_TOKEN -e ACTIONS_ID_TOKEN_REQUEST_URL -e ACTIONS_ID_TOKEN_REQUEST_TOKEN \
    -v "$work:/work" -v "${DOCKER_CONFIG:-$HOME/.docker}:/root/.docker:ro" \
    "$cosign_image" "$@"
}
if [[ "$mode" == --dry-run ]]; then
  export COSIGN_PASSWORD=""
  (cd "$work" && cosign generate-key-pair --output-key-prefix /work/cosign >/dev/null 2>&1)
fi
images_ok=true
for edition in community ee; do
  name="parley"; tags=""
  [[ "$edition" == ee ]] && { name="parley-ee"; tags="ee"; }
  ref_img="$registry/$name"
  docker buildx build --builder "$builder" --platform linux/amd64,linux/arm64 \
    --build-arg VERSION="$tag" --build-arg GO_TAGS="$tags" \
    --sbom=true --provenance=mode=max \
    -t "$ref_img:$version" --metadata-file "$out/$name.json" --push "$src"
  digest="$(python3 -c "import json,sys;print(json.load(open(sys.argv[1]))['containerimage.digest'])" "$out/$name.json")"
  if [[ "$mode" == --dry-run ]]; then
    cosign sign --key /work/cosign.key --tlog-upload=false --allow-insecure-registry --allow-http-registry "$ref_img@$digest" >/dev/null
    cosign verify --key /work/cosign.pub --insecure-ignore-tlog=true --allow-insecure-registry --allow-http-registry "$ref_img@$digest" >/dev/null || images_ok=false
  else
    cosign sign "$ref_img@$digest" >/dev/null
  fi
  # Both platforms and an SBOM for each.
  platforms="$(docker buildx imagetools inspect "$ref_img:$version" --format '{{json .Manifest}}' |
    python3 -c "import json,sys;m=json.load(sys.stdin);print(' '.join(sorted(p['platform']['architecture'] for p in m.get('manifests',[]) if p.get('platform',{}).get('os')=='linux')))")"
  sbom="$(docker buildx imagetools inspect "$ref_img:$version" --format '{{json .SBOM}}' |
    python3 -c "import json,sys;s=json.load(sys.stdin);print(sum(1 for v in s.values() if v.get('SPDX')) if isinstance(s,dict) and 'SPDX' not in s else (1 if s.get('SPDX') else 0))")"
  [[ "$platforms" == "amd64 arm64" && "$sbom" == 2 ]] || { echo "release: $name has platforms '$platforms' and $sbom SBOMs" >&2; images_ok=false; }
done

# Size of the amd64 community image and of its binary (NFR-001).
docker pull -q --platform linux/amd64 "$registry/parley:$version" >/dev/null
image_bytes="$(docker image inspect -f '{{.Size}}' "$registry/parley:$version")"
ctr="$(docker create --platform linux/amd64 "$registry/parley:$version")"
docker cp "$ctr:/usr/local/bin/parley" "$out/parley-amd64" >/dev/null
docker rm "$ctr" >/dev/null
binary_bytes="$(wc -c < "$out/parley-amd64" | tr -d ' ')"

# The release feed of parley upgrade check: the image of this release reads it, and the release before it is told to
# upgrade to this one.
"$root/scripts/release-feed.sh" "$tag" > "$out/releases.json"
previous="$(jq -r '.releases | if length > 1 then .[-2].version else "v0.0.0" end' "$out/releases.json")"
feed_ok=false
if next="$(docker run --rm -i --platform linux/amd64 --entrypoint parley "$registry/parley:$version" upgrade check --feed - \
  --current "$previous" --json < "$out/releases.json" | jq -r .next.version)" && [[ "$next" == "$tag" ]]; then
  feed_ok=true
fi
cp "$out/releases.json" "$reports/releases.json"
check SCN-OPS-008-feed "$feed_ok" "\"previous\":\"$previous\",\"next\":\"${next:-}\""
[[ "$mode" == --dry-run ]] && docker image rm "$registry/parley:$version" >/dev/null
size_ok=false
(( image_bytes <= 300 * 1000 * 1000 && binary_bytes <= 60 * 1000 * 1000 )) && size_ok=true
check SCN-LOAD-001 "$size_ok" "\"image_bytes\":$image_bytes,\"binary_bytes\":$binary_bytes"

# npm packages: bun pm pack writes the workspace versions in place of workspace:*.
(
  cd "$src"
  for p in client widget react server; do (cd "sdk/$p" && npm pkg set version="$version" >/dev/null); done
  bun install --frozen-lockfile >/dev/null 2>&1 || bun install >/dev/null
  for p in client widget react server; do bun run --cwd "sdk/$p" build >/dev/null; done
  for p in client widget react server; do (cd "sdk/$p" && bun pm pack --destination "$out" >/dev/null); done
)
npm_ok=true
for p in client widget react server; do
  f="$out/parley-$p-$version.tgz"
  [[ -f "$f" ]] || { echo "release: $f is missing" >&2; npm_ok=false; continue; }
  if tar -xOzf "$f" package/package.json | grep -q 'workspace:'; then echo "release: $f keeps a workspace: version" >&2; npm_ok=false; fi
done

# NuGet package.
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e DOTNET_NOLOGO=1 \
  -v "$src:/repo" -v "$out:/out" -w /repo/sdk/dotnet/src "$dotnet_image" \
  dotnet pack -c Release -p:Version="$version" -o /out >/dev/null
nuget_ok=false
[[ -f "$out/Parley.Server.Sdk.$version.nupkg" ]] && nuget_ok=true

pass=false
[[ "$images_ok" == true && "$npm_ok" == true && "$nuget_ok" == true && "$feed_ok" == true ]] && pass=true
check SCN-OPS-008 "$pass" "\"mode\":\"${mode#--}\",\"tag\":\"$tag\",\"images\":$images_ok,\"npm\":$npm_ok,\"nuget\":$nuget_ok"

if [[ "$mode" == --push && "$pass" == true ]]; then
  # The GitHub release carries the feed, so releases/latest/download/releases.json serves the newest one.
  if gh release view "$tag" >/dev/null 2>&1; then
    gh release upload "$tag" "$out/releases.json" --clobber
  else
    gh release create "$tag" "$out/releases.json" --title "$tag" --generate-notes $([[ "$version" == *-* ]] && echo --prerelease)
  fi
  if [[ -n "${NPM_TOKEN:-}" ]]; then
    printf '//registry.npmjs.org/:_authToken=%s\n' "$NPM_TOKEN" > "$work/.npmrc"
    for p in client widget react server; do
      NPM_CONFIG_USERCONFIG="$work/.npmrc" npm publish --access public --provenance "$out/parley-$p-$version.tgz"
    done
  else
    echo "release: NPM_TOKEN is not set: the npm packages are not published" >&2
  fi
  if [[ -n "${NUGET_API_KEY:-}" ]]; then
    docker run --rm -e NUGET_API_KEY -v "$out:/out" "$dotnet_image" sh -c \
      'dotnet nuget push /out/Parley.Server.Sdk.*.nupkg --api-key "$NUGET_API_KEY" --source https://api.nuget.org/v3/index.json'
  else
    echo "release: NUGET_API_KEY is not set: the NuGet package is not published" >&2
  fi
fi
[[ "$pass" == true && "$size_ok" == true ]]
