package app

import (
	"context"

	"github.com/danielgtaylor/huma/v2"
)

// Extension adds routes and background work to every node. The Enterprise build (build tag ee) registers one from
// ee/; the default build registers none, and core code never imports ee/ (D-18).
type Extension struct {
	Name string
	// Routes registers the extension's API routes; it runs once per node, after the core routes.
	Routes func(s *Server, api huma.API)
	// Run is the extension's background work on worker nodes; it returns when ctx ends.
	Run func(ctx context.Context, s *Server) error
}

var extensions []Extension

// Extend registers an extension. Call it from an init function only.
func Extend(e Extension) { extensions = append(extensions, e) }

// Edition is "enterprise" when an extension is registered, else "community".
func Edition() string {
	if len(extensions) > 0 {
		return "enterprise"
	}
	return "community"
}

// HandleInstanceAdmin registers an extension route that only an instance admin may call, with the core
// authentication, problem bodies and x-parley-caller extension.
func HandleInstanceAdmin[I, O any](s *Server, api huma.API, op huma.Operation, fn func(ctx context.Context, c *Caller, in *I) (*O, error)) {
	handle(s, api, needInstanceAdmin, op, fn)
}
