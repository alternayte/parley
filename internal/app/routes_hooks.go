package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/hooks"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/render"
)

// HookView is the before-send hook of a channel type with its state. The secret appears only when it is new.
type HookView struct {
	ChannelType   string     `json:"channel_type"`
	URL           string     `json:"url"`
	TimeoutMS     int        `json:"timeout_ms"`
	FailureMode   string     `json:"failure_mode" enum:"allow,reject" doc:"What happens to a send when the hook fails, times out or is paused"`
	Enabled       bool       `json:"enabled"`
	SecretLast4   string     `json:"secret_last4"`
	Secret        string     `json:"secret,omitempty" doc:"Only when the secret is new. Store it: Parley shows it once."`
	State         string     `json:"state" enum:"active,paused,disabled" doc:"paused: 20 failures in 1 minute stop calls for 5 minutes"`
	PausedUntil   *time.Time `json:"paused_until,omitempty"`
	RecentFailure string     `json:"recent_failure,omitempty" doc:"The last failure, in one plain sentence"`
	LastFailureAt *time.Time `json:"last_failure_at,omitempty"`
}

func hookView(h *hooks.Hook) HookView {
	v := HookView{ChannelType: h.ChannelType, URL: h.URL, TimeoutMS: h.TimeoutMS, FailureMode: h.FailureMode, Enabled: h.Enabled,
		SecretLast4: h.SecretLast4, State: "active", RecentFailure: h.LastError, LastFailureAt: h.LastFailureAt}
	switch {
	case !h.Enabled:
		v.State = "disabled"
	case h.Paused(time.Now()):
		v.State, v.PausedUntil = "paused", h.PausedUntil
	}
	return v
}

// HookBody holds the settings of a before-send hook.
type HookBody struct {
	URL          *string `json:"url,omitempty" doc:"An http or https URL. Required for a new hook."`
	TimeoutMS    *int    `json:"timeout_ms,omitempty" minimum:"100" maximum:"5000" doc:"Default 1500"`
	FailureMode  *string `json:"failure_mode,omitempty" enum:"allow,reject" doc:"Default reject for record and policy types, allow for others"`
	Enabled      *bool   `json:"enabled,omitempty"`
	RotateSecret bool    `json:"rotate_secret,omitempty" doc:"Make a new secret; the answer shows it once"`
}

type hookIn struct {
	TypePath
	Body HookBody
}

type hookOut struct{ Body HookView }

// HookTestResult is the answer of a hook test with a sample message.
type HookTestResult struct {
	OK         bool   `json:"ok"`
	Action     string `json:"action,omitempty" enum:"allow,reject,rewrite," doc:"The answer of the hook"`
	Reason     string `json:"reason,omitempty"`
	Error      string `json:"error,omitempty" doc:"What went wrong, in one plain sentence"`
	NextAction string `json:"next_action,omitempty"`
}

type hookTestOut struct{ Body HookTestResult }

func (s *Server) hookRoutes(api huma.API) {
	tags := []string{"Hooks"}
	handle(s, api, needServer, huma.Operation{OperationID: "getHook", Method: http.MethodGet, Path: "/v1/channel-types/{name}/hook",
		Tags: tags, Summary: "Read the before-send hook of a channel type and its state"},
		func(ctx context.Context, c *Caller, in *TypePath) (*hookOut, error) {
			var out *hookOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				h, err := hooks.Get(ctx, c.App.ID(), in.Name)
				if err == nil {
					out = &hookOut{Body: hookView(h)}
				}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "putHook", Method: http.MethodPut, Path: "/v1/channel-types/{name}/hook",
		Tags: tags, Summary: "Set the before-send hook of a channel type"},
		func(ctx context.Context, c *Caller, in *hookIn) (*hookOut, error) {
			var out *hookOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				ct, err := channeltypes.Get(ctx, c.App.ID(), in.Name)
				if err != nil {
					return err
				}
				b := in.Body
				h, secret, err := hooks.Put(ctx, s.Keys, c.App.ID(), in.Name, ct.Record || ct.PolicyTemplateID != nil,
					hooks.Input{URL: b.URL, TimeoutMS: b.TimeoutMS, FailureMode: b.FailureMode, Enabled: b.Enabled, RotateSecret: b.RotateSecret}, c.Actor())
				if err != nil {
					return err
				}
				v := hookView(h)
				v.Secret = secret
				out = &hookOut{Body: v}
				return nil
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "deleteHook", Method: http.MethodDelete, Path: "/v1/channel-types/{name}/hook",
		Tags: tags, DefaultStatus: http.StatusNoContent, Summary: "Remove the before-send hook of a channel type"},
		func(ctx context.Context, c *Caller, in *TypePath) (*struct{}, error) {
			return &struct{}{}, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return hooks.Delete(ctx, c.App.ID(), in.Name, c.Actor())
			})
		})
	handle(s, api, needServer, huma.Operation{OperationID: "testHook", Method: http.MethodPost, Path: "/v1/channel-types/{name}/hook/test",
		Tags: tags, Summary: "Send a sample message to the hook and report its answer"},
		func(ctx context.Context, c *Caller, in *TypePath) (*hookTestOut, error) {
			var h *hooks.Hook
			if err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				h, err = hooks.Get(ctx, c.App.ID(), in.Name)
				return err
			}); err != nil {
				return nil, err
			}
			body, _ := json.Marshal(HookRequest{
				Message: HookMessage{CID: in.Name + ":hook-test", Type: "regular", Text: "This is a test message from Parley.",
					Custom: json.RawMessage("{}")},
				Channel: sampleChannel(in.Name)})
			a, err := s.Hooks.Probe(ctx, h, body)
			if err != nil {
				return &hookTestOut{Body: HookTestResult{Error: outbound.Describe(err), NextAction: hookNextAction(err)}}, nil
			}
			return &hookTestOut{Body: HookTestResult{OK: true, Action: a.Action, Reason: a.Reason}}, nil
		})
}

func sampleChannel(typ string) render.Channel {
	return render.Channel{CID: typ + ":hook-test", Type: typ, ID: "hook-test", Name: "Hook test", Custom: json.RawMessage("{}")}
}

func hookNextAction(err error) string {
	switch {
	case errors.Is(err, outbound.ErrRefused):
		return "Use a public address, or set PARLEY_ALLOW_PRIVATE_NETWORKS=true for a hook on a private network."
	}
	return "Make the hook answer 200 with {\"action\":\"allow\"} within the timeout, and check that the URL is right."
}
