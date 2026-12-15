// Package app wires the server: configuration, routes, problems, health and metrics.
package app

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/auth-all/humaauth"
	"github.com/alternayte/drel"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"golang.org/x/sync/errgroup"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/delivery"
	enrichment "github.com/alternayte/parley/internal/enrichment"
	"github.com/alternayte/parley/internal/events"
	files "github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/hooks"
	"github.com/alternayte/parley/internal/ingest"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/realtime"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/tracing"
)

// Version is set at build time.
var Version = "dev"

// Server is one Parley node.
type Server struct {
	Config Config
	Log    *slog.Logger
	DB     *db.DB
	// Realtime is the pool of the event tailer and the socket hub (db.RealtimePoolSize).
	Realtime   *db.DB
	Keys       *apps.Keyring
	Apps       *apps.Service
	Auth       *auth.Authenticator
	Accounts   *dashboard.Accounts
	Hub        *realtime.Hub
	Tailer     *realtime.Tailer
	Limits     *auth.Limiter
	Store      files.Store
	Tools      files.Tools // exiftool and qpdf for scrubbing (D-15)
	Enricher   *enrichment.Enricher
	Listener   *realtime.Listener
	Relay      *realtime.Relay
	Waker      *realtime.Waker
	Dispatcher *delivery.Dispatcher
	Deliverer  *delivery.Deliverer
	Hooks      *hooks.Caller
	Ingest     *ingest.Worker
	Metrics    *Metrics
	Anchor     ed25519.PrivateKey // signs record chain heads (§10.4); nil signs nothing
	Trace      *tracing.Provider  // OpenTelemetry export (PARLEY_OTLP_ENDPOINT); nil when off
	// TelemetryGuard is the outbound guard of telemetry reports (PARLEY_TELEMETRY).
	TelemetryGuard *outbound.Guard

	API    huma.API
	router chi.Router
	once   sync.Once
}

