// Command load is the load generator of layer L (SDD reference hosts). It runs on its own host and drives Parley
// nodes over their private addresses. Each scenario prints one JSON line per check to standard output:
//
//	{"scn":"SCN-LOAD-003","pass":true,"host":"<profile>","p95_ms":...}
//
// scripts/load.sh builds it for linux/amd64, copies it to the load host and runs one scenario at a time.
//
//	load <scenario> -nodes http://10.0.0.2:8080[,...] -api-key <key> -secret <app secret> -profile <host profile>
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/ids"
)

// env is the target of a run: the nodes of one app.
type env struct {
	nodes   []string
	apiKey  string
	secret  []byte
	profile string
	client  *http.Client
	ws      *http.Client // for WebSocket handshakes: no total timeout, the context limits each dial
	server  string       // a server token, renewed by serverToken
	mu      sync.Mutex
	at      time.Time
}

var scenarios = map[string]func(context.Context, *env, []string) error{
	"sockets":  sockets,
	"sends":    sends,
	"records":  records,
	"dataset":  dataset,
	"failover": failover,
	"oracle":   oracle,
}

func main() {
	if len(os.Args) < 2 || scenarios[os.Args[1]] == nil {
		fmt.Fprintln(os.Stderr, "usage: load <sockets|sends|records|dataset|failover|oracle> -nodes <urls> -api-key <key> -secret <secret> -profile <p> [scenario flags]")
		os.Exit(2)
	}
	name := os.Args[1]
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	nodes := fs.String("nodes", "", "comma-separated base URLs of the Parley nodes")
	key := fs.String("api-key", "", "the API key of the app")
	secret := fs.String("secret", "", "the app secret")
	profile := fs.String("profile", "", "the host profile, for the report")
	appID := fs.String("app", "", "the app ID; with -admin-token the run raises the request limits of the app")
	admin := fs.String("admin-token", "", "an access token (pk_) with the admin scope for the app")
	fs.SetOutput(io.Discard)
	// The shared flags come first; the rest go to the scenario.
	shared, rest := splitArgs(os.Args[2:], "nodes", "api-key", "secret", "profile", "app", "admin-token")
	if err := fs.Parse(shared); err != nil || *nodes == "" || *key == "" || *secret == "" {
		fmt.Fprintln(os.Stderr, "load: -nodes, -api-key and -secret are needed")
		os.Exit(2)
	}
	tr := &http.Transport{MaxIdleConns: 4096, MaxIdleConnsPerHost: 2048, IdleConnTimeout: 90 * time.Second,
		DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext}
	e := &env{nodes: strings.Split(*nodes, ","), apiKey: *key, secret: []byte(*secret), profile: *profile,
		client: &http.Client{Transport: tr, Timeout: 60 * time.Second}, ws: &http.Client{Transport: tr.Clone()}}
	if *admin != "" {
		if err := e.raiseLimits(context.Background(), *appID, *admin); err != nil {
			fmt.Fprintln(os.Stderr, "load: raise the request limits: "+err.Error())
			os.Exit(1)
		}
	}
	if err := scenarios[name](context.Background(), e, rest); err != nil {
		fmt.Fprintln(os.Stderr, "load "+name+": "+err.Error())
		os.Exit(1)
	}
}

// splitArgs moves -name value pairs of the named flags to shared and keeps the others in order.
func splitArgs(args []string, names ...string) (shared, rest []string) {
	for i := 0; i < len(args); i++ {
		a := strings.TrimLeft(args[i], "-")
		name, _, hasValue := strings.Cut(a, "=")
		known := false
		for _, n := range names {
			known = known || n == name
		}
		switch {
		case known && hasValue:
			shared = append(shared, args[i])
		case known && i+1 < len(args):
			shared = append(shared, args[i], args[i+1])
			i++
		default:
			rest = append(rest, args[i])
		}
	}
	return shared, rest
}

