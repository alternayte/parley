// Package migrations holds the hand-written SQL of the dashboard feature.
package migrations

import "embed"

// FS holds the migration files.
//
//go:embed *.sql
var FS embed.FS
