package app_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

// closedPort returns a local port that nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// emailNode starts a node whose deliver endpoint QueueBox reaches, with the instance SMTP settings at Mailpit.
func emailNode(t *testing.T, f *testkit.Fixture, mp *testkit.Mailpit) (*node, *client) {
	t.Helper()
	testkit.Secret("deliver token", testDeliverToken)
	n := startNode(t, f.Env, "all", func(s *app.Server) {
		s.Deliverer.Token = testDeliverToken
		s.Deliverer.Schedule = []time.Duration{time.Second}
	})
	_, port := testkit.ListenAll(t, n.S.Deliverer)
	testkit.StartQueueBox(t, f.DBT, testkit.HostURL(port), testDeliverToken, nil)
	admin := dashboardClient(t, n, "ops@example.com", true)
	admin.must(http.StatusOK, "PUT", "/v1/admin/email-settings", map[string]any{"host": mp.SMTPHost, "port": mp.SMTPPort,
		"tls": "none", "from": "Acme <chat@acme.test>"})
	return n, admin
}

// backdate makes the pending digests of an app older than the digest delay.
func backdate(t *testing.T, f *testkit.Fixture, minutes int) {
	t.Helper()
	conn := dbtest.Conn(t, f.DBT.AdminDSN)
	if _, err := conn.Exec(context.Background(), `UPDATE parley.digest_state SET pending_since = pending_since - make_interval(mins => $2)
		WHERE app_id = $1 AND pending_since IS NOT NULL`, f.Acme.ID(), minutes); err != nil {
		t.Fatal(err)
	}
}

// pending returns the users of an app whose digest is pending.
func pending(t *testing.T, f *testkit.Fixture) []string {
	t.Helper()
	conn := dbtest.Conn(t, f.DBT.AdminDSN)
	rows, err := conn.Query(context.Background(), `SELECT user_id FROM parley.digest_state WHERE app_id = $1 AND pending_since IS NOT NULL ORDER BY 1`, f.Acme.ID())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		_ = rows.Scan(&u)
		out = append(out, u)
	}
	return out
}

