package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/db"
	jobs "github.com/alternayte/parley/internal/jobs"
	"github.com/alternayte/parley/internal/testkit"
)

// dashboardClient signs in a dashboard account and keeps its session cookie.
func dashboardClient(t *testing.T, n *node, email string, instanceAdmin bool) *client {
	t.Helper()
	testkit.Secret("dashboard password", "correct horse battery staple")
	ctx := context.Background()
	id, err := n.S.Accounts.CreateAccount(ctx, email, "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if instanceAdmin {
		if err := dashboard.Grant(ctx, n.S.DB, id, nil, dashboard.RoleInstanceAdmin, "test"); err != nil {
			t.Fatal(err)
		}
	}
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, base: n.URL, header: http.Header{"Origin": {n.URL}}, http: &http.Client{Jar: jar}}
	c.must(http.StatusOK, "POST", "/auth/sign-in/email", map[string]string{"email": email, "password": "correct horse battery staple"})
	return c
}

func checkProblem(t *testing.T, r response, status int, code string) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("status %d, want %d: %s", r.Status, status, r.Body)
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/problem+json") {
		t.Fatalf("content type %q, want application/problem+json: %s", ct, r.Body)
	}
	p := r.JSON(t)
	if p["code"] != code {
		t.Fatalf("code %v, want %s: %s", p["code"], code, r.Body)
	}
	doc, err := os.ReadFile("../../docs/problems.md")
	if err != nil {
		t.Fatal(err)
	}
	typ, _ := p["type"].(string)
	if typ == "" || !strings.Contains(string(doc), "`"+typ+"`") {
		t.Fatalf("type %q is not listed in docs/problems.md", typ)
	}
	if na, _ := p["next_action"].(string); na == "" {
		t.Fatalf("no next_action: %s", r.Body)
	}
}

func TestSCN_AGT_007_ProblemsOnEveryRouteGroup(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	anon := &client{t: t, base: n.URL, header: http.Header{}}
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})

	// Users.
	many := make([]map[string]string, 101)
	for i := range many {
		many[i] = map[string]string{"id": fmt.Sprintf("u%d", i)}
	}
	checkProblem(t, srv.do("POST", "/v1/users", map[string]any{"users": many}), 400, "validation_failed")
	checkProblem(t, ana.do("POST", "/v1/users", map[string]any{"users": []map[string]string{{"id": "x"}}}), 403, "forbidden")
	checkProblem(t, srv.do("GET", "/v1/users/nobody", nil), 404, "not_found")
	checkProblem(t, anon.do("GET", "/v1/users/nobody", nil), 401, "unauthenticated")

	// Channel types.
	checkProblem(t, srv.do("POST", "/v1/channel-types", map[string]any{"name": "Bad Name"}), 400, "validation_failed")
	checkProblem(t, ana.do("POST", "/v1/channel-types", map[string]any{"name": "team"}), 403, "forbidden")
	checkProblem(t, srv.do("POST", "/v1/channel-types", map[string]any{"name": "messaging"}), 409, "channel_type_exists")
	checkProblem(t, srv.do("DELETE", "/v1/channel-types/messaging", nil), 409, "channel_type_in_use")
	checkProblem(t, srv.do("GET", "/v1/channel-types/nope", nil), 404, "not_found")

	// Channels.
	checkProblem(t, srv.do("POST", "/v1/channels", map[string]any{"type": "messaging", "id": "has space"}), 400, "validation_failed")
	checkProblem(t, ana.do("DELETE", "/v1/channels/messaging/t1", nil), 403, "forbidden")
	checkProblem(t, ana.do("GET", "/v1/channels/messaging/nope", nil), 404, "not_found")
	srv.must(http.StatusOK, "PATCH", "/v1/channels/messaging/t1", map[string]any{"frozen": true})
	checkProblem(t, ana.do("POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "x"}), 403, "channel_frozen")
	srv.must(http.StatusOK, "PATCH", "/v1/channels/messaging/t1", map[string]any{"frozen": false})

	// Messages.
	var m struct{ ID string }
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "hi"}).Decode(t, &m)
	checkProblem(t, ana.do("GET", "/v1/channels/messaging/t1/messages?limit=101", nil), 400, "validation_failed")
	checkProblem(t, n.user(t, f.Acme, testkit.ID("ben")).do("PATCH", "/v1/messages/"+m.ID, map[string]any{"text": "mine now"}), 403, "forbidden")
	checkProblem(t, ana.do("GET", "/v1/messages/"+uuid.NewString(), nil), 404, "not_found")

	// Dashboard.
	admin := dashboardClient(t, n, "admin@example.test", true)
	checkProblem(t, admin.do("POST", "/v1/apps", map[string]any{"name": ""}), 400, "validation_failed")
	var created struct {
		App struct{ ID string }
	}
	admin.must(http.StatusCreated, "POST", "/v1/apps", map[string]any{"name": "Demo"}).Decode(t, &created)
	admin.must(http.StatusCreated, "POST", "/v1/apps/"+created.App.ID+"/secrets", nil)
	checkProblem(t, admin.do("POST", "/v1/apps/"+created.App.ID+"/secrets", nil), 409, "too_many_secrets")
	checkProblem(t, admin.do("GET", "/v1/apps/"+uuid.NewString(), nil), 404, "not_found")
	checkProblem(t, srv.do("POST", "/v1/apps", map[string]any{"name": "x"}), 403, "forbidden")

	// Unknown routes and the sign-up block are problems too.
	checkProblem(t, anon.do("GET", "/v1/nothing-here", nil), 404, "not_found")
	checkProblem(t, anon.do("POST", "/auth/sign-up/email", map[string]string{"email": "a@example.test", "password": "long enough password"}), 404, "not_found")
}

