package app_test

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/fakes/web"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_FILE_006_URLEnrichment(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	fx, err := web.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fx.Close)
	n := startNode(t, f.Env, "all", func(s *app.Server) {
		s.Enricher.Guard = &outbound.Guard{Lookup: fx.Lookup, Dial: fx.Dial, RootCAs: fx.RootCAs()}
	})
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ben := connect(t, n, f.Acme, testkit.ID("ben"))

	send := func(text string) string {
		var m struct{ ID string }
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": text}).Decode(t, &m)
		return m.ID
	}
	docs := send("see https://docs.test/a.")
	ev := ben.waitFor("message.updated", 10*time.Second)
	msg := ev["message"].(map[string]any)
	p, _ := msg["preview"].(map[string]any)
	if msg["id"] != docs || p == nil || p["url"] != "https://docs.test/a" || p["title"] != "Docs page A" ||
		p["description"] != "What page A says." || p["image_url"] != "https://docs.test/a.png" || p["site_name"] != "Docs" {
		t.Fatalf("message.updated %v, want the docs.test preview", msg)
	}

	for _, u := range []string{"https://big.test/", "https://meta.test/", "https://rebind.test/"} {
		id := send("look " + u)
		time.Sleep(4 * time.Second) // longer than the fetch timeout
		var got map[string]any
		ana.must(http.StatusOK, "GET", "/v1/messages/"+id, nil).Decode(t, &got)
		if got["preview"] != nil {
			t.Fatalf("%s got a preview %v", u, got["preview"])
		}
	}
	for _, r := range fx.Requests() {
		if strings.HasPrefix(r, "meta.test") || strings.HasPrefix(r, "rebind.test") {
			t.Fatalf("the fixture server got %s: the guard let it through", r)
		}
	}
	// The guard connects to the IP it checked, never to a name that could resolve again.
	for _, a := range fx.Dialed() {
		host := a[:strings.LastIndex(a, ":")]
		if _, err := netip.ParseAddr(host); err != nil {
			t.Fatalf("the guard dialed %q, not an IP literal", a)
		}
	}
}

// SCN-SEC-002 covers every caller of the guard; this pins the address rules of SI-12.
func TestOutboundGuardAddresses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, allow := range []bool{false, true} {
		g := &outbound.Guard{AllowPrivate: allow}
		for addr, refusedWhenAllowed := range map[string]bool{
			"127.0.0.1": false, "10.0.0.5": false, "100.64.0.1": false, "169.254.10.1": false, "::1": false, "fd12::1": false,
			"169.254.169.254": true, "fd00:ec2::254": true, "::ffff:169.254.169.254": true, "64:ff9b::a9fe:a9fe": true, "0.0.0.0": true,
		} {
			_, err := g.Resolve(ctx, addr)
			want := !allow || refusedWhenAllowed
			if (err != nil) != want || (err != nil && !errors.Is(err, outbound.ErrRefused)) {
				t.Errorf("private allowed %v: %s gave %v, refused want %v", allow, addr, err, want)
			}
		}
		if _, err := g.Resolve(ctx, "93.184.215.14"); err != nil {
			t.Errorf("a public address was refused: %v", err)
		}
	}
}
