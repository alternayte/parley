package lint

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// importOrder is the order of the feature packages of internal/: a package imports only packages above it
// (§4.4, D-152). records sits right after apps, because channels, files and messages write record rows in their own
// transactions; the transcript export (records/export) renders messages, so it sits after timeline. tracing imports no feature, so events
// and delivery can carry trace context.
var importOrder = []string{
	"ids", "tracing", "db", "jobs", "outbound", "events", "audit", "apps", "records", "tokens", "users", "auth", "disclosure",
	"channeltypes", "channels", "modrules", "files", "messages", "search", "enrichment", "hooks", "moderation",
	"notifications", "render", "timeline", "records/export", "realtime", "delivery", "bridges", "ingest", "privacy",
	"usage", "dashboard", "config", "backup", "cli", "mcp",
}

// exempt packages wire or test the features: they may import any of them.
var exempt = []string{"app", "fakes", "lint", "testkit", "migrations"}

// layer returns the entry of importOrder for an internal package path, or "" for an exempt or unknown package.
func layer(path string) string {
	rest, ok := strings.CutPrefix(path, "github.com/alternayte/parley/internal/")
	if !ok {
		return ""
	}
	parts := strings.Split(rest, "/")
	if slices.Contains(exempt, parts[0]) {
		return ""
	}
	if len(parts) > 1 && slices.Contains(importOrder, parts[0]+"/"+parts[1]) {
		return parts[0] + "/" + parts[1]
	}
	if len(parts) > 1 && parts[1] == "migrations" {
		return "" // a migrations folder holds SQL only
	}
	return parts[0]
}

func TestImportOrder(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedImports, Dir: "../.."}, "./internal/...")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		from := layer(p.PkgPath)
		if from == "" {
			continue
		}
		fi := slices.Index(importOrder, from)
		if fi < 0 {
			t.Errorf("package %s is not in the import order of §4.4: add it to importOrder", p.PkgPath)
			continue
		}
		for imp := range p.Imports {
			to := layer(imp)
			if to == "" || to == from {
				continue
			}
			if ti := slices.Index(importOrder, to); ti < 0 || ti > fi {
				t.Errorf("%s imports %s, which is below it in the import order (§4.4)", p.PkgPath, imp)
			}
		}
	}
}