func TestSCN_APP_003_ServerTokenScope(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/users", map[string]any{"users": []map[string]string{{"id": "zed", "name": "Zed"}}})
	srv.must(http.StatusOK, "PATCH", "/v1/users/zed", map[string]any{"name": "Zed Two"})
	srv.must(http.StatusOK, "GET", "/v1/users/zed", nil)
	srv.must(http.StatusOK, "GET", "/v1/channel-types", nil)
	srv.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": "team"})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "team", "id": "t1", "members": members("ana", "ben")})
	srv.must(http.StatusOK, "POST", "/v1/channels/team/t1/messages", map[string]any{"text": "as ana", "user_id": string(testkit.ID("ana"))})
	srv.must(http.StatusOK, "POST", "/v1/channels/team/t1/messages", map[string]any{"text": "system", "system": true})
	srv.must(http.StatusOK, "GET", "/v1/channels/team/t1/messages", nil)
	srv.must(http.StatusOK, "POST", "/v1/channels/team/t1/members", map[string]any{"members": members("eve")})
	srv.must(http.StatusOK, "PATCH", "/v1/channels/team/t1/members/"+string(testkit.ID("eve")), map[string]any{"channel_role": "moderator"})
	srv.must(http.StatusNoContent, "DELETE", "/v1/channels/team/t1/members/"+string(testkit.ID("eve")), nil)
	srv.must(http.StatusOK, "GET", "/v1/channels", nil)
	srv.must(http.StatusOK, "POST", "/v1/users/zed/deactivate", nil)
	srv.must(http.StatusOK, "POST", "/v1/users/zed/reactivate", nil)
	srv.must(http.StatusOK, "POST", "/v1/users/zed/revoke-tokens", nil)
	srv.must(http.StatusNoContent, "POST", "/v1/channels/team/t1/truncate", nil)
	srv.must(http.StatusNoContent, "DELETE", "/v1/channels/team/t1", nil)

	// acme's server token with other's API key.
	crossed := *srv
	crossed.apiKey = f.Other.APIKey
	checkProblem(t, crossed.do("GET", "/v1/channel-types", nil), 401, "unauthenticated")

	// other's server token sees nothing of acme.
	osrv := n.server(t, f.Other)
	checkProblem(t, osrv.do("GET", "/v1/users/"+string(testkit.ID("ana")), nil), 404, "not_found")
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "secret", "members": members("ana")})
	checkProblem(t, osrv.do("GET", "/v1/channels/messaging/secret", nil), 404, "not_found")
	var list struct {
		Channels []struct{ Channel struct{ CID string } }
	}
	osrv.must(http.StatusOK, "GET", "/v1/channels", nil).Decode(t, &list)
	for _, c := range list.Channels {
		if c.Channel.CID == "messaging:secret" {
			t.Fatal("other's server token lists an acme channel")
		}
	}
}

