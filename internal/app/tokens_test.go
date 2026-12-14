package app_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_AGT_002_AccessTokens(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	admin := dashboardClient(t, n, "ops@example.com", true)
	conn := dbtest.Conn(t, f.DBT.AdminDSN)
	ctx := context.Background()

	create := func(body map[string]any) (string, string) {
		t.Helper()
		var out struct {
			Token struct {
				ID string `json:"id"`
			} `json:"token"`
			Secret string `json:"secret"`
		}
		admin.must(http.StatusCreated, "POST", "/v1/tokens", body).Decode(t, &out)
		if !strings.HasPrefix(out.Secret, "pk_") {
			t.Fatalf("secret %q", out.Secret)
		}
		testkit.Secret("access token", out.Secret)
		return out.Token.ID, out.Secret
	}
	withToken := func(secret string) *client { return &client{t: t, base: n.URL, token: secret, header: http.Header{}} }

	readID, read := create(map[string]any{"name": "ci-reader", "kind": "ci", "scopes": []string{"read"}, "app_id": f.Acme.ID().String()})
	_, inst := create(map[string]any{"name": "ops-agent", "kind": "agent", "scopes": []string{"admin"}})

	t.Run("an app read token lists acme channel types but cannot change them or see other", func(t *testing.T) {
		c := withToken(read)
		c.must(http.StatusOK, "GET", "/v1/channel-types", nil)
		c.must(http.StatusForbidden, "POST", "/v1/channel-types", map[string]any{"name": "support"})
		other := &client{t: t, base: n.URL, token: read, apiKey: f.Other.APIKey, header: http.Header{}}
		if got := other.do("GET", "/v1/channel-types", nil).Status; got != http.StatusForbidden && got != http.StatusNotFound {
			t.Fatalf("other with an acme token: %d", got)
		}
		c.must(http.StatusNotFound, "GET", "/v1/apps/"+f.Other.ID().String(), nil)
		var apps struct {
			Apps []struct {
				ID string `json:"id"`
			} `json:"apps"`
		}
		c.must(http.StatusOK, "GET", "/v1/apps", nil).Decode(t, &apps)
		if len(apps.Apps) != 1 || apps.Apps[0].ID != f.Acme.ID().String() {
			t.Fatalf("apps of an acme token: %+v", apps)
		}
		c.must(http.StatusForbidden, "POST", "/v1/apps", map[string]any{"name": "nope"})
	})

	t.Run("an instance admin token creates an app", func(t *testing.T) {
		withToken(inst).must(http.StatusCreated, "POST", "/v1/apps", map[string]any{"name": "made-by-agent"})
	})

	t.Run("an expired or revoked token gets 401", func(t *testing.T) {
		expID, expired := create(map[string]any{"name": "short", "scopes": []string{"read"}, "app_id": f.Acme.ID().String()})
		if _, err := conn.Exec(ctx, `UPDATE parley.access_tokens SET expires_at = now() - interval '1 minute' WHERE id = $1`, expID); err != nil {
			t.Fatal(err)
		}
		withToken(expired).must(http.StatusUnauthorized, "GET", "/v1/channel-types", nil)
		admin.must(http.StatusNoContent, "DELETE", "/v1/tokens/"+readID, nil)
		withToken(read).must(http.StatusUnauthorized, "GET", "/v1/channel-types", nil)
	})

	t.Run("the database holds only the hash", func(t *testing.T) {
		for _, secret := range []string{read, inst} {
			var c int
			if err := conn.QueryRow(ctx, `SELECT count(*) FROM parley.access_tokens t WHERE t::text LIKE '%' || $1 || '%'`, secret[3:]).Scan(&c); err != nil {
				t.Fatal(err)
			}
			if c != 0 {
				t.Fatal("a token secret is stored in access_tokens")
			}
			if err := conn.QueryRow(ctx, `SELECT count(*) FROM parley.audit_log a WHERE a::text LIKE '%' || $1 || '%'`, secret[3:]).Scan(&c); err != nil {
				t.Fatal(err)
			}
			if c != 0 {
				t.Fatal("a token secret is in the audit log")
			}
		}
	})

	t.Run("each call writes an audit row with the token name", func(t *testing.T) {
		rows, err := conn.Query(ctx, `SELECT actor_id, target, (details->>'status')::int FROM parley.audit_log WHERE actor_kind = 'token' AND action = 'token.call' ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		calls := map[string][]string{}
		for rows.Next() {
			var name, op string
			var status int
			if err := rows.Scan(&name, &op, &status); err != nil {
				t.Fatal(err)
			}
			calls[name] = append(calls[name], op)
		}
		// ci-reader: listChannelTypes, createChannelType (refused), listChannelTypes as other (refused before the
		// app is known: no app, still audited), getApp, listApps, createApp (refused).
		if got := strings.Join(calls["ci-reader"], ","); !strings.Contains(got, "listChannelTypes") || !strings.Contains(got, "createChannelType") ||
			!strings.Contains(got, "listApps") || !strings.Contains(got, "createApp") {
			t.Fatalf("ci-reader calls audited: %v", got)
		}
		if got := strings.Join(calls["ops-agent"], ","); got != "createApp" {
			t.Fatalf("ops-agent calls audited: %v", got)
		}
	})
}

func TestDeviceLoginIssuesATokenOnceAfterApproval(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	admin := dashboardClient(t, n, "ops@example.com", true)
	// The test process shares one cookie jar with the dashboard client; the CLI sends no cookie.
	public := &client{t: t, base: n.URL, header: http.Header{"Origin": {n.URL}}}

	var dc struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		URI        string `json:"verification_uri_complete"`
	}
	public.must(http.StatusOK, "POST", "/v1/device/code", map[string]any{"client_name": "laptop"}).Decode(t, &dc)
	testkit.Secret("device code", dc.DeviceCode)
	if !strings.HasSuffix(dc.URI, "/device?code="+dc.UserCode) {
		t.Fatalf("verification URI %q", dc.URI)
	}
	poll := func() response {
		return public.do("POST", "/v1/device/token", map[string]any{"device_code": dc.DeviceCode})
	}
	if r := poll(); r.Status != http.StatusBadRequest || r.JSON(t)["code"] != "authorization_pending" {
		t.Fatalf("first poll: %d %s", r.Status, r.Body)
	}
	if r := poll(); r.JSON(t)["code"] != "slow_down" {
		t.Fatalf("a fast poll: %d %s", r.Status, r.Body)
	}
	got := admin.must(http.StatusOK, "GET", "/v1/device/requests/"+strings.ToLower(strings.ReplaceAll(dc.UserCode, "-", "")), nil).JSON(t)
	if got["client_name"] != "laptop" || got["status"] != "pending" {
		t.Fatalf("request %v", got)
	}
	admin.must(http.StatusNoContent, "POST", "/v1/device/requests/"+dc.UserCode, map[string]any{"approve": true, "scopes": []string{"read"},
		"app_id": f.Acme.ID().String()})
	time.Sleep(tokensInterval)
	r := poll()
	if r.Status != http.StatusOK {
		t.Fatalf("poll after approval: %d %s", r.Status, r.Body)
	}
	secret := r.JSON(t)["access_token"].(string)
	testkit.Secret("access token", secret)
	(&client{t: t, base: n.URL, token: secret, header: http.Header{}}).must(http.StatusOK, "GET", "/v1/channel-types", nil)
	time.Sleep(tokensInterval)
	if r := poll(); r.JSON(t)["code"] != "expired_token" {
		t.Fatalf("a second token for one approval: %d %s", r.Status, r.Body)
	}
}

const tokensInterval = 5 * time.Second
