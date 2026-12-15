package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

func dbExec(ctx context.Context, q string, args ...any) (int64, error) {
	return drel.MustFromContext(ctx).Exec(ctx, q, args...)
}

// setBlocklist assigns one blocklist to the messaging type with an action.
func setBlocklist(t *testing.T, srv *client, name, action string) {
	t.Helper()
	cfg := srv.must(http.StatusOK, "GET", "/v1/channel-types/messaging", nil).JSON(t)["config"].(map[string]any)
	cfg["blocklists"] = []map[string]any{{"name": name, "action": action}}
	srv.must(http.StatusOK, "PUT", "/v1/channel-types/messaging", map[string]any{"config": cfg})
}

func TestSCN_MOD_002_Blocklists(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	send := func(text string) response {
		return ben.do("POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": text})
	}

	srv.must(http.StatusOK, "PUT", "/v1/blocklists/spam", map[string]any{"mode": "word", "words": []string{"spam"}})
	// A channel type cannot name a list that does not exist, and a list in use cannot be deleted.
	cfg := srv.must(http.StatusOK, "GET", "/v1/channel-types/messaging", nil).JSON(t)["config"].(map[string]any)
	cfg["blocklists"] = []map[string]any{{"name": "nope", "action": "block"}}
	srv.must(http.StatusBadRequest, "PUT", "/v1/channel-types/messaging", map[string]any{"config": cfg})

	t.Run("block refuses normalized matches with a reason", func(t *testing.T) {
		setBlocklist(t, srv, "spam", "block")
		for _, text := range []string{"SP4M", "spám", "buy $p@m now", "Spam!"} {
			r := send(text)
			if r.Status != http.StatusBadRequest || r.JSON(t)["code"] != "blocklist_blocked" {
				t.Fatalf("%q: %d %s, want 400 blocklist_blocked", text, r.Status, r.Body)
			}
		}
		if r := send("spammer and aspamb are other words"); r.Status != http.StatusOK {
			t.Fatalf("whole words only: %d %s", r.Status, r.Body)
		}
		srv.must(http.StatusConflict, "DELETE", "/v1/blocklists/spam", nil)
		// An edit runs the same check.
		id := send("clean").JSON(t)["id"].(string)
		if r := ben.do("PATCH", "/v1/messages/"+id, map[string]any{"text": "sp4m"}); r.Status != http.StatusBadRequest {
			t.Fatalf("edit to a blocked word: %d %s", r.Status, r.Body)
		}
	})

	t.Run("mask stores asterisks", func(t *testing.T) {
		setBlocklist(t, srv, "spam", "mask")
		m := send("spam").JSON(t)
		if m["text"] != "****" {
			t.Fatalf("masked text %q, want ****", m["text"])
		}
		var stored string
		f.Must(t, func(ctx context.Context) error {
			return dbRow(ctx, `SELECT text FROM messages WHERE id = $1`, []any{m["id"]}, &stored)
		})
		if stored != "****" {
			t.Fatalf("stored text %q, want ****", stored)
		}
		if got := send("no SPÁM here").JSON(t)["text"]; got != "no **** here" {
			t.Fatalf("masked text %q", got)
		}
	})

	t.Run("flag sends and files a flag", func(t *testing.T) {
		setBlocklist(t, srv, "spam", "flag")
		m := send("more spam").JSON(t)
		if m["text"] != "more spam" {
			t.Fatalf("a flag list changed the text: %q", m["text"])
		}
		var flags []struct {
			Kind    string `json:"kind"`
			Reason  string `json:"reason"`
			Status  string `json:"status"`
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		srv.must(http.StatusOK, "GET", "/v1/flags?status=open", nil).Decode(t, &struct {
			Flags *[]struct {
				Kind    string `json:"kind"`
				Reason  string `json:"reason"`
				Status  string `json:"status"`
				Message struct {
					ID string `json:"id"`
				} `json:"message"`
			} `json:"flags"`
		}{&flags})
		if len(flags) != 1 || flags[0].Message.ID != m["id"] || flags[0].Reason != "blocklist:spam" || flags[0].Kind != "flag" {
			t.Fatalf("flags %+v, want one blocklist flag of %v", flags, m["id"])
		}
	})

	t.Run("regex lists match the normalized text", func(t *testing.T) {
		srv.must(http.StatusOK, "PUT", "/v1/blocklists/links", map[string]any{"mode": "regex", "words": []string{`fr[e]+ m[o]ney`}})
		setBlocklist(t, srv, "links", "mask")
		if got := send("get FR33 M0NEY today").JSON(t)["text"]; got != "get **** ***** today" {
			t.Fatalf("regex mask %q", got)
		}
		srv.must(http.StatusBadRequest, "PUT", "/v1/blocklists/bad", map[string]any{"mode": "regex", "words": []string{"("}})
	})
}

