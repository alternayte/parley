package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/fakes/apns"
	"github.com/alternayte/parley/internal/fakes/fcm"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/fakes/webpush"
	"github.com/alternayte/parley/internal/ids"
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

// pushNode starts a node with the push fakes and QueueBox, which calls the node's deliver endpoint.
func pushNode(t *testing.T, f *testkit.Fixture, fk *pushFakes, role string) (*node, *testkit.QueueBox) {
	t.Helper()
	testkit.Secret("deliver token", testDeliverToken)
	n := startNode(t, f.Env, role, func(s *app.Server) {
		fk.tune(s)
		s.Deliverer.Token = testDeliverToken
		s.Deliverer.Schedule = []time.Duration{time.Second, time.Second}
	})
	_, port := testkit.ListenAll(t, n.S.Deliverer)
	qb := testkit.StartQueueBox(t, f.DBT, testkit.HostURL(port), testDeliverToken, nil)
	return n, qb
}

// pushMessageIDs returns the message or notification IDs of the FCM pushes to a token, in arrival order; a
// badge-only push gives "".
func pushMessageIDs(fk *pushFakes, token string) []string {
	var out []string
	for _, d := range fk.FCM.Deliveries() {
		if d.Message["token"] != token {
			continue
		}
		data, _ := d.Message["data"].(map[string]any)
		id, _ := data["message_id"].(string)
		if id == "" {
			id, _ = data["notification_id"].(string)
		}
		out = append(out, id)
	}
	return out
}

// alerts returns the APNs deliveries to a token that show an alert, and those that only set the badge.
func alerts(list []apns.Delivery, token string) (alert, badgeOnly []apns.Delivery) {
	for _, d := range list {
		if d.Token != token {
			continue
		}
		if _, ok := d.Payload["aps"].(map[string]any)["alert"]; ok {
			alert = append(alert, d)
		} else {
			badgeOnly = append(badgeOnly, d)
		}
	}
	return alert, badgeOnly
}

func TestSCN_NTF_005_PushRulesThrottleBadgeAndInvalidTokens(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	fk := newPushFakes(t)
	n, _ := pushNode(t, f, fk, "all")
	srv := n.server(t, f.Acme)
	fk.providers(t, srv)
	ana, ben := testkit.ID("ana"), testkit.ID("ben")
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "name": "Launch", "members": members("ana", "ben")})
	benC := n.user(t, f.Acme, ben)
	apnsToken := strings.Repeat("be", 32)
	benC.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "apns", "token": apnsToken})
	benC.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "fcm", "token": "fcm-ben"})
	anaC := n.user(t, f.Acme, ana)

	// ben is offline: one push per device with the template text and the badge.
	anaC.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "first note"})
	waitUntil(t, 20*time.Second, func() bool {
		a, _ := alerts(fk.APNs.Deliveries(), apnsToken)
		return len(a) == 1 && len(fk.FCM.Deliveries()) == 1
	}, "one alert on each device")
	a, _ := alerts(fk.APNs.Deliveries(), apnsToken)
	aps := a[0].Payload["aps"].(map[string]any)
	alert := aps["alert"].(map[string]any)
	if alert["title"] != "Launch" || alert["body"] != testkit.People["ana"].Name+": first note" || aps["badge"] != 1.0 {
		t.Fatalf("APNs payload %v", a[0].Payload)
	}
	if a[0].Payload["cid"] != "messaging:t1" || a[0].Topic != "test.acme.app" {
		t.Fatalf("APNs data %v", a[0])
	}
	fm := fk.FCM.Deliveries()[0].Message
	if fm["token"] != "fcm-ben" || fm["notification"].(map[string]any)["body"] != testkit.People["ana"].Name+": first note" {
		t.Fatalf("FCM message %v", fm)
	}

	// 5 more messages within 10 s make no new alert: they update the badge only.
	for i := range 5 {
		anaC.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": fmt.Sprintf("more %d", i)})
	}
	waitUntil(t, 20*time.Second, func() bool {
		_, b := alerts(fk.APNs.Deliveries(), apnsToken)
		return len(b) == 5
	}, "five badge updates")
	a, b := alerts(fk.APNs.Deliveries(), apnsToken)
	if len(a) != 1 || b[4].Payload["aps"].(map[string]any)["badge"] != 6.0 {
		t.Fatalf("after 5 more: %d alerts, last badge %v", len(a), b[4].Payload)
	}

	// An APNs 410 removes that device.
	fk.APNs.Answer(apnsToken, apns.Answer{Status: http.StatusGone, Reason: "Unregistered"})
	anaC.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "gone device"})
	waitUntil(t, 20*time.Second, func() bool {
		var l struct{ Devices []map[string]any }
		benC.must(http.StatusOK, "GET", "/v1/devices", nil).Decode(t, &l)
		return len(l.Devices) == 1 && l.Devices[0]["kind"] == "fcm"
	}, "the APNs device is removed")

	// A connected member gets no push.
	sock := connect(t, n, f.Acme, ben)
	before := len(fk.FCM.Deliveries())
	anaC.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "while online"})
	sock.waitFor("message.new", 5*time.Second)
	time.Sleep(2 * time.Second)
	if got := len(fk.FCM.Deliveries()); got != before {
		t.Fatalf("an online member got %d pushes", got-before)
	}
}

