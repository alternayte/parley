package app_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_CHAT_012_MutesAndBlocks(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	rex := n.user(t, f.Acme, testkit.ID("rex"))

	var dm struct {
		Channel struct {
			CID string `json:"cid"`
		} `json:"channel"`
	}
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "members": members("ana", "ben")}).Decode(t, &dm)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "g1", "members": members("ana", "ben", "rex")})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ben", "rex")})
	dmPath := "/v1/channels/messaging/" + dm.Channel.CID[len("messaging:"):]

	ben.must(http.StatusNoContent, "POST", "/v1/blocks", map[string]any{"user_id": testkit.ID("ana")})
	benSock := connect(t, n, f.Acme, testkit.ID("ben"))

	t.Run("the blocked user cannot send or create in the distinct 1:1", func(t *testing.T) {
		r := ana.do("POST", dmPath+"/messages", map[string]any{"text": "hi"})
		checkProblem(t, r, http.StatusForbidden, "forbidden")
		r = ana.do("POST", "/v1/channels", map[string]any{"type": "messaging", "members": members("ben")})
		checkProblem(t, r, http.StatusForbidden, "forbidden")
		ben.must(http.StatusOK, "POST", dmPath+"/messages", map[string]any{"text": "the blocker can still write"})
	})

	t.Run("in a shared group the blocker gets seq.skip for the blocked user's messages", func(t *testing.T) {
		var sent struct {
			ID  string `json:"id"`
			Seq int64  `json:"seq"`
		}
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/g1/messages", map[string]any{"text": "from ana"}).Decode(t, &sent)
		rex.must(http.StatusOK, "POST", "/v1/channels/messaging/g1/messages", map[string]any{"text": "from rex"})

		var frames []map[string]any
		for len(frames) < 2 {
			fr := benSock.next(3 * time.Second)
			if fr["cid"] == "messaging:g1" {
				frames = append(frames, fr)
			}
		}
		if frames[0]["type"] != "seq.skip" || frames[0]["seq"] != float64(sent.Seq) || len(frames[0]) != 3 {
			t.Fatalf("first g1 frame is %v, want only seq.skip for seq %d", frames[0], sent.Seq)
		}
		if frames[1]["type"] != "message.new" {
			t.Fatalf("second g1 frame is %v, want message.new from rex", frames[1])
		}

		var page historyPage
		ben.must(http.StatusOK, "GET", "/v1/channels/messaging/g1/messages", nil).Decode(t, &page)
		if len(page.Items) != 2 || page.Items[1].Type != "seq.skip" || page.Items[1].Message != nil || page.Items[0].Type != "message" {
			t.Fatalf("ben's history is %+v, want rex's message and one seq.skip", page.Items)
		}
		rex.must(http.StatusOK, "GET", "/v1/channels/messaging/g1/messages", nil).Decode(t, &page)
		if len(page.Items) != 2 || page.Items[1].Type != "message" {
			t.Fatalf("rex's history is %+v, want both messages", page.Items)
		}
		checkProblem(t, ben.do("GET", "/v1/messages/"+sent.ID, nil), http.StatusNotFound, "not_found")

		var item channelItem
		waitUntil(t, time.Second, func() bool {
			ben.must(http.StatusOK, "GET", "/v1/channels/messaging/g1", nil).Decode(t, &item)
			return item.UnreadCount == 1
		}, "ben's g1 unread count is not 1 (only rex's message counts)")
		if item.LastMessage == nil || item.LastMessage.Text != "from rex" {
			t.Fatalf("ben's last g1 message is %+v, want rex's", item.LastMessage)
		}
	})

	t.Run("a muted channel leaves the total unread", func(t *testing.T) {
		for range 2 {
			rex.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "t1"})
		}
		var me struct {
			Total int `json:"total_unread_count"`
		}
		waitUntil(t, time.Second, func() bool {
			ben.must(http.StatusOK, "GET", "/v1/me", nil).Decode(t, &me)
			return me.Total == 3
		}, "ben's total is not 3 (1 in g1, 2 in t1)")
		ben.must(http.StatusNoContent, "POST", "/v1/mutes", map[string]any{"cid": "messaging:t1"})
		ben.must(http.StatusOK, "GET", "/v1/me", nil).Decode(t, &me)
		if me.Total != 1 {
			t.Fatalf("after the mute the total is %d, want 1", me.Total)
		}
		var item channelItem
		ben.must(http.StatusOK, "GET", "/v1/channels/messaging/t1", nil).Decode(t, &item)
		if item.Membership == nil || !item.Membership.Muted {
			t.Fatalf("t1 membership is %+v, want muted", item.Membership)
		}
		ben.must(http.StatusNoContent, "DELETE", "/v1/mutes?cid=messaging:t1", nil)
		ben.must(http.StatusOK, "GET", "/v1/me", nil).Decode(t, &me)
		if me.Total != 3 {
			t.Fatalf("after the unmute the total is %d, want 3", me.Total)
		}
		checkProblem(t, ben.do("POST", "/v1/mutes", map[string]any{"cid": "messaging:nope"}), http.StatusNotFound, "not_found")
		checkProblem(t, ben.do("POST", "/v1/mutes", map[string]any{}), http.StatusBadRequest, "validation_failed")
		ben.must(http.StatusNoContent, "POST", "/v1/mutes", map[string]any{"user_id": testkit.ID("rex"), "expiration": 60})
		ben.must(http.StatusNoContent, "DELETE", "/v1/mutes?user_id="+string(testkit.ID("rex")), nil)
	})

	t.Run("after unblock the messages show again", func(t *testing.T) {
		ben.must(http.StatusNoContent, "DELETE", "/v1/blocks?user_id="+string(testkit.ID("ana")), nil)
		var page historyPage
		ben.must(http.StatusOK, "GET", "/v1/channels/messaging/g1/messages", nil).Decode(t, &page)
		if len(page.Items) != 2 || page.Items[1].Type != "message" {
			t.Fatalf("after unblock ben's history is %+v", page.Items)
		}
		ana.must(http.StatusOK, "POST", dmPath+"/messages", map[string]any{"text": "hi again"})
	})
}