func TestSCN_APP_009_AllowedOrigins(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	if _, err := f.Apps.UpdateSettings(context.Background(), f.Acme.ID(),
		map[string]json.RawMessage{"allowed_origins": json.RawMessage(`["http://localhost:5173"]`)}, "test"); err != nil {
		t.Fatal(err)
	}
	ana := n.user(t, f.Acme, testkit.ID("ana"))

	ana.header.Set("Origin", "http://localhost:5173")
	r := ana.must(http.StatusOK, "GET", "/v1/me", nil)
	if r.Header.Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Fatalf("allowed origin got no CORS header: %v", r.Header)
	}
	ana.header.Set("Origin", "http://evil.localhost")
	r = ana.do("GET", "/v1/me", nil)
	checkProblem(t, r, 403, "forbidden")
	if r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("a refused origin got a CORS header")
	}
	ana.header.Del("Origin")
	ana.must(http.StatusOK, "GET", "/v1/me", nil) // a server SDK sends no Origin

	tok := ana.token
	evil := dialSocket(t, n, "http://evil.localhost")
	evil.send(map[string]string{"type": "auth", "api_key": f.Acme.APIKey, "token": tok})
	if code := evil.closeCode(3 * time.Second); code != 4003 {
		t.Fatalf("socket from a refused origin: close code %d, want 4003", code)
	}
	good := dialSocket(t, n, "http://localhost:5173")
	good.send(map[string]string{"type": "auth", "api_key": f.Acme.APIKey, "token": tok})
	if fr := good.next(3 * time.Second); fr["type"] != "connection.ok" {
		t.Fatalf("socket from the allowed origin got %v", fr)
	}
}

func TestSCN_CHAT_002_ChannelTypeConfig(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "api", nil)
	srv := n.server(t, f.Acme)
	var defaults map[string]any
	srv.must(http.StatusOK, "GET", "/v1/channel-types-defaults", nil).Decode(t, &defaults)
	delete(defaults, "$schema")
	defaults["max_message_length"] = 100
	defaults["features"].(map[string]any)["reactions"] = false
	srv.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": "short", "config": defaults})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "short", "id": "s1", "members": members("ana")})
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ana.must(http.StatusOK, "POST", "/v1/channels/short/s1/messages", map[string]any{"text": strings.Repeat("a", 100)})
	r := ana.do("POST", "/v1/channels/short/s1/messages", map[string]any{"text": strings.Repeat("a", 101)})
	checkProblem(t, r, 400, "message_too_long")
	if d, _ := r.JSON(t)["detail"].(string); !strings.Contains(d, "100") {
		t.Fatalf("the error does not name the limit: %q", d)
	}
	var sent struct{ ID string }
	ana.must(http.StatusOK, "POST", "/v1/channels/short/s1/messages", map[string]any{"text": "hi"}).Decode(t, &sent)
	checkProblem(t, ana.do("POST", "/v1/messages/"+sent.ID+"/reactions", map[string]any{"type": "like"}), 403, "forbidden")
}

type channelItem struct {
	Channel struct {
		CID string `json:"cid"`
	} `json:"channel"`
	UnreadCount int `json:"unread_count"`
	LastMessage *struct {
		Text string `json:"text"`
	} `json:"last_message"`
	Membership *struct {
		Muted bool `json:"muted"`
	} `json:"membership"`
}

