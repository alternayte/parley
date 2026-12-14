package app_test

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/fakes/idp"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_APP_005_JWKSMode(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	provider := idp.New()
	t.Cleanup(provider.Close)
	var skew atomic.Int64 // moves the JWKS cache clock forward
	n := startNode(t, f.Env, "all", func(s *app.Server) {
		s.Auth.JWKS.Guard.AllowPrivate = true
		s.Auth.JWKS.Now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
	})
	admin := dashboardClient(t, n, "ops@example.com", true)
	appPath := "/v1/apps/" + f.Acme.ID().String()

	r := admin.must(http.StatusOK, "POST", appPath+"/jwks/test", map[string]any{"url": provider.JWKSURL()}).JSON(t)
	if r["ok"] != true || len(r["kids"].([]any)) != 3 {
		t.Fatalf("jwks test: %v", r)
	}
	admin.must(http.StatusOK, "PATCH", appPath+"/settings", map[string]any{"jwks": map[string]any{
		"enabled": true, "url": provider.JWKSURL(), "issuer": "https://idp.acme.test", "audience": "parley-acme"}})

	ana := string(testkit.ID("ana"))
	claims := func(mut func(jwt.MapClaims)) jwt.MapClaims {
		now := time.Now()
		c := jwt.MapClaims{"sub": ana, "iss": "https://idp.acme.test", "aud": "parley-acme", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
		if mut != nil {
			mut(c)
		}
		return c
	}
	call := func(token string) int {
		return n.as(t, f.Acme, token).do("GET", "/v1/channels", nil).Status
	}

	t.Run("RS256, ES256 and EdDSA tokens with the right issuer and audience work", func(t *testing.T) {
		for _, kid := range []string{"rs1", "es1", "ed1"} {
			if got := call(idp.Sign(provider.Key(kid), claims(nil))); got != http.StatusOK {
				t.Fatalf("%s: %d", kid, got)
			}
		}
	})

	t.Run("wrong audience, wrong issuer and an HS256 user token get 401", func(t *testing.T) {
		for name, tok := range map[string]string{
			"audience": idp.Sign(provider.Key("rs1"), claims(func(c jwt.MapClaims) { c["aud"] = "someone-else" })),
			"issuer":   idp.Sign(provider.Key("rs1"), claims(func(c jwt.MapClaims) { c["iss"] = "https://evil.test" })),
		} {
			if got := call(tok); got != http.StatusUnauthorized {
				t.Fatalf("%s: %d", name, got)
			}
		}
		hs, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims(func(c jwt.MapClaims) { c["user_id"] = ana })).SignedString(f.Acme.Secret)
		if err != nil {
			t.Fatal(err)
		}
		if got := call(hs); got != http.StatusUnauthorized {
			t.Fatalf("HS256 user token: %d", got)
		}
	})

	t.Run("an unknown kid gets 401 after one refetch", func(t *testing.T) {
		skew.Store(int64(61 * time.Second)) // the last fetch is more than a minute old
		before := provider.Fetches()
		stranger := idp.NewRSAKey("rs-unknown")
		tok := idp.Sign(stranger, claims(nil))
		for range 3 {
			if got := call(tok); got != http.StatusUnauthorized {
				t.Fatalf("unknown kid: %d", got)
			}
		}
		if got := provider.Fetches() - before; got != 1 {
			t.Fatalf("%d refetches for an unknown kid within a minute, want 1", got)
		}
	})

	t.Run("an identity-provider token with server: true cannot call a server route", func(t *testing.T) {
		tok := idp.Sign(provider.Key("rs1"), claims(func(c jwt.MapClaims) { c["server"] = true }))
		if got := n.as(t, f.Acme, tok).do("POST", "/v1/users", map[string]any{"users": []map[string]any{{"id": "x1"}}}).Status; got != http.StatusForbidden {
			t.Fatalf("server route with an IdP token: %d", got)
		}
	})

	t.Run("an HS256 server token signed with the app secret still works", func(t *testing.T) {
		n.server(t, f.Acme).must(http.StatusOK, "POST", "/v1/users", map[string]any{"users": []map[string]any{{"id": "x2"}}})
	})

	t.Run("dev tokens are refused in JWKS mode", func(t *testing.T) {
		admin.must(http.StatusConflict, "POST", appPath+"/dev-tokens", map[string]any{"user_id": ana})
	})
}
