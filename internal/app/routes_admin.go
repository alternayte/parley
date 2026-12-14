package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/outbound"
)

// AppView is an app as the dashboard sees it. The secret value appears only on creation and rotation.
type AppView struct {
	ID               string        `json:"id"`
	Name             string        `json:"name"`
	APIKey           string        `json:"api_key"`
	Status           string        `json:"status"`
	Settings         apps.Settings `json:"settings"`
	SettingsRevision int           `json:"settings_revision"`
	CreatedAt        time.Time     `json:"created_at"`
	Role             string        `json:"role,omitempty"`
}

func appView(a *apps.App, role string) AppView {
	return AppView{ID: a.ID().String(), Name: a.Name, APIKey: a.APIKey, Status: a.Status, Settings: a.Settings,
		SettingsRevision: a.SettingsRevision, CreatedAt: a.CreatedAt(), Role: role}
}

// SecretView shows a secret by its last four characters only (SI-07).
type SecretView struct {
	ID        string     `json:"id"`
	Last4     string     `json:"last4"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

type AppIDPath struct {
	AppID string `path:"app_id" format:"uuid" doc:"App ID"`
}

func (p AppIDPath) id() (uuid.UUID, error) {
	id, err := uuid.Parse(p.AppID)
	if err != nil {
		return uuid.Nil, NewProblem("not_found", "app not found", "app_id")
	}
	return id, nil
}

// appAccess loads an app and checks the dashboard role of the caller in it.
func (s *Server) appAccess(ctx context.Context, c *Caller, raw AppIDPath, roles ...string) (*apps.App, string, error) {
	id, err := raw.id()
	if err != nil {
		return nil, "", err
	}
	var a *apps.App
	if err := s.DB.InInstance(ctx, func(ctx context.Context) error {
		var err error
		a, err = apps.Get(ctx, id)
		return err
	}); err != nil {
		return nil, "", err
	}
	role, err := s.roleIn(ctx, c, id)
	if err != nil {
		return nil, "", err
	}
	if role == "" {
		return nil, "", NewProblem("not_found", "app not found", "app_id")
	}
	if len(roles) > 0 {
		ok := false
		for _, r := range roles {
			ok = ok || r == role
		}
		if !ok {
			return nil, "", NewProblem("forbidden", "your dashboard role cannot do this in the app", "")
		}
	}
	return a, role, nil
}

type accountOut struct {
	Body struct {
		ID            string    `json:"id"`
		Email         string    `json:"email"`
		InstanceAdmin bool      `json:"instance_admin"`
		TOTPEnabled   bool      `json:"totp_enabled"`
		Scopes        []string  `json:"scopes,omitempty" doc:"For an access token: its scopes"`
		Apps          []AppView `json:"apps"`
	}
}

type appsOut struct {
	Body struct {
		Apps []AppView `json:"apps"`
	}
}

type appOut struct{ Body AppView }

type createAppIn struct {
	Body struct {
		Name string `json:"name" minLength:"1" maxLength:"100" doc:"Display name of the app"`
	}
}

type createdAppOut struct {
	Body struct {
		App    AppView `json:"app"`
		Secret string  `json:"secret" doc:"The app secret. It is shown only once."`
	}
}

type updateAppIn struct {
	AppIDPath
	Body struct {
		Name   *string `json:"name,omitempty" minLength:"1" maxLength:"100"`
		Status *string `json:"status,omitempty" enum:"active,suspended,deleted"`
	}
}

type secretsOut struct {
	Body struct {
		Secrets []SecretView `json:"secrets"`
	}
}

type addSecretOut struct {
	Body struct {
		Secret SecretView `json:"secret"`
		Value  string     `json:"value" doc:"The new secret. It is shown only once."`
	}
}

type SecretPath struct {
	AppIDPath
	SecretID string `path:"secret_id" format:"uuid"`
}

type settingsIn struct {
	AppIDPath
	Body map[string]json.RawMessage `doc:"Settings to change, by name. Other settings stay as they are."`
}

// SettingChangeView is one row of the settings history.
type SettingChangeView struct {
	Key       string          `json:"key"`
	Old       json.RawMessage `json:"old"`
	New       json.RawMessage `json:"new"`
	Revision  int             `json:"revision"`
	ChangedBy string          `json:"changed_by"`
	At        time.Time       `json:"at"`
}

type historyOut struct {
	Body struct {
		Changes []SettingChangeView `json:"changes"`
	}
}

type devTokenIn struct {
	AppIDPath
	Body struct {
		UserID string `json:"user_id" minLength:"1" maxLength:"255"`
		TTLS   int    `json:"ttl_s,omitempty" minimum:"60" maximum:"2592000" doc:"Lifetime in seconds (default 1 hour)"`
	}
}

type tokenOut struct {
	Body struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
}

type setupStatusOut struct {
	Body struct {
		NeedsSetup bool `json:"needs_setup"`
	}
}

type setupIn struct {
	Body struct {
		Token    string `json:"token" minLength:"20"`
		Password string `json:"password" minLength:"12" maxLength:"4096"`
	}
}

type setupOut struct {
	Body struct {
		AccountID string `json:"account_id"`
	}
}

type emptyOut struct{}

func (s *Server) adminRoutes(api huma.API) {
	tags := []string{"Dashboard"}
	handle(s, api, needAccount, huma.Operation{OperationID: "getAccount", Method: http.MethodGet, Path: "/v1/account", Tags: tags,
		Summary: "Get the signed-in dashboard account and its apps"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*accountOut, error) {
			out := &accountOut{}
			out.Body.ID, out.Body.Email, out.Body.InstanceAdmin = c.AccountID.String(), c.Email, c.InstanceAdmin
			var err error
			if c.Kind == KindToken {
				// An access token answers with its own ID and name; it has no email and no second factor.
				out.Body.ID, out.Body.Email, out.Body.Scopes = c.Token.ID().String(), "token:"+c.Token.Name, c.Token.Scopes
			} else if out.Body.TOTPEnabled, err = s.Accounts.TOTPEnabled(ctx, c.AccountID); err != nil {
				return nil, err
			}
			list, err := s.visibleApps(ctx, c)
			out.Body.Apps = list
			return out, err
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "listApps", Method: http.MethodGet, Path: "/v1/apps", Tags: tags,
		Summary: "List the apps that the account can open"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*appsOut, error) {
			out := &appsOut{}
			list, err := s.visibleApps(ctx, c)
			out.Body.Apps = list
			return out, err
		})
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "createApp", Method: http.MethodPost, Path: "/v1/apps", Tags: tags,
		Summary: "Create an app", DefaultStatus: http.StatusCreated},
		func(ctx context.Context, c *Caller, in *createAppIn) (*createdAppOut, error) {
			created, err := s.Apps.Create(ctx, in.Body.Name, c.Actor())
			if err != nil {
				return nil, err
			}
			if err := s.DB.InApp(ctx, created.App.ID(), func(ctx context.Context) error {
				return channeltypes.EnsureDefault(ctx, created.App.ID())
			}); err != nil {
				return nil, err
			}
			out := &createdAppOut{}
			out.Body.App, out.Body.Secret = appView(created.App, dashboard.RoleAppAdmin), created.Secret
			return out, nil
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "getApp", Method: http.MethodGet, Path: "/v1/apps/{app_id}", Tags: tags,
		Summary: "Get an app"},
		func(ctx context.Context, c *Caller, in *AppIDPath) (*appOut, error) {
			a, role, err := s.appAccess(ctx, c, *in)
			if err != nil {
				return nil, err
			}
			return &appOut{Body: appView(a, role)}, nil
		})
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "updateApp", Method: http.MethodPatch, Path: "/v1/apps/{app_id}", Tags: tags,
		Summary: "Rename, suspend, reactivate or delete an app"},
		func(ctx context.Context, c *Caller, in *updateAppIn) (*appOut, error) {
			id, err := in.id()
			if err != nil {
				return nil, err
			}
			var a *apps.App
			if in.Body.Name != nil {
				if a, err = s.Apps.Rename(ctx, id, *in.Body.Name, c.Actor()); err != nil {
					return nil, err
				}
			}
			if in.Body.Status != nil {
				if a, err = s.Apps.SetStatus(ctx, id, *in.Body.Status, c.Actor()); err != nil {
					return nil, err
				}
			}
			if a == nil {
				err = s.DB.InInstance(ctx, func(ctx context.Context) error { a, err = apps.Get(ctx, id); return err })
			}
			if err != nil {
				return nil, err
			}
			return &appOut{Body: appView(a, dashboard.RoleAppAdmin)}, nil
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "listAppSecrets", Method: http.MethodGet, Path: "/v1/apps/{app_id}/secrets", Tags: tags,
		Summary: "List the secrets of an app (last four characters only)"},
		func(ctx context.Context, c *Caller, in *AppIDPath) (*secretsOut, error) {
			a, _, err := s.appAccess(ctx, c, *in, dashboard.RoleAppAdmin)
			if err != nil {
				return nil, err
			}
			out := &secretsOut{}
			err = s.DB.InApp(ctx, a.ID(), func(ctx context.Context) error {
				list, err := apps.Secrets(ctx, a.ID())
				for _, x := range list {
					out.Body.Secrets = append(out.Body.Secrets, SecretView{ID: x.ID.String(), Last4: x.Last4, CreatedAt: x.CreatedAt, RevokedAt: x.RevokedAt})
				}
				return err
			})
			return out, err
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "addAppSecret", Method: http.MethodPost, Path: "/v1/apps/{app_id}/secrets", Tags: tags,
		Summary: "Add a second secret for rotation", DefaultStatus: http.StatusCreated},
		func(ctx context.Context, c *Caller, in *AppIDPath) (*addSecretOut, error) {
			a, _, err := s.appAccess(ctx, c, *in, dashboard.RoleAppAdmin)
			if err != nil {
				return nil, err
			}
			plain, info, err := s.Apps.AddSecret(ctx, a.ID(), c.Actor())
			if err != nil {
				return nil, err
			}
			out := &addSecretOut{}
			out.Body.Secret = SecretView{ID: info.ID.String(), Last4: info.Last4, CreatedAt: info.CreatedAt}
			out.Body.Value = plain
			return out, nil
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "revokeAppSecret", Method: http.MethodDelete, Path: "/v1/apps/{app_id}/secrets/{secret_id}",
		Tags: tags, Summary: "Revoke a secret", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, c *Caller, in *SecretPath) (*emptyOut, error) {
			a, _, err := s.appAccess(ctx, c, in.AppIDPath, dashboard.RoleAppAdmin)
			if err != nil {
				return nil, err
			}
			sid, err := uuid.Parse(in.SecretID)
			if err != nil {
				return nil, NewProblem("not_found", "secret not found", "secret_id")
			}
			return &emptyOut{}, s.Apps.RevokeSecret(ctx, a.ID(), sid, c.Actor())
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "updateAppSettings", Method: http.MethodPatch, Path: "/v1/apps/{app_id}/settings",
		Tags: tags, Summary: "Change app settings"},
		func(ctx context.Context, c *Caller, in *settingsIn) (*appOut, error) {
			a, role, err := s.appAccess(ctx, c, in.AppIDPath, dashboard.RoleAppAdmin)
			if err != nil {
				return nil, err
			}
			a, err = s.Apps.UpdateSettings(ctx, a.ID(), in.Body, c.Actor())
			if err != nil {
				return nil, err
			}
			return &appOut{Body: appView(a, role)}, nil
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "listAppSettingsHistory", Method: http.MethodGet, Path: "/v1/apps/{app_id}/settings/history",
		Tags: tags, Summary: "List the settings history of an app"},
		func(ctx context.Context, c *Caller, in *AppIDPath) (*historyOut, error) {
			a, _, err := s.appAccess(ctx, c, *in)
			if err != nil {
				return nil, err
			}
			out := &historyOut{}
			out.Body.Changes = []SettingChangeView{}
			err = s.DB.InApp(ctx, a.ID(), func(ctx context.Context) error {
				list, err := apps.History(ctx, a.ID(), 200)
				for _, h := range list {
					out.Body.Changes = append(out.Body.Changes, SettingChangeView{Key: h.Key, Old: h.Old.Raw, New: h.New.Raw,
						Revision: h.Revision, ChangedBy: h.ChangedBy, At: h.CreatedAt()})
				}
				return err
			})
			return out, err
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "revokeAppTokens", Method: http.MethodPost, Path: "/v1/apps/{app_id}/revoke-tokens",
		Tags: tags, Summary: "Make every user token issued before now invalid", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, c *Caller, in *AppIDPath) (*emptyOut, error) {
			a, _, err := s.appAccess(ctx, c, *in, dashboard.RoleAppAdmin)
			if err != nil {
				return nil, err
			}
			return &emptyOut{}, s.Apps.RevokeTokens(ctx, a.ID(), c.Actor())
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "testAppJWKS", Method: http.MethodPost, Path: "/v1/apps/{app_id}/jwks/test",
		Tags: tags, Summary: "Fetch a JWKS document through the outbound guard and report its keys"},
		func(ctx context.Context, c *Caller, in *jwksTestIn) (*jwksTestOut, error) {
			a, _, err := s.appAccess(ctx, c, in.AppIDPath, dashboard.RoleAppAdmin)
			if err != nil {
				return nil, err
			}
			url := in.Body.URL
			if url == "" {
				url = a.Settings.JWKS.URL
			}
			out := &jwksTestOut{}
			out.Body.Kids = []string{}
			if err := outbound.CheckURL(url); err != nil {
				out.Body.Detail = "jwks.url: " + err.Error()
				out.Body.NextAction = "Set jwks.url to the https URL of your identity provider's JWKS document."
				return out, nil
			}
			keys, err := s.Auth.JWKS.Fetch(ctx, url)
			if err != nil {
				out.Body.Detail = err.Error()
				out.Body.NextAction = jwksNextAction(err)
				return out, nil
			}
			for kid := range keys {
				out.Body.Kids = append(out.Body.Kids, kid)
			}
			slices.Sort(out.Body.Kids)
			out.Body.OK, out.Body.Detail = true, fmt.Sprintf("the document holds %d usable keys", len(keys))
			return out, nil
		})
	handle(s, api, needAccount, huma.Operation{OperationID: "createDevUserToken", Method: http.MethodPost, Path: "/v1/apps/{app_id}/dev-tokens",
		Tags: tags, Summary: "Create a user token for tests and examples"},
		func(ctx context.Context, c *Caller, in *devTokenIn) (*tokenOut, error) {
			a, _, err := s.appAccess(ctx, c, in.AppIDPath, dashboard.RoleAppAdmin)
			if err != nil {
				return nil, err
			}
			uid, err := ids.ParseUserID(in.Body.UserID)
			if err != nil {
				return nil, NewProblem("validation_failed", "user_id must have 1 to 255 characters", "user_id")
			}
			if a.Settings.JWKS.Enabled {
				return nil, NewProblem("conflict", "the app is in JWKS mode: user tokens come from its identity provider", "")
			}
			ttl := time.Duration(in.Body.TTLS) * time.Second
			if ttl == 0 {
				ttl = time.Hour
			}
			var secrets [][]byte
			if err := s.DB.InApp(ctx, a.ID(), func(ctx context.Context) error {
				var err error
				secrets, err = s.Apps.ActiveSecrets(ctx, a.ID())
				return err
			}); err != nil {
				return nil, err
			}
			now := time.Now()
			tok, err := auth.SignUserToken(secrets[len(secrets)-1], uid, ttl, now)
			if err != nil {
				return nil, err
			}
			out := &tokenOut{}
			out.Body.Token, out.Body.ExpiresAt = tok, now.Add(ttl).UTC()
			return out, nil
		})
	handlePublic(s, api, huma.Operation{OperationID: "getSetupStatus", Method: http.MethodGet, Path: "/v1/setup", Tags: tags,
		Summary: "Report whether the instance needs its first admin"},
		func(ctx context.Context, _ *struct{}) (*setupStatusOut, error) {
			out := &setupStatusOut{}
			var err error
			out.Body.NeedsSetup, err = dashboard.NeedsBootstrap(ctx, s.DB)
			return out, err
		})
	handlePublic(s, api, huma.Operation{OperationID: "completeSetup", Method: http.MethodPost, Path: "/v1/setup", Tags: tags,
		Summary: "Create the first instance admin from the one-time setup link"},
		func(ctx context.Context, in *setupIn) (*setupOut, error) {
			id, err := s.Accounts.RedeemSetupLink(ctx, s.DB, in.Body.Token, in.Body.Password)
			if err != nil {
				if err == dashboard.ErrSetupTokenInvalid {
					return nil, NewProblem("not_found", err.Error(), "token")
				}
				return nil, err
			}
			out := &setupOut{}
			out.Body.AccountID = id.String()
			return out, nil
		})
}

// roleIn is the role of a dashboard account or an access token in an app; "" means no access.
func (s *Server) roleIn(ctx context.Context, c *Caller, appID uuid.UUID) (string, error) {
	if c.Kind == KindToken {
		if c.Token.AppID != nil && *c.Token.AppID != appID {
			return "", nil
		}
		return tokenRole(c.Token), nil
	}
	return dashboard.AppRole(ctx, s.DB, c.AccountID, appID)
}

func (s *Server) visibleApps(ctx context.Context, c *Caller) ([]AppView, error) {
	var list []*apps.App
	if err := s.DB.InInstance(ctx, func(ctx context.Context) error {
		var err error
		list, err = apps.List(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	out := []AppView{}
	for _, a := range list {
		role, err := s.roleIn(ctx, c, a.ID())
		if err != nil {
			return nil, err
		}
		if role != "" {
			out = append(out, appView(a, role))
		}
	}
	return out, nil
}

type jwksTestIn struct {
	AppIDPath
	Body struct {
		URL string `json:"url,omitempty" doc:"The URL to test; default the app's jwks.url"`
	}
}

// JWKSTestResult is the result of a JWKS check.
type JWKSTestResult struct {
	OK         bool     `json:"ok"`
	Kids       []string `json:"kids" doc:"The kid of each usable key"`
	Detail     string   `json:"detail"`
	NextAction string   `json:"next_action,omitempty"`
}

type jwksTestOut struct{ Body JWKSTestResult }

func jwksNextAction(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "private") || strings.Contains(msg, "not allowed"):
		return "Use a public URL, or set PARLEY_ALLOW_PRIVATE_NETWORKS when the identity provider is on your own network."
	case strings.Contains(msg, "HTTP"):
		return "Check the URL path: it must return the JWKS document (often /.well-known/jwks.json)."
	case strings.Contains(msg, "no RSA"):
		return "Publish an RS256, ES256 or EdDSA signing key with a kid in the document."
	}
	return "Check that Parley can reach the URL and that it returns a JWKS document."
}