// waitUntil polls cond until it is true, or fails after the timeout.
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("after %s: %s", timeout, msg)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSCN_CHAT_014_SyncAndInbox(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t2", "members": members("ana", "rex")})
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ben := n.user(t, f.Acme, testkit.ID("ben"))

	var first struct {
		ID string `json:"id"`
	}
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "before"}).Decode(t, &first)
	ana.must(http.StatusOK, "POST", "/v1/messages/"+first.ID+"/reactions", map[string]any{"type": "like"})

	// The connection cursor is the tailer's position, which may lag the commits above under load. One sync from it
	// returns a cursor at the current snapshot: the baseline that the checks below count from.
	var base struct {
		Cursor string `json:"cursor"`
	}
	ben.must(http.StatusOK, "POST", "/v1/sync", map[string]any{"channel_cids": []string{"messaging:t1", "messaging:t2"},
		"cursor": connectionCursor(t, n, f.Acme, testkit.ID("ben"))}).Decode(t, &base)
	cursor := base.Cursor

	var ids []string
	for i := range 10 {
		var m struct {
			ID string `json:"id"`
		}
		ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "m" + string(rune('0'+i))}).Decode(t, &m)
		ids = append(ids, m.ID)
	}
	ana.must(http.StatusOK, "PATCH", "/v1/messages/"+ids[0], map[string]any{"text": "edit 1"})
	ana.must(http.StatusOK, "PATCH", "/v1/messages/"+ids[1], map[string]any{"text": "edit 2"})
	ana.must(http.StatusOK, "DELETE", "/v1/messages/"+first.ID+"/reactions?type=like", nil)
	srv.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/members", map[string]any{"members": members("rex")})
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t2/messages", map[string]any{"text": "not ben's channel"})

	var res struct {
		Events []struct {
			Type    string `json:"type"`
			CID     string `json:"cid"`
			Seq     int64  `json:"seq"`
			Message *struct {
				ID   string `json:"id"`
				Text string `json:"text"`
			} `json:"message"`
		} `json:"events"`
		Cursor string `json:"cursor"`
	}
	ben.must(http.StatusOK, "POST", "/v1/sync", map[string]any{"channel_cids": []string{"messaging:t1", "messaging:t2"}, "cursor": cursor}).Decode(t, &res)
	var got []string
	for _, e := range res.Events {
		if e.CID != "messaging:t1" {
			t.Fatalf("sync returned an event of %s", e.CID)
		}
		got = append(got, e.Type)
	}
	want := []string{}
	for range 10 {
		want = append(want, "message.new")
	}
	want = append(want, "message.updated", "message.updated", "reaction.deleted", "member.added")
	if !slices.Equal(got, want) {
		t.Fatalf("sync events %v, want %v", got, want)
	}
	for i := range 10 {
		if res.Events[i].Message.ID != ids[i] || res.Events[i].Seq != int64(i+2) {
			t.Fatalf("event %d is message %s seq %d, want %s seq %d", i, res.Events[i].Message.ID, res.Events[i].Seq, ids[i], i+2)
		}
	}
	if res.Events[10].Message.Text != "edit 1" || res.Cursor == "" || res.Cursor == cursor {
		t.Fatalf("edit text %q, cursor %q", res.Events[10].Message.Text, res.Cursor)
	}

	var again struct {
		Events []any `json:"events"`
	}
	ben.must(http.StatusOK, "POST", "/v1/sync", map[string]any{"channel_cids": []string{"messaging:t1"}, "cursor": res.Cursor}).Decode(t, &again)
	if len(again.Events) != 0 {
		t.Fatalf("a sync with the new cursor returned %d events", len(again.Events))
	}

	old, err := events.DecodeCursor(cursor)
	if err != nil {
		t.Fatal(err)
	}
	old.At = time.Now().Add(-31 * 24 * time.Hour).Unix()
	r := ben.do("POST", "/v1/sync", map[string]any{"channel_cids": []string{"messaging:t1"}, "cursor": old.Encode()})
	checkProblem(t, r, http.StatusConflict, "resync_required")
	checkProblem(t, ben.do("POST", "/v1/sync", map[string]any{"channel_cids": []string{}, "cursor": "nope"}), http.StatusBadRequest, "validation_failed")

	var inbox struct {
		Total    int `json:"total_unread_count"`
		Unread   int `json:"unread_channels"`
		Channels []struct {
			Channel struct {
				CID string `json:"cid"`
			} `json:"channel"`
		} `json:"channels"`
	}
	waitUntil(t, time.Second, func() bool {
		ben.must(http.StatusOK, "GET", "/v1/inbox", nil).Decode(t, &inbox)
		return inbox.Total == 11
	}, "ben's inbox total is not 11")
	if inbox.Unread != 1 || len(inbox.Channels) != 1 || inbox.Channels[0].Channel.CID != "messaging:t1" {
		t.Fatalf("inbox %+v", inbox)
	}

	// A run of new messages renders in one batch: a message of a user whom the viewer blocks is a seq.skip in it,
	// as it is when each event renders alone.
	var fresh struct {
		Cursor string `json:"cursor"`
	}
	ben.must(http.StatusOK, "POST", "/v1/sync", map[string]any{"channel_cids": []string{"messaging:t1"}, "cursor": res.Cursor}).Decode(t, &fresh)
	ben.must(http.StatusNoContent, "POST", "/v1/blocks", map[string]any{"user_id": testkit.ID("rex")})
	rex := n.user(t, f.Acme, testkit.ID("rex"))
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "a1"})
	rex.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "r1"})
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "a2"})
	var run struct {
		Events []struct {
			Type    string `json:"type"`
			CID     string `json:"cid"`
			Seq     int64  `json:"seq"`
			Message *struct {
				Text string `json:"text"`
			} `json:"message"`
		} `json:"events"`
	}
	ben.must(http.StatusOK, "POST", "/v1/sync", map[string]any{"channel_cids": []string{"messaging:t1"}, "cursor": fresh.Cursor}).Decode(t, &run)
	var seen []string
	for _, e := range run.Events {
		if e.CID != "messaging:t1" {
			continue
		}
		s := e.Type
		if e.Message != nil {
			s += " " + e.Message.Text
		}
		seen = append(seen, s)
	}
	if want := []string{"message.new a1", "seq.skip", "message.new a2"}; !slices.Equal(seen, want) {
		t.Fatalf("sync of a run with a blocked author: %v, want %v", seen, want)
	}
}

