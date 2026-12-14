package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

const testDeliverToken = "deliver-test-token-0123456789"

// webhookNode starts a node whose deliver endpoint QueueBox reaches, and QueueBox itself.
func webhookNode(t *testing.T, f *testkit.Fixture, schedule []time.Duration) (*node, *testkit.QueueBox, string) {
	t.Helper()
	testkit.Secret("deliver token", testDeliverToken)
	n := startNode(t, f.Env, "all", func(s *app.Server) {
		s.Deliverer.Token = testDeliverToken
		s.Deliverer.Guard.AllowPrivate = true // the receiver listens on loopback
		s.Deliverer.Schedule = schedule
	})
	srv, port := testkit.ListenAll(t, n.S.Deliverer)
	qb := testkit.StartQueueBox(t, f.DBT, testkit.HostURL(port), testDeliverToken, nil)
	return n, qb, srv.URL
}

type hookView struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
	Status string `json:"status"`
}

func createHook(t *testing.T, c *client, url string, body map[string]any) hookView {
	t.Helper()
	body["url"] = url
	var h hookView
	c.must(http.StatusCreated, "POST", "/v1/webhooks", body).Decode(t, &h)
	if !strings.HasPrefix(h.Secret, "whsec_") {
		t.Fatalf("create answer has no secret: %+v", h)
	}
	testkit.Secret("webhook secret", h.Secret)
	return h
}

type hookBody struct {
	EventID   int64  `json:"event_id"`
	WebhookID string `json:"webhook_id"`
	Type      string `json:"type"`
	CID       string `json:"cid"`
	Seq       int64  `json:"seq"`
	Message   struct {
		Text string `json:"text"`
	} `json:"message"`
}

func decodeHook(t *testing.T, q receiver.Request) hookBody {
	t.Helper()
	var b hookBody
	if err := json.Unmarshal(q.Body, &b); err != nil {
		t.Fatalf("webhook body: %v: %s", err, q.Body)
	}
	return b
}

// texts returns the message texts of the calls whose text has the prefix.
func texts(reqs []receiver.Request, prefix string) []string {
	var out []string
	for _, q := range reqs {
		var b hookBody
		if json.Unmarshal(q.Body, &b) == nil && strings.HasPrefix(b.Message.Text, prefix) {
			out = append(out, b.Message.Text)
		}
	}
	return out
}