// New opens the database and builds every component of a node.
func New(ctx context.Context, cfg Config, log *slog.Logger) (_ *Server, retErr error) {
	if cfg.DatabaseURL == "" {
		return nil, errors.New("PARLEY_DATABASE_URL is not set: set it to the parley_app connection URL")
	}
	master, err := apps.LoadMasterKey(cfg.MasterKey, cfg.MasterKeyFile)
	if err != nil {
		return nil, err
	}
	keys, err := apps.NewKeyring(master)
	if err != nil {
		return nil, err
	}
	anchor, err := records.LoadAnchorKey(cfg.AnchorKey, cfg.AnchorKeyFile)
	if err != nil {
		return nil, err
	}
	// Every log line gets the request and trace IDs of its context.
	log = slog.New(tracing.LogHandler(log.Handler()))
	metrics := NewMetrics()
	node := uuid.New()
	tp, err := tracing.Start(ctx, tracing.Options{Endpoint: cfg.OTLPEndpoint, Version: Version, Node: node.String(),
		Gatherer: metrics.reg})
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			_ = tp.Shutdown(ctx)
		}
	}()
	var dbOpts []drel.Option
	if tp != nil {
		dbOpts = append(dbOpts, drel.WithTracer(tp.Drel()))
	}
	if n := db.PoolSize(cfg.DatabaseURL); n > 0 {
		dbOpts = append(dbOpts, drel.WithMaxConns(n))
	}
	d, err := db.Open(ctx, cfg.DatabaseURL, dbOpts...)
	if err != nil {
		return nil, err
	}
	rt, err := db.Open(ctx, cfg.DatabaseURL, append(slices.Clone(dbOpts), drel.WithMaxConns(db.RealtimePoolSize()))...)
	if err != nil {
		d.Close()
		return nil, err
	}
	defer func() {
		if retErr != nil {
			rt.Close()
		}
	}()
	dsn, _ := db.WithSchema(cfg.DatabaseURL)
	accounts, err := dashboard.Open(ctx, dashboard.Options{DSN: dsn, PublicURL: cfg.PublicURL, Log: log})
	if err != nil {
		d.Close()
		return nil, err
	}
	store, err := files.Open(ctx, cfg.Storage, cfg.S3Endpoint)
	if err != nil {
		accounts.Close()
		d.Close()
		return nil, err
	}
	roots, err := outbound.RootPool(cfg.ExtraCAFile)
	if err != nil {
		accounts.Close()
		d.Close()
		return nil, err
	}
	proxy := outbound.ProxyFromConfig(cfg.HTTPProxy, cfg.HTTPSProxy, cfg.NoProxy)
	// guard is the outbound guard of one caller (SI-12, C-07); each caller has its own, so tests can tune one.
	guard := func() *outbound.Guard {
		return &outbound.Guard{AllowPrivate: cfg.AllowPrivateNets, RootCAs: roots, Proxy: proxy}
	}
	s := &Server{Config: cfg, Log: log, DB: d, Keys: keys, Accounts: accounts, Metrics: metrics, Limits: auth.NewLimiter(), Store: store, Tools: files.DefaultTools(), Anchor: anchor, Trace: tp}
	s.Apps = &apps.Service{DB: d, Keys: keys}
	s.TelemetryGuard = guard()
	s.Auth = &auth.Authenticator{DB: d, Apps: s.Apps, JWKS: &auth.JWKS{Guard: guard()}}
	s.Listener = &realtime.Listener{DSN: dsn, Log: log}
	s.Waker = &realtime.Waker{DSN: dsn, Log: log}
	d.OnEventCommit(s.Waker.Poke)
	s.Realtime = rt
	s.Tailer = &realtime.Tailer{DB: rt, Wake: s.Listener.Subscribe(), Log: log}
	s.Enricher = enrichment.New(d, guard(), log)
	s.Enricher.Store, s.Enricher.Tools, s.Enricher.Keys = store, &s.Tools, keys
	s.Relay = &realtime.Relay{DSN: dsn, Log: log}
	s.Hub = &realtime.Hub{OnFrames: func(n int) { metrics.EventsSent.Add(float64(n)) },
		OnLag: func(d time.Duration) { metrics.FanoutLag.Set(d.Seconds()) }, DB: rt, Keys: s.Keys, Auth: s.Auth, Source: s.Tailer, Tailer: s.Tailer, Log: log, NodeID: node, Relay: s.Relay}
	s.Listener.OnRelay = s.Hub.HandleRelay
	s.Dispatcher = &delivery.Dispatcher{DB: d, Keys: s.Keys, Log: log, Wake: s.Listener.Subscribe(), Trace: tp}
	s.Deliverer = &delivery.Deliverer{DB: d, Keys: s.Keys, Guard: guard(),
		Token: cfg.DeliverToken, Log: log, Results: s.Metrics.deliverResult, PublicURL: cfg.PublicURL,
		Push: NewPushEnv(cfg, roots), Trace: tp}
	s.Hooks = &hooks.Caller{DB: d, Keys: s.Keys, Guard: guard(), Log: log,
		Observe: s.Metrics.hookCall}
	// The pull client names the QueueBox inbox table without a schema (D-07).
	qdsn, err := db.WithSearchPath(cfg.DatabaseURL, "queuebox")
	if err != nil {
		s.Close()
		return nil, err
	}
	pull, err := sql.Open("pgx", qdsn)
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("open the ingest connection: %w", err)
	}
	s.Ingest = &ingest.Worker{SQL: pull, DB: d, Inbox: drel.NewInbox(d.Engine, "ingest_inbox"), Log: log,
		Exec: s.execIngest, After: s.afterIngest}
	s.build()
	return s, nil
}

// anchorPublic is the public key that checks anchors, or nil without an anchor key.
func (s *Server) anchorPublic() ed25519.PublicKey {
	if s.Anchor == nil {
		return nil
	}
	return s.Anchor.Public().(ed25519.PublicKey)
}

// NewForOpenAPI builds the routes with no database, for `parley openapi`.
func NewForOpenAPI(ctx context.Context) (*Server, error) {
	accounts, err := dashboard.Open(ctx, dashboard.Options{DSN: "postgres://openapi@127.0.0.1:1/parley", PublicURL: "http://localhost:8080"})
	if err != nil {
		return nil, err
	}
	s := &Server{Log: slog.Default(), Accounts: accounts, Metrics: NewMetrics(), Limits: auth.NewLimiter()}
	s.build()
	return s, nil
}

