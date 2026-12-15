//go:build ee

// Package ee holds the Parley Enterprise features (ee/LICENSE). It registers itself with the server when the build
// has the ee tag; the default build has none of this code.
package ee

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/ee/licence"
	licencemig "github.com/alternayte/parley/ee/licence/migrations"
	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/migrations"
)

func init() {
	migrations.Register(licencemig.FS)
	app.Extend(app.Extension{Name: "enterprise", Routes: routes, Run: run})
}

// publicKey verifies licence keys; a test replaces it.
var publicKey = licence.PublicKey

// LicenceView is the licence state of the instance.
type LicenceView struct {
	State    licence.State     `json:"state" enum:"none,active,grace,read_only" doc:"none: no key; grace: expired, features on for 14 days; read_only: Enterprise data reads only"`
	LicenceClaims   *licence.LicenceClaims   `json:"claims,omitempty"`
	Features map[string]string `json:"features" doc:"Each Enterprise feature: off, read or write"`
	Warning  string            `json:"warning,omitempty" doc:"What to do before the features stop"`
}

type licenceOut struct{ Body LicenceView }

type licenceIn struct {
	Body struct {
		Key string `json:"key" minLength:"1" doc:"The licence key, as the licence issuer sent it"`
	}
}

func routes(s *app.Server, api huma.API) {
	tags := []string{"Enterprise"}
	app.HandleInstanceAdmin(s, api, huma.Operation{OperationID: "getLicence", Method: http.MethodGet,
		Path: "/v1/admin/licence", Tags: tags, Summary: "Show the Enterprise licence: state, claims and what each feature may do"},
		func(ctx context.Context, c *app.Caller, _ *struct{}) (*licenceOut, error) {
			var cl licence.LicenceClaims
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				var err error
				cl, err = licence.Load(ctx)
				return err
			})
			if err != nil {
				return nil, err
			}
			return &licenceOut{Body: view(cl, time.Now())}, nil
		})
	app.HandleInstanceAdmin(s, api, huma.Operation{OperationID: "setLicence", Method: http.MethodPut,
		Path: "/v1/admin/licence", Tags: tags, Summary: "Verify a licence key offline and make it the key of the instance"},
		func(ctx context.Context, c *app.Caller, in *licenceIn) (*licenceOut, error) {
			var cl licence.LicenceClaims
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				var err error
				if cl, err = licence.Save(ctx, in.Body.Key, publicKey(), time.Now()); err != nil {
					return err
				}
				return audit.Write(ctx, audit.Entry{Actor: c.Actor(), Action: "licence.changed", Target: "licence",
					Details: map[string]any{"customer": cl.Customer, "expires": cl.Expires, "features": cl.Features}})
			})
			if errors.Is(err, licence.ErrInvalid) {
				return nil, app.NewProblem("licence_invalid", err.Error(), "key")
			}
			if err != nil {
				return nil, err
			}
			return &licenceOut{Body: view(cl, time.Now())}, nil
		})
}

func view(c licence.LicenceClaims, now time.Time) LicenceView {
	v := LicenceView{State: c.State(now), Features: map[string]string{}}
	if v.State != licence.StateNone {
		v.LicenceClaims = &c
	}
	for _, f := range licence.AllFeatures {
		v.Features[f] = [...]string{"off", "read", "write"}[c.Allow(f, now)]
	}
	switch v.State {
	case licence.StateGrace:
		v.Warning = "The licence expired on " + c.Expires.Format(time.DateOnly) + ". Enterprise features become read-only on " +
			c.Expires.Add(licence.Grace).Format(time.DateOnly) + ". Set a new key."
	case licence.StateReadOnly:
		v.Warning = "The licence expired on " + c.Expires.Format(time.DateOnly) + ". Enterprise features are read-only. Set a new key."
	}
	return v
}

// run stores PARLEY_LICENSE_KEY when it is set and differs from the stored key, so the environment wins at start.
func run(ctx context.Context, s *app.Server) error {
	key := os.Getenv("PARLEY_LICENSE_KEY")
	if key == "" {
		return nil
	}
	err := s.DB.InInstance(ctx, func(ctx context.Context) error {
		cl, err := licence.Save(ctx, key, publicKey(), time.Now())
		if err != nil {
			return err
		}
		return audit.Write(ctx, audit.Entry{Actor: "system:env", Action: "licence.changed", Target: "licence",
			Details: map[string]any{"customer": cl.Customer, "expires": cl.Expires, "features": cl.Features}})
	})
	if err != nil {
		s.Log.ErrorContext(ctx, "PARLEY_LICENSE_KEY is not used", "error", err)
	}
	return nil
}