// raiseLimits sets the rate limits of the app so high that a run measures latency, not the limiter: each limit is an
// in-memory counter per node. The send scenarios spread their sends over many users and stay under the defaults.
func (e *env) raiseLimits(ctx context.Context, appID, token string) error {
	var app struct {
		Settings struct {
			Limits map[string]any `json:"limits"`
		} `json:"settings"`
	}
	req := func(method string, body, out any) error {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		r, err := http.NewRequestWithContext(ctx, method, e.nodes[0]+"/v1/apps/"+appID+map[string]string{"GET": "", "PATCH": "/settings"}[method], rd)
		if err != nil {
			return err
		}
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		res, err := e.client.Do(r)
		if err != nil {
			return err
		}
		defer func() { _ = res.Body.Close() }()
		raw, _ := io.ReadAll(res.Body)
		if res.StatusCode >= 300 {
			return fmt.Errorf("%s: %d %s", method, res.StatusCode, truncate(raw, 300))
		}
		if out != nil {
			return json.Unmarshal(raw, out)
		}
		return nil
	}
	if err := req("GET", nil, &app); err != nil {
		return err
	}
	l := app.Settings.Limits
	for _, k := range []string{"server_requests_per_s", "client_requests_per_10s", "sends_per_10s", "reactions_per_10s", "uploads_per_minute"} {
		l[k] = 1000000
	}
	return req("PATCH", map[string]any{"limits": l}, nil)
}

// report prints one JSON line of a check.
func (e *env) report(scn string, pass bool, fields map[string]any) {
	m := map[string]any{"scn": scn, "pass": pass, "host": e.profile}
	for k, v := range fields {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	fmt.Println(string(b))
}

func (e *env) serverToken() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.server == "" || time.Since(e.at) > 10*time.Minute {
		tok, err := auth.SignServerToken(e.secret, time.Now())
		if err != nil {
			panic(err)
		}
		e.server, e.at = tok, time.Now()
	}
	return e.server
}

func (e *env) userToken(u string) string {
	tok, err := auth.SignUserToken(e.secret, ids.UserID(u), 2*time.Hour, time.Now())
	if err != nil {
		panic(err)
	}
	return tok
}

// call sends one request and decodes a 2xx answer into out. It returns the status and the time to the answer.
func (e *env) call(ctx context.Context, node, method, path, token string, body, out any) (int, time.Duration, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, node+path, rd)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Parley-Api-Key", e.apiKey)
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	start := time.Now()
	res, err := e.client.Do(req)
	if err != nil {
		return 0, time.Since(start), err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	took := time.Since(start)
	if err != nil {
		return res.StatusCode, took, err
	}
	if res.StatusCode >= 300 {
		return res.StatusCode, took, fmt.Errorf("%s %s: %d %s", method, path, res.StatusCode, truncate(raw, 300))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return res.StatusCode, took, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return res.StatusCode, took, nil
}

func truncate(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "..."
	}
	return string(b)
}

// upsertUsers creates users in calls of 100.
func (e *env) upsertUsers(ctx context.Context, list []string) error {
	return parallel(ctx, chunks(len(list), 100), 16, func(ctx context.Context, r [2]int) error {
		users := make([]map[string]string, 0, r[1]-r[0])
		for _, u := range list[r[0]:r[1]] {
			users = append(users, map[string]string{"id": u, "name": "User " + u})
		}
		_, _, err := e.call(ctx, e.nodes[0], "POST", "/v1/users", e.serverToken(), map[string]any{"users": users}, nil)
		return err
	})
}

// createChannel creates a channel with members; party gives the party of each member of a policy channel.
func (e *env) createChannel(ctx context.Context, typ, id string, members []string, party func(i int) string) error {
	ms := make([]map[string]string, len(members))
	for i, u := range members {
		ms[i] = map[string]string{"user_id": u}
		if party != nil {
			ms[i]["party"] = party(i)
		}
	}
	_, _, err := e.call(ctx, e.nodes[0], "POST", "/v1/channels", e.serverToken(), map[string]any{"type": typ, "id": id, "members": ms}, nil)
	return err
}

// chunks splits [0,n) into ranges of size.
func chunks(n, size int) [][2]int {
	var out [][2]int
	for i := 0; i < n; i += size {
		out = append(out, [2]int{i, min(i+size, n)})
	}
	return out
}