func TestSCN_NTF_006_EmailDigests(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	mp := testkit.StartMailpit(t)
	n, admin := emailNode(t, f, mp)
	srv := n.server(t, f.Acme)
	ctx := context.Background()

	// The test button sends to Mailpit; a closed port gives a plain error with one next action.
	var res struct {
		OK         bool
		Error      string
		NextAction string `json:"next_action"`
	}
	admin.must(http.StatusOK, "POST", "/v1/admin/email-settings/test", map[string]any{"to": "ops@acme.test"}).Decode(t, &res)
	if !res.OK {
		t.Fatalf("test email: %+v", res)
	}
	waitUntil(t, 10*time.Second, func() bool { return len(mp.Messages(t, "ops@acme.test")) == 1 }, "the test email reaches Mailpit")
	admin.must(http.StatusOK, "PUT", "/v1/admin/email-settings", map[string]any{"port": closedPort(t)})
	admin.must(http.StatusOK, "POST", "/v1/admin/email-settings/test", map[string]any{"to": "ops@acme.test"}).Decode(t, &res)
	if res.OK || res.Error == "" || res.NextAction == "" {
		t.Fatalf("test with a closed port: %+v", res)
	}
	view := admin.must(http.StatusOK, "PUT", "/v1/admin/email-settings", map[string]any{"port": mp.SMTPPort}).JSON(t)
	if view["test_result"] != nil || view["scope"] != "instance" {
		t.Fatalf("settings after a change: %v", view)
	}
	// An app override may not point at a private address (SI-12).
	checkProblem(t, srv.do("PUT", "/v1/email-settings", map[string]any{"host": "127.0.0.1", "port": mp.SMTPPort, "tls": "none",
		"from": "chat@acme.test"}), http.StatusBadRequest, "validation_failed")

	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "name": "Launch", "members": members("ana", "ben", "mia")})
	sock := connect(t, n, f.Acme, testkit.ID("mia")) // mia reads on a socket: no digest
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "the plan is ready"})
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "please review it"})
	sock.waitFor("message.new", 5*time.Second)
	waitUntil(t, 10*time.Second, func() bool { p := pending(t, f); return len(p) == 1 && p[0] == string(testkit.ID("ben")) }, "ben's digest is pending")
	if got, err := n.S.SendDigests(ctx, f.Acme.ID()); err != nil || got != 0 {
		t.Fatalf("a digest before the delay: %d %v", got, err)
	}
	backdate(t, f, 31)
	// The node's email_digests job may claim it first; Mailpit shows that exactly one digest went out. The claim
	// skips a row that a dispatcher transaction still locks (the second message), so claim again until one is out.
	got := 0
	waitUntil(t, 10*time.Second, func() bool {
		k, err := n.S.SendDigests(ctx, f.Acme.ID())
		if err != nil {
			t.Fatalf("digests after 31 minutes: %v", err)
		}
		got += k
		return got > 0 || len(mp.Messages(t, "ben@acme.test")) > 0
	}, "ben's digest is claimed")
	if got > 1 {
		t.Fatalf("digests after 31 minutes: %d", got)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		conn := dbtest.Conn(t, f.DBT.AdminDSN)
		var dump string
		_ = conn.QueryRow(ctx, `SELECT coalesce(string_agg(topic || ' ' || state, ', '), '') FROM queuebox.outbox WHERE topic = 'deliver.email'`).Scan(&dump)
		t.Logf("claimed %d; outbox: %s", got, dump)
		_ = conn.QueryRow(ctx, `SELECT coalesce(string_agg(status || ' ' || error, ', '), '') FROM parley.deliveries_log WHERE kind = 'email'`).Scan(&dump)
		t.Logf("log: %s", dump)
		_ = conn.QueryRow(ctx, `SELECT coalesce(string_agg(d::text, ', '), '') FROM parley.digest_state d`).Scan(&dump)
		t.Logf("state: %s", dump)
	})
	var mails []testkit.Mail
	waitUntil(t, time.Minute, func() bool { mails = mp.Messages(t, "ben@acme.test"); return len(mails) > 0 }, "the digest reaches Mailpit")
	time.Sleep(time.Second)
	if mails = mp.Messages(t, "ben@acme.test"); len(mails) != 1 {
		t.Fatalf("ben got %d digests", len(mails))
	}
	m := mails[0]
	name := testkit.People["ana"].Name
	for part, body := range map[string]string{"text": m.Text, "html": m.HTML} {
		if !strings.Contains(body, "Launch") || !strings.Contains(body, name) || !strings.Contains(body, "please review it") {
			t.Fatalf("the %s part: %s", part, body)
		}
	}
	if m.Subject != "2 unread messages" || len(m.Headers["List-Unsubscribe-Post"]) != 1 || m.Headers["List-Unsubscribe-Post"][0] != "List-Unsubscribe=One-Click" {
		t.Fatalf("subject %q headers %v", m.Subject, m.Headers)
	}
	if len(mp.Messages(t, "mia@acme.test")) != 0 {
		t.Fatal("mia got a digest of messages that her socket showed")
	}

	// At most one digest per hour.
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "one more"})
	waitUntil(t, 10*time.Second, func() bool { return len(pending(t, f)) == 1 }, "the new message is pending")
	backdate(t, f, 31)
	if got, _ := n.S.SendDigests(ctx, f.Acme.ID()); got != 0 {
		t.Fatalf("a second digest within the hour: %d", got)
	}

	// The one-click link turns email off; the page link shows a button and changes nothing on GET.
	raw := strings.Trim(m.Headers["List-Unsubscribe"][0], "<>")
	u, err := url.Parse(raw)
	if err != nil || u.Path != "/v1/email/unsubscribe" {
		t.Fatalf("List-Unsubscribe %q", raw)
	}
	page, err := http.Get(n.URL + "/email/unsubscribe?" + u.RawQuery)
	if err != nil || page.StatusCode != http.StatusOK {
		t.Fatalf("the unsubscribe page: %v %v", page, err)
	}
	_ = page.Body.Close()
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	emailOn := func() bool {
		var p struct{ Preferences []map[string]any }
		ben.must(http.StatusOK, "GET", "/v1/notification-preferences", nil).Decode(t, &p)
		for _, x := range p.Preferences {
			if x["category"] == "messages" {
				return x["email"] == true
			}
		}
		return true
	}
	if !emailOn() {
		t.Fatal("a GET of the page turned email off")
	}
	res2, err := http.Post(n.URL+u.Path+"?"+u.RawQuery, "application/x-www-form-urlencoded", strings.NewReader("List-Unsubscribe=One-Click"))
	if err != nil || res2.StatusCode != http.StatusNoContent {
		t.Fatalf("one-click unsubscribe: %v %v", res2, err)
	}
	_ = res2.Body.Close()
	if emailOn() {
		t.Fatal("email is still on after the one-click unsubscribe")
	}
	bad, _ := http.Post(n.URL+"/v1/email/unsubscribe?token="+url.QueryEscape(strings.Replace(u.Query().Get("token"), ".", ".x", 1)), "", nil)
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("a forged token answers %d", bad.StatusCode)
	}
	_ = bad.Body.Close()
}

