// Package migrations lists the migration sets of every feature, for `parley migrate` and the test harness.
package migrations

import (
	"io/fs"

	events "github.com/alternayte/parley/internal/events/migrations"
)

// Sets returns every migration set. drel merges them by version.
func Sets() []fs.FS {
	return []fs.FS{
		events.FS,
	}
}
