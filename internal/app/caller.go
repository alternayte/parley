package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	authall "github.com/alternayte/auth-all"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/tokens"
	"github.com/alternayte/parley/internal/users"
)

// Caller kinds.
const (
	KindAnonymous = "anonymous"
	KindUser      = "user"
	KindServer    = "server"
	KindDashboard = "dashboard"
	KindToken     = "token" // an access token of the management API (§15.5)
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
	AppRole       string // dashboard role in App; for a token, the role its scopes give
	Token         *tokens.Token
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
	case KindToken:
		return "token:" + c.Token.Name
	}
	return "anonymous"
}

// AsServer reports whether the caller acts with server rights in its app.
func (c *Caller) AsServer() bool {
	return c.Kind == KindServer || (c.Kind == KindDashboard && c.AppRole == dashboard.RoleAppAdmin) || (c.Kind == KindToken && c.App != nil)
}

// asRole reports whether the caller has server rights or the dashboard role in its app.
func (c *Caller) asRole(role string) bool {
	return c.AsServer() || c.Kind == KindDashboard && c.AppRole == role
}

// tokenRole is the dashboard role that a token's scopes give in its app: admin acts as app admin, records and audit
// as auditor, and the rest as viewer. The scope check of each operation comes first (opScope).
func tokenRole(t *tokens.Token) string {
	switch {
	case t.Has(tokens.ScopeAdmin):
		return dashboard.RoleAppAdmin
	case t.Has(tokens.ScopeRecords), t.Has(tokens.ScopeAudit):
		return dashboard.RoleAppAuditor
	}
	return dashboard.RoleAppViewer
}

// identifyToken resolves an access token. An app token acts in its own app; an instance token names an app with
// Parley-Api-Key, or acts on the instance.
func (s *Server) identifyToken(ctx context.Context, c *Caller, secret, apiKey string) {
	c.authErr = s.DB.InInstance(ctx, func(ctx context.Context) error {
		t, err := tokens.Lookup(ctx, secret, time.Now())
		if err != nil {
			return err
		}
		c.Kind, c.Token = KindToken, t
		c.InstanceAdmin = t.AppID == nil && t.Has(tokens.ScopeAdmin)
		var app *apps.App
		switch {
		case apiKey != "":
			if app, err = apps.ByAPIKey(ctx, apiKey); err != nil {
				return err
			}
			if t.AppID != nil && *t.AppID != app.ID() {
				return apps.ErrNotFound
			}
		case t.AppID != nil:
			if app, err = apps.Get(ctx, *t.AppID); err != nil {
				return err
			}
		}
		if app != nil {
			if app.Status != apps.StatusActive {
				return fmt.Errorf("%w: the app is suspended", auth.ErrForbidden)
			}
			c.App, c.AppRole = app, tokenRole(t)
		}
		return nil
	})
	if errors.Is(c.authErr, tokens.ErrRefused) {
		c.authErr = fmt.Errorf("%w: %v", auth.ErrUnauthenticated, c.authErr)
	}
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
		case hasBearer && strings.HasPrefix(strings.TrimSpace(bearer), tokens.Prefix):
			s.identifyToken(ctx, c, strings.TrimSpace(bearer), apiKey)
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
	needAccount   // any signed-in dashboard account
	needModerator // server token, access token, or dashboard app_admin or app_moderator (§14)
	needAuditor   // server token, access token, or dashboard app_admin or app_auditor (REQ-CORE-008)
)

// String is the x-parley-caller value of the OpenAPI document: who may call the operation.
func (r requirement) String() string {
	return [...]string{"app", "server", "user", "instance_admin", "account", "moderator", "auditor"}[r]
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
			case needModerator:
				if c.App == nil || !c.asRole(dashboard.RoleAppModerator) {
					p = NewProblem("forbidden", "this route needs a server token or a moderator", "")
				}
			case needAuditor:
				if c.App == nil || !c.asRole(dashboard.RoleAppAuditor) {
					p = NewProblem("forbidden", "this route needs a server token or an auditor", "")
				}
			case needUser:
				if c.Kind != KindUser {
					p = NewProblem("forbidden", "this route needs a user token", "")
				}
			case needInstanceAdmin:
				if (c.Kind != KindDashboard && c.Kind != KindToken) || !c.InstanceAdmin {
					p = NewProblem("forbidden", "this route needs an instance admin", "")
				}
			case needAccount:
				if c.Kind != KindDashboard && c.Kind != KindToken {
					p = NewProblem("forbidden", "this route needs a dashboard session or an access token", "")
				}
			}
		}
		if p == nil && c.Kind == KindToken {
			if scope := opScope(hc.Operation()); !c.Token.Has(scope) {
				p = NewProblem("forbidden", "the access token lacks the "+scope+" scope for "+hc.Operation().OperationID, "")
				p.NextAction = "Create a token with the " + scope + " scope (parley tokens create --scopes " + scope + ")."
			}
		}
		if p == nil && c.App != nil {
			l := c.App.Settings.Limits
			switch c.Kind {
			case KindUser:
				p = s.rateLimit("client:"+c.App.ID().String()+":"+string(c.UserID), l.ClientRequestsPer10s, 10*time.Second)
			case KindServer, KindDashboard, KindToken:
				p = s.rateLimit("server:"+c.App.ID().String(), l.ServerRequestsPerS, time.Second)
			}
		}
		if p != nil {
			writeProblem(hc, p)
		} else {
			next(hc)
		}
		if c.Kind == KindToken {
			s.auditTokenCall(hc, c)
		}
	}
}