// connectionCursor opens a socket and returns the cursor of its connection.ok.
func connectionCursor(t *testing.T, n *node, a testkit.App, id ids.UserID) string {
	t.Helper()
	tok, err := auth.SignUserToken(a.Secret, id, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s := dialSocket(t, n, "")
	s.send(map[string]string{"type": "auth", "api_key": a.APIKey, "token": tok})
	f := s.next(5 * time.Second)
	c, _ := f["cursor"].(string)
	if c == "" {
		t.Fatalf("connection.ok has no cursor: %v", f)
	}
	_ = s.conn.Close(1000, "")
	return c
}

func TestSCN_CHAT_015_SystemAndSilentMessages(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "all", nil)
	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "t1", "members": members("ana", "ben")})
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	sock := connect(t, n, f.Acme, testkit.ID("ben"))

	var sys struct {
		Type string         `json:"type"`
		Text string         `json:"text"`
		User map[string]any `json:"user"`
	}
	srv.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "The order shipped.", "system": true}).Decode(t, &sys)
	if sys.Type != "system" || sys.User != nil {
		t.Fatalf("system message %+v, want type system without a user", sys)
	}
	fr := sock.waitFor("message.new", 3*time.Second)
	if m := fr["message"].(map[string]any); m["type"] != "system" || m["text"] != "The order shipped." || m["user"] != nil {
		t.Fatalf("message.new carries %v", m)
	}
	var page historyPage
	ben.must(http.StatusOK, "GET", "/v1/channels/messaging/t1/messages", nil).Decode(t, &page)
	if len(page.Items) != 1 || page.Items[0].Message.Text != "The order shipped." {
		t.Fatalf("history %+v", page.Items)
	}
	checkProblem(t, ana.do("POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "x", "system": true}), http.StatusForbidden, "forbidden")

	var item channelItem
	waitUntil(t, time.Second, func() bool {
		ben.must(http.StatusOK, "GET", "/v1/channels/messaging/t1", nil).Decode(t, &item)
		return item.UnreadCount == 1
	}, "the system message does not count as unread")
	ben.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/read", map[string]any{})

	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "quiet", "silent": true})
	srv.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "quiet system", "system": true, "silent": true})
	sock.waitFor("message.new", 3*time.Second)
	fr = sock.waitFor("message.new", 3*time.Second)
	if fr["message"].(map[string]any)["silent"] != true {
		t.Fatalf("message.new of a silent message carries %v", fr["message"])
	}
	// The dispatcher handles events in order: after a later normal message counts, the silent ones have counted nothing.
	ana.must(http.StatusOK, "POST", "/v1/channels/messaging/t1/messages", map[string]any{"text": "loud"})
	waitUntil(t, time.Second, func() bool {
		ben.must(http.StatusOK, "GET", "/v1/channels/messaging/t1", nil).Decode(t, &item)
		return item.UnreadCount > 0
	}, "the normal message does not count")
	if item.UnreadCount != 1 {
		t.Fatalf("unread %d after two silent messages and one normal message, want 1", item.UnreadCount)
	}
}