func TestSCN_NTF_005_DispatcherWritesPushRowsOutsideTheSend(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	fk := newPushFakes(t)
	api, _ := pushNode(t, f, fk, "api") // no dispatcher on this node
	srv := api.server(t, f.Acme)
	fk.providers(t, srv)
	var list []map[string]any
	for i := range 500 {
		list = append(list, map[string]any{"id": fmt.Sprintf("g%03d", i), "name": fmt.Sprintf("Member %d", i)})
	}
	for i := 0; i < 500; i += 100 {
		srv.must(http.StatusOK, "POST", "/v1/users", map[string]any{"users": list[i : i+100]})
	}
	ms := []map[string]string{}
	for i := range 500 {
		ms = append(ms, map[string]string{"user_id": fmt.Sprintf("g%03d", i)})
	}
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "big", "members": ms})
	for i := 1; i <= 10; i++ {
		u := api.user(t, f.Acme, ids.UserID(fmt.Sprintf("g%03d", i)))
		u.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "fcm", "token": fmt.Sprintf("fcm-g%03d", i)})
	}
	sender := api.user(t, f.Acme, "g000")
	sender.must(http.StatusOK, "POST", "/v1/channels/messaging/big/messages", map[string]any{"text": "to all"})
	conn := dbtest.Conn(t, f.DBT.AdminDSN)
	count := func() int {
		var c int
		if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM queuebox.outbox WHERE topic = 'deliver.push'`).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	time.Sleep(500 * time.Millisecond)
	if c := count(); c != 0 {
		t.Fatalf("%d push rows exist before a dispatcher ran", c)
	}
	startNode(t, f.Env, "worker", fk.tune)
	waitUntil(t, 20*time.Second, func() bool { return count() == 10 }, "the dispatcher writes 10 push rows")
	waitUntil(t, 30*time.Second, func() bool { return len(fk.FCM.Deliveries()) == 10 }, "10 pushes reach FCM")
}

func TestSCN_NTF_002_PreferencesNotifyLevelsAndMutes(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	fk := newPushFakes(t)
	n, _ := pushNode(t, f, fk, "all")
	srv := n.server(t, f.Acme)
	fk.providers(t, srv)
	ben := testkit.ID("ben")
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben", "mia")})
	benC, anaC, miaC := n.user(t, f.Acme, ben), n.user(t, f.Acme, testkit.ID("ana")), n.user(t, f.Acme, testkit.ID("mia"))
	benC.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "fcm", "token": "fcm-ben"})
	benC.must(http.StatusOK, "PUT", "/v1/notification-preferences", map[string]any{"preferences": []map[string]any{
		{"category": "billing", "in_app": true, "push": false, "email": true}}})
	benC.must(http.StatusNoContent, "PUT", "/v1/channels/messaging/t1/notify-level", map[string]any{"level": "mentions"})
	benC.must(http.StatusNoContent, "POST", "/v1/mutes", map[string]any{"user_id": string(testkit.ID("ana"))})
	miaC.must(http.StatusNotFound, "PUT", "/v1/channels/messaging/none/notify-level", map[string]any{"level": "all"})

	bill := srv.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": []string{string(ben)}, "category": "billing", "title": "Invoice"}).JSON(t)
	if bill["created"] != 1.0 {
		t.Fatalf("billing notification: %v", bill)
	}
	miaC.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "no mention"})
	anaC.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "from a muted user", "mentions": []string{string(ben)}})
	want := miaC.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "a mention", "mentions": []string{string(ben)}}).JSON(t)["id"]
	// The dispatcher handles events in order: once the last message pushes, the others had their turn.
	waitUntil(t, 20*time.Second, func() bool { return len(pushMessageIDs(fk, "fcm-ben")) > 0 }, "the mention by another user pushes")
	time.Sleep(time.Second)
	if got := pushMessageIDs(fk, "fcm-ben"); len(got) != 1 || got[0] != want {
		t.Fatalf("pushes %v, want only %v", got, want)
	}
	// Another category still pushes.
	srv.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": []string{string(ben)}, "category": "orders", "title": "Shipped"})
	waitUntil(t, 20*time.Second, func() bool { return len(pushMessageIDs(fk, "fcm-ben")) == 2 }, "a notification of another category pushes")
}

func TestSCN_CHAT_015_SilentMessagesMakeNoPush(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	fk := newPushFakes(t)
	n, _ := pushNode(t, f, fk, "all")
	srv := n.server(t, f.Acme)
	fk.providers(t, srv)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	n.user(t, f.Acme, testkit.ID("ben")).must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "fcm", "token": "fcm-ben"})
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "quiet", "silent": true})
	srv.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "quiet system", "system": true, "silent": true})
	loud := ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "loud"}).JSON(t)["id"]
	waitUntil(t, 20*time.Second, func() bool { return len(pushMessageIDs(fk, "fcm-ben")) > 0 }, "the normal message pushes")
	time.Sleep(time.Second)
	if got := pushMessageIDs(fk, "fcm-ben"); len(got) != 1 || got[0] != loud {
		t.Fatalf("pushes %v, want only the normal message %v", got, loud)
	}
}

func TestSCN_NTF_007_DelegatePush(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	fk := newPushFakes(t)
	n, _ := pushNode(t, f, fk, "all")
	n.S.Deliverer.Guard.AllowPrivate = true // the webhook receiver listens on loopback
	srv := n.server(t, f.Acme)
	fk.providers(t, srv)
	if _, err := f.Apps.UpdateSettings(context.Background(), f.Acme.ID(),
		map[string]json.RawMessage{"push_mode": json.RawMessage(`"delegate"`)}, "test"); err != nil {
		t.Fatal(err)
	}
	rcv := receiver.New()
	defer rcv.Close()
	createHook(t, srv, rcv.URL()+"/full", map[string]any{"events": []string{"notification.push_requested"}})
	ben := testkit.ID("ben")
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "name": "Launch", "members": members("ana", "ben")})
	n.user(t, f.Acme, ben).must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "fcm", "token": "fcm-ben"})
	n.user(t, f.Acme, testkit.ID("ana")).must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "over to you"})

	waitUntil(t, 20*time.Second, func() bool { return len(rcv.Requests("/full")) > 0 }, "the webhook gets notification.push_requested")
	var ev struct {
		Type         string `json:"type"`
		Recipient    string `json:"recipient"`
		Badge        *int   `json:"badge"`
		CauseEventID int64  `json:"cause_event_id"`
		Push         *struct {
			Title string            `json:"title"`
			Body  string            `json:"body"`
			Data  map[string]string `json:"data"`
		} `json:"push"`
	}
	if err := json.Unmarshal(rcv.Requests("/full")[0].Body, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Type != "notification.push_requested" || ev.Recipient != string(ben) || ev.Badge == nil || *ev.Badge != 1 || ev.CauseEventID == 0 ||
		ev.Push == nil || ev.Push.Title != "Launch" || ev.Push.Body != testkit.People["ana"].Name+": over to you" || ev.Push.Data["cid"] != "messaging:t1" {
		t.Fatalf("delegate event %s", rcv.Requests("/full")[0].Body)
	}
	time.Sleep(time.Second)
	if d := fk.FCM.Deliveries(); len(d) != 0 {
		t.Fatalf("delegate mode called FCM %d times", len(d))
	}
}
