package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/alternayte/parley/internal/testkit"
)

// The app limits devices_per_user and webhooks_per_app apply, not only the instance maximums.
func TestAppLimitsDevicesAndWebhooks(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	l := f.Acme.Settings.Limits
	l.DevicesPerUser, l.WebhooksPerApp = 1, 1
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Env.Apps.UpdateSettings(context.Background(), f.Acme.ID(), map[string]json.RawMessage{"limits": raw}, "test"); err != nil {
		t.Fatal(err)
	}

	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ana.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "fcm", "token": "fcm-limit-1"})
	checkProblem(t, ana.do("POST", "/v1/devices", map[string]any{"kind": "fcm", "token": "fcm-limit-2"}),
		http.StatusBadRequest, "too_many_devices")

	srv := n.server(t, f.Acme)
	createHook(t, srv, "https://hooks.acme.test/a", map[string]any{"events": []string{"message.new"}})
	checkProblem(t, srv.do("POST", "/v1/webhooks", map[string]any{"url": "https://hooks.acme.test/b", "events": []string{"message.new"}}),
		http.StatusConflict, "too_many_webhooks")
}
