package app

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	authall "github.com/alternayte/auth-all"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/users"
)

// Caller kinds.
const (
	KindAnonymous = "anonymous"
	KindUser      = "user"
	KindServer    = "server"
	KindDashboard = "dashboard"
)

// Caller is who sends a request.
type Caller struct {
	Kind          string
	App           *apps.App // set for user, server and dashboard callers that name an app
	UserID        ids.UserID
	User          *users.User
	AccountID     uuid.UUID
	Email         string
	InstanceAdmin bool
	AppRole       string     // dashboard role in App
	asUser        ids.UserID // view-as: a server caller renders as this member (§9.10)
	authErr       error
}

type callerKey struct{}

// CallerFrom returns the caller of a request.
func CallerFrom(ctx context.Context) *Caller {
	c, _ := ctx.Value(callerKey{}).(*Caller)
	if c == nil {
		return &Caller{Kind: KindAnonymous}
	}
	return c
}

// Actor is the author string for history and audit rows.
func (c *Caller) Actor() string {
	switch c.Kind {
	case KindUser:
		return "user:" + string(c.UserID)
	case KindServer:
		return "server"
	case KindDashboard:
		return "dashboard:" + c.Email
	}
	return "anonymous"
}

// AsServer reports whether the caller acts with server rights in its app.
func (c *Caller) AsServer() bool {
	return c.Kind == KindServer || (c.Kind == KindDashboard && c.AppRole == dashboard.RoleAppAdmin)
}

// Messages returns the caller as the messages feature sees it.
func (c *Caller) Messages() messages.Caller {
	if c.Kind == KindUser {
		return messages.Caller{UserID: c.UserID, AppRole: c.User.Role}
	}
	return messages.Caller{Server: true}
}

// Viewer returns the render viewer of the caller.
func (c *Caller) Viewer() render.Viewer {
	if c.asUser != "" {
		return render.Viewer{UserID: c.asUser}
	}
	if c.Kind == KindUser {
		return render.Viewer{UserID: c.UserID}
	}
	return render.Viewer{Server: true}
}

// identify reads the API key, the bearer token or the dashboard session (§6.2).
func (s *Server) identify(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &Caller{Kind: KindAnonymous}
		apiKey := r.Header.Get("Parley-Api-Key")
		bearer, hasBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		ctx := r.Context()
		switch {
		case hasBearer && apiKey != "":
			p, err := s.Auth.Authenticate(ctx, apiKey, strings.TrimSpace(bearer))
			if err != nil {
				c.authErr = err
				break
			}
			c.App = p.App
			if p.Server {
				c.Kind = KindServer
			} else {
				c.Kind, c.UserID, c.User = KindUser, p.UserID, p.User
			}
		case !hasBearer && s.Accounts != nil:
			// The dashboard: an auth-all session cookie, and Parley-Api-Key to name the app.
			tw := &trackingWriter{ResponseWriter: w}
			s.Accounts.Auth.LoadSession(http.HandlerFunc(func(_ http.ResponseWriter, r2 *http.Request) {
				ctx = r2.Context()
				p := authall.PrincipalFrom(ctx)
				if p == nil || p.User == nil {
					return
				}
				id, err := uuid.Parse(p.User.ID)
				if err != nil {
					return
				}
				c.Kind, c.AccountID, c.Email = KindDashboard, id, p.User.Email
				c.InstanceAdmin, c.authErr = dashboard.IsInstanceAdmin(ctx, s.DB, id)
				if apiKey == "" || c.authErr != nil {
					return
				}
				var app *apps.App
				c.authErr = s.DB.InInstance(ctx, func(ctx context.Context) error {
					var err error
					app, err = apps.ByAPIKey(ctx, apiKey)
					return err
				})
				if c.authErr != nil {
					return
				}
				c.App = app
				c.AppRole, c.authErr = dashboard.AppRole(ctx, s.DB, id, app.ID())
			})).ServeHTTP(tw, r)
			if tw.written {
				return // auth-all refused an unsafe cross-origin request and wrote the answer (SI-15)
			}
		}
		if c.Kind == KindAnonymous {
			host := clientIP(r, s.Config.TrustedProxies)
			if p := s.rateLimit("ip:"+host, anonymousPerMinute, time.Minute); p != nil {
				writeJSONProblem(w, p)
				return
			}
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != s.Config.PublicURL {
			// REQ-APP-009: a browser request from another origin needs the app's allowed origins.
			if c.App == nil || c.Kind == KindDashboard || !slices.Contains(c.App.Settings.AllowedOrigins, origin) {
				writeJSONProblem(w, NewProblem("forbidden", "origin "+origin+" is not in the app's allowed origins", "allowed_origins"))
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Expose-Headers", "Retry-After, Content-Type")
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, callerKey{}, c)))
	})
}