func TestSCN_INT_001_Webhooks(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n, qb, deliverURL := webhookNode(t, f, []time.Duration{2 * time.Second, 2 * time.Second, 2 * time.Second})
	rcv := receiver.New()
	t.Cleanup(rcv.Close)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	a := createHook(t, srv, rcv.URL()+"/a", map[string]any{"events": []string{"message.new"}})

	t.Run("the deliver endpoint needs the deliver token", func(t *testing.T) {
		for _, auth := range []string{"", "Bearer wrong"} {
			req, _ := http.NewRequest("POST", deliverURL+"/internal/deliver", strings.NewReader(`{}`))
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("deliver with %q: status %d, want 401", auth, res.StatusCode)
			}
		}
	})

	t.Run("a send leads to one signed POST", func(t *testing.T) {
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "first hello"})
		if _, ok := rcv.Wait("/a", 15*time.Second, func(r []receiver.Request) bool { return len(r) >= 1 }); !ok {
			t.Fatal("no webhook call within 15 s")
		}
		time.Sleep(2 * time.Second)
		got := rcv.Requests("/a")
		if len(got) != 1 {
			t.Fatalf("%d calls for one send, want 1", len(got))
		}
		q := got[0]
		if !receiver.Verify(a.Secret, q, time.Minute) {
			t.Fatalf("signature does not verify: %v", q.Header)
		}
		for _, h := range []string{"X-Parley-Timestamp", "X-Parley-Webhook-Id", "X-Parley-Delivery-Id", "X-Parley-Attempt"} {
			if q.Header.Get(h) == "" {
				t.Fatalf("header %s is missing", h)
			}
		}
		if q.Header.Get("X-Parley-Webhook-Id") != a.ID || q.Header.Get("X-Parley-Attempt") != "0" {
			t.Fatalf("headers %v", q.Header)
		}
		b := decodeHook(t, q)
		if b.Type != "message.new" || b.Message.Text != "first hello" || b.CID != "messaging:t1" || b.EventID == 0 || b.Seq == 0 {
			t.Fatalf("body %s", q.Body)
		}
		changed := receiver.Request{Header: q.Header, Body: []byte(strings.Replace(string(q.Body), "first hello", "first hellO", 1))}
		if receiver.Verify(a.Secret, changed, time.Minute) {
			t.Fatal("a changed body verifies")
		}
	})

	t.Run("a failed call retries on the schedule with the same delivery ID", func(t *testing.T) {
		rcv.Fail("/a", http.StatusInternalServerError)
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "retry me"})
		if _, ok := rcv.Wait("/a", 15*time.Second, func(r []receiver.Request) bool { return len(texts(r, "retry me")) >= 2 }); !ok {
			t.Fatal("no retry within 15 s")
		}
		rcv.Fail("/a", 0)
		got, ok := rcv.Wait("/a", 15*time.Second, func(r []receiver.Request) bool {
			return len(r) > 0 && r[len(r)-1].Status == http.StatusOK && len(texts(r, "retry me")) >= 3
		})
		if !ok {
			t.Fatalf("no successful retry: %d calls", len(got))
		}
		var tries []receiver.Request
		for _, q := range got {
			if len(texts([]receiver.Request{q}, "retry me")) == 1 {
				tries = append(tries, q)
			}
		}
		for i, q := range tries {
			if q.Header.Get("X-Parley-Delivery-Id") != tries[0].Header.Get("X-Parley-Delivery-Id") {
				t.Fatalf("attempt %d has another delivery ID", i)
			}
			if q.Header.Get("X-Parley-Attempt") != strings.TrimSpace(string(rune('0'+i))) {
				t.Fatalf("attempt %d has X-Parley-Attempt %s", i, q.Header.Get("X-Parley-Attempt"))
			}
			if i > 0 && q.At.Sub(tries[i-1].At) < 1500*time.Millisecond {
				t.Fatalf("attempt %d came %s after the previous one; the schedule says 2 s", i, q.At.Sub(tries[i-1].At))
			}
		}
		var log struct {
			Deliveries []struct {
				DeliveryID string `json:"delivery_id"`
				Status     string `json:"status"`
				Attempt    int    `json:"attempt"`
			} `json:"deliveries"`
		}
		srv.must(http.StatusOK, "GET", "/v1/webhooks/"+a.ID+"/deliveries", nil).Decode(t, &log)
		statuses := map[string]bool{}
		for _, d := range log.Deliveries {
			if d.DeliveryID == tries[0].Header.Get("X-Parley-Delivery-Id") {
				statuses[d.Status] = true
			}
		}
		if !statuses["failed"] || !statuses["delivered"] {
			t.Fatalf("deliveries log of the retried delivery: %+v", statuses)
		}
	})

	t.Run("a resend delivers again", func(t *testing.T) {
		first := rcv.Requests("/a")[0]
		id := first.Header.Get("X-Parley-Delivery-Id")
		before := len(rcv.Requests("/a"))
		srv.must(http.StatusAccepted, "POST", "/v1/webhooks/"+a.ID+"/deliveries/"+id+"/resend", nil)
		got, ok := rcv.Wait("/a", 15*time.Second, func(r []receiver.Request) bool { return len(r) > before })
		if !ok || got[len(got)-1].Header.Get("X-Parley-Delivery-Id") != id {
			t.Fatal("the resend did not deliver the same delivery")
		}
		other := createHook(t, srv, rcv.URL()+"/other", map[string]any{})
		checkProblem(t, srv.do("POST", "/v1/webhooks/"+other.ID+"/deliveries/"+id+"/resend", nil), http.StatusNotFound, "not_found")
		checkProblem(t, n.server(t, f.Other).do("POST", "/v1/webhooks/"+a.ID+"/deliveries/"+id+"/resend", nil), http.StatusNotFound, "not_found")
		srv.must(http.StatusNoContent, "DELETE", "/v1/webhooks/"+other.ID, nil)
	})

	t.Run("a dead webhook does not delay another and pauses after 50 failures", func(t *testing.T) {
		b := createHook(t, srv, rcv.URL()+"/b", map[string]any{"events": []string{"message.*"}})
		rcv.Fail("/b", http.StatusServiceUnavailable)
		start := time.Now()
		for i := 0; i < 50; i++ {
			ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "burst " + string(rune('A'+i%26))})
		}
		if _, ok := rcv.Wait("/a", 30*time.Second, func(r []receiver.Request) bool { return len(texts(r, "burst")) >= 50 }); !ok {
			t.Fatalf("the healthy webhook got %d of 50 calls", len(texts(rcv.Requests("/a"), "burst")))
		}
		t.Logf("the healthy webhook got 50 calls in %s while the other one failed", time.Since(start))
		waitUntil(t, 60*time.Second, func() bool {
			var h hookView
			srv.must(http.StatusOK, "GET", "/v1/webhooks/"+b.ID, nil).Decode(t, &h)
			return h.Status == "paused"
		}, "the failing webhook is not paused after 50 failures")
		var paused int
		if err := dbtest.Conn(t, f.DBT.AdminDSN).QueryRow(context.Background(),
			`SELECT count(*) FROM audit_log WHERE action = 'webhook.paused' AND target = $1`, "webhook:"+b.ID).Scan(&paused); err != nil || paused != 1 {
			t.Fatalf("audit rows for the pause: %d (%v)", paused, err)
		}
		time.Sleep(3 * time.Second) // retries that were already scheduled find the webhook paused
		count := len(rcv.Requests("/b"))
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "after pause"})
		rcv.Wait("/a", 15*time.Second, func(r []receiver.Request) bool { return len(texts(r, "after pause")) == 1 })
		time.Sleep(2 * time.Second)
		if got := len(rcv.Requests("/b")); got != count {
			t.Fatalf("a paused webhook got %d more calls", got-count)
		}
	})

	// NFR-011 names a 5-minute outage: `just nightly` runs it (PARLEY_NIGHTLY=1); `just test` uses 30 s (D-196).
	outage := 30 * time.Second
	if os.Getenv("PARLEY_NIGHTLY") == "1" {
		outage = 5 * time.Minute
	}
	t.Run("with QueueBox stopped for "+outage.String()+", sends succeed and every delivery arrives after the restart", func(t *testing.T) {
		qb.Stop(t)
		for i := 0; i < 3; i++ {
			ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "during outage " + string(rune('A'+i))})
		}
		time.Sleep(outage)
		if got := texts(rcv.Requests("/a"), "during outage"); len(got) != 0 {
			t.Fatalf("calls arrived while QueueBox was stopped: %v", got)
		}
		qb.Start(t)
		got, ok := rcv.Wait("/a", 60*time.Second, func(r []receiver.Request) bool { return len(texts(r, "during outage")) >= 3 })
		if !ok {
			t.Fatalf("after the restart %d of 3 deliveries arrived", len(texts(got, "during outage")))
		}
	})
}

