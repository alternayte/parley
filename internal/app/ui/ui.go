// Package ui embeds the dashboard build. `just web` writes it to dist.
package ui

import "embed"

// Dist holds the built dashboard.
//
//go:embed all:dist
var Dist embed.FS
