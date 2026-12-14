//go:build live

package app_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"testing"

	"github.com/alternayte/parley/internal/testkit"
)

// TestLive sends to the real services that the owner configures with PARLEY_LIVE_* variables (just live): a push to a
// real phone through APNs and FCM, and an email through a real SMTP server. Each part runs when its variables are set;
// the test fails when no part is set.
func TestLive(t *testing.T) {
	env := func(name string) string { return os.Getenv("PARLEY_LIVE_" + name) }
	file := func(t *testing.T, name string) string {
		b, err := os.ReadFile(env(name))
		if err != nil {
			t.Fatalf("PARLEY_LIVE_%s: %v", name, err)
		}
		testkit.Secret("live "+name, string(b))
		return string(b)
	}
	parts := map[string][]string{
		"apns": {"APNS_KEY_FILE", "APNS_KEY_ID", "APNS_TEAM_ID", "APNS_BUNDLE_ID", "APNS_TOKEN"},
		"fcm":  {"FCM_SERVICE_ACCOUNT_FILE", "FCM_TOKEN"},
		"smtp": {"SMTP_HOST", "SMTP_FROM", "EMAIL_TO"},
	}
	set := func(part string) bool {
		for _, v := range parts[part] {
			if env(v) == "" {
				return false
			}
		}
		return true
	}
	if !set("apns") && !set("fcm") && !set("smtp") {
		t.Fatalf("set the PARLEY_LIVE_* variables of at least one part: %v", parts)
	}

	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "api", nil)
	srv := n.server(t, f.Acme)
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	type result struct {
		OK         bool
		Devices    int
		Error      string
		NextAction string `json:"next_action"`
	}
	push := func(t *testing.T, provider map[string]any, device map[string]any) {
		id := srv.must(http.StatusCreated, "POST", "/v1/push-providers", provider).JSON(t)["id"].(string)
		ben.must(http.StatusCreated, "POST", "/v1/devices", device)
		var res result
		srv.must(http.StatusOK, "POST", "/v1/push-providers/"+id+"/test", map[string]any{"user_id": string(testkit.ID("ben"))}).Decode(t, &res)
		if !res.OK || res.Devices != 1 {
			t.Fatalf("test push: %+v", res)
		}
		t.Logf("the device got the push \"Parley test\"; check the phone")
	}

	t.Run("apns", func(t *testing.T) {
		if !set("apns") {
			t.Skipf("set %v", parts["apns"])
		}
		environment := env("APNS_ENVIRONMENT")
		if environment == "" {
			environment = "sandbox"
		}
		testkit.Secret("live apns token", env("APNS_TOKEN"))
		push(t, map[string]any{"kind": "apns", "apns": map[string]any{"key_p8": file(t, "APNS_KEY_FILE"), "key_id": env("APNS_KEY_ID"),
			"team_id": env("APNS_TEAM_ID"), "bundle_id": env("APNS_BUNDLE_ID"), "environment": environment}},
			map[string]any{"kind": "apns", "token": env("APNS_TOKEN")})
	})
	t.Run("fcm", func(t *testing.T) {
		if !set("fcm") {
			t.Skipf("set %v", parts["fcm"])
		}
		testkit.Secret("live fcm token", env("FCM_TOKEN"))
		push(t, map[string]any{"kind": "fcm", "fcm": map[string]any{"service_account": json.RawMessage(file(t, "FCM_SERVICE_ACCOUNT_FILE"))}},
			map[string]any{"kind": "fcm", "token": env("FCM_TOKEN")})
	})
	t.Run("smtp", func(t *testing.T) {
		if !set("smtp") {
			t.Skipf("set %v", parts["smtp"])
		}
		body := map[string]any{"host": env("SMTP_HOST"), "from": env("SMTP_FROM"), "username": env("SMTP_USERNAME")}
		if p := env("SMTP_PASSWORD"); p != "" {
			testkit.Secret("live smtp password", p)
			body["password"] = p
		}
		if p := env("SMTP_PORT"); p != "" {
			port, err := strconv.Atoi(p)
			if err != nil {
				t.Fatalf("PARLEY_LIVE_SMTP_PORT: %v", err)
			}
			body["port"] = port
		}
		if v := env("SMTP_TLS"); v != "" {
			body["tls"] = v
		}
		admin := dashboardClient(t, n, "ops@example.com", true)
		admin.must(http.StatusOK, "PUT", "/v1/admin/email-settings", body)
		var res result
		admin.must(http.StatusOK, "POST", "/v1/admin/email-settings/test", map[string]any{"to": env("EMAIL_TO")}).Decode(t, &res)
		if !res.OK {
			t.Fatalf("test email: %+v", res)
		}
		t.Logf("the test email went to %s; check the inbox", env("EMAIL_TO"))
	})
}
