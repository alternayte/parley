# Parley tasks. Run `just --list` to see them.

set shell := ["bash", "-euo", "pipefail", "-c"]

reports := if path_exists(".build") == "true" { ".build/reports" } else { "tmp/reports" }

default:
    @just --list

# Installs the pinned tools.
setup:
    go mod download
    go install golang.org/x/tools/cmd/goimports@v0.40.0

# Regenerates drel code, the OpenAPI document with its JSON Schemas, and the TypeScript clients.
gen:
    go run github.com/alternayte/drel/cmd/drel generate
    gofmt -w internal
    go run ./cmd/parley openapi --out api
    bun install --frozen-lockfile
    bun run gen

# Fails when generated files differ from the code.
gen-check: gen
    git diff --exit-code -- internal api sdk/client/src/gen web/dashboard/src/api

# Builds the TypeScript client and the dashboard into the Go embed folder.
web:
    bun install --frozen-lockfile
    bun run --cwd sdk/client build
    bun run --cwd web/dashboard build

# Type checks the TypeScript packages.
typecheck:
    bun run --cwd sdk/client typecheck
    bun run --cwd web/dashboard typecheck

# Builds the server binary with the dashboard.
build: web
    go build -o bin/parley ./cmd/parley

# Builds the container image.
image tag="ghcr.io/alternayte/parley:latest":
    docker build -t {{tag}} .

# Starts the Compose stack with a fresh image.
up: image
    docker compose -f deploy/compose.yaml up -d --no-build

# Checks formatting.
fmt-check:
    test -z "$(gofmt -l cmd internal)"

# Static checks and forbidden words.
lint: forbid typecheck
    go vet ./...

# Fails on placeholder markers and private words.
forbid:
    scripts/forbid.sh

# Layers U and I.
test:
    mkdir -p {{reports}}
    go test -race -count=1 ./... 2>&1 | tee {{reports}}/test.txt

# The CI gate.
ci: gen-check fmt-check lint test