func TestSCN_MOD_003_Bans(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	for _, id := range []string{"t1", "t2"} {
		srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": id, "members": members("ana", "ben")})
	}
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	sock := connect(t, n, f.Acme, testkit.ID("ben"))

	srv.must(http.StatusNoContent, "POST", "/v1/bans", map[string]any{"user_id": testkit.ID("ben"), "reason": "spam", "expires_in_s": 3600})
	if ev := sock.waitFor("user.banned", 5*time.Second); ev["expires_at"] == nil {
		t.Fatalf("user.banned %v has no expires_at", ev)
	}
	if code := sock.closeCode(5 * time.Second); code != 4003 {
		t.Fatalf("an app-wide ban closed the socket with %d, want 4003", code)
	}
	for _, id := range []string{"t1", "t2"} {
		r := ben.do("POST", "/v1/channels/messaging/"+id+"/messages", map[string]any{"text": "hi"})
		if r.Status != http.StatusForbidden || r.JSON(t)["code"] != "user_banned" {
			t.Fatalf("%s: %d %s, want 403 user_banned", id, r.Status, r.Body)
		}
	}
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "others are not affected"})
	tok, err := auth.SignUserToken(f.Acme.Secret, testkit.ID("ben"), time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	again := dialSocket(t, n, "")
	again.send(map[string]any{"type": "auth", "api_key": f.Acme.APIKey, "token": tok})
	if code := again.closeCode(5 * time.Second); code != 4003 {
		t.Fatalf("a banned user's new socket closed with %d, want 4003", code)
	}
	var bans struct {
		Bans []struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
			CID string `json:"cid"`
		} `json:"bans"`
	}
	srv.must(http.StatusOK, "GET", "/v1/bans?active=true", nil).Decode(t, &bans)
	if len(bans.Bans) != 1 || bans.Bans[0].User.ID != string(testkit.ID("ben")) || bans.Bans[0].CID != "" {
		t.Fatalf("bans %+v", bans)
	}
	if rows := auditRows(t, f, "user.banned"); len(rows) != 1 {
		t.Fatalf("%d user.banned audit rows, want 1", len(rows))
	}

	// After expiry the sends work.
	f.Must(t, func(ctx context.Context) error {
		_, err := dbExec(ctx, `UPDATE bans SET expires_at = now() - interval '1 second'`)
		return err
	})
	ben.must(http.StatusOK, "POST", "/v1/channels/messaging/t2/messages", map[string]any{"text": "back"})

	t.Run("channel ban", func(t *testing.T) {
		srv.must(http.StatusNoContent, "POST", "/v1/bans", map[string]any{"user_id": testkit.ID("ben"), "cid": "messaging:t1"})
		if r := ben.do("POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "hi"}); r.Status != http.StatusForbidden {
			t.Fatalf("channel ban: %d %s", r.Status, r.Body)
		}
		ben.must(http.StatusOK, "POST", "/v1/channels/messaging/t2/messages", map[string]any{"text": "other channel"})
		srv.must(http.StatusNoContent, "DELETE", "/v1/bans?user_id="+string(testkit.ID("ben"))+"&cid=messaging:t1", nil)
		ben.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "unbanned"})
		srv.must(http.StatusNotFound, "DELETE", "/v1/bans?user_id="+string(testkit.ID("ben"))+"&cid=messaging:t1", nil)
	})

	t.Run("a member cannot ban without the grant", func(t *testing.T) {
		r := ana.do("POST", "/v1/bans", map[string]any{"user_id": testkit.ID("ben"), "cid": "messaging:t1"})
		if r.Status != http.StatusForbidden {
			t.Fatalf("member ban: %d %s", r.Status, r.Body)
		}
		if r := ana.do("POST", "/v1/bans", map[string]any{"user_id": testkit.ID("ben")}); r.Status != http.StatusForbidden {
			t.Fatalf("member app ban: %d %s", r.Status, r.Body)
		}
	})
}