// preflight answers CORS preflight requests. The real request is checked against the app's origins.
func preflight(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" && r.Header.Get("Origin") != "" {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			h.Set("Vary", "Origin")
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
			h.Set("Access-Control-Allow-Headers", "Authorization, Parley-Api-Key, Content-Type, Idempotency-Key")
			h.Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requirement of an operation.
type requirement int

const (
	needAppCaller requirement = iota // user, server or dashboard with an app role
	needServer                       // server token, or dashboard app_admin
	needUser                         // a user token
	needInstanceAdmin
	needAccount // any signed-in dashboard account
)

// String is the x-parley-caller value of the OpenAPI document: who may call the operation.
func (r requirement) String() string {
	return [...]string{"app", "server", "user", "instance_admin", "account"}[r]
}

func (s *Server) require(api huma.API, need requirement) func(huma.Context, func(huma.Context)) {
	return func(hc huma.Context, next func(huma.Context)) {
		c := CallerFrom(hc.Context())
		var p *Problem
		switch {
		case c.authErr != nil && errors.Is(c.authErr, auth.ErrForbidden):
			p = toProblem(c.authErr).(*Problem)
		case c.authErr != nil && !errors.Is(c.authErr, apps.ErrNotFound):
			p = NewProblem("unauthenticated", "authentication failed", "")
		case c.Kind == KindAnonymous:
			p = NewProblem("unauthenticated", "no valid token or session", "")
		}
		if p == nil {
			switch need {
			case needAppCaller:
				if c.App == nil || (c.Kind == KindDashboard && c.AppRole == "") {
					p = NewProblem("forbidden", "the caller has no access to this app", "")
				}
			case needServer:
				if c.App == nil || !c.AsServer() {
					p = NewProblem("forbidden", "this route needs a server token", "")
				}
			case needUser:
				if c.Kind != KindUser {
					p = NewProblem("forbidden", "this route needs a user token", "")
				}
			case needInstanceAdmin:
				if c.Kind != KindDashboard || !c.InstanceAdmin {
					p = NewProblem("forbidden", "this route needs an instance admin", "")
				}
			case needAccount:
				if c.Kind != KindDashboard {
					p = NewProblem("forbidden", "this route needs a dashboard session", "")
				}
			}
		}
		if p == nil && c.App != nil {
			l := c.App.Settings.Limits
			switch c.Kind {
			case KindUser:
				p = s.rateLimit("client:"+c.App.ID().String()+":"+string(c.UserID), l.ClientRequestsPer10s, 10*time.Second)
			case KindServer, KindDashboard:
				p = s.rateLimit("server:"+c.App.ID().String(), l.ServerRequestsPerS, time.Second)
			}
		}
		if p != nil {
			writeProblem(hc, p)
			return
		}
		next(hc)
	}
}

// Unauthenticated requests per IP (Appendix B.1).
const anonymousPerMinute = 30

// rateLimit takes one request from a bucket of n per period, and returns a 429 problem when the bucket is empty.
func (s *Server) rateLimit(key string, n int, period time.Duration) *Problem {
	if s.Limits == nil {
		return nil // the test harness turns limits off
	}
	ok, wait := s.Limits.Allow(key, n, period)
	if ok {
		return nil
	}
	p := NewProblem("rate_limited", "too many requests; wait for the time in Retry-After", "")
	p.RetryAfter = max(1, int(math.Ceil(wait.Seconds())))
	return p
}

type trackingWriter struct {
	http.ResponseWriter
	written bool
}

func (t *trackingWriter) WriteHeader(code int) { t.written = true; t.ResponseWriter.WriteHeader(code) }
func (t *trackingWriter) Write(b []byte) (int, error) {
	t.written = true
	return t.ResponseWriter.Write(b)
}

func writeProblem(hc huma.Context, p *Problem) {
	for k, v := range p.GetHeaders() {
		hc.SetHeader(k, v[0])
	}
	hc.SetHeader("Content-Type", "application/problem+json")
	hc.SetStatus(p.Status)
	_ = json.NewEncoder(hc.BodyWriter()).Encode(p)
}