type historyPage struct {
	Items []struct {
		Type    string `json:"type"`
		Seq     int64  `json:"seq"`
		Message *struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"message"`
	} `json:"items"`
}

type channelPage struct {
	Channels   []channelItem `json:"channels"`
	NextCursor string        `json:"next_cursor"`
}

func TestSCN_CHAT_009_UnreadCountsAndRead(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "muted", "members": members("ana", "ben")})
	anaSock := connect(t, n, f.Acme, testkit.ID("ana"))
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ben := n.user(t, f.Acme, testkit.ID("ben"))

	ben.must(http.StatusNoContent, "POST", "/v1/mutes", map[string]any{"cid": "messaging:muted", "expiration": 3600})

	for i := range 5 {
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": fmt.Sprintf("m%d", i)})
	}
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "quiet", "silent": true})
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/muted/messages", map[string]any{"text": "muted"})

	deadline := time.Now().Add(time.Second)
	var item channelItem
	var me struct {
		Total int `json:"total_unread_count"`
	}
	for {
		ben.must(http.StatusOK, "GET", "/v1/channels/messaging/t1", nil).Decode(t, &item)
		ben.must(http.StatusOK, "GET", "/v1/me", nil).Decode(t, &me)
		if item.UnreadCount == 5 && me.Total == 5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 1 s: channel unread %d, total %d, want 5 and 5", item.UnreadCount, me.Total)
		}
		time.Sleep(20 * time.Millisecond)
	}

	var read struct {
		Total int `json:"total_unread_count"`
	}
	ben.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/read", map[string]any{}).Decode(t, &read)
	ben.must(http.StatusOK, "GET", "/v1/channels/messaging/t1", nil).Decode(t, &item)
	if item.UnreadCount != 0 || read.Total != 0 {
		t.Fatalf("after read: channel unread %d, total %d, want 0 and 0", item.UnreadCount, read.Total)
	}
	fr := anaSock.waitFor("message.read", 2*time.Second)
	if u := fr["user"].(map[string]any); u["id"] != "ben" {
		t.Fatalf("message.read names %v, want ben", u["id"])
	}
}

func TestSCN_CHAT_013_ChannelList(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": "team"})
	for i := range 120 {
		typ := "messaging"
		if i%3 == 0 {
			typ = "team"
		}
		custom := map[string]any{"topic": "other"}
		if i%4 == 0 {
			custom["topic"] = "billing"
		}
		srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": typ, "id": fmt.Sprintf("c%03d", i), "custom": custom, "members": members("ana", "ben")})
	}
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	unread := map[string]int{}
	for i := 0; i < 120; i += 10 {
		typ := "messaging"
		if i%3 == 0 {
			typ = "team"
		}
		cid := fmt.Sprintf("%s:c%03d", typ, i)
		count := 1 + i/40
		for range count {
			ben.must(http.StatusOK, "POST", fmt.Sprintf("/v1/channels/%s/c%03d/messages", typ, i), map[string]any{"text": "x"})
		}
		unread[cid] = count
	}
	// Wait for the dispatcher.
	deadline := time.Now().Add(3 * time.Second)
	for {
		var me struct {
			Total int `json:"total_unread_count"`
		}
		ana.must(http.StatusOK, "GET", "/v1/me", nil).Decode(t, &me)
		want := 0
		for _, c := range unread {
			want += c
		}
		if me.Total == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("total unread %d, want %d", me.Total, want)
		}
		time.Sleep(20 * time.Millisecond)
	}

	all := func(query string) []channelItem {
		var out []channelItem
		seen := map[string]bool{}
		cursor := ""
		for {
			q := query + "&limit=17"
			if cursor != "" {
				q += "&cursor=" + cursor
			}
			var p channelPage
			ana.must(http.StatusOK, "GET", "/v1/channels?"+strings.TrimPrefix(q, "&"), nil).Decode(t, &p)
			for _, it := range p.Channels {
				if seen[it.Channel.CID] {
					t.Fatalf("%s: %s repeats across pages", query, it.Channel.CID)
				}
				seen[it.Channel.CID] = true
				out = append(out, it)
			}
			if p.NextCursor == "" {
				return out
			}
			cursor = p.NextCursor
		}
	}

	if got := all(""); len(got) != 120 {
		t.Fatalf("all channels: %d, want 120", len(got))
	}
	if got := all("type=team"); len(got) != 40 {
		t.Fatalf("type=team: %d, want 40", len(got))
	}
	got := all("has_unread=true")
	if len(got) != len(unread) {
		t.Fatalf("has_unread: %d, want %d", len(got), len(unread))
	}
	for _, it := range got {
		if unread[it.Channel.CID] != it.UnreadCount {
			t.Fatalf("%s unread %d, want %d", it.Channel.CID, it.UnreadCount, unread[it.Channel.CID])
		}
	}
	if got := all(`custom={"topic":"billing"}`); len(got) != 30 {
		t.Fatalf("custom topic billing: %d, want 30", len(got))
	}
	byUnread := all("sort=unread_count")
	counts := make([]int, len(byUnread))
	for i, it := range byUnread {
		counts[i] = it.UnreadCount
	}
	if !slices.IsSortedFunc(counts, func(a, b int) int { return b - a }) {
		t.Fatalf("sort=unread_count is not descending: %v", counts)
	}
	byVisible := all("sort=last_visible_at")
	if len(byVisible) != 120 {
		t.Fatalf("sort=last_visible_at: %d, want 120", len(byVisible))
	}
	// The newest message went to the last channel that got one.
	if byVisible[0].Channel.CID != "messaging:c110" {
		t.Fatalf("sort=last_visible_at starts with %s, want messaging:c110", byVisible[0].Channel.CID)
	}
}

func TestSCN_CORE_003_HealthReadyMetrics(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	anon := &client{t: t, base: n.URL, header: http.Header{}}
	anon.must(http.StatusOK, "GET", "/healthz", nil)
	anon.must(http.StatusOK, "GET", "/readyz", nil)
	metrics := string(anon.must(http.StatusOK, "GET", "/metrics", nil).Body)
	for _, fam := range []string{"parley_connections", "parley_events_sent_total", "parley_send_latency_seconds", "parley_fanout_lag_seconds",
		"parley_resolver_seconds", "parley_outbox_rows_total", "parley_deliver_results_total", "parley_hook_latency_seconds",
		"parley_hook_failures_total", "parley_scrub_results_total", "parley_job_runs_total"} {
		if !strings.Contains(metrics, "# TYPE "+fam+" ") {
			t.Errorf("/metrics has no family %s", fam)
		}
	}
	f.DBT.Admin(t, `DROP TABLE queuebox.inbox CASCADE`)
	r := anon.do("GET", "/readyz", nil)
	if r.Status != http.StatusServiceUnavailable || !strings.Contains(string(r.Body), "QueueBox") {
		t.Fatalf("/readyz without QueueBox tables: %d %s", r.Status, r.Body)
	}
}

func TestAdminResetPasswordLink(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "api", nil)
	_ = dashboardClient(t, n, "ops@example.test", true)

	ctx := context.Background()
	capture := dashboard.NewLinkCapture()
	dsn, _ := db.WithSchema(f.DBT.AppDSN)
	acc, err := dashboard.Open(ctx, dashboard.Options{DSN: dsn, PublicURL: n.S.Config.PublicURL, Sender: capture})
	if err != nil {
		t.Fatal(err)
	}
	defer acc.Close()
	link, err := acc.ResetLink(ctx, capture, n.S.Config.PublicURL, "ops@example.test")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil || u.Path != "/reset-password" || u.Query().Get("token") == "" {
		t.Fatalf("reset link %q", link)
	}
	resetJar, _ := cookiejar.New(nil)
	c := &client{t: t, base: n.URL, header: http.Header{"Origin": {n.URL}}, http: &http.Client{Jar: resetJar}}
	c.must(http.StatusOK, "POST", "/auth/password/reset", map[string]string{"token": u.Query().Get("token"), "password": "a brand new long password"})
	c.must(http.StatusOK, "POST", "/auth/sign-in/email", map[string]string{"email": "ops@example.test", "password": "a brand new long password"})
}

func TestCORSPreflight(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "api", nil)
	req, _ := http.NewRequest(http.MethodOptions, n.URL+"/v1/me", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Access-Control-Request-Method", "GET")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Origin") != "http://localhost:5173" ||
		!strings.Contains(res.Header.Get("Access-Control-Allow-Headers"), "Parley-Api-Key") {
		t.Fatalf("preflight: %d %v", res.StatusCode, res.Header)
	}
}

func TestClientChannelCreationContacts(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "api", nil)
	set := func(v string) {
		if _, err := f.Apps.UpdateSettings(context.Background(), f.Acme.ID(),
			map[string]json.RawMessage{"client_channel_creation": json.RawMessage(`"` + v + `"`)}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	srv := n.server(t, f.Acme)
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	create := func(c *client, id string, who ...string) response {
		return c.do("POST", "/v1/channels", map[string]any{"type": "messaging", "id": id, "members": members(who...)})
	}

	set("off")
	checkProblem(t, create(ana, "off1", "ana", "ben"), 403, "forbidden")

	set("contacts")
	checkProblem(t, create(ana, "c1", "ana", "ben"), 403, "not_contact")

	var list struct {
		Contacts []struct {
			ID string `json:"id"`
		} `json:"contacts"`
	}
	path := "/v1/users/" + string(testkit.ID("ana")) + "/contacts"
	srv.must(http.StatusOK, "PUT", path, map[string]any{"user_ids": []string{string(testkit.ID("ben")), string(testkit.ID("ben"))}}).Decode(t, &list)
	if len(list.Contacts) != 1 || list.Contacts[0].ID != string(testkit.ID("ben")) {
		t.Fatalf("contacts after PUT: %+v", list)
	}
	srv.must(http.StatusOK, "GET", path, nil).Decode(t, &list)
	if len(list.Contacts) != 1 {
		t.Fatalf("contacts after GET: %+v", list)
	}
	checkProblem(t, ana.do("GET", path, nil), 403, "forbidden")
	checkProblem(t, srv.do("PUT", path, map[string]any{"user_ids": []string{"nobody-here"}}), 400, "validation_failed")
	checkProblem(t, srv.do("PUT", path, map[string]any{"user_ids": []string{string(testkit.ID("ana"))}}), 400, "validation_failed")

	if r := create(ana, "c1", "ana", "ben"); r.Status != http.StatusOK {
		t.Fatalf("channel with a contact: %d %s", r.Status, r.Body)
	}
	checkProblem(t, create(ana, "c2", "ana", "ben", "rae"), 403, "not_contact")
	checkProblem(t, create(ben, "c3", "ben", "ana"), 403, "not_contact") // the list is one-way

	srv.must(http.StatusOK, "PUT", path, map[string]any{"user_ids": []string{}})
	checkProblem(t, create(ana, "c4", "ana", "ben"), 403, "not_contact")

	set("any")
	if r := create(ben, "c5", "ben", "ana"); r.Status != http.StatusOK {
		t.Fatalf("channel under any: %d %s", r.Status, r.Body)
	}
}

// SCN-APP-001 checks HttpOnly and SameSite on the Compose stack over HTTP. This checks Secure behind HTTPS.
func TestDashboardCookieSecureOnHTTPS(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	ctx := context.Background()
	srv := httptest.NewUnstartedServer(nil)
	public := "https://" + srv.Listener.Addr().String()
	s, err := app.New(ctx, app.Config{DatabaseURL: f.DBT.AppDSN, MasterKey: base64.StdEncoding.EncodeToString(f.Master),
		PublicURL: public, Role: "api", DispatchPartitions: 4, Storage: "disk:" + t.TempDir()}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	srv.Config.Handler = s.Handler()
	srv.StartTLS()
	t.Cleanup(srv.Close)
	if _, err := s.Accounts.CreateAccount(ctx, "secure@example.com", "correct horse battery staple"); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("POST", srv.URL+"/auth/sign-in/email",
		strings.NewReader(`{"email":"secure@example.com","password":"correct horse battery staple"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", public)
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("sign-in: %d", res.StatusCode)
	}
	var session *http.Cookie
	for _, c := range res.Cookies() {
		if c.Name == "parley.session" {
			session = c
		}
	}
	if session == nil || !session.Secure || !session.HttpOnly || session.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie over HTTPS: %+v", session)
	}
}

