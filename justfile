# Parley tasks. Run `just --list` to see them.

set shell := ["bash", "-euo", "pipefail", "-c"]

reports := if path_exists(".build") == "true" { ".build/reports" } else { "tmp/reports" }

default:
    @just --list

# Installs the pinned tools.
setup:
    go mod download
    go install golang.org/x/tools/cmd/goimports@v0.40.0

# Regenerates drel code.
gen:
    go run github.com/alternayte/drel/cmd/drel generate
    gofmt -w internal

# Fails when generated files differ from the code.
gen-check: gen
    git diff --exit-code -- internal

# Checks formatting.
fmt-check:
    test -z "$(gofmt -l cmd internal)"

# Static checks and forbidden words.
lint: forbid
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
