package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/db/dbtest"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_INT_004_Ingest(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	testkit.Secret("deliver token", testDeliverToken)
	_, port := testkit.ListenAll(t, rf.N.S.Deliverer)
	qb := testkit.StartQueueBox(t, rf.DBT, testkit.HostURL(port), testDeliverToken, nil)
	admin := dashboardClient(t, rf.N, "ops@example.com", true)
	acme, other := rf.Acme.ID().String(), rf.Other.ID().String()
	admin.must(http.StatusOK, "PATCH", "/v1/admin/settings", map[string]any{"ingest": map[string]any{"apps": []string{acme}}})
	conn := dbtest.Conn(t, rf.DBT.AdminDSN)

	post := func(cmd map[string]any) int {
		t.Helper()
		b, _ := json.Marshal(cmd)
		req, _ := http.NewRequest("POST", qb.InboxURL+"/inbox/parley", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+qb.IngestTok)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	state := func(id string) (st, lastErr string) {
		t.Helper()
		var e *string
		err := conn.QueryRow(context.Background(), `SELECT state, last_error FROM queuebox.inbox WHERE source = 'parley-ingest' AND idempotency_key = $1`, id).Scan(&st, &e)
		if err != nil {
			return "", ""
		}
		if e != nil {
			lastErr = *e
		}
		return st, lastErr
	}
	waitState := func(id, want string) string {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			st, lastErr := state(id)
			if st == want {
				return lastErr
			}
			if time.Now().After(deadline) {
				t.Fatalf("after 30s: inbox row %s did not reach %s: state %q, error %q", id, want, st, lastErr)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	count := func(text string) int {
		t.Helper()
		var c int
		if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM parley.messages WHERE app_id = $1 AND text = $2`, rf.Acme.ID(), text).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	send := func(key, text string) map[string]any {
		return map[string]any{"id": acme + ":" + key, "app_id": acme, "type": "message.send",
			"data": map[string]any{"cid": "review:m1", "user_id": string(ana), "text": text}}
	}

	t.Run("a command posted two times makes one message", func(t *testing.T) {
		if c := post(send("k1", "ingest once")); c != http.StatusAccepted {
			t.Fatalf("first post: %d", c)
		}
		if c := post(send("k1", "ingest once")); c != http.StatusOK {
			t.Fatalf("second post: %d, want 200 duplicate", c)
		}
		waitState(acme+":k1", "processed")
		if n := count("ingest once"); n != 1 {
			t.Fatalf("%d messages, want 1", n)
		}
	})

	t.Run("a redelivery after the commit does nothing", func(t *testing.T) {
		// The worker committed the command and stopped before QueueBox completed the row: the same command
		// arrives again.
		cmd := send("k2", "ingest after crash")
		raw, _ := json.Marshal(cmd)
		if err := rf.N.S.Ingest.Handle(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
		if c := post(cmd); c != http.StatusAccepted {
			t.Fatalf("post: %d", c)
		}
		waitState(acme+":k2", "processed")
		if n := count("ingest after crash"); n != 1 {
			t.Fatalf("%d messages, want 1", n)
		}
	})

	t.Run("a command for an app outside ingest.apps is dead with the reason", func(t *testing.T) {
		post(map[string]any{"id": other + ":k1", "app_id": other, "type": "user.upsert", "data": map[string]any{"id": "u1"}})
		if e := waitState(other+":k1", "dead"); !strings.Contains(e, "ingest.apps") {
			t.Fatalf("reason %q", e)
		}
	})

	t.Run("invalid commands are dead with the reason", func(t *testing.T) {
		for key, c := range map[string]struct {
			cmd  map[string]any
			want string
		}{
			"bad-prefix": {map[string]any{"id": other + ":x", "app_id": acme, "type": "user.upsert", "data": map[string]any{"id": "u1"}}, "<app_id>:<key>"},
			"bad-type":   {map[string]any{"id": acme + ":bad-type", "app_id": acme, "type": "user.explode", "data": map[string]any{}}, "not known"},
			"bad-data":   {map[string]any{"id": acme + ":bad-data", "app_id": acme, "type": "channel.stage", "data": map[string]any{"cid": "review:m1", "stage": 3}}, "data does not match"},
			"bad-rule":   {map[string]any{"id": acme + ":bad-rule", "app_id": acme, "type": "message.send", "data": map[string]any{"cid": "review:none", "user_id": string(ana), "text": "x"}}, "not_found"},
		} {
			post(c.cmd)
			if e := waitState(c.cmd["id"].(string), "dead"); !strings.Contains(e, c.want) {
				t.Fatalf("%s: reason %q, want %q", key, e, c.want)
			}
		}
	})

	t.Run("channel.stage moves the stage", func(t *testing.T) {
		post(map[string]any{"id": acme + ":stage", "app_id": acme, "type": "channel.stage", "data": map[string]any{"cid": "review:m1", "stage": "decided"}})
		waitState(acme+":stage", "processed")
		r := rf.Server.must(http.StatusOK, "GET", "/v1/channels/review/m1", nil).JSON(t)
		if st := r["channel"].(map[string]any)["policy"].(map[string]any)["stage"]; st != "decided" {
			t.Fatalf("stage %v", st)
		}
	})

	t.Run("a system message and a member command run with the server rules", func(t *testing.T) {
		post(map[string]any{"id": acme + ":sys", "app_id": acme, "type": "message.send", "data": map[string]any{"cid": "review:m1", "user_id": nil, "text": "ingest system note"}})
		post(map[string]any{"id": acme + ":down", "app_id": acme, "type": "member.set_party", "data": map[string]any{"cid": "review:m1", "user_id": string(ana), "party": "reviewer"}})
		waitState(acme+":sys", "processed")
		if n := count("ingest system note"); n != 1 {
			t.Fatalf("%d system messages", n)
		}
		// Moving the author to the reviewer party would show the author to the reviewers at a higher level later;
		// the server API refuses it, so ingest does too.
		if e := waitState(acme+":down", "dead"); e == "" {
			t.Fatal("no reason")
		}
	})

	t.Run("notification.create notifies users", func(t *testing.T) {
		if c := post(map[string]any{"id": acme + ":ntf", "app_id": acme, "type": "notification.create", "data": map[string]any{
			"user_ids": []string{string(ana)}, "category": "billing", "title": "Ingest invoice"}}); c != http.StatusAccepted {
			st, e := state(acme + ":ntf")
			t.Fatalf("post: %d (%s %s)", c, st, e)
		}
		waitState(acme+":ntf", "processed")
		var l notificationList
		rf.N.user(t, rf.Acme, ana).must(http.StatusOK, "GET", "/v1/notifications?category=billing", nil).Decode(t, &l)
		if len(l.Notifications) != 1 || l.Notifications[0].Title != "Ingest invoice" {
			t.Fatalf("notifications %+v", l)
		}
	})
}
