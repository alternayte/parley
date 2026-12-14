package app_test

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/fakes/web"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/testkit"
)

// TestSCN_SEC_002_OutboundGuardEveryCaller drives each caller of the outbound guard (webhook, before-send hook, URL
// enrichment, JWKS) at refused addresses, through the routes that operators use.
func TestSCN_SEC_002_OutboundGuardEveryCaller(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	fx, err := web.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fx.Close)
	guarded := func(allow bool) func(*app.Server) {
		return func(s *app.Server) {
			g := func() *outbound.Guard {
				return &outbound.Guard{AllowPrivate: allow, Lookup: fx.Lookup, Dial: fx.Dial, RootCAs: fx.RootCAs()}
			}
			s.Enricher.Guard, s.Deliverer.Guard, s.Hooks.Guard, s.Auth.JWKS.Guard = g(), g(), g(), g()
		}
	}
	deny := startNode(t, f.Env, "all", guarded(false))
	allow := startNode(t, f.Env, "all", guarded(true))
	admin := dashboardClient(t, deny, "ops@example.com", true)
	deny.server(t, f.Acme).must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})

	type result struct {
		OK     bool   `json:"ok"`
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	// call drives one caller at a URL and returns the error text of its result.
	callers := map[string]func(n *node, url string) string{
		"webhook": func(n *node, url string) string {
			srv := n.server(t, f.Acme)
			h := createHook(t, srv, url, map[string]any{})
			var r result
			srv.must(http.StatusOK, "POST", "/v1/webhooks/"+h.ID+"/test", nil).Decode(t, &r)
			srv.must(http.StatusNoContent, "DELETE", "/v1/webhooks/"+h.ID, nil)
			if r.OK {
				return ""
			}
			return r.Error
		},
		"hook": func(n *node, url string) string {
			srv := n.server(t, f.Acme)
			var put struct {
				Secret string `json:"secret"`
			}
			srv.must(http.StatusOK, "PUT", "/v1/channel-types/messaging/hook", map[string]any{"url": url}).Decode(t, &put)
			if put.Secret != "" {
				testkit.Secret("hook secret", put.Secret)
			}
			var r result
			srv.must(http.StatusOK, "POST", "/v1/channel-types/messaging/hook/test", nil).Decode(t, &r)
			srv.must(http.StatusNoContent, "DELETE", "/v1/channel-types/messaging/hook", nil)
			if r.OK {
				return ""
			}
			return r.Error
		},
		"jwks": func(n *node, url string) string {
			c := admin
			if n != deny {
				// The session cookie of the shared database works on the second node too (cookies ignore the port).
				c = &client{t: t, base: n.URL, header: http.Header{"Origin": {n.URL}}, http: admin.http}
			}
			var r result
			c.must(http.StatusOK, "POST", "/v1/apps/"+f.Acme.ID().String()+"/jwks/test", map[string]any{"url": url}).Decode(t, &r)
			if r.OK {
				return ""
			}
			return r.Detail
		},
		"smtp": func(n *node, raw string) string {
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			port := 80
			if p := u.Port(); p != "" {
				port, _ = strconv.Atoi(p)
			}
			srv := n.server(t, f.Acme)
			r := srv.do("PUT", "/v1/email-settings", map[string]any{"host": u.Hostname(), "port": port, "tls": "none", "from": "chat@acme.test"})
			if r.Status != http.StatusOK {
				return r.JSON(t)["detail"].(string)
			}
			var res result
			srv.must(http.StatusOK, "POST", "/v1/email-settings/test", map[string]any{"to": "ops@acme.test"}).Decode(t, &res)
			srv.must(http.StatusNoContent, "DELETE", "/v1/email-settings", nil)
			if res.OK {
				return ""
			}
			return res.Error
		},
		"enrichment": func(n *node, url string) string {
			before := len(fx.Dialed())
			n.user(t, f.Acme, testkit.ID("ana")).must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "see " + url})
			time.Sleep(3 * time.Second) // the fetch ends or fails within its timeout
			for _, d := range fx.Dialed()[before:] {
				return "dialed " + d
			}
			return "not dialed"
		},
	}
	refused := []string{"http://127.0.0.1:9/x", "http://10.0.0.5/x", "http://169.254.169.254/latest/meta-data/", "http://100.64.0.1/x", "https://rebind.test/x"}

	for name, call := range callers {
		t.Run(name+" refuses every private, metadata and rebinding address", func(t *testing.T) {
			before := len(fx.Dialed())
			for _, u := range refused {
				got := call(deny, u)
				if name != "enrichment" && !strings.Contains(got, "refused") {
					t.Fatalf("%s: %q, want a refusal by the outbound guard", u, got)
				}
			}
			if d := fx.Dialed()[before:]; len(d) != 0 {
				t.Fatalf("the guard dialed %v", d)
			}
		})
	}

	for name, call := range callers {
		t.Run(name+" with private networks allowed reaches 10.0.0.5 and still refuses the metadata address", func(t *testing.T) {
			before := len(fx.Dialed())
			got := call(allow, "http://10.0.0.5/allowed")
			if strings.Contains(got, "refused the address") {
				t.Fatalf("10.0.0.5 refused with private networks allowed: %q", got)
			}
			if !slices.Contains(fx.Dialed()[before:], "10.0.0.5:80") {
				t.Fatalf("10.0.0.5 was not dialed: %v (%q)", fx.Dialed()[before:], got)
			}
			before = len(fx.Dialed())
			got = call(allow, "http://169.254.169.254/latest/user-data/")
			if name != "enrichment" && !strings.Contains(got, "metadata") {
				t.Fatalf("the metadata address: %q", got)
			}
			if d := fx.Dialed()[before:]; len(d) != 0 {
				t.Fatalf("the guard dialed %v", d)
			}
		})
	}
}
