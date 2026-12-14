// Command parley-lint runs the analyzers PRL001 to PRL004 under go vet: go vet -vettool=bin/parley-lint ./...
package main

import (
	"golang.org/x/tools/go/analysis/unitchecker"

	"github.com/alternayte/parley/internal/lint"
)

func main() { unitchecker.Main(lint.Analyzers...) }
