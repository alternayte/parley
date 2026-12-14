package app

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/alternayte/drel"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/users"
)

// APNsSettings are the token-auth settings of APNs.
type APNsSettings struct {
	KeyP8       *string `json:"key_p8,omitempty" maxLength:"4096" doc:"The .p8 key file of the Apple developer account, with its BEGIN and END lines. Write only."`
	KeyID       *string `json:"key_id,omitempty" maxLength:"10"`
	TeamID      *string `json:"team_id,omitempty" maxLength:"10"`
	BundleID    *string `json:"bundle_id,omitempty" maxLength:"255"`
	Environment *string `json:"environment,omitempty" enum:"sandbox,production" doc:"sandbox for development builds; default production"`
}

// FCMSettings are the settings of FCM HTTP v1.
type FCMSettings struct {
	ServiceAccount json.RawMessage `json:"service_account,omitempty" parley:"opaque" doc:"The JSON key file of a Google service account with the Firebase Cloud Messaging role. Write only."`
}

// WebPushSettings are the settings of Web Push. Parley makes the VAPID key pair.
type WebPushSettings struct {
	Subject *string `json:"subject,omitempty" maxLength:"255" doc:"A mailto: or https: URL where push services can reach the app owner"`
}

// PushProviderSettings holds the fields of a push provider create or change.
type PushProviderSettings struct {
	Kind    string           `json:"kind,omitempty" enum:"apns,fcm,webpush" doc:"Required for a create"`
	Name    *string          `json:"name,omitempty" maxLength:"64" doc:"Devices name a provider; default default"`
	APNs    *APNsSettings    `json:"apns,omitempty"`
	FCM     *FCMSettings     `json:"fcm,omitempty"`
	WebPush *WebPushSettings `json:"webpush,omitempty"`
}

func (b PushProviderSettings) input() delivery.ProviderInput {
	in := delivery.ProviderInput{Name: b.Name}
	if b.APNs != nil {
		in.KeyP8, in.KeyID, in.TeamID, in.BundleID, in.Environment = b.APNs.KeyP8, b.APNs.KeyID, b.APNs.TeamID, b.APNs.BundleID, b.APNs.Environment
	}
	if b.FCM != nil {
		in.ServiceAccount = b.FCM.ServiceAccount
	}
	if b.WebPush != nil {
		in.Subject = b.WebPush.Subject
	}
	return in
}

// PushProviderView is a push provider as the API shows it: never its credentials.
type PushProviderView struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind" enum:"apns,fcm,webpush"`
	Name        string     `json:"name"`
	KeyID       string     `json:"key_id,omitempty"`
	TeamID      string     `json:"team_id,omitempty"`
	BundleID    string     `json:"bundle_id,omitempty"`
	Environment string     `json:"environment,omitempty"`
	ProjectID   string     `json:"project_id,omitempty"`
	ClientEmail string     `json:"client_email,omitempty"`
	Subject     string     `json:"subject,omitempty"`
	PublicKey   string     `json:"public_key,omitempty" doc:"Web Push: the VAPID public key that the browser subscribes with"`
	TestedAt    *time.Time `json:"tested_at,omitempty"`
	TestResult  string     `json:"test_result,omitempty" doc:"ok, or the error of the last test"`
	CreatedAt   time.Time  `json:"created_at"`
}

func providerView(p *delivery.Provider) PushProviderView {
	i := p.Info
	return PushProviderView{ID: p.ID.String(), Kind: p.Kind, Name: p.Name, KeyID: i.KeyID, TeamID: i.TeamID, BundleID: i.BundleID,
		Environment: i.Environment, ProjectID: i.ProjectID, ClientEmail: i.ClientEmail, Subject: i.Subject, PublicKey: i.PublicKey,
		TestedAt: p.TestedAt, TestResult: p.TestResult, CreatedAt: p.CreatedAt}
}

// PushProviderList holds the push providers of an app.
type PushProviderList struct {
	Providers []PushProviderView `json:"providers"`
}

// WebPushKey is the VAPID public key that a browser subscribes with.
type WebPushKey struct {
	PublicKey string `json:"public_key" doc:"Pass it as applicationServerKey to PushManager.subscribe"`
}

// ProviderPath names one push provider.
type ProviderPath struct {
	ProviderID string `path:"provider_id" format:"uuid"`
}