// parallel runs fn on each item with at most workers at a time and returns the first error.
func parallel[T any](ctx context.Context, items []T, workers int, fn func(context.Context, T) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	work := make(chan T)
	var once sync.Once
	var first error
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range work {
				if err := fn(ctx, it); err != nil {
					once.Do(func() { first = err; cancel() })
				}
			}
		}()
	}
loop:
	for _, it := range items {
		select {
		case work <- it:
		case <-ctx.Done():
			break loop
		}
	}
	close(work)
	wg.Wait()
	return first
}

// sock is one authenticated WebSocket of a user. Frames go to onFrame from the reader goroutine; the reader answers
// health.check itself.
type sock struct {
	user   string
	node   int
	conn   *websocket.Conn
	cursor string
	closed chan struct{}
}

type frame struct {
	Type       string `json:"type"`
	Cursor     string `json:"cursor"`
	HeartbeatS int    `json:"heartbeat_s"`
	CID        string `json:"cid"`
	Message    *struct {
		ID   string `json:"id"`
		CID  string `json:"cid"`
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	} `json:"message"`
}

func (e *env) dial(ctx context.Context, user string, node int, onFrame func(*sock, *frame, time.Time)) (*sock, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, strings.Replace(e.nodes[node], "http", "ws", 1)+"/v1/connect",
		&websocket.DialOptions{Subprotocols: []string{"parley.v1"}, HTTPClient: e.ws})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(8 << 20)
	b, _ := json.Marshal(map[string]string{"type": "auth", "api_key": e.apiKey, "token": e.userToken(user)})
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	_, raw, err := conn.Read(ctx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	var ok frame
	if err := json.Unmarshal(raw, &ok); err != nil || ok.Type != "connection.ok" {
		_ = conn.CloseNow()
		return nil, fmt.Errorf("first frame of %s: %s", user, truncate(raw, 200))
	}
	s := &sock{user: user, node: node, conn: conn, cursor: ok.Cursor, closed: make(chan struct{})}
	go s.read(onFrame)
	go s.ping(time.Duration(max(5, ok.HeartbeatS)) * time.Second)
	return s, nil
}

func (s *sock) read(onFrame func(*sock, *frame, time.Time)) {
	defer close(s.closed)
	for {
		_, raw, err := s.conn.Read(context.Background())
		if err != nil {
			return
		}
		at := time.Now()
		var f frame
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		if f.Type == "health.check" {
			continue
		}
		if onFrame != nil {
			onFrame(s, &f, at)
		}
	}
}

// ping sends the client heartbeat, as the SDK does: a ping every heartbeat_s; the server closes a socket that sends
// no frame for 60 s. The first ping comes at a random point of the period, so the pings of many sockets spread out.
func (s *sock) ping(every time.Duration) {
	frame := []byte(`{"type":"ping"}`)
	t := time.NewTimer(time.Duration(rand.Int64N(int64(every))))
	defer t.Stop()
	for {
		select {
		case <-s.closed:
			return
		case <-t.C:
		}
		wctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = s.conn.Write(wctx, websocket.MessageText, frame)
		cancel()
		t.Reset(every)
	}
}

// dialAll opens one socket per user, user i on node i mod len(nodes), with at most 256 handshakes at a time.
func (e *env) dialAll(ctx context.Context, users []string, onFrame func(*sock, *frame, time.Time)) ([]*sock, error) {
	out := make([]*sock, len(users))
	idx := make([]int, len(users))
	for i := range idx {
		idx[i] = i
	}
	err := parallel(ctx, idx, 256, func(ctx context.Context, i int) error {
		s, err := e.dial(ctx, users[i], i%len(e.nodes), onFrame)
		out[i] = s
		return err
	})
	return out, err
}

// pace calls fn rate times per second for d, from workers goroutines, and returns the number of calls.
func pace(ctx context.Context, rate int, d time.Duration, workers int, fn func(context.Context, int)) int {
	jobs := make(chan int, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range jobs {
				fn(ctx, n)
			}
		}()
	}
	start := time.Now()
	n := 0
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for now := range tick.C {
		el := now.Sub(start)
		if el >= d || ctx.Err() != nil {
			break
		}
		for due := int(el.Seconds() * float64(rate)); n < due; n++ {
			jobs <- n
		}
	}
	close(jobs)
	wg.Wait()
	return n
}
