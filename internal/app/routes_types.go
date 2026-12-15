package app

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/modrules"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
)

// ChannelTypeView is a channel type.
type ChannelTypeView struct {
	Name             string              `json:"name"`
	Config           channeltypes.Config `json:"config"`
	Record           bool                `json:"record"`
	PolicyTemplateID string              `json:"policy_template_id,omitempty"`
	Revision         int                 `json:"revision"`
	CreatedAt        time.Time           `json:"created_at"`
	UpdatedAt        time.Time           `json:"updated_at"`
}

func typeView(t *channeltypes.ChannelType) ChannelTypeView {
	v := ChannelTypeView{Name: t.ID().Name, Config: t.Config, Record: t.Record, Revision: t.Revision, CreatedAt: t.CreatedAt(), UpdatedAt: t.UpdatedAt()}
	if t.PolicyTemplateID != nil {
		v.PolicyTemplateID = t.PolicyTemplateID.String()
	}
	return v
}

type typesOut struct {
	Body struct {
		ChannelTypes []ChannelTypeView `json:"channel_types"`
	}
}

type typeOut struct{ Body ChannelTypeView }

type TypePath struct {
	Name string `path:"name" pattern:"^[a-z0-9_-]{1,64}$"`
}

type createTypeIn struct {
	Body struct {
		Name             string               `json:"name" pattern:"^[a-z0-9_-]{1,64}$"`
		Config           *channeltypes.Config `json:"config,omitempty" doc:"Defaults apply when it is left out"`
		Record           bool                 `json:"record,omitempty"`
		PolicyTemplateID string               `json:"policy_template_id,omitempty" format:"uuid" doc:"A policy template: channels of this type become policy channels"`
	}
}

type updateTypeIn struct {
	TypePath
	Body struct {
		Config channeltypes.Config `json:"config"`
	}
}

type defaultsOut struct{ Body channeltypes.Config }

func (s *Server) channelTypeRoutes(api huma.API) {
	tags := []string{"Channel types"}
	handle(s, api, needAppCaller, huma.Operation{OperationID: "listChannelTypes", Method: http.MethodGet, Path: "/v1/channel-types", Tags: tags,
		Summary: "List channel types"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*typesOut, error) {
			out := &typesOut{}
			out.Body.ChannelTypes = []ChannelTypeView{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := channeltypes.List(ctx, c.App.ID())
				for _, t := range list {
					out.Body.ChannelTypes = append(out.Body.ChannelTypes, typeView(t))
				}
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getChannelTypeDefaults", Method: http.MethodGet, Path: "/v1/channel-types-defaults",
		Tags: tags, Summary: "Get the default configuration of a new channel type"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*defaultsOut, error) {
			return &defaultsOut{Body: channeltypes.DefaultConfig()}, nil
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getChannelType", Method: http.MethodGet, Path: "/v1/channel-types/{name}", Tags: tags,
		Summary: "Get a channel type"},
		func(ctx context.Context, c *Caller, in *TypePath) (*typeOut, error) {
			var t *channeltypes.ChannelType
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				t, err = channeltypes.Get(ctx, c.App.ID(), in.Name)
				return err
			})
			if err != nil {
				return nil, err
			}
			return &typeOut{Body: typeView(t)}, nil
		})
	handle(s, api, needServer, huma.Operation{OperationID: "createChannelType", Method: http.MethodPost, Path: "/v1/channel-types", Tags: tags,
		Summary: "Create a channel type", DefaultStatus: http.StatusCreated},
		func(ctx context.Context, c *Caller, in *createTypeIn) (*typeOut, error) {
			var tpl *uuid.UUID
			if in.Body.PolicyTemplateID != "" {
				id, err := uuid.Parse(in.Body.PolicyTemplateID)
				if err != nil {
					return nil, NewProblem("validation_failed", "policy_template_id is not a UUID", "policy_template_id")
				}
				tpl = &id
			}
			cfg := channeltypes.DefaultConfig()
			if tpl != nil {
				cfg = channeltypes.DefaultPolicyConfig()
			}
			if in.Body.Config != nil {
				cfg = *in.Body.Config
			}
			var t *channeltypes.ChannelType
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if tpl != nil {
					if _, err := disclosure.GetTemplate(ctx, c.App.ID(), *tpl); err != nil {
						return err
					}
				}
				if err := modrules.CheckRefs(ctx, cfg.Blocklists); err != nil {
					return err
				}
				var err error
				t, err = channeltypes.Create(ctx, c.App.ID(), channeltypes.Input{Name: in.Body.Name, Config: cfg, Record: in.Body.Record, PolicyTemplateID: tpl})
				if err != nil {
					return err
				}
				return audit.App(ctx, c.App.ID(), c.Actor(), "channel_type.created", t.ID().Name, map[string]any{"policy_template_id": in.Body.PolicyTemplateID, "record": t.Record})
			})
			if err != nil {
				return nil, err
			}
			return &typeOut{Body: typeView(t)}, nil
		})
	handle(s, api, needServer, huma.Operation{OperationID: "updateChannelType", Method: http.MethodPut, Path: "/v1/channel-types/{name}", Tags: tags,
		Summary: "Replace the configuration of a channel type"},
		func(ctx context.Context, c *Caller, in *updateTypeIn) (*typeOut, error) {
			var t *channeltypes.ChannelType
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if err := modrules.CheckRefs(ctx, in.Body.Config.Blocklists); err != nil {
					return err
				}
				var err error
				if t, err = channeltypes.Update(ctx, c.App.ID(), in.Name, in.Body.Config); err != nil {
					return err
				}
				return audit.App(ctx, c.App.ID(), c.Actor(), "channel_type.updated", in.Name, map[string]any{"revision": t.Revision})
			})
			if err != nil {
				return nil, err
			}
			return &typeOut{Body: typeView(t)}, nil
		})
	handle(s, api, needServer, huma.Operation{OperationID: "deleteChannelType", Method: http.MethodDelete, Path: "/v1/channel-types/{name}", Tags: tags,
		Summary: "Delete a channel type that has no channels", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, c *Caller, in *TypePath) (*emptyOut, error) {
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				used, err := channels.HasChannelsOfType(ctx, c.App.ID(), in.Name)
				if err != nil {
					return err
				}
				if err := channeltypes.Delete(ctx, c.App.ID(), in.Name, used); err != nil {
					return err
				}
				return audit.App(ctx, c.App.ID(), c.Actor(), "channel_type.deleted", in.Name, nil)
			})
			return &emptyOut{}, err
		})
}
