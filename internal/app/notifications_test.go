package app_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/testkit"
)

type notificationList struct {
	Notifications []struct {
		ID       string         `json:"id"`
		Category string         `json:"category"`
		Title    string         `json:"title"`
		GroupKey string         `json:"group_key"`
		ReadAt   *time.Time     `json:"read_at"`
		SeenAt   *time.Time     `json:"seen_at"`
		Actor    map[string]any `json:"actor"`
	} `json:"notifications"`
	Next string `json:"next"`
}

type inboxCounts struct {
	UnseenNotifications int `json:"unseen_notifications"`
	UnreadNotifications int `json:"unread_notifications"`
}

func TestSCN_NTF_001_InAppNotifications(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	n, srv := rf.N, rf.Server
	people := []string{"ana", "ben", "rae"}
	socks := map[string]*socket{}
	for _, p := range people {
		socks[p] = connect(t, n, rf.Acme, testkit.ID(p))
	}
	ana := n.user(t, rf.Acme, testkit.ID("ana"))
	inbox := func() inboxCounts {
		var c inboxCounts
		ana.must(http.StatusOK, "GET", "/v1/inbox", nil).Decode(t, &c)
		return c
	}
	list := func(query string) notificationList {
		var l notificationList
		ana.must(http.StatusOK, "GET", "/v1/notifications"+query, nil).Decode(t, &l)
		return l
	}

	// A server call notifies 3 users: each gets notification.new.
	ids := []string{string(testkit.ID("ana")), string(testkit.ID("ben")), string(testkit.ID("rae"))}
	srv.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": ids, "category": "billing",
		"title": "Invoice 1", "body": "Your invoice is ready", "url": "https://acme.test/inv/1", "group_key": "invoice"})
	for _, p := range people {
		fr := socks[p].waitFor("notification.new", 3*time.Second)
		if nt := fr["notification"].(map[string]any); nt["title"] != "Invoice 1" || nt["category"] != "billing" {
			t.Fatalf("%s got %v", p, fr)
		}
	}
	first := list("").Notifications
	if len(first) != 1 || first[0].ReadAt != nil {
		t.Fatalf("ana's notifications: %+v", first)
	}
	if c := inbox(); c.UnseenNotifications != 1 || c.UnreadNotifications != 1 {
		t.Fatalf("inbox after one notification: %+v", c)
	}

	// A second notification with the same group key replaces the unread one.
	srv.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": ids[:1], "category": "billing",
		"title": "Invoice 2", "group_key": "invoice"})
	if fr := socks["ana"].waitFor("notification.deleted", 3*time.Second); fr["notification_id"] != first[0].ID {
		t.Fatalf("notification.deleted names %v, want %s", fr, first[0].ID)
	}
	socks["ana"].waitFor("notification.new", 3*time.Second)
	got := list("").Notifications
	if len(got) != 1 || got[0].Title != "Invoice 2" || got[0].ID == first[0].ID {
		t.Fatalf("after the replace: %+v", got)
	}

	// Read one.
	ana.must(http.StatusNoContent, "POST", "/v1/notifications/read", map[string]any{"ids": []string{got[0].ID}})
	socks["ana"].waitFor("notification.read", 3*time.Second)
	if l := list("?unread=true").Notifications; len(l) != 0 {
		t.Fatalf("unread after read: %+v", l)
	}
	if c := inbox(); c.UnreadNotifications != 0 || c.UnseenNotifications != 0 {
		t.Fatalf("inbox after read: %+v", c)
	}
	// A read notification is not replaced: the group key starts a new one.
	srv.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": ids[:1], "category": "billing",
		"title": "Invoice 3", "group_key": "invoice"})
	srv.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": ids[:1], "category": "news",
		"title": "News"})
	if l := list(""); len(l.Notifications) != 3 || l.Notifications[0].Title != "News" {
		t.Fatalf("list after two more: %+v", l)
	}
	if l := list("?category=news"); len(l.Notifications) != 1 {
		t.Fatalf("category filter: %+v", l)
	}
	if c := inbox(); c.UnreadNotifications != 2 || c.UnseenNotifications != 2 {
		t.Fatalf("inbox with two new: %+v", c)
	}
	// Seen, then read-all.
	ana.must(http.StatusNoContent, "POST", "/v1/notifications/seen", map[string]any{"all": true})
	if c := inbox(); c.UnseenNotifications != 0 || c.UnreadNotifications != 2 {
		t.Fatalf("inbox after seen: %+v", c)
	}
	ana.must(http.StatusNoContent, "POST", "/v1/notifications/read", map[string]any{"all": true})
	if c := inbox(); c.UnreadNotifications != 0 {
		t.Fatalf("inbox after read-all: %+v", c)
	}
	// Delete.
	l := list("")
	ana.must(http.StatusNoContent, "DELETE", "/v1/notifications/"+l.Notifications[0].ID, nil)
	if after := list(""); len(after.Notifications) != 2 {
		t.Fatalf("after delete: %+v", after)
	}
	// Another user's notification is not found.
	ben := n.user(t, rf.Acme, testkit.ID("ben"))
	ben.must(http.StatusNotFound, "DELETE", "/v1/notifications/"+l.Notifications[1].ID, nil)

	// The actor renders through the channel view of cid: ana sees rae as an alias in review:m1, and at full without cid.
	srv.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": ids[:1], "category": "review",
		"title": "New comment", "actor_user_id": ids[2], "cid": "review:m1"})
	srv.must(http.StatusCreated, "POST", "/v1/notifications", map[string]any{"user_ids": ids[:1], "category": "profile",
		"title": "Profile", "actor_user_id": ids[2]})
	byTitle := map[string]map[string]any{}
	for _, nt := range list("").Notifications {
		byTitle[nt.Title] = nt.Actor
	}
	if a := byTitle["New comment"]; a["level"] != "alias" || a["name"] != "Reviewer 1" || a["id"] == ids[2] {
		t.Fatalf("actor through review:m1: %v", a)
	}
	if a := byTitle["Profile"]; a["level"] != "full" || a["id"] != ids[2] {
		t.Fatalf("actor without cid: %v", a)
	}
	// User tokens cannot create notifications (SI-09); more than 1,000 recipients is refused.
	ana.must(http.StatusForbidden, "POST", "/v1/notifications", map[string]any{"user_ids": ids, "category": "x", "title": "x"})
	many := make([]string, 1001)
	for i := range many {
		many[i] = "u" + string(rune('a'+i%26))
	}
	srv.must(http.StatusBadRequest, "POST", "/v1/notifications", map[string]any{"user_ids": many, "category": "x", "title": "x"})
}

