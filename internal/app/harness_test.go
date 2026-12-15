package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/testkit"
)

// node is one running Parley server on the test database.
type node struct {
	S     *app.Server
	URL   string
	Stop  func()      // stops the node like a shutdown; the test cleanup calls it too
	block atomic.Bool // drops NOTIFY wake-ups on this node (SCN-RT-003)
}

// testLogger writes to the package's log capture, which TestMain checks for secrets (SCN-CORE-010).
func testLogger() *slog.Logger { return testkit.Logger() }

// startNode starts a node with every background worker, like `parley serve`.
// testAnchorKey is the anchor seed of every test node (the base64 of 32 bytes).
const testAnchorKey = "cGFybGV5LXRlc3QtYW5jaG9yLWtleS0zMi1ieXRlcyE="

func startNode(t *testing.T, env *testkit.Env, role string, tune func(*app.Server)) *node {
	t.Helper()
	return startNodeConfig(t, env, role, nil, tune)
}

// startNodeConfig is startNode with a change to the configuration before the server is built.
func startNodeConfig(t *testing.T, env *testkit.Env, role string, configure func(*app.Config), tune func(*app.Server)) *node {
	t.Helper()
	return startNodeLog(t, env, role, configure, tune, testLogger())
}

// startNodeLog is startNodeConfig with another logger.
func startNodeLog(t *testing.T, env *testkit.Env, role string, configure func(*app.Config), tune func(*app.Server), log *slog.Logger) *node {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	srv := httptest.NewUnstartedServer(nil)
	cfg := app.Config{DatabaseURL: env.DBT.AppDSN, MasterKey: base64.StdEncoding.EncodeToString(env.Master),
		PublicURL: "http://" + srv.Listener.Addr().String(), Role: role, DispatchPartitions: 4, Storage: "disk:" + t.TempDir(),
		AnchorKey: testAnchorKey}
	if configure != nil {
		configure(&cfg)
	}
	s, err := app.New(ctx, cfg, log)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	n := &node{S: s}
	s.Listener.Block = n.block.Load
	s.Limits = nil // tests poll faster than the client limits; TestSCN_APP_007 turns them on
	if tune != nil {
		tune(s)
	}
	wait, err := s.Start(ctx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	srv.Config.Handler = s.Handler()
	srv.Start()
	n.URL = srv.URL
	var once sync.Once
	n.Stop = func() {
		once.Do(func() {
			srv.CloseClientConnections()
			srv.Close()
			cancel()
			_ = wait()
			s.Close()
		})
	}
	t.Cleanup(n.Stop)
	return n
}

// client calls the REST API with an API key and a token.
type client struct {
	t      *testing.T
	base   string
	apiKey string
	token  string
	header http.Header
	http   *http.Client // a dashboard session's own cookie jar; nil uses a client with none
}

func (n *node) as(t *testing.T, a testkit.App, token string) *client {
	return &client{t: t, base: n.URL, apiKey: a.APIKey, token: token, header: http.Header{}}
}

func (n *node) user(t *testing.T, a testkit.App, id ids.UserID) *client {
	t.Helper()
	tok, err := auth.SignUserToken(a.Secret, id, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return n.as(t, a, tok)
}

func (n *node) server(t *testing.T, a testkit.App) *client {
	t.Helper()
	tok, err := auth.SignServerToken(a.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return n.as(t, a, tok)
}

type response struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r response) JSON(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("response is not a JSON object: %v: %s", err, r.Body)
	}
	return m
}

func (r response) Decode(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decode: %v: %s", err, r.Body)
	}
}

func (c *client) do(method, path string, body any) response {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		c.t.Fatal(err)
	}
	for k, v := range c.header {
		req.Header[k] = v
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Parley-Api-Key", c.apiKey)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	hc := c.http
	if hc == nil {
		hc = http.DefaultClient
	}
	res, err := hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	registerSecrets(b)
	return response{Status: res.StatusCode, Header: res.Header, Body: b}
}

// registerSecrets adds the secrets that a response shows once (app creation, secret rotation) to the log check.
func registerSecrets(body []byte) {
	var v struct {
		Secret any    `json:"secret"`
		Value  string `json:"value"`
	}
	if json.Unmarshal(body, &v) != nil {
		return
	}
	if s, ok := v.Secret.(string); ok {
		testkit.Secret("app secret", s)
	}
	testkit.Secret("app secret", v.Value)
}

// must runs a request and fails the test unless the status matches.
func (c *client) must(status int, method, path string, body any) response {
	c.t.Helper()
	r := c.do(method, path, body)
	if r.Status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, r.Status, status, r.Body)
	}
	return r
}

// socket is a test WebSocket client.
type socket struct {
	t    *testing.T
	conn *websocket.Conn
}

func dialSocket(t *testing.T, n *node, origin string) *socket {
	t.Helper()
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, strings.Replace(n.URL, "http", "ws", 1)+"/v1/connect",
		&websocket.DialOptions{Subprotocols: []string{"parley.v1"}, HTTPHeader: h})
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(4 << 20)
	t.Cleanup(func() { _ = conn.CloseNow() })
	return &socket{t: t, conn: conn}
}

func (s *socket) send(v any) {
	s.t.Helper()
	b, _ := json.Marshal(v)
	if err := s.conn.Write(context.Background(), websocket.MessageText, b); err != nil {
		s.t.Fatal(err)
	}
}

// connect dials, authenticates and waits for connection.ok.
func connect(t *testing.T, n *node, a testkit.App, id ids.UserID) *socket {
	t.Helper()
	tok, err := auth.SignUserToken(a.Secret, id, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s := dialSocket(t, n, "")
	s.send(map[string]string{"type": "auth", "api_key": a.APIKey, "token": tok})
	f := s.next(5 * time.Second)
	if f["type"] != "connection.ok" {
		t.Fatalf("first frame is %v, want connection.ok", f)
	}
	return s
}

// next returns the next frame, or fails after the timeout.
func (s *socket) next(timeout time.Duration) map[string]any {
	s.t.Helper()
	f, err := s.read(timeout)
	if err != nil {
		s.t.Fatalf("no frame within %s: %v", timeout, err)
	}
	return f
}

func (s *socket) read(timeout time.Duration) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, b, err := s.conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// waitFor returns the first frame of a type and fails after the timeout.
func (s *socket) waitFor(typ string, timeout time.Duration) map[string]any {
	s.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			s.t.Fatalf("no %s frame within %s", typ, timeout)
		}
		f, err := s.read(left)
		if err != nil {
			s.t.Fatalf("no %s frame within %s: %v", typ, timeout, err)
		}
		if f["type"] == typ {
			return f
		}
	}
}

// closeCode reads until the socket closes and returns the close code.
func (s *socket) closeCode(timeout time.Duration) websocket.StatusCode {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		_, _, err := s.conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				s.t.Fatalf("socket still open after %s", timeout)
			}
			return websocket.CloseStatus(err)
		}
	}
}
