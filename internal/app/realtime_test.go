package app_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/testkit"
)

func members(list ...string) []map[string]string {
	out := make([]map[string]string, 0, len(list))
	for _, l := range list {
		out = append(out, map[string]string{"user_id": string(testkit.ID(l))})
	}
	return out
}

func TestSCN_RT_001_SocketAuthAndIdle(t *testing.T) {
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "api", func(s *app.Server) { s.Hub.Idle = time.Second })

	start := time.Now()
	silent := dialSocket(t, n, "")
	if code := silent.closeCode(8 * time.Second); code != 4000 {
		t.Fatalf("no auth frame: close code %d, want 4000", code)
	}
	if took := time.Since(start); took < 4*time.Second {
		t.Fatalf("closed after %s, want about 5 s", took)
	}

	bad := dialSocket(t, n, "")
	bad.send(map[string]string{"type": "auth", "api_key": f.Acme.APIKey, "token": "not-a-token"})
	if code := bad.closeCode(3 * time.Second); code != 4001 {
		t.Fatalf("bad token: close code %d, want 4001", code)
	}

	ok := connect(t, n, f.Acme, testkit.ID("ana"))
	if code := ok.closeCode(3 * time.Second); code != 4000 {
		t.Fatalf("idle socket: close code %d, want 4000", code)
	}
}

func TestSCN_RT_002_EventsInOrderOnlyToMembers(t *testing.T) {
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})

	ben := connect(t, n, f.Acme, testkit.ID("ben"))
	mallory := connect(t, n, f.Other, "mallory")
	ana := n.user(t, f.Acme, testkit.ID("ana"))

	var sent struct{ ID string }
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "hello"}).Decode(t, &sent)
	ana.must(http.StatusOK, "PATCH", "/v1/messages/"+sent.ID, map[string]any{"text": "hello again"})
	ana.must(http.StatusOK, "POST", "/v1/messages/"+sent.ID+"/reactions", map[string]any{"type": "like"})
	ana.must(http.StatusOK, "DELETE", "/v1/messages/"+sent.ID, nil)
	srv.must(http.StatusOK, "PATCH", "/v1/users/"+string(testkit.ID("ana")), map[string]any{"name": "Ana Q"})

	var got []string
	for len(got) < 5 {
		fr := ben.next(3 * time.Second)
		typ, _ := fr["type"].(string)
		switch typ {
		case "reaction.new":
			r := fr["reaction"].(map[string]any)
			counts := fr["message"].(map[string]any)["reaction_counts"].(map[string]any)
			if r["type"] != "like" || r["message_id"] != sent.ID || r["user"].(map[string]any)["id"] != string(testkit.ID("ana")) || counts["like"] != 1.0 {
				t.Fatalf("reaction.new carries %v", fr)
			}
			got = append(got, typ)
		case "message.new", "message.updated", "message.deleted":
			msg := fr["message"].(map[string]any)
			if msg["id"] != sent.ID {
				t.Fatalf("%s for message %v, want %s", typ, msg["id"], sent.ID)
			}
			got = append(got, typ)
		case "user.updated":
			if u := fr["user"].(map[string]any); u["id"] != string(testkit.ID("ana")) || u["name"] != "Ana Q" {
				t.Fatalf("user.updated carries %v", u)
			}
			got = append(got, typ)
		}
	}
	want := []string{"message.new", "message.updated", "reaction.new", "message.deleted", "user.updated"}
	if !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	if fr, err := mallory.read(500 * time.Millisecond); err == nil {
		t.Fatalf("mallory got a frame: %v", fr)
	}
}

func TestSCN_RT_003_TwoNodesWithAndWithoutNotify(t *testing.T) {
	f := testkit.NewFixture(t)
	n1 := startNode(t, f.Env, "all", nil)
	n2 := startNode(t, f.Env, "api", nil)
	n1.server(t, f.Acme).must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})

	// Every parley_wake notification must come from a waker connection, never from a send transaction.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watch, err := pgx.Connect(ctx, f.DBT.AppDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close(context.Background())
	if _, err := watch.Exec(ctx, "LISTEN parley_wake"); err != nil {
		t.Fatal(err)
	}
	senders := make(chan uint32, 1000)
	go func() {
		for {
			nt, err := watch.WaitForNotification(ctx)
			if err != nil {
				close(senders)
				return
			}
			senders <- nt.PID
		}
	}()

	ben := connect(t, n2, f.Acme, testkit.ID("ben"))
	ana := n1.user(t, f.Acme, testkit.ID("ana"))
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "via notify"})
	if fr := ben.waitFor("message.new", 2*time.Second); fr["message"].(map[string]any)["text"] != "via notify" {
		t.Fatalf("wrong message: %v", fr)
	}

	n2.block.Store(true)
	for i := range 5 {
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "polled"})
		start := time.Now() // the send has committed
		ben.waitFor("message.new", time.Second)
		if took := time.Since(start); took > 100*time.Millisecond {
			t.Fatalf("send %d with NOTIFY blocked reached node 2 after %s, want 100 ms or less", i, took)
		}
	}

	time.Sleep(50 * time.Millisecond)
	cancel()
	wakers := append(n1.S.Waker.PIDs(), n2.S.Waker.PIDs()...)
	count := 0
	for pid := range senders {
		count++
		if !slices.Contains(wakers, pid) {
			t.Fatalf("a parley_wake notification came from backend %d, which is not a waker connection %v", pid, wakers)
		}
	}
	if count == 0 {
		t.Fatal("no parley_wake notification was seen")
	}
}
