package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_CHAT_012_MutesAndBlocks(t *testing.T) {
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
