// Package migrations lists the migration sets of every feature, for `parley migrate` and the test harness.
package migrations

import (
	"io/fs"

	apps "github.com/alternayte/parley/internal/apps/migrations"
	events "github.com/alternayte/parley/internal/events/migrations"
)

// Sets returns every migration set. drel merges them by version.
func Sets() []fs.FS {
	return []fs.FS{
		events.FS,
		apps.FS,
	}
}
