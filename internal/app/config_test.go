package app_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/fakes/fcm"
	"github.com/alternayte/parley/internal/testkit"
)

func TestConfigPlanApplyExport(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	srv := rf.Server
	fcmFake := fcm.New()
	defer fcmFake.Close()
	sa := string(fcmFake.ServiceAccount(false))
	testkit.Secret("fcm service account", sa)
	testkit.Secret("smtp password", "cnry-config-smtp-pass")
	file := map[string]any{
		"settings":         map[string]any{"allowed_origins": []string{"https://app.acme.test"}},
		"policy_templates": []any{map[string]any{"name": "blind2", "preset": "peer_review_double_blind"}},
		"blocklists":       []any{map[string]any{"name": "profanity", "words": []string{"darn", "heck"}}},
		"channel_types": []any{
			map[string]any{"name": "support", "config": map[string]any{"max_members": 50,
				"blocklists": []map[string]any{{"name": "profanity", "action": "mask"}}}},
			map[string]any{"name": "papers", "policy_template": "blind2"},
		},
		"webhooks": []any{map[string]any{"url": "https://hooks.acme.test/config", "events": []string{"message.new"}}},
		"push_providers": []any{
			map[string]any{"kind": "webpush", "subject": "mailto:push@acme.test"},
			map[string]any{"kind": "fcm", "service_account": sa},
		},
		"email": map[string]any{"host": "203.0.113.25", "from": "Acme <chat@acme.test>", "username": "mailer", "password": "cnry-config-smtp-pass"},
	}
	type change struct {
		Kind, Name, Action string
	}
	var res struct {
		Changes []change          `json:"changes"`
		Secrets map[string]string `json:"secrets"`
	}
	want := []change{{"settings", "settings", "update"}, {"policy_template", "blind2", "create"}, {"blocklist", "profanity", "create"},
		{"channel_type", "support", "create"},
		{"channel_type", "papers", "create"}, {"webhook", "https://hooks.acme.test/config", "create"},
		{"push_provider", "webpush/default", "create"}, {"push_provider", "fcm/default", "create"}, {"email", "smtp", "create"}}

	t.Run("plan lists the creates and changes nothing", func(t *testing.T) {
		srv.must(http.StatusOK, "POST", "/v1/config/plan", map[string]any{"config": file}).Decode(t, &res)
		if !reflect.DeepEqual(res.Changes, want) || res.Secrets != nil {
			t.Fatalf("plan %+v", res)
		}
		srv.must(http.StatusNotFound, "GET", "/v1/channel-types/support", nil)
	})

	t.Run("apply creates them and a second apply changes nothing", func(t *testing.T) {
		srv.must(http.StatusOK, "POST", "/v1/config/apply", map[string]any{"config": file}).Decode(t, &res)
		if !reflect.DeepEqual(res.Changes, want) || !strings.HasPrefix(res.Secrets["https://hooks.acme.test/config"], "whsec_") {
			t.Fatalf("apply %+v", res.Changes)
		}
		for _, s := range res.Secrets {
			rfSecret(s)
		}
		ct := srv.must(http.StatusOK, "GET", "/v1/channel-types/support", nil).JSON(t)
		if ct["config"].(map[string]any)["max_members"] != float64(50) {
			t.Fatalf("support %v", ct["config"])
		}
		if bl := srv.must(http.StatusOK, "GET", "/v1/blocklists/profanity", nil).JSON(t); bl["mode"] != "word" || len(bl["words"].([]any)) != 2 {
			t.Fatalf("blocklist %v", bl)
		}
		res.Changes = nil
		srv.must(http.StatusOK, "POST", "/v1/config/apply", map[string]any{"config": file}).Decode(t, &res)
		if len(res.Changes) != 0 {
			t.Fatalf("a second apply changed %+v", res.Changes)
		}
	})

	t.Run("export round-trips", func(t *testing.T) {
		first := srv.must(http.StatusOK, "GET", "/v1/config/export", nil).JSON(t)["config"]
		res.Changes = nil
		srv.must(http.StatusOK, "POST", "/v1/config/apply", map[string]any{"config": first}).Decode(t, &res)
		if len(res.Changes) != 0 {
			t.Fatalf("applying the export changed %+v", res.Changes)
		}
		second := srv.must(http.StatusOK, "GET", "/v1/config/export", nil).JSON(t)["config"]
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("export changed:\n%v\n%v", first, second)
		}
		// Credentials are write only: the export names the providers and the SMTP host, never a secret.
		raw := toJSON(t, first)
		if !strings.Contains(raw, `"subject":"mailto:push@acme.test"`) || !strings.Contains(raw, `"host":"203.0.113.25"`) ||
			strings.Contains(raw, "PRIVATE KEY") || strings.Contains(raw, "cnry-config-smtp-pass") || strings.Contains(raw, "service_account") {
			t.Fatalf("export of push and email: %s", raw)
		}
		types := first.(map[string]any)["channel_types"].([]any)
		found := false
		for _, ct := range types {
			m := ct.(map[string]any)
			if m["name"] == "papers" {
				found = m["policy_template"] == "blind2" && m["config"] == nil
			}
		}
		if !found {
			t.Fatalf("export of papers: %v", types)
		}
	})

	t.Run("a file that lowers a cell at the current stage of a live channel is refused and changes nothing", func(t *testing.T) {
		lower := disclosure.Preset("peer_review_double_blind")
		lower.Matrix["review"]["reviewer"]["author"] = disclosure.Hidden
		bad := map[string]any{
			"settings":         map[string]any{"allowed_origins": []string{"https://other.acme.test"}},
			"webhooks":         []any{map[string]any{"url": "https://hooks.acme.test/partial"}},
			"policy_templates": []any{map[string]any{"name": "double", "definition": lower}},
		}
		p := srv.must(http.StatusConflict, "POST", "/v1/config/apply", map[string]any{"config": bad}).JSON(t)
		if p["code"] != "disclosure_would_decrease" || !strings.Contains(string(mustJSON(t, p["errors"])), "review") ||
			!strings.Contains(p["detail"].(string), "review:m1") {
			t.Fatalf("problem %v", p)
		}
		app := srv.must(http.StatusOK, "GET", "/v1/config/export", nil).JSON(t)["config"].(map[string]any)
		if origins := app["settings"].(map[string]any)["allowed_origins"].([]any); len(origins) != 1 || origins[0] != "https://app.acme.test" {
			t.Fatalf("the failed apply changed the settings: %v", origins)
		}
		for _, w := range app["webhooks"].([]any) {
			if w.(map[string]any)["url"] == "https://hooks.acme.test/partial" {
				t.Fatal("the failed apply created a webhook")
			}
		}
	})
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// rfSecret registers a secret that an answer showed, so the log check fails if it ever appears in a log line.
func rfSecret(s string) { testkit.Secret("config secret", s) }