func TestSCN_NTF_007_DelegateEmail(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	mp := testkit.StartMailpit(t)
	n, _ := emailNode(t, f, mp)
	n.S.Deliverer.Guard.AllowPrivate = true // the webhook receiver listens on loopback
	srv := n.server(t, f.Acme)
	if _, err := f.Apps.UpdateSettings(context.Background(), f.Acme.ID(),
		map[string]json.RawMessage{"email_mode": json.RawMessage(`"delegate"`)}, "test"); err != nil {
		t.Fatal(err)
	}
	rcv := receiver.New()
	defer rcv.Close()
	createHook(t, srv, rcv.URL()+"/full", map[string]any{"events": []string{"notification.email_requested"}})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "name": "Launch", "members": members("ana", "ben")})
	n.user(t, f.Acme, testkit.ID("ana")).must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "status update"})
	waitUntil(t, 10*time.Second, func() bool { return len(pending(t, f)) == 1 }, "ben's digest is pending")
	backdate(t, f, 31)
	if got, err := n.S.SendDigests(context.Background(), f.Acme.ID()); err != nil || got > 1 { // or the node's job claims it
		t.Fatalf("delegate digests: %d %v", got, err)
	}
	waitUntil(t, 20*time.Second, func() bool { return len(rcv.Requests("/full")) > 0 }, "the webhook gets notification.email_requested")
	var ev struct {
		Type      string `json:"type"`
		Recipient string `json:"recipient"`
		Email     *struct {
			DigestID string `json:"digest_id"`
			Subject  string `json:"subject"`
			Text     string `json:"text"`
			HTML     string `json:"html"`
		} `json:"email"`
	}
	body := rcv.Requests("/full")[0].Body
	if err := json.Unmarshal(body, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Type != "notification.email_requested" || ev.Recipient != string(testkit.ID("ben")) || ev.Email == nil || ev.Email.DigestID == "" ||
		ev.Email.Subject != "1 unread message" || !strings.Contains(ev.Email.Text, testkit.People["ana"].Name+": status update") ||
		strings.Contains(ev.Email.Text, "Stop these emails") || ev.Email.HTML == "" {
		t.Fatalf("delegate event %s", body)
	}
	time.Sleep(time.Second)
	if got := mp.Messages(t, ""); len(got) != 0 {
		t.Fatalf("delegate mode sent %d emails", len(got))
	}
}