func TestSCN_INT_007_HandlesWebhook(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	rcv := receiver.New()
	t.Cleanup(rcv.Close)
	_, port := testkit.ListenAll(t, rf.N.S.Deliverer)
	testkit.StartQueueBox(t, rf.DBT, testkit.HostURL(port), testDeliverToken, nil)
	createHook(t, rf.Server, rcv.URL()+"/handles", map[string]any{"disclosure": "handles"})
	createHook(t, rf.Server, rcv.URL()+"/full", map[string]any{})

	rae := rf.N.user(t, rf.Acme, testkit.ID("rae"))
	ana := rf.N.user(t, rf.Acme, testkit.ID("ana"))
	eve := rf.N.user(t, rf.Acme, testkit.ID("eve"))
	rae.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "review notes"})
	ana.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "author reply"})
	eve.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "for the editor", "audience": []string{"editor"}})
	rf.Server.must(http.StatusOK, "PATCH", "/v1/users/"+string(testkit.ID("rae")), map[string]any{"name": "Cnry91c2 Rae Voss"})
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review/m1/stage", map[string]any{"stage": "decided"})

	done := func(r []receiver.Request) bool {
		seen := map[string]bool{}
		for _, q := range r {
			seen[decodeHook(t, q).Type] = true
		}
		return seen["message.new"] && seen["channel.stage_changed"]
	}
	handles, ok := rcv.Wait("/handles", 30*time.Second, done)
	if !ok {
		t.Fatalf("the handles webhook got %d calls", len(handles))
	}
	full, ok := rcv.Wait("/full", 30*time.Second, func(r []receiver.Request) bool { return done(r) && len(texts(r, "")) >= 3 })
	if !ok {
		t.Fatalf("the full webhook got %d calls", len(full))
	}
	time.Sleep(2 * time.Second)
	handles = rcv.Requests("/handles")
	var all strings.Builder
	sawAlias := false
	for _, q := range handles {
		b := string(q.Body)
		all.WriteString(b)
		for _, label := range []string{"ana", "rae", "rex", "eve"} {
			p := testkit.People[label]
			for _, canary := range []string{string(p.ID), p.Name, p.Email, strings.Fields(p.Name)[0]} {
				if strings.Contains(b, canary) {
					t.Errorf("a handles payload holds %s's %q: %s", label, canary, b)
				}
			}
		}
		if decodeHook(t, q).Type == "user.updated" {
			t.Errorf("a handles webhook got a user event: %s", b)
		}
		if strings.Contains(b, `"level":"full"`) {
			t.Errorf("a handles payload has a full reference: %s", b)
		}
		if strings.Contains(b, `"id":"h_`) && strings.Contains(b, "Reviewer 1") {
			sawAlias = true
		}
	}
	if !sawAlias {
		t.Fatalf("no handles payload carries a handle and the alias Reviewer 1: %s", all.String())
	}
	if !strings.Contains(all.String(), "for the editor") {
		t.Fatal("the handles webhook (the customer's backend) misses the restricted message")
	}
	var fullBodies strings.Builder
	for _, q := range rcv.Requests("/full") {
		fullBodies.Write(q.Body)
	}
	if !strings.Contains(fullBodies.String(), `"id":"`+string(testkit.ID("rae"))+`"`) {
		t.Fatalf("the full webhook carries no user ID of rae: %s", fullBodies.String())
	}
	if !strings.Contains(fullBodies.String(), `"type":"user.updated"`) {
		t.Fatal("the full webhook got no user event")
	}
}