func TestSCN_MOD_004_SlowMode(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben", "mia")})
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	mia := n.user(t, f.Acme, testkit.ID("mia"))
	// A member without freeze_channel cannot set slow mode.
	ben.must(http.StatusForbidden, "PATCH", "/v1/channels/messaging/t1", map[string]any{"slow_mode_s": 30})
	ch := srv.must(http.StatusOK, "PATCH", "/v1/channels/messaging/t1", map[string]any{"slow_mode_s": 30}).JSON(t)
	if ch["channel"].(map[string]any)["slow_mode_s"] != float64(30) {
		t.Fatalf("channel %v has no slow_mode_s 30", ch["channel"])
	}
	ben.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "one"})
	r := ben.do("POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "two"})
	if r.Status != http.StatusTooManyRequests || r.JSON(t)["code"] != "slow_mode" {
		t.Fatalf("second send: %d %s, want 429 slow_mode", r.Status, r.Body)
	}
	if wait, err := strconv.Atoi(r.Header.Get("Retry-After")); err != nil || wait < 1 || wait > 30 {
		t.Fatalf("Retry-After %q, want 1 to 30", r.Header.Get("Retry-After"))
	}
	// mia has the app role moderator.
	for range 3 {
		mia.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "mod"})
	}
	// After the cooldown ben sends again.
	f.Must(t, func(ctx context.Context) error {
		_, err := dbExec(ctx, `UPDATE messages SET created_at = created_at - interval '31 seconds' WHERE cid = 'messaging:t1'`)
		return err
	})
	ben.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "three"})
}

func TestSCN_MOD_005_ModerationWebhooks(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	rcv := receiver.New()
	t.Cleanup(rcv.Close)
	_, port := testkit.ListenAll(t, rf.N.S.Deliverer)
	testkit.StartQueueBox(t, rf.DBT, testkit.HostURL(port), testDeliverToken, nil)
	createHook(t, rf.Server, rcv.URL()+"/full", map[string]any{"events": []string{"user.banned", "flag.new", "report.new"}})
	rf.Server.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ana := rf.N.user(t, rf.Acme, testkit.ID("ana"))
	ben := rf.N.user(t, rf.Acme, testkit.ID("ben"))
	msg := ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "rude"}).JSON(t)["id"].(string)
	flag := ben.must(http.StatusCreated, "POST", "/v1/flags", map[string]any{"message_id": msg, "reason": "rude"}).JSON(t)
	if flag["status"] != "open" {
		t.Fatalf("flag answer %v", flag)
	}
	ben.must(http.StatusCreated, "POST", "/v1/reports", map[string]any{"user_id": testkit.ID("ana"), "cid": "messaging:t1", "reason": "abuse"})
	rf.Server.must(http.StatusNoContent, "POST", "/v1/bans", map[string]any{"user_id": testkit.ID("ana"), "reason": "abuse"})

	got, ok := rcv.Wait("/full", 30*time.Second, func(r []receiver.Request) bool { return len(r) >= 3 })
	if !ok {
		t.Fatalf("the webhook got %d calls, want 3", len(got))
	}
	byType := map[string]map[string]any{}
	for _, q := range got {
		var body map[string]any
		if err := json.Unmarshal(q.Body, &body); err != nil {
			t.Fatal(err)
		}
		byType[body["type"].(string)] = body
	}
	fl, _ := byType["flag.new"]["flag"].(map[string]any)
	if fl == nil || fl["id"] != flag["id"] || fl["reason"] != "rude" || fl["message"].(map[string]any)["text"] != "rude" ||
		fl["reporter"].(map[string]any)["id"] != string(testkit.ID("ben")) {
		t.Fatalf("flag.new %v", byType["flag.new"])
	}
	rp, _ := byType["report.new"]["flag"].(map[string]any)
	if rp == nil || rp["kind"] != "report" || rp["user"].(map[string]any)["id"] != string(testkit.ID("ana")) {
		t.Fatalf("report.new %v", byType["report.new"])
	}
	if u, _ := byType["user.banned"]["user"].(map[string]any); u == nil || u["id"] != string(testkit.ID("ana")) {
		t.Fatalf("user.banned %v", byType["user.banned"])
	}
}
