package lint_test

import (
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/go/analysis/passes/inspect"

	"github.com/alternayte/parley/internal/lint"
)

// all runs the four analyzers in one pass, so that the testdata holds every expected finding once.
var all = &analysis.Analyzer{
	Name:     "parleylint",
	Doc:      "PRL001 to PRL004",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		for _, a := range lint.Analyzers {
			if _, err := a.Run(pass); err != nil {
				return nil, err
			}
		}
		return nil, nil
	},
}

func TestSCN_DSC_009_Analyzers(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), all, "github.com/alternayte/parley/internal/channels",
		"github.com/alternayte/parley/internal/app", "github.com/alternayte/parley/internal/search",
		"github.com/alternayte/parley/internal/disclosure")
}
