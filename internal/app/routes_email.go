package app

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/delivery"
)

// EmailSettingsBody holds the fields of an email settings change. Fields that the body leaves out keep their value.
type EmailSettingsBody struct {
	Host           *string `json:"host,omitempty" maxLength:"253" doc:"The SMTP server. Required the first time."`
	Port           *int    `json:"port,omitempty" minimum:"1" maximum:"65535" doc:"Default 587 for starttls, 465 for tls, 25 for none"`
	Username       *string `json:"username,omitempty" maxLength:"255"`
	Password       *string `json:"password,omitempty" maxLength:"1024" doc:"Write only"`
	TLS            *string `json:"tls,omitempty" enum:"starttls,tls,none" doc:"Default starttls"`
	From           *string `json:"from,omitempty" maxLength:"320" doc:"The sender, such as Acme <chat@acme.test>. Required the first time."`
	DigestDelayMin *int    `json:"digest_delay_min,omitempty" minimum:"1" maximum:"1440" doc:"Minutes that a message waits unread before a digest; default 30"`
}

func (b EmailSettingsBody) input() delivery.EmailInput {
	return delivery.EmailInput{Host: b.Host, Port: b.Port, Username: b.Username, Password: b.Password, TLS: b.TLS, From: b.From,
		DigestDelayMin: b.DigestDelayMin}
}

