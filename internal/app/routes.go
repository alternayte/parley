package app

import (
	"context"

	"github.com/danielgtaylor/huma/v2"
)

// handle registers one operation with a caller requirement and maps errors to problems.
func handle[I, O any](s *Server, api huma.API, need requirement, op huma.Operation, fn func(ctx context.Context, c *Caller, in *I) (*O, error)) {
	op.Middlewares = append(op.Middlewares, s.require(api, need))
	if op.Extensions == nil {
		op.Extensions = map[string]any{}
	}
	op.Extensions["x-parley-caller"] = need.String()
	if op.Security == nil {
		switch need {
		case needInstanceAdmin, needAccount:
			op.Security = []map[string][]string{{"session": {}}}
		default:
			op.Security = []map[string][]string{{"bearer": {}, "apiKey": {}}, {"session": {}, "apiKey": {}}}
		}
	}
	huma.Register(api, op, func(ctx context.Context, in *I) (*O, error) {
		out, err := fn(ctx, CallerFrom(ctx), in)
		if err != nil {
			p := toProblem(err)
			if pr, ok := p.(*Problem); ok && pr.Status >= 500 {
				s.Log.ErrorContext(ctx, "request failed", "operation", op.OperationID, "error", err)
			}
			return nil, p
		}
		return out, nil
	})
}

// handlePublic registers an operation that needs no caller.
func handlePublic[I, O any](s *Server, api huma.API, op huma.Operation, fn func(ctx context.Context, in *I) (*O, error)) {
	op.Security = []map[string][]string{}
	if op.Extensions == nil {
		op.Extensions = map[string]any{}
	}
	op.Extensions["x-parley-caller"] = "public"
	huma.Register(api, op, func(ctx context.Context, in *I) (*O, error) {
		out, err := fn(ctx, in)
		if err != nil {
			p := toProblem(err)
			if pr, ok := p.(*Problem); ok && pr.Status >= 500 {
				s.Log.Error("request failed", "operation", op.OperationID, "error", err)
			}
			return nil, p
		}
		return out, nil
	})
}

func (s *Server) routes(api huma.API) {
	s.adminRoutes(api)
	s.userRoutes(api)
	s.channelTypeRoutes(api)
	s.channelRoutes(api)
	s.policyRoutes(api)
	s.stageRoutes(api)
	s.recordRoutes(api)
	s.privacyRoutes(api)
	s.exportRoutes(api)
	s.messageRoutes(api)
	s.muteRoutes(api)
	s.moderationRoutes(api)
	s.auditRoutes(api)
	s.usageRoutes(api)
	s.telemetryRoutes(api)
	for _, e := range extensions {
		e.Routes(s, api)
	}
	s.syncRoutes(api)
	s.uploadRoutes(api)
	s.uploadReportRoute(api)
	s.mediaRoutes(api)
	s.searchRoutes(api)
	s.webhookRoutes(api)
	s.notificationRoutes(api)
	s.pushDeviceRoutes(api)
	s.pushRoutes(api)
	s.emailRoutes(api)
	s.hookRoutes(api)
	s.instanceRoutes(api)
	s.tokenRoutes(api)
	s.deviceRoutes(api)
	s.configRoutes(api)
}