func TestSCN_APP_007_RateLimits(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", func(s *app.Server) { s.Limits = auth.NewLimiter() })
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ben := n.user(t, f.Acme, testkit.ID("ben"))

	// 20 sends per 10 s: a burst of 20 passes, and a faster sender gets 429 soon after.
	limited := response{}
	for i := range 30 {
		r := ana.do("POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": fmt.Sprintf("m%d", i)})
		if r.Status == http.StatusTooManyRequests {
			if i < 20 {
				t.Fatalf("send %d got 429, want at least 20 sends to pass", i+1)
			}
			limited = r
			break
		}
	}
	checkProblem(t, limited, http.StatusTooManyRequests, "rate_limited")
	if ra, err := strconv.Atoi(limited.Header.Get("Retry-After")); err != nil || ra < 1 || ra > 10 {
		t.Fatalf("Retry-After %q, want 1 to 10 seconds", limited.Header.Get("Retry-After"))
	}
	ben.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "ben is not limited"})
	ana.must(http.StatusOK, "GET", "/v1/channels/messaging/t1/messages", nil) // reads use the separate client limit

	// Unauthenticated requests per IP: 30 per minute.
	anon := n.as(t, f.Acme, "")
	var last response
	for range 31 {
		last = anon.do("GET", "/v1/me", nil)
	}
	checkProblem(t, last, http.StatusTooManyRequests, "rate_limited")
	srv.must(http.StatusOK, "GET", "/v1/channels/messaging/t1", nil)
}

