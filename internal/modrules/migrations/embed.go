// Package migrations holds the hand-written SQL of the moderation rules: blocklists and bans.
package migrations

import "embed"

// FS holds the migration files.
//
//go:embed *.sql
var FS embed.FS
