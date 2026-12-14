package app

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/tokens"
)

// AccessTokenView is an access token without its secret.
type AccessTokenView struct {
	ID         string     `json:"id"`
	AppID      *string    `json:"app_id,omitempty" doc:"The app of an app token; absent for an instance token"`
	Name       string     `json:"name"`
	Kind       string     `json:"kind" enum:"person,agent,ci"`
	Scopes     []string   `json:"scopes"`
	Prefix     string     `json:"prefix" doc:"The first characters of the secret, to recognize it"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

func tokenView(t *tokens.Token) AccessTokenView {
	v := AccessTokenView{ID: t.ID().String(), Name: t.Name, Kind: t.Kind, Scopes: t.Scopes, Prefix: t.Prefix, CreatedBy: t.CreatedBy,
		CreatedAt: t.CreatedAt(), ExpiresAt: t.ExpiresAt, RevokedAt: t.RevokedAt, LastUsedAt: t.LastUsedAt}
	if t.AppID != nil {
		id := t.AppID.String()
		v.AppID = &id
	}
	return v
}

type createTokenIn struct {
	Body struct {
		Name          string   `json:"name" minLength:"1" maxLength:"64"`
		Kind          string   `json:"kind,omitempty" enum:"person,agent,ci" doc:"Default person"`
		Scopes        []string `json:"scopes" minItems:"1" doc:"read, write, admin, records, audit"`
		AppID         string   `json:"app_id,omitempty" doc:"The app of an app token; leave out for an instance token (instance admins only)"`
		ExpiresInDays int      `json:"expires_in_days,omitempty" minimum:"1" maximum:"365" doc:"Default 90"`
	}
}

type createdTokenOut struct {
	Body struct {
		Token  AccessTokenView `json:"token"`
		Secret string          `json:"secret" doc:"The token. It is shown only in this answer."`
	}
}

type tokenListOut struct {
	Body struct {
		Tokens []AccessTokenView `json:"tokens"`
	}
}

type tokenPath struct {
	TokenID string `path:"token_id" format:"uuid"`
}

// mayManage checks that the caller can create or revoke a token of app (nil: an instance token) with these scopes.
// A token caller grants only scopes it has itself.
func (s *Server) mayManage(ctx context.Context, c *Caller, app *uuid.UUID, scopes []string) error {
	if app == nil {
		if !c.InstanceAdmin {
			return NewProblem("forbidden", "only an instance admin can manage instance tokens", "app_id")
		}
	} else if _, _, err := s.appAccess(ctx, c, AppIDPath{AppID: app.String()}, dashboard.RoleAppAdmin); err != nil {
		return err
	}
	if c.Kind == KindToken {
		for _, sc := range scopes {
			if !c.Token.Has(sc) {
				return NewProblem("forbidden", "an access token cannot grant the "+sc+" scope that it does not have", "scopes")
			}
		}
	}
	return nil
}

func (s *Server) tokenRoutes(api huma.API) {
	tags := []string{"Access tokens"}
	handle(s, api, needAccount, huma.Operation{OperationID: "createAccessToken", Method: http.MethodPost, Path: "/v1/tokens", Tags: tags,
		Summary: "Create an access token for the management API; the secret is shown once", DefaultStatus: http.StatusCreated},
		func(ctx context.Context, c *Caller, in *createTokenIn) (*createdTokenOut, error) {
			b := in.Body
			var app *uuid.UUID
			if b.AppID != "" {
				id, err := uuid.Parse(b.AppID)
				if err != nil {
					return nil, NewProblem("validation_failed", "app_id is not an app ID", "app_id")
				}
				app = &id
			}
			if err := s.mayManage(ctx, c, app, b.Scopes); err != nil {
				return nil, err
			}
			out := &createdTokenOut{}
			run := func(ctx context.Context) error {
				t, secret, err := tokens.Create(ctx, tokens.Input{AppID: app, Name: b.Name, Kind: b.Kind, Scopes: b.Scopes,
					TTL: time.Duration(b.ExpiresInDays) * 24 * time.Hour}, c.Actor(), time.Now())
				if err != nil {
					return err
				}
				out.Body.Token, out.Body.Secret = tokenView(t), secret
				return nil
			}
			var err error
			if app != nil {
				err = s.DB.InApp(ctx, *app, run)
			} else {
				err = s.DB.InInstance(ctx, run)
			}
			return out, err
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "listAccessTokens", Method: http.MethodGet, Path: "/v1/tokens", Tags: tags,
		Summary: "List the access tokens that the caller manages"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*tokenListOut, error) {
			var admin []uuid.UUID
			if !c.InstanceAdmin {
				visible, err := s.visibleApps(ctx, c)
				if err != nil {
					return nil, err
				}
				for _, a := range visible {
					if a.Role == dashboard.RoleAppAdmin {
						id, _ := uuid.Parse(a.ID)
						admin = append(admin, id)
					}
				}
			}
			out := &tokenListOut{}
			out.Body.Tokens = []AccessTokenView{}
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				list, err := tokens.List(ctx, admin, c.InstanceAdmin)
				for _, t := range list {
					out.Body.Tokens = append(out.Body.Tokens, tokenView(t))
				}
				return err
			})
			return out, err
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "revokeAccessToken", Method: http.MethodDelete, Path: "/v1/tokens/{token_id}",
		Tags: tags, Summary: "Revoke an access token now", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, c *Caller, in *tokenPath) (*emptyOut, error) {
			id, err := uuid.Parse(in.TokenID)
			if err != nil {
				return nil, NewProblem("validation_failed", "token_id is not a token ID", "token_id")
			}
			var t *tokens.Token
			if err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				t, err = tokens.Get(ctx, id)
				return err
			}); err != nil {
				return nil, err
			}
			if err := s.mayManage(ctx, c, t.AppID, nil); err != nil {
				if p, ok := err.(*Problem); ok && p.Status == http.StatusForbidden {
					return nil, NewProblem("not_found", "access token not found", "token_id")
				}
				return nil, err
			}
			run := func(ctx context.Context) error { return tokens.Revoke(ctx, t, c.Actor(), time.Now()) }
			if t.AppID != nil {
				err = s.DB.InApp(ctx, *t.AppID, run)
			} else {
				err = s.DB.InInstance(ctx, run)
			}
			return &emptyOut{}, err
		})
}