func TestSCN_NTF_003_DeviceLimit(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	n := startNode(t, f.Env, "api", nil)
	ben := n.user(t, f.Acme, testkit.ID("ben"))
	var first string
	for i := range 25 {
		var d struct{ ID string }
		ben.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "apns", "token": fmt.Sprintf("apns-token-%04d", i)}).Decode(t, &d)
		if i == 0 {
			first = d.ID
		}
	}
	// The same token again is not a new device.
	ben.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "apns", "token": "apns-token-0000"})
	r := ben.do("POST", "/v1/devices", map[string]any{"kind": "fcm", "token": "fcm-token-26"})
	if r.Status != http.StatusBadRequest || r.JSON(t)["code"] != "too_many_devices" {
		t.Fatalf("the 26th device: %d %s", r.Status, r.Body)
	}
	var l struct{ Devices []map[string]any }
	ben.must(http.StatusOK, "GET", "/v1/devices", nil).Decode(t, &l)
	if len(l.Devices) != 25 || l.Devices[0]["token_last4"] != "0000" {
		t.Fatalf("devices: %d %v", len(l.Devices), l.Devices[0])
	}
	// Removal works, and frees a place; another user's device is not found.
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ana.must(http.StatusNotFound, "DELETE", "/v1/devices/"+first, nil)
	ben.must(http.StatusNoContent, "DELETE", "/v1/devices/"+first, nil)
	ben.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "webpush", "subscription": map[string]any{
		"endpoint": "https://push.example.test/sub/1", "keys": map[string]any{"p256dh": "BPk", "auth": "au"}}})
	// The database holds only ciphertext.
	f.Must(t, func(ctx context.Context) error {
		var plain int
		err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM devices WHERE app_id = $1
			AND (position(convert_to('apns-token', 'UTF8') in ciphertext) > 0 OR position(convert_to('push.example', 'UTF8') in ciphertext) > 0)`,
			f.Acme.ID()).Scan(&plain)
		if err == nil && plain > 0 {
			t.Errorf("%d device rows hold a plain token", plain)
		}
		return err
	})
}