func (p ProviderPath) id() uuid.UUID {
	id, _ := uuid.Parse(p.ProviderID)
	return id
}

type providerIn struct {
	ProviderPath
	Body PushProviderSettings
}

type providerOut struct{ Body PushProviderView }

type providerListOut struct{ Body PushProviderList }

type providerTestIn struct {
	ProviderPath
	Body struct {
		UserID string `json:"user_id,omitempty" maxLength:"255" doc:"Send a test push to the devices of this user. Without it, the test checks the credentials only."`
	}
}

type providerTestOut struct{ Body delivery.ProviderTest }

type webPushKeyOut struct{ Body WebPushKey }

func (s *Server) pushRoutes(api huma.API) {
	tags := []string{"Push"}
	handle(s, api, needServer, huma.Operation{OperationID: "createPushProvider", Method: http.MethodPost, Path: "/v1/push-providers",
		Tags: tags, DefaultStatus: http.StatusCreated, Summary: "Add an APNs, FCM or Web Push provider"},
		func(ctx context.Context, c *Caller, in *struct{ Body PushProviderSettings }) (*providerOut, error) {
			if in.Body.Kind == "" {
				return nil, NewProblem("validation_failed", "kind is required: apns, fcm or webpush", "kind")
			}
			out := &providerOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				p, err := delivery.CreateProvider(ctx, s.Keys, c.App.ID(), in.Body.Kind, in.Body.input(), c.Actor())
				if err == nil {
					out.Body = providerView(p)
				}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "listPushProviders", Method: http.MethodGet, Path: "/v1/push-providers",
		Tags: tags, Summary: "List the push providers of the app"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*providerListOut, error) {
			out := &providerListOut{Body: PushProviderList{Providers: []PushProviderView{}}}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := delivery.ListProviders(ctx, c.App.ID())
				for _, p := range list {
					out.Body.Providers = append(out.Body.Providers, providerView(p))
				}
				return err
			}, drel.WithReadOnly())
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "updatePushProvider", Method: http.MethodPatch, Path: "/v1/push-providers/{provider_id}",
		Tags: tags, Summary: "Change a push provider", Description: "Fields that the body leaves out keep their value. A change clears the last test result."},
		func(ctx context.Context, c *Caller, in *providerIn) (*providerOut, error) {
			out := &providerOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				p, err := delivery.UpdateProvider(ctx, s.Keys, c.App.ID(), in.id(), in.Body.input(), c.Actor())
				if err == nil {
					out.Body = providerView(p)
				}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "deletePushProvider", Method: http.MethodDelete, Path: "/v1/push-providers/{provider_id}",
		Tags: tags, DefaultStatus: http.StatusNoContent, Summary: "Delete a push provider"},
		func(ctx context.Context, c *Caller, in *ProviderPath) (*struct{}, error) {
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return delivery.DeleteProvider(ctx, c.App.ID(), in.id(), c.Actor())
			})
		})
	handle(s, api, needServer, huma.Operation{OperationID: "testPushProvider", Method: http.MethodPost, Path: "/v1/push-providers/{provider_id}/test",
		Tags: tags, Summary: "Test a push provider", Description: "Checks the credentials, or sends a test push to the devices of user_id. " +
			"The answer has the result and one next action."},
		func(ctx context.Context, c *Caller, in *providerTestIn) (*providerTestOut, error) {
			res, err := s.Deliverer.TestProvider(ctx, c.App.ID(), in.id(), ids.UserID(in.Body.UserID))
			return &providerTestOut{Body: res}, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getWebPushKey", Method: http.MethodGet, Path: "/v1/push/webpush-key",
		Tags: tags, Summary: "Get the VAPID public key of the app's Web Push provider"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*webPushKeyOut, error) {
			out := &webPushKeyOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := delivery.ListProviders(ctx, c.App.ID())
				if err != nil {
					return err
				}
				for _, p := range list {
					if p.Kind == users.DeviceWebPush && (out.Body.PublicKey == "" || p.Name == "default") {
						out.Body.PublicKey = p.Info.PublicKey
					}
				}
				if out.Body.PublicKey == "" {
					return NewProblem("not_found", "the app has no Web Push provider", "")
				}
				return nil
			}, drel.WithReadOnly())
			return out, err
		})
}