// HumaConfig is the OpenAPI configuration of the API.
func HumaConfig() huma.Config {
	cfg := huma.DefaultConfig("Parley API", Version)
	cfg.OpenAPIPath = "/v1/openapi"
	cfg.DocsPath = "/v1/docs"
	cfg.SchemasPath = "/v1/schemas"
	cfg.Info.Description = "In-app messaging you can host yourself. " +
		"Every POST route that a server token calls accepts an Idempotency-Key header: a repeat with the same body " +
		"within 24 hours gets the stored answer, and a repeat with another body gets idempotency_reuse (422)."
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"bearer":  {Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
		"apiKey":  {Type: "apiKey", In: "header", Name: "Parley-Api-Key"},
		"session": {Type: "apiKey", In: "cookie", Name: "parley.session"},
	}
	return cfg
}

func (s *Server) build() {
	s.once.Do(func() {
		installHumaErrors()
		r := chi.NewRouter()
		r.Use(middleware.RequestID, echoRequestID, tracing.NameRoute, s.recoverer, s.Metrics.middleware(s.Log), preflight)
		r.Get("/healthz", s.healthz)
		r.Get("/readyz", s.readyz)
		r.Handle("/metrics", s.Metrics.Handler())
		r.Group(func(r chi.Router) {
			r.Use(blockPublicSignUp)
			r.Mount(dashboard.BasePath, s.Accounts.Auth.Handler())
		})
		if s.Hub != nil {
			r.Handle("/v1/connect", s.Hub)
		}
		r.Group(func(r chi.Router) {
			r.Use(s.identify, s.idempotency)
			api := humachi.New(r, HumaConfig())
			if err := humaauth.Register(api, s.Accounts.Auth); err != nil {
				panic(fmt.Sprintf("register auth routes: %v", err))
			}
			delete(api.OpenAPI().Paths, dashboard.BasePath+"/sign-up/email")
			s.API = api
			s.routes(api)
			documentSocket(api)
			documentPayloads(api)
		})
		r.With(s.identify).Handle("/mcp", s.mcpHandler())
		r.Get("/email/unsubscribe", s.unsubscribePageHandler)
		r.Post("/email/unsubscribe", s.unsubscribePageHandler)
		r.Handle("/*", s.dashboardHandler())
		s.router = r
	})
}

// blockPublicSignUp refuses public sign-up: accounts come from an admin or the setup link (auth-all issue #17).
func blockPublicSignUp(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sign-up/email") {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(NewProblem("not_found", "public sign-up is off: ask an instance admin for an account", ""))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.Log.ErrorContext(r.Context(), "request panicked", "path", r.URL.Path, "panic", fmt.Sprint(v))
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(NewProblem("internal", "the server failed", ""))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// Handler returns the HTTP handler of the public port.
func (s *Server) Handler() http.Handler { return s.Trace.Handler(s.router, "parley") }

// echoRequestID sends the request ID back in X-Request-Id, so that a caller can name the log lines of a request.
func echoRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := middleware.GetReqID(r.Context()); id != "" {
			w.Header().Set(middleware.RequestIDHeader, id)
		}
		next.ServeHTTP(w, r)
	})
}

// Close releases the database connections.
func (s *Server) Close() {
	if s.Ingest != nil {
		_ = s.Ingest.SQL.Close()
	}
	if s.Accounts != nil {
		s.Accounts.Close()
	}
	if s.DB != nil {
		s.DB.Close()
	}
	if s.Realtime != nil {
		s.Realtime.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Trace.Shutdown(ctx); err != nil {
		s.Log.Warn("OpenTelemetry export did not stop cleanly", "error", err)
	}
}

// Start runs the background work of the node's role until ctx ends. Wait returns the first error.
func (s *Server) Start(ctx context.Context) (wait func() error, err error) {
	if err := checkCursors(ctx, s.DB); err != nil {
		return nil, err
	}
	if err := s.Tailer.Start(ctx); err != nil {
		return nil, fmt.Errorf("start the event tailer: %w", err)
	}
	s.Metrics.connectionCount = func() float64 { return float64(s.Hub.Count()) }
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return s.Listener.Run(gctx) })
	g.Go(func() error { return s.Waker.Run(gctx) })
	if s.Config.Role != "worker" {
		g.Go(func() error { return s.Hub.Run(gctx) })
		g.Go(func() error { return s.Hub.RunPresence(gctx) })
		g.Go(func() error { return s.Relay.Run(gctx) })
		g.Go(func() error { s.Enricher.Run(gctx); return nil })
	}
	if s.Config.Role != "api" {
		g.Go(func() error { return s.Dispatcher.Run(gctx) })
		g.Go(func() error { return runJobs(gctx, s) })
		for _, e := range extensions {
			if e.Run != nil {
				g.Go(func() error { return e.Run(gctx, s) })
			}
		}
		g.Go(func() error { return s.Ingest.Run(gctx) })
	}
	return g.Wait, nil
}

