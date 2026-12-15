# Parley tasks. Run `just --list` to see them.

set shell := ["bash", "-euo", "pipefail", "-c"]

reports := if path_exists(".build") == "true" { ".build/reports" } else { "tmp/reports" }

default:
    @just --list

# Installs the pinned tools.
setup:
    go mod download
    go install golang.org/x/tools/cmd/goimports@v0.40.0

# Regenerates drel code, the OpenAPI document with its JSON Schemas, the TypeScript clients and the Go and .NET
# server SDK clients (.NET through a container).
gen:
    go run github.com/alternayte/drel/cmd/drel generate
    gofmt -w internal
    go run -tags ee ./cmd/parley openapi --out api
    bun install --frozen-lockfile
    bun run gen
    cd sdk/go && go generate ./...
    scripts/gen-dotnet.sh

# Fails when generated files differ from the code.
gen-check: gen
    git diff --exit-code -- internal api sdk/client/src/gen sdk/server/src/gen sdk/go/gen.go sdk/dotnet/src/Generated.cs web/dashboard/src/api

# Builds the TypeScript client and the dashboard into the Go embed folder.
web:
    bun install --frozen-lockfile
    bun run --cwd sdk/client build
    bun run --cwd sdk/widget build
    bun run --cwd sdk/react build
    bun run --cwd web/dashboard build

# Type checks the TypeScript packages.
typecheck:
    bun run --cwd sdk/client build
    bun run --cwd sdk/client typecheck
    bun run --cwd sdk/server typecheck
    bun run --cwd sdk/widget typecheck
    bun run --cwd sdk/react build
    bun run --cwd sdk/react typecheck
    bun run --cwd examples/vue typecheck
    bun run --cwd examples/react typecheck
    bun run --cwd web/dashboard typecheck
    bun run --cwd tests/e2e typecheck

# Builds the server binary with the dashboard.
build: web
    go build -o bin/parley ./cmd/parley

# Builds the container image.
image tag="ghcr.io/alternayte/parley:latest":
    docker build --build-arg VERSION="$(git describe --tags --always --dirty)" -t {{tag}} .

# The test fakes image (parley fake serve) for deploy/compose.fakes.yaml.
image-fakes tag="ghcr.io/alternayte/parley:fakes":
    docker build --target fakes --build-arg VERSION="$(git describe --tags --always --dirty)" -t {{tag}} .

# Starts the Compose stack with a fresh image.
up: image
    docker compose -f deploy/compose.yaml up -d --no-build

# Checks formatting.
fmt-check:
    test -z "$(gofmt -l cmd internal sdk/go tools)"
    bunx prettier --check "sdk/*/src/**/*.{ts,tsx}" "sdk/*/test/**/*.{ts,tsx}" "sdk/widget/locales/*.json" "web/dashboard/src/**/*.{ts,tsx,css}" "examples/*/{src,public}/**/*.{ts,tsx,js,html,css}" "examples/*/*.ts" "tests/e2e/**/*.ts" "site/src/**/*.{md,ts}" "site/*.mjs" "site/scripts/*.ts" "examples/*/wwwroot/**/*.{js,html,css}" "examples/nextjs/*.ts" "skills/**/*.md"

# Static checks and forbidden words.
lint: forbid typecheck
    go vet ./...
    go build -o bin/parley-lint ./cmd/parley-lint
    go vet -vettool="$PWD/bin/parley-lint" ./...
    golangci-lint run ./...
    go vet -tags ee ./ee/... ./cmd/...
    go vet -tags ee -vettool="$PWD/bin/parley-lint" ./ee/...
    golangci-lint run --build-tags ee ./ee/... ./cmd/...
    cd sdk/go && go vet ./...
    go run ./tools/licensecheck
    cmp -s deploy/queuebox.yml deploy/k8s/base/queuebox.yml || { echo "deploy/k8s/base/queuebox.yml must equal deploy/queuebox.yml: copy it" >&2; exit 1; }

# Fails on placeholder markers and private words.
forbid:
    scripts/forbid.sh

# Layers U and I.
test:
    mkdir -p {{reports}}
    rm -rf {{reports}}/test-logs
    PARLEY_TEST_LOG_DIR={{justfile_directory()}}/{{reports}}/test-logs go test -race -count=1 -parallel 4 -timeout 40m ./... 2>&1 | tee {{reports}}/test.txt
    PARLEY_TEST_LOG_DIR={{justfile_directory()}}/{{reports}}/test-logs go test -race -count=1 -tags ee ./ee/... 2>&1 | tee -a {{reports}}/test.txt
    bun run --cwd sdk/client build
    bun run --cwd sdk/react test 2>&1 | tee -a {{reports}}/test.txt

# Long checks that `just test` shortens (NFR-011: QueueBox down for 5 minutes); run nightly and before a tag.
nightly:
    PARLEY_NIGHTLY=1 go test -race -count=1 -timeout 20m -run 'TestSCN_INT_001_Webhooks' ./internal/app/

# Layer E: the Compose stack, the TypeScript client flows and Playwright.
e2e: image image-fakes
    bun run --cwd sdk/client build
    bun run --cwd sdk/widget build
    bun run --cwd sdk/react build
    PARLEY_REPORTS={{reports}} scripts/e2e.sh

# Layer S alone: the Compose quickstart on its own fresh stack. just e2e runs the same check on the e2e stack.
smoke: image
    PARLEY_REPORTS={{reports}} scripts/smoke.sh

# The gzip sizes of the widget and the dashboard bundles (SCN-LOAD-006).
bundle-size:
    PARLEY_REPORTS={{reports}} scripts/bundle-size.sh

# Optional owner check against real services: a push to a real phone (APNs, FCM) and an email through a real SMTP
# server. Set the PARLEY_LIVE_* variables of at least one part; TestLive in internal/app names them.
live:
    go test -tags live -count=1 -run '^TestLive$' -v ./internal/app/

# Layer S: the kustomize base on a kind cluster (SCN-OPS-002); run it before a tag and after a change to deploy/k8s.
release-smoke: image
    PARLEY_REPORTS={{reports}} scripts/k8s-smoke.sh

# Layer S (SCN-UX-008, SCN-AGT-008): builds the docs site (a broken internal link fails the build) with the Markdown
# twins and llms.txt, builds every example, runs the Compose quickstart page word for word on a fresh stack, and runs
# the commands of every skill in skills/ on another fresh stack. The Kubernetes page runs in release-smoke.
docs: image
    bun run --cwd site build
    PARLEY_REPORTS={{reports}} scripts/examples-build.sh
    PARLEY_REPORTS={{reports}} scripts/docs-quickstart.sh
    PARLEY_REPORTS={{reports}} scripts/skills-check.sh

# Layer L (SCN-LOAD-002..005, 007, 008): creates the reference hosts on Hetzner Cloud, runs the load scenarios of
# tests/load and deletes every host at the end. Needs PARLEY_HCLOUD_TOKEN. Not part of ci: it costs money and time.
load *scenarios:
    PARLEY_REPORTS={{reports}} scripts/load.sh {{scenarios}}

# The CI gate. just e2e includes the quickstart check (SCN-OPS-001).
ci: gen-check fmt-check lint test e2e bundle-size docs

# Layer S: a release dry run (SCN-OPS-008, SCN-LOAD-001): both images for amd64 and arm64 with SBOMs, cosign
# signatures, and the npm and NuGet packages, in a local registry. Nothing leaves the machine.
release-dry-run tag="v1.0.0-rc.1":
    PARLEY_REPORTS={{reports}} scripts/release.sh {{tag}}

# The gate before a release tag.
release-check: ci release-smoke release-dry-run
