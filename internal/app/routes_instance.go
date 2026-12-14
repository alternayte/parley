package app

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/apps"
)

// InstanceSettingsView holds the instance settings and their revision.
type InstanceSettingsView struct {
	Settings apps.InstanceSettings `json:"settings"`
	Revision int                   `json:"revision"`
}

type instanceSettingsOut struct{ Body InstanceSettingsView }

type statusOut struct{ Body *Diagnosis }

type instanceSettingsIn struct {
	Body map[string]json.RawMessage `doc:"Top-level keys to change: bridges, ingest, delivery. Each value replaces the old one."`
}

func (s *Server) instanceRoutes(api huma.API) {
	tags := []string{"Instance"}
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "getInstanceSettings", Method: http.MethodGet,
		Path: "/v1/admin/settings", Tags: tags, Summary: "Read the instance settings"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*instanceSettingsOut, error) {
			var out *instanceSettingsOut
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				st, rev, err := apps.LoadInstanceSettings(ctx)
				out = &instanceSettingsOut{Body: InstanceSettingsView{Settings: st, Revision: rev}}
				return err
			})
			return out, err
		})
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "updateInstanceSettings", Method: http.MethodPatch,
		Path: "/v1/admin/settings", Tags: tags, Summary: "Change instance settings; each change is versioned"},
		func(ctx context.Context, c *Caller, in *instanceSettingsIn) (*instanceSettingsOut, error) {
			var out *instanceSettingsOut
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				st, rev, err := apps.UpdateInstanceSettings(ctx, in.Body, c.Actor())
				out = &instanceSettingsOut{Body: InstanceSettingsView{Settings: st, Revision: rev}}
				return err
			})
			return out, err
		})
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "getInstanceStatus", Method: http.MethodGet,
		Path: "/v1/admin/status", Tags: tags,
		Summary: "Report the version, migrations, dispatcher lag and a check with pass or fail and a reason for every dependency"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*statusOut, error) {
			return &statusOut{Body: Diagnose(ctx, DiagnoseInput{DB: s.DB, Store: s.Store, QueueBoxURL: s.Config.QueueBoxURL,
				HTTP: internalClient(3 * time.Second), Keys: s.Keys, RootCAs: s.Deliverer.Guard.RootCAs, Push: &s.Deliverer.Push})}, nil
		})
}
