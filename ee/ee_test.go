//go:build ee

package ee

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/ee/licence"
	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/testkit"
)

// adminNode starts an API node of the Enterprise build and signs in an instance admin.
func adminNode(t *testing.T) (*app.Server, func(method, path string, body any) (int, []byte)) {
	t.Helper()
	env := testkit.New(t)
	srv := httptest.NewUnstartedServer(nil)
	ctx := context.Background()
	s, err := app.New(ctx, app.Config{DatabaseURL: env.DBT.AppDSN, MasterKey: base64.StdEncoding.EncodeToString(env.Master),
		PublicURL: "http://" + srv.Listener.Addr().String(), Role: "api", DispatchPartitions: 4, Storage: "disk:" + t.TempDir()},
		testkit.Logger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	srv.Config.Handler = s.Handler()
	srv.Start()
	t.Cleanup(srv.Close)

	const password = "correct horse battery staple"
	testkit.Secret("dashboard password", password)
	id, err := s.Accounts.CreateAccount(ctx, "ee-admin@example.com", password)
	if err != nil {
		t.Fatal(err)
	}
	if err := dashboard.Grant(ctx, s.DB, id, nil, dashboard.RoleInstanceAdmin, "test"); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar}
	do := func(method, path string, body any) (int, []byte) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rd = bytes.NewReader(raw)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rd)
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("Content-Type", "application/json")
		res, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}
	if st, b := do("POST", "/auth/sign-in/email", map[string]string{"email": "ee-admin@example.com", "password": password}); st != http.StatusOK {
		t.Fatalf("sign-in: %d %s", st, b)
	}
	return s, do
}

func TestSCN_EE_001_LicenceRoutes(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey = func() ed25519.PublicKey { return pub }
	t.Cleanup(func() { publicKey = licence.PublicKey })
	_, do := adminNode(t)

	var v LicenceView
	st, b := do("GET", "/v1/admin/licence", nil)
	if st != http.StatusOK || json.Unmarshal(b, &v) != nil || v.State != licence.StateNone || v.Features[licence.FeatureSSO] != "off" {
		t.Fatalf("licence of a fresh instance: %d %s", st, b)
	}
	if st, b := do("GET", "/v1/admin/status", nil); st != http.StatusOK || !strings.Contains(string(b), `"edition":"enterprise"`) {
		t.Fatalf("status of the Enterprise build: %d %s", st, b)
	}

	key, err := licence.Sign(licence.LicenceClaims{Customer: "acme", Features: []string{licence.FeatureSSO},
		Expires: time.Now().Add(-20 * 24 * time.Hour)}, priv)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Secret("licence key", key)
	st, b = do("PUT", "/v1/admin/licence", map[string]string{"key": key[:len(key)-3] + "AAA"})
	if st != http.StatusBadRequest || !strings.Contains(string(b), `"code":"licence_invalid"`) {
		t.Fatalf("a changed key: %d %s", st, b)
	}
	st, b = do("PUT", "/v1/admin/licence", map[string]string{"key": key})
	if st != http.StatusOK || json.Unmarshal(b, &v) != nil {
		t.Fatalf("set a key: %d %s", st, b)
	}
	if v.State != licence.StateReadOnly || v.Features[licence.FeatureSSO] != "read" || v.Features[licence.FeatureSCIM] != "off" || v.Warning == "" {
		t.Fatalf("a key expired 20 days ago: %+v", v)
	}
	st, b = do("GET", "/v1/admin/audit?action=licence.changed", nil)
	if st != http.StatusOK || !strings.Contains(string(b), `"licence.changed"`) || strings.Contains(string(b), key) {
		t.Fatalf("audit of the licence change: %d %s", st, b)
	}
}
