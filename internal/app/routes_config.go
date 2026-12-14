package app

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/config"
)

type configIn struct {
	Body struct {
		Config config.File `json:"config" doc:"The parsed parley.yaml file"`
	}
}

type configResultOut struct{ Body config.Result }

// ConfigExport is the current configuration of an app.
type ConfigExport struct {
	Config config.File `json:"config"`
}

type configExportOut struct{ Body ConfigExport }

func (s *Server) configRoutes(api huma.API) {
	tags := []string{"Configuration"}
	run := func(ctx context.Context, c *Caller, f *config.File, plan bool) (*configResultOut, error) {
		out := &configResultOut{}
		err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
			r, err := config.Run(ctx, config.Env{Keys: s.Keys, Apps: s.Apps, App: c.App, Actor: c.Actor(),
				CheckSMTPHost: func(ctx context.Context, host string) error {
					_, err := s.Deliverer.Guard.Resolve(ctx, host)
					return err
				}}, f, plan)
			if r != nil {
				out.Body = *r
			}
			return err
		})
		if config.IsPlan(err) {
			err = nil
		}
		return out, err
	}
	handle(s, api, needServer, huma.Operation{OperationID: "planConfig", Method: http.MethodPost, Path: "/v1/config/plan", Tags: tags,
		Summary: "List what applying a parley.yaml file would change, with every check of apply; nothing changes"},
		func(ctx context.Context, c *Caller, in *configIn) (*configResultOut, error) {
			return run(ctx, c, &in.Body.Config, true)
		})
	handle(s, api, needServer, huma.Operation{OperationID: "applyConfig", Method: http.MethodPost, Path: "/v1/config/apply", Tags: tags,
		Summary: "Apply a parley.yaml file in one transaction; a failure changes nothing, and a second apply changes nothing"},
		func(ctx context.Context, c *Caller, in *configIn) (*configResultOut, error) {
			return run(ctx, c, &in.Body.Config, false)
		})
	handle(s, api, needServer, huma.Operation{OperationID: "exportConfig", Method: http.MethodGet, Path: "/v1/config/export", Tags: tags,
		Summary: "Read the configuration of the app as a parley.yaml file; values at their defaults are left out"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*configExportOut, error) {
			out := &configExportOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				f, err := config.Export(ctx, s.Keys, c.App)
				if f != nil {
					out.Body.Config = *f
				}
				return err
			})
			return out, err
		})
}
