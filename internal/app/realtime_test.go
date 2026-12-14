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

func TestSCN_CHAT_010_Typing(t *testing.T) {
	f := testkit.NewFixture(t)
	n1 := startNode(t, f.Env, "all", nil)
	n2 := startNode(t, f.Env, "api", nil)
	srv := n1.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})

	ana := connect(t, n1, f.Acme, testkit.ID("ana"))
	ben := connect(t, n2, f.Acme, testkit.ID("ben"))
	mallory := connect(t, n1, f.Other, "mallory")

	ana.send(map[string]string{"type": "typing.start", "cid": "messaging:t1"})
	start := ben.waitFor("typing.start", 3*time.Second)
	if start["cid"] != "messaging:t1" || start["user"].(map[string]any)["id"] != string(testkit.ID("ana")) {
		t.Fatalf("typing.start carries %v", start)
	}
	last := time.Now()
	// A second start within 2 s is not forwarded; it does not extend the 6 s either.
	ana.send(map[string]string{"type": "typing.start", "cid": "messaging:t1"})
	stop := ben.next(8 * time.Second)
	if stop["type"] != "typing.stop" {
		t.Fatalf("after typing.start the next frame is %v, want typing.stop", stop)
	}
	if d := time.Since(last); d < 5500*time.Millisecond || d > 7500*time.Millisecond {
		t.Fatalf("typing.stop came %s after the last start, want about 6 s", d)
	}

	ana.send(map[string]string{"type": "typing.start", "cid": "messaging:t1"})
	ben.waitFor("typing.start", 3*time.Second)
	ana.send(map[string]string{"type": "typing.stop", "cid": "messaging:t1"})
	ben.waitFor("typing.stop", time.Second)

	// A non-member's typing reaches nobody; no frame goes to other apps.
	ben.send(map[string]string{"type": "typing.start", "cid": "messaging:nope"})
	for {
		fr, err := ana.read(500 * time.Millisecond)
		if err != nil {
			break
		}
		if fr["type"] == "typing.start" {
			t.Fatalf("ana got %v", fr)
		}
	}
	for {
		fr, err := mallory.read(300 * time.Millisecond)
		if err != nil {
			break
		}
		if fr["type"] != "user.presence.changed" { // her own presence
			t.Fatalf("mallory got a frame: %v", fr)
		}
	}
}

func TestSCN_CHAT_011_PresenceAndInvisible(t *testing.T) {
	f := testkit.NewFixture(t)
	n1 := startNode(t, f.Env, "all", nil)
	n2 := startNode(t, f.Env, "api", nil)
	srv := n1.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ana := connect(t, n1, f.Acme, testkit.ID("ana"))

	ben := connect(t, n2, f.Acme, testkit.ID("ben"))
	benPresence := func() map[string]any {
		t.Helper()
		for {
			fr := ana.waitFor("user.presence.changed", 3*time.Second)
			if fr["user"].(map[string]any)["id"] == "ben" {
				return fr
			}
		}
	}
	fr := benPresence()
	if fr["online"] != true {
		t.Fatalf("presence frame %v, want ben online", fr)
	}
	online := func() any {
		var item struct {
			Members []struct {
				User map[string]any `json:"user"`
			} `json:"members"`
		}
		n1.user(t, f.Acme, testkit.ID("ana")).must(http.StatusOK, "GET", "/v1/channels/messaging/t1", nil).Decode(t, &item)
		for _, m := range item.Members {
			if m.User["id"] == "ben" {
				return m.User["online"]
			}
		}
		return nil
	}
	if v := online(); v != true {
		t.Fatalf("ben in ana's member list: online %v, want true", v)
	}

	ben.conn.Close(1000, "")
	fr = benPresence()
	if fr["online"] != false {
		t.Fatalf("presence frame %v, want ben offline", fr)
	}

	srv.must(http.StatusOK, "PATCH", "/v1/users/ben", map[string]any{"invisible": true})
	ana.waitFor("user.updated", 3*time.Second)
	connect(t, n2, f.Acme, testkit.ID("ben"))
	for {
		fr, err := ana.read(time.Second)
		if err != nil {
			break
		}
		if fr["type"] == "user.presence.changed" && fr["user"].(map[string]any)["id"] == "ben" {
			t.Fatalf("an invisible user made a presence frame: %v", fr)
		}
	}
	if v := online(); v != false {
		t.Fatalf("invisible ben in ana's member list: online %v, want false", v)
	}
}