// Run serves HTTP and runs the background work of the node's role until ctx ends (REQ-CORE-006).
func (s *Server) Run(ctx context.Context) error {
	bg, stopBG := context.WithCancel(context.WithoutCancel(ctx))
	defer stopBG()
	wait, err := s.Start(bg)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: fmt.Sprintf(":%d", s.Config.HTTPPort), Handler: s.router, ReadHeaderTimeout: 10 * time.Second}
	// The internal port serves only the deliver endpoint (SI-13); Compose and Kubernetes do not publish it.
	internal := &http.Server{Addr: fmt.Sprintf(":%d", s.Config.InternalPort), Handler: s.Deliverer, ReadHeaderTimeout: 10 * time.Second}
	errs := make(chan error, 3)
	go func() {
		s.Log.Info("listening", "port", s.Config.HTTPPort, "role", s.Config.Role, "version", Version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()
	go func() {
		if s.Config.DeliverToken == "" {
			s.Log.Warn("PARLEY_DELIVER_TOKEN is not set: the deliver endpoint refuses every call, so webhooks, push and email do not leave")
		}
		if err := internal.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()
	go func() { errs <- wait() }()
	select {
	case <-ctx.Done():
	case err := <-errs:
		if err != nil {
			s.Log.Error("node stopped", "error", err)
		}
	}
	s.Log.Info("shutting down")
	s.Hub.CloseAll(realtime.CloseRestart, "server restart")
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	err = srv.Shutdown(sctx)
	_ = internal.Shutdown(sctx)
	stopBG()
	if werr := wait(); werr != nil && !errors.Is(werr, context.Canceled) {
		return werr
	}
	return err
}

// documentPayloads adds the schemas of what Parley sends out of band: webhook calls and before-send hook calls,
// with the answer a hook gives (§12.5).
func documentPayloads(api huma.API) {
	reg := api.OpenAPI().Components.Schemas
	webhook := reg.Schema(reflect.TypeFor[delivery.WebhookPayload](), true, "WebhookPayload")
	hookReq := reg.Schema(reflect.TypeFor[HookRequest](), true, "HookRequest")
	hookAns := reg.Schema(reflect.TypeFor[hooks.HookAnswer](), true, "HookAnswer")
	bridge := reg.Schema(reflect.TypeFor[delivery.BridgePayload](), true, "BridgePayload")
	// The calls that Parley makes to the customer and the operator are the OpenAPI webhooks of the document, so
	// generators make their types.
	call := func(id, summary string, body, answer *huma.Schema) *huma.PathItem {
		res := &huma.Response{Description: "Any 2xx answer acknowledges the call."}
		if answer != nil {
			res = &huma.Response{Description: "The decision of the hook.", Content: map[string]*huma.MediaType{"application/json": {Schema: answer}}}
		}
		return &huma.PathItem{Post: &huma.Operation{OperationID: id, Summary: summary,
			RequestBody: &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: body}}},
			Responses:   map[string]*huma.Response{"200": res}}}
	}
	// Webhook and bridge payloads carry the event log kinds; typing never leaves the socket.
	kinds := []any{}
	for _, k := range events.Kinds {
		kinds = append(kinds, string(k))
	}
	for _, sc := range []*huma.Schema{webhook, bridge} {
		if named := reg.SchemaFromRef(sc.Ref); named != nil && named.Properties["type"] != nil {
			named.Properties["type"].Enum = kinds
		}
	}
	api.OpenAPI().Webhooks = map[string]*huma.PathItem{
		"event":      call("webhookEvent", "A signed event to a webhook URL (X-Parley-Signature, X-Parley-Timestamp, X-Parley-Delivery-Id)", webhook, nil),
		"beforeSend": call("beforeSendHook", "A signed before-send hook call; the answer allows, rejects or rewrites the message", hookReq, hookAns),
		"bridge":     call("bridgeEvent", "An event at full on a bridge.<event type> row, through a QueueBox destination of the operator", bridge, nil),
	}
	reg.Schema(reflect.TypeFor[IngestCommand](), true, "IngestCommand")
	for name, t := range map[string]reflect.Type{
		"IngestUser": reflect.TypeFor[IngestUser](), "IngestUserRef": reflect.TypeFor[IngestUserRef](),
		"IngestChannel": reflect.TypeFor[IngestChannel](), "IngestMember": reflect.TypeFor[IngestMember](),
		"IngestParty": reflect.TypeFor[IngestParty](), "IngestStage": reflect.TypeFor[IngestStage](),
		"IngestMessage": reflect.TypeFor[IngestMessage](), "IngestHold": reflect.TypeFor[IngestHold](),
		"IngestNotification": reflect.TypeFor[IngestNotification](),
	} {
		reg.Schema(t, true, name)
	}
}

