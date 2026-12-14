package app_test

import (
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/alternayte/parley/internal/app"
)

// TestProblemTypesAreDocumented keeps docs/problems.md and the problem codes in step (REQ-AGT-007).
func TestProblemTypesAreDocumented(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("../../docs/problems.md")
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]string, 0, len(app.Codes))
	for c := range app.Codes {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	for _, c := range codes {
		uri := app.NewProblem(c, "", "").Type
		if !strings.Contains(string(doc), "`"+uri+"`") {
			t.Errorf("docs/problems.md does not list %s (%s)", c, uri)
		}
	}
}