// auditTokenCall writes one audit row for every call through an access token, with the token name (SI-22).
func (s *Server) auditTokenCall(hc huma.Context, c *Caller) {
	ctx := context.WithoutCancel(hc.Context())
	op := hc.Operation()
	e := audit.Entry{Actor: c.Actor(), Action: "token.call", Target: op.OperationID,
		Details: map[string]any{"method": op.Method, "path": hc.URL().Path, "status": hc.Status(), "token_id": c.Token.ID().String()}}
	write := func(ctx context.Context) error { return audit.Write(ctx, e) }
	var err error
	if c.App != nil {
		id := c.App.ID()
		e.AppID = &id
		err = s.DB.InApp(ctx, id, write)
	} else {
		err = s.DB.InInstance(ctx, write)
	}
	if err != nil {
		s.Log.Error("audit of a token call failed", "error", err, "operation", op.OperationID)
	}
}

// opScope is the token scope that an operation needs: read for GET, write for other methods, and admin, records or
// audit for the operations of those areas (§15.5).
func opScope(op *huma.Operation) string {
	if sc, ok := scopeOverrides[op.OperationID]; ok {
		return sc
	}
	if op.Method == http.MethodGet || op.Method == http.MethodHead {
		return tokens.ScopeRead
	}
	return tokens.ScopeWrite
}

var scopeOverrides = map[string]string{
	// admin: keys, members, settings, tokens and instance operations
	"createApp": tokens.ScopeAdmin, "updateApp": tokens.ScopeAdmin, "listAppSecrets": tokens.ScopeAdmin, "addAppSecret": tokens.ScopeAdmin,
	"revokeAppSecret": tokens.ScopeAdmin, "updateAppSettings": tokens.ScopeAdmin, "revokeAppTokens": tokens.ScopeAdmin,
	"createDevUserToken": tokens.ScopeAdmin, "testAppJWKS": tokens.ScopeAdmin, "getInstanceSettings": tokens.ScopeAdmin,
	"updateInstanceSettings": tokens.ScopeAdmin, "getDeadDeliveries": tokens.ScopeAdmin, "replayDeliveries": tokens.ScopeAdmin,
	"createAccessToken": tokens.ScopeAdmin, "listAccessTokens": tokens.ScopeAdmin, "revokeAccessToken": tokens.ScopeAdmin,
	"getDeviceLogin": tokens.ScopeAdmin, "decideDeviceLogin": tokens.ScopeAdmin, "planConfig": tokens.ScopeWrite,
	"applyConfig": tokens.ScopeAdmin, "exportConfig": tokens.ScopeRead,
	// records: record content, exports, legal holds and erasure
	"exportChannel": tokens.ScopeRecords, "getExport": tokens.ScopeRecords, "downloadExport": tokens.ScopeRecords,
	"exportUser": tokens.ScopeRecords, "verifyRecordChannel": tokens.ScopeRecords, "setChannelLegalHold": tokens.ScopeRecords,
	"releaseChannelLegalHold": tokens.ScopeRecords, "setUserLegalHold": tokens.ScopeRecords, "releaseUserLegalHold": tokens.ScopeRecords,
	"deleteUser": tokens.ScopeRecords, "listErasureRequests": tokens.ScopeRecords,
	// audit
	"listAppSettingsHistory": tokens.ScopeAudit,
	"listAuditLog":           tokens.ScopeAudit,
	"listInstanceAuditLog":   tokens.ScopeAudit,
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