// documentSocket adds GET /v1/connect and the frame schemas to the OpenAPI document (Appendix C).
func documentSocket(api huma.API) {
	reg := api.OpenAPI().Components.Schemas
	frames := &huma.Schema{OneOf: []*huma.Schema{
		reg.Schema(reflect.TypeFor[realtime.ConnectionOK](), true, "ConnectionOK"),
		reg.Schema(reflect.TypeFor[render.Event](), true, "Event"),
		reg.Schema(reflect.TypeFor[render.SeqSkip](), true, "SeqSkip"),
		reg.Schema(reflect.TypeFor[realtime.HealthCheck](), true, "HealthCheck"),
		reg.Schema(reflect.TypeFor[realtime.TokenExpiring](), true, "TokenExpiring"),
		reg.Schema(reflect.TypeFor[realtime.ResyncRequired](), true, "ResyncRequired"),
	}}
	// Event.type lists every event type: the event log kinds and the typing events of the socket.
	types := []any{}
	for _, k := range events.Kinds {
		types = append(types, string(k))
	}
	types = append(types, realtime.TypingStart, realtime.TypingStop)
	if ev := reg.Map()["Event"]; ev != nil && ev.Properties["type"] != nil {
		ev.Properties["type"].Enum = types
	}
	api.OpenAPI().AddOperation(&huma.Operation{
		OperationID: "connect",
		Method:      http.MethodGet,
		Path:        "/v1/connect",
		Tags:        []string{"Realtime"},
		Summary:     "Open the realtime WebSocket",
		Description: "Upgrade to a WebSocket with subprotocol parley.v1. Send an auth frame {type, api_key, token} within 5 s. " +
			"The server answers connection.ok, then sends events, health.check, token.expiring, seq.skip and resync.required frames. Close codes: 1012 restart, 4000 bad request, 4001 authentication, " +
			"4003 forbidden, 4008 frame rate, 4009 too many sockets, 4010 slow consumer.",
		Security: []map[string][]string{},
		Responses: map[string]*huma.Response{
			"101": {Description: "Switching protocols. Frames are JSON text: ConnectionOK, Event and SeqSkip.",
				Content: map[string]*huma.MediaType{"application/json": {Schema: frames}}},
		},
	})
}

// NewPushEnv is how a node reaches the push services: APNs and FCM at their fixed hosts (or the operator's test
// hosts) through the proxy and the extra CA, Web Push through the outbound guard (SI-12).
func NewPushEnv(cfg Config, roots *x509.CertPool) delivery.PushEnv {
	proxy := outbound.ProxyFromConfig(cfg.HTTPProxy, cfg.HTTPSProxy, cfg.NoProxy)
	guard := &outbound.Guard{AllowPrivate: cfg.AllowPrivateNets, RootCAs: roots, Proxy: proxy}
	return delivery.PushEnv{APNsURL: cfg.APNsURL, FCMURL: cfg.FCMURL, FCMTokenURL: cfg.FCMTokenURL,
		Client: providerClient(roots, proxy), WebPushClient: guard.Client(10*time.Second, 0)}
}

// providerClient is the HTTP client of the fixed push provider hosts (APNs, FCM): the operator sets them, so it
// uses the proxy and the extra CA (C-07) without the guard's address check.
func providerClient(roots *x509.CertPool, proxy func(*url.URL) (*url.URL, error)) *http.Client {
	t := &http.Transport{ForceAttemptHTTP2: true, MaxIdleConns: 20, IdleConnTimeout: 90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	if proxy != nil {
		t.Proxy = func(r *http.Request) (*url.URL, error) { return proxy(r.URL) }
	}
	return &http.Client{Transport: t, Timeout: 15 * time.Second}
}
