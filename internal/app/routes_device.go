package app

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/tokens"
)

// DeviceCode is the start of a parley login (RFC 8628 §3.2).
type DeviceCode struct {
	DeviceCode              string `json:"device_code" doc:"The CLI polls with this code"`
	UserCode                string `json:"user_code" doc:"The person types or checks this code in the dashboard"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in" doc:"Seconds"`
	Interval                int    `json:"interval" doc:"Seconds between polls"`
}

type deviceCodeIn struct {
	Body struct {
		ClientName string `json:"client_name,omitempty" maxLength:"64" doc:"Shown to the person who approves, for example the host name"`
	}
}

type deviceCodeOut struct{ Body DeviceCode }

type deviceTokenIn struct {
	Body struct {
		DeviceCode string `json:"device_code" minLength:"1"`
	}
}

// DeviceToken is the access token that an approved login gets, once.
type DeviceToken struct {
	AccessToken string          `json:"access_token"`
	TokenType   string          `json:"token_type" enum:"Bearer"`
	Token       AccessTokenView `json:"token"`
}

type deviceTokenOut struct{ Body DeviceToken }

// DeviceRequestPath names a pending login by its user code.
type DeviceRequestPath struct {
	UserCode string `path:"user_code" minLength:"8" maxLength:"9"`
}

// DeviceRequestView is a pending login as the approving person sees it.
type DeviceRequestView struct {
	UserCode   string    `json:"user_code"`
	ClientName string    `json:"client_name"`
	Status     string    `json:"status" enum:"pending,approved,denied,used"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type deviceRequestOut struct{ Body DeviceRequestView }

type deviceDecideIn struct {
	DeviceRequestPath
	Body struct {
		Approve bool     `json:"approve"`
		Scopes  []string `json:"scopes,omitempty" doc:"The scopes of the token; needed to approve"`
		AppID   string   `json:"app_id,omitempty" doc:"An app token for this app; leave out for an instance token (instance admins only)"`
	}
}

func (s *Server) deviceRoutes(api huma.API) {
	tags := []string{"Access tokens"}
	handlePublic(s, api, huma.Operation{OperationID: "startDeviceLogin", Method: http.MethodPost, Path: "/v1/device/code", Tags: tags,
		Summary: "Start a parley login: get a device code and a user code (RFC 8628)"},
		func(ctx context.Context, in *deviceCodeIn) (*deviceCodeOut, error) {
			out := &deviceCodeOut{}
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				dc, uc, err := tokens.StartDevice(ctx, in.Body.ClientName, time.Now())
				uri := s.Config.PublicURL + "/device"
				out.Body = DeviceCode{DeviceCode: dc, UserCode: uc, VerificationURI: uri, VerificationURIComplete: uri + "?code=" + uc,
					ExpiresIn: int(tokens.DeviceTTL.Seconds()), Interval: int(tokens.DeviceInterval.Seconds())}
				return err
			})
			return out, err
		})
	handlePublic(s, api, huma.Operation{OperationID: "pollDeviceLogin", Method: http.MethodPost, Path: "/v1/device/token", Tags: tags,
		Summary: "Poll a parley login; after approval the answer holds the access token, once"},
		func(ctx context.Context, in *deviceTokenIn) (*deviceTokenOut, error) {
			out := &deviceTokenOut{}
			var answer error
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				a, err := tokens.PollDevice(ctx, in.Body.DeviceCode, time.Now())
				if errors.Is(err, tokens.ErrPending) || errors.Is(err, tokens.ErrSlowDown) {
					answer = err // the poll time commits
					return nil
				}
				if err != nil {
					return err
				}
				create := func(ctx context.Context) error {
					t, secret, err := tokens.Create(ctx, a.Input(), a.ApprovedBy, time.Now())
					if err != nil {
						return err
					}
					out.Body = DeviceToken{AccessToken: secret, TokenType: "Bearer", Token: tokenView(t)}
					return nil
				}
				if a.AppID != nil {
					return s.DB.InApp(ctx, *a.AppID, create)
				}
				return create(ctx)
			})
			if err == nil {
				err = answer
			}
			return out, err
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "getDeviceLogin", Method: http.MethodGet, Path: "/v1/device/requests/{user_code}",
		Tags: tags, Summary: "Read a pending parley login by its user code"},
		func(ctx context.Context, c *Caller, in *DeviceRequestPath) (*deviceRequestOut, error) {
			if c.Kind != KindDashboard {
				return nil, NewProblem("forbidden", "a person approves a login in the dashboard", "")
			}
			out := &deviceRequestOut{}
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				d, err := tokens.GetDevice(ctx, in.UserCode)
				if err != nil {
					return err
				}
				out.Body = DeviceRequestView{UserCode: d.UserCode, ClientName: d.ClientName, Status: d.Status, CreatedAt: d.CreatedAt, ExpiresAt: d.ExpiresAt}
				return nil
			})
			return out, err
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "decideDeviceLogin", Method: http.MethodPost, Path: "/v1/device/requests/{user_code}",
		Tags: tags, Summary: "Approve or deny a pending parley login", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, c *Caller, in *deviceDecideIn) (*emptyOut, error) {
			if c.Kind != KindDashboard {
				return nil, NewProblem("forbidden", "a person approves a login in the dashboard", "")
			}
			b := in.Body
			var app *uuid.UUID
			if b.AppID != "" {
				id, err := uuid.Parse(b.AppID)
				if err != nil {
					return nil, NewProblem("validation_failed", "app_id is not an app ID", "app_id")
				}
				app = &id
			}
			if b.Approve {
				if err := s.mayManage(ctx, c, app, b.Scopes); err != nil {
					return nil, err
				}
			}
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				return tokens.DecideDevice(ctx, in.UserCode, b.Approve, app, b.Scopes, c.Actor(), time.Now())
			})
			return &emptyOut{}, err
		})
}