// EmailSettingsView shows email settings without the password.
type EmailSettingsView struct {
	Scope          string     `json:"scope" enum:"instance,app"`
	Host           string     `json:"host"`
	Port           int        `json:"port"`
	Username       string     `json:"username,omitempty"`
	PasswordSet    bool       `json:"password_set"`
	TLS            string     `json:"tls" enum:"starttls,tls,none"`
	From           string     `json:"from"`
	DigestDelayMin int        `json:"digest_delay_min"`
	TestedAt       *time.Time `json:"tested_at,omitempty"`
	TestResult     string     `json:"test_result,omitempty" doc:"ok, or the error of the last test"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

func emailView(e *delivery.EmailSettings) EmailSettingsView {
	scope := "app"
	if e.AppID == nil {
		scope = "instance"
	}
	return EmailSettingsView{Scope: scope, Host: e.SMTP.Host, Port: e.SMTP.Port, Username: e.SMTP.Username, PasswordSet: e.SMTP.Password != "",
		TLS: e.SMTP.TLS, From: e.From, DigestDelayMin: e.DigestDelayMin, TestedAt: e.TestedAt, TestResult: e.TestResult, UpdatedAt: e.UpdatedAt}
}

type emailIn struct{ Body EmailSettingsBody }

type emailOut struct{ Body EmailSettingsView }

type emailTestIn struct {
	Body struct {
		To string `json:"to" format:"email" maxLength:"320" doc:"The address that gets the test email"`
	}
}

type unsubscribeIn struct {
	Token string `query:"token" required:"true" maxLength:"2048"`
}

func (s *Server) emailRoutes(api huma.API) {
	tags := []string{"Email"}
	// scope runs fn in the transaction of the caller's app (app nil: the instance).
	scope := func(ctx context.Context, app *uuid.UUID, fn func(context.Context) error) error {
		if app == nil {
			return s.DB.InInstance(ctx, fn)
		}
		return s.DB.InApp(ctx, *app, fn)
	}
	for _, instance := range []bool{false, true} {
		path, need, idPart, who := "/v1/email-settings", needServer, "", "the app's SMTP override"
		if instance {
			path, need, idPart, who = "/v1/admin/email-settings", needInstanceAdmin, "Instance", "the instance SMTP settings"
		}
		app := func(c *Caller) *uuid.UUID {
			if instance {
				return nil
			}
			id := c.App.ID()
			return &id
		}
		handle(s, api, need, huma.Operation{OperationID: "get" + idPart + "EmailSettings", Method: http.MethodGet, Path: path, Tags: tags,
			Summary: "Read " + who + " without the password"},
			func(ctx context.Context, c *Caller, _ *struct{}) (*emailOut, error) {
				out := &emailOut{}
				err := scope(ctx, app(c), func(ctx context.Context) error {
					e, err := delivery.GetEmail(ctx, s.Keys, app(c))
					if err == nil {
						out.Body = emailView(e)
					}
					return err
				})
				return out, err
			})
		desc := "Fields that the body leaves out keep their value. A change clears the last test result."
		if !instance {
			desc += " The host must pass the outbound guard: no private, loopback or metadata address."
		}
		handle(s, api, need, huma.Operation{OperationID: "set" + idPart + "EmailSettings", Method: http.MethodPut, Path: path, Tags: tags,
			Summary: "Set " + who, Description: desc},
			func(ctx context.Context, c *Caller, in *emailIn) (*emailOut, error) {
				var check func(context.Context, string) error
				if !instance {
					check = func(ctx context.Context, host string) error {
						_, err := s.Deliverer.Guard.Resolve(ctx, host)
						return err
					}
				}
				out := &emailOut{}
				err := scope(ctx, app(c), func(ctx context.Context) error {
					e, err := delivery.PutEmail(ctx, s.Keys, app(c), in.Body.input(), check, c.Actor())
					if err == nil {
						out.Body = emailView(e)
					}
					return err
				})
				return out, err
			})
		handle(s, api, need, huma.Operation{OperationID: "delete" + idPart + "EmailSettings", Method: http.MethodDelete, Path: path, Tags: tags,
			DefaultStatus: http.StatusNoContent, Summary: "Delete " + who},
			func(ctx context.Context, c *Caller, _ *struct{}) (*struct{}, error) {
				return nil, scope(ctx, app(c), func(ctx context.Context) error { return delivery.DeleteEmail(ctx, app(c), c.Actor()) })
			})
		handle(s, api, need, huma.Operation{OperationID: "test" + idPart + "EmailSettings", Method: http.MethodPost, Path: path + "/test", Tags: tags,
			Summary: "Send a test email with " + who, Description: "The answer has the result and one next action."},
			func(ctx context.Context, c *Caller, in *emailTestIn) (*providerTestOut, error) {
				res, err := s.Deliverer.TestEmail(ctx, app(c), in.Body.To)
				return &providerTestOut{Body: res}, err
			})
	}
	handlePublic(s, api, huma.Operation{OperationID: "unsubscribeEmail", Method: http.MethodPost, Path: "/v1/email/unsubscribe", Tags: tags,
		DefaultStatus: http.StatusNoContent, Summary: "Turn email digests off with the signed link of a digest (RFC 8058 one-click)",
		Description: "Mail clients send this POST from the List-Unsubscribe header. The token in the link names the app and the user."},
		func(ctx context.Context, in *unsubscribeIn) (*struct{}, error) {
			return nil, s.unsubscribe(ctx, in.Token)
		})
}

func (s *Server) unsubscribe(ctx context.Context, token string) error {
	appID, err := delivery.UnsubscribeApp(token)
	if err != nil {
		return err
	}
	return s.DB.InApp(ctx, appID, func(ctx context.Context) error {
		user, err := delivery.VerifyUnsubscribe(ctx, s.Keys, appID, token)
		if err != nil {
			return err
		}
		return delivery.Unsubscribe(ctx, appID, user)
	})
}

var unsubscribePage = template.Must(template.New("u").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Email digests</title></head>
<body style="font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif;max-width:480px;margin:48px auto;padding:0 16px;color:#1d1d1b">
{{if .Done}}<h1 style="font-size:20px">Email digests are off</h1>
<p>You will get no more emails about unread messages. You can turn them on again in the app.</p>
{{else}}<h1 style="font-size:20px">Stop email digests</h1>
<p>Stop the emails about unread messages. You can turn them on again in the app.</p>
<form method="post" action="/email/unsubscribe?token={{.Token}}">
<button type="submit" style="font:inherit;padding:8px 16px">Stop the emails</button>
</form>{{end}}
</body></html>
`))

// unsubscribePageHandler is the page that the link in a digest opens: GET shows one button and changes nothing
// (link scanners in mail systems open links); its POST turns digests off.
func (s *Server) unsubscribePageHandler(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if _, err := delivery.UnsubscribeApp(token); err != nil {
		http.Error(w, "This link is not valid.", http.StatusBadRequest)
		return
	}
	done := false
	if r.Method == http.MethodPost {
		if err := s.unsubscribe(r.Context(), token); err != nil {
			if errors.Is(err, delivery.ErrBadUnsubscribe) {
				http.Error(w, "This link is not valid.", http.StatusBadRequest)
				return
			}
			s.Log.Error("unsubscribe", "error", err)
			http.Error(w, "Something went wrong. Try again later.", http.StatusInternalServerError)
			return
		}
		done = true
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; style-src 'unsafe-inline'")
	w.Header().Set("Cache-Control", "no-store")
	_ = unsubscribePage.Execute(w, struct {
		Token string
		Done  bool
	}{token, done})
}
