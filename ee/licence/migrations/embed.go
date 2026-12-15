//go:build ee

// Package migrations holds the SQL of the Enterprise licence.
package migrations

import "embed"

// FS holds the migration files.
//
//go:embed *.sql
var FS embed.FS
