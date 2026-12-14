package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/fakes/apns"
	"github.com/alternayte/parley/internal/fakes/fcm"
	"github.com/alternayte/parley/internal/fakes/webpush"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/testkit"
)

// pushFakes are the fake APNs, FCM and Web Push services of §24.4.
type pushFakes struct {
	APNs    *apns.Server
	FCM     *fcm.Server
	WebPush *webpush.Server
}

func newPushFakes(t *testing.T) *pushFakes {
	f := &pushFakes{APNs: apns.New(), FCM: fcm.New(), WebPush: webpush.New()}
	t.Cleanup(func() { f.APNs.Close(); f.FCM.Close(); f.WebPush.Close() })
	return f
}

// tune points a node's push delivery at the fakes. The Web Push mock listens on loopback, so its guard allows
// private networks; SCN-SEC-002 covers the guard itself.
func (f *pushFakes) tune(s *app.Server) {
	s.Deliverer.Push.APNsURL = f.APNs.URL
	s.Deliverer.Push.FCMURL = f.FCM.URL
	s.Deliverer.Push.FCMTokenURL = f.FCM.URL + "/token"
	s.Deliverer.Push.Client = f.APNs.Client()
	s.Deliverer.Push.WebPushClient = (&outbound.Guard{AllowPrivate: true}).Client(10*time.Second, 0)
}

// providers adds an APNs, an FCM and a Web Push provider to an app and returns their IDs by kind.
func (f *pushFakes) providers(t *testing.T, srv *client) map[string]string {
	testkit.Secret("apns key", f.APNs.KeyP8)
	testkit.Secret("fcm service account", string(f.FCM.ServiceAccount(false)))
	out := map[string]string{}
	for kind, body := range map[string]map[string]any{
		"apns": {"kind": "apns", "apns": map[string]any{"key_p8": f.APNs.KeyP8, "key_id": f.APNs.KeyID, "team_id": f.APNs.TeamID,
			"bundle_id": "test.acme.app", "environment": "sandbox"}},
		"fcm":     {"kind": "fcm", "fcm": map[string]any{"service_account": jsonRaw(f.FCM.ServiceAccount(false))}},
		"webpush": {"kind": "webpush", "webpush": map[string]any{"subject": "mailto:push@acme.test"}},
	} {
		r := srv.must(http.StatusCreated, "POST", "/v1/push-providers", body)
		out[kind] = r.JSON(t)["id"].(string)
	}
	return out
}

func TestSCN_NTF_004_PushProvidersAndTests(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	fk := newPushFakes(t)
	n := startNode(t, f.Env, "api", fk.tune)
	srv := n.server(t, f.Acme)
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	ids := fk.providers(t, srv)
	apnsToken := strings.Repeat("ab", 32)
	ben.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "apns", "token": apnsToken})
	ben.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "fcm", "token": "fcm-ben-1"})
	_, sub := fk.WebPush.Subscribe()
	ben.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "webpush", "subscription": sub})

	// Each test sends to the fakes and reports success; a credentials check without a user passes too.
	for kind, id := range ids {
		var res struct {
			OK      bool
			Devices int
			Error   string
		}
		srv.must(http.StatusOK, "POST", "/v1/push-providers/"+id+"/test", map[string]any{"user_id": string(testkit.ID("ben"))}).Decode(t, &res)
		if !res.OK || res.Devices != 1 {
			t.Fatalf("%s test: %+v", kind, res)
		}
		srv.must(http.StatusOK, "POST", "/v1/push-providers/"+id+"/test", map[string]any{}).Decode(t, &res)
		if !res.OK {
			t.Fatalf("%s credential check: %+v", kind, res)
		}
	}
	if d := fk.APNs.Deliveries(); len(d) != 1 || d[0].Token != apnsToken || d[0].Topic != "test.acme.app" {
		t.Fatalf("APNs deliveries: %+v", d)
	}
	if d := fk.FCM.Deliveries(); len(d) != 1 || d[0].Message["token"] != "fcm-ben-1" {
		t.Fatalf("FCM deliveries: %+v", d)
	}
	if d := fk.WebPush.Deliveries(); len(d) != 1 || d[0].Payload["title"] != "Parley test" {
		t.Fatalf("Web Push deliveries: %+v", d)
	}

	// Wrong credentials give a plain error with one next action.
	wrongAPNs := apns.New()
	defer wrongAPNs.Close()
	srv.must(http.StatusOK, "PATCH", "/v1/push-providers/"+ids["apns"], map[string]any{"apns": map[string]any{"key_p8": wrongAPNs.KeyP8}})
	srv.must(http.StatusOK, "PATCH", "/v1/push-providers/"+ids["fcm"], map[string]any{"fcm": map[string]any{"service_account": jsonRaw(fk.FCM.ServiceAccount(true))}})
	for _, kind := range []string{"apns", "fcm"} {
		var res struct {
			OK         bool
			Error      string
			NextAction string `json:"next_action"`
		}
		srv.must(http.StatusOK, "POST", "/v1/push-providers/"+ids[kind]+"/test", map[string]any{}).Decode(t, &res)
		if res.OK || res.Error == "" || res.NextAction == "" {
			t.Fatalf("%s with wrong credentials: %+v", kind, res)
		}
	}
	var list struct{ Providers []map[string]any }
	srv.must(http.StatusOK, "GET", "/v1/push-providers", nil).Decode(t, &list)
	for _, p := range list.Providers {
		if p["kind"] != "webpush" && (p["test_result"] == "ok" || p["test_result"] == nil) {
			t.Fatalf("the list shows no failed test for %v", p)
		}
	}
	// A browser gets the VAPID public key.
	if k := ben.must(http.StatusOK, "GET", "/v1/push/webpush-key", nil).JSON(t)["public_key"]; k == "" {
		t.Fatal("no VAPID key")
	}

	// Stored credentials are ciphertext, and no answer shows them.
	raw := srv.must(http.StatusOK, "GET", "/v1/push-providers", nil).Body
	if strings.Contains(string(raw), "PRIVATE KEY") || strings.Contains(string(raw), "private_key") {
		t.Fatalf("the provider list shows a key: %s", raw)
	}
	f.Must(t, func(ctx context.Context) error {
		var plain int
		err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM push_providers WHERE app_id = $1 AND
			(position(convert_to('PRIVATE KEY', 'UTF8') in ciphertext) > 0 OR info::text LIKE '%PRIVATE%')`, f.Acme.ID()).Scan(&plain)
		if err == nil && plain > 0 {
			t.Errorf("%d provider rows hold a plain key", plain)
		}
		return err
	})
}

// jsonRaw embeds a JSON document in a request body as JSON, not as a string.
func jsonRaw(b []byte) json.RawMessage { return json.RawMessage(b) }