func TestSCN_APP_008_IdempotencyKey(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.header.Set("Idempotency-Key", "k1")
	body := map[string]any{"users": []map[string]any{{"id": "idem-1", "name": "First"}}}
	first := srv.must(http.StatusOK, "POST", "/v1/users", body)
	// A change between the two calls: a repeat must not apply the upsert again.
	n.server(t, f.Acme).must(http.StatusOK, "PATCH", "/v1/users/idem-1", map[string]any{"name": "Changed"})
	second := srv.must(http.StatusOK, "POST", "/v1/users", body)
	if !bytes.Equal(first.Body, second.Body) || second.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("the repeat answered %s, want the stored %s", second.Body, first.Body)
	}
	var u struct {
		Name string `json:"name"`
	}
	n.server(t, f.Acme).must(http.StatusOK, "GET", "/v1/users/idem-1", nil).Decode(t, &u)
	if u.Name != "Changed" {
		t.Fatalf("the repeat changed the user again: name %q", u.Name)
	}
	r := srv.do("POST", "/v1/users", map[string]any{"users": []map[string]any{{"id": "idem-2"}}})
	checkProblem(t, r, http.StatusUnprocessableEntity, "idempotency_reuse")
	// Keys belong to one app.
	o := n.server(t, f.Other)
	o.header.Set("Idempotency-Key", "k1")
	o.must(http.StatusOK, "POST", "/v1/users", map[string]any{"users": []map[string]any{{"id": "idem-other"}}})
}

// SCN-OPS-003 checks two nodes on the Compose stack; this pins that concurrent claims run a job once per period.
func TestJobClaimOncePerPeriod(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			err := f.DB.InInstance(context.Background(), func(ctx context.Context) error {
				ok, err := jobs.Claim(ctx, "claim-test", time.Hour)
				if ok {
					wins.Add(1)
				}
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d claims won, want 1", wins.Load())
	}
	// A failed run rolls back its claim, so the job is due again.
	_ = f.DB.InInstance(context.Background(), func(ctx context.Context) error {
		if ok, _ := jobs.Claim(ctx, "claim-fail", time.Hour); !ok {
			t.Fatal("first claim of claim-fail lost")
		}
		return errors.New("the job failed")
	})
	_ = f.DB.InInstance(context.Background(), func(ctx context.Context) error {
		if ok, _ := jobs.Claim(ctx, "claim-fail", time.Hour); !ok {
			t.Fatal("a failed run kept its claim")
		}
		return nil
	})
}
