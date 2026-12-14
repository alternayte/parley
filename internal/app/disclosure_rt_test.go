package app_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/testkit"
)

// handleOf returns the rendered ID under which viewer sees a member with a name.
func (rf *reviewFixture) handleOf(t *testing.T, viewer ids.UserID, cid, name string) string {
	t.Helper()
	u := byName(rf.members(t, viewer, cid), name)
	if u == nil {
		t.Fatalf("%s does not see %s in %s", viewer, name, cid)
	}
	return u["id"].(string)
}

func TestSCN_DSC_008_HandlesInBothDirections(t *testing.T) {
	rf := newReviewFixture(t)
	h1 := rf.handleOf(t, ana, "review:m1", "Reviewer 1")
	h2 := rf.handleOf(t, ana, "review:m2", "Reviewer 1")
	if h1 == h2 || !strings.HasPrefix(h1, "h_") {
		t.Fatalf("handles %q and %q", h1, h2)
	}
	for _, part := range []string{"u_", "cnry", "91c2", "rae"} {
		if strings.Contains(h1, part) || strings.Contains(h2, part) {
			t.Fatalf("a handle holds a part of the user ID: %s %s", h1, h2)
		}
	}
	a := rf.user(t, ana)
	m := a.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "thanks", "mentions": []string{h1}}).JSON(t)
	if got := toJSON(t, m["mentioned_users"]); !strings.Contains(got, h1) || strings.Contains(got, string(rae)) {
		t.Fatalf("ana sees the mention as %s", got)
	}
	var stored []string
	rf.Must(t, func(ctx context.Context) error {
		return dbRow(ctx, `SELECT mentions FROM messages WHERE id = $1`, []any{uuid.MustParse(m["id"].(string))}, &stored)
	})
	if len(stored) != 1 || stored[0] != string(rae) {
		t.Fatalf("stored mentions %v", stored)
	}
	seen := rf.user(t, eve).must(http.StatusOK, "GET", "/v1/messages/"+m["id"].(string), nil).JSON(t)
	if got := toJSON(t, seen["mentioned_users"]); !strings.Contains(got, string(rae)) {
		t.Fatalf("eve sees the mention as %s", got)
	}
	// A handle of review:m2 in review:m1 names nobody, like a non-member.
	other := a.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "x", "mentions": []string{h2}}).JSON(t)
	none := a.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "x", "mentions": []string{"nobody-here"}}).JSON(t)
	if toJSON(t, other["mentioned_users"]) != "[]" || toJSON(t, none["mentioned_users"]) != "[]" {
		t.Fatalf("foreign handle %v, non-member %v", other["mentioned_users"], none["mentioned_users"])
	}
}

func TestSCN_DSC_010_MetadataControlsOnEveryPath(t *testing.T) {
	rf := newReviewFixture(t)
	anaS := connect(t, rf.N, rf.Acme, ana)
	eveS := connect(t, rf.N, rf.Acme, eve)
	// Presence none: rae's connection reaches neither ana nor eve.
	raeS := connect(t, rf.N, rf.Acme, rae)
	rae := rf.user(t, testkit.ID("rae"))
	msg := rae.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "first"}).JSON(t)
	id := msg["id"].(string)
	if uid := uuid.MustParse(id); uid.Version() != 4 {
		t.Fatalf("message ID %s is not a random UUID", id)
	}
	if u := msg["user"].(map[string]any); u["level"] != "full" {
		t.Fatalf("rae sees her own message as %v", u)
	}
	// Timestamps: minute precision for ana, exact for eve.
	anaNew := anaS.waitFor("message.new", 5*time.Second)
	anaMsg := anaNew["message"].(map[string]any)
	created, _ := time.Parse(time.RFC3339Nano, anaMsg["created_at"].(string))
	if created.Second() != 0 || created.Nanosecond() != 0 || anaMsg["user"].(map[string]any)["name"] != "Reviewer 1" {
		t.Fatalf("ana sees %v", anaMsg)
	}
	eveMsg := eveS.waitFor("message.new", 5*time.Second)["message"].(map[string]any)
	if eveMsg["created_at"] != msg["created_at"] {
		t.Fatalf("eve sees created_at %v, rae %v", eveMsg["created_at"], msg["created_at"])
	}
	rexView := rf.user(t, testkit.ID("rex")).must(http.StatusOK, "GET", "/v1/messages/"+id, nil).JSON(t)
	if rexView["user"].(map[string]any)["name"] != "Reviewer 1" {
		t.Fatalf("rex sees %v", rexView["user"])
	}
	// Typing none: no typing frames for any member.
	raeS.send(map[string]string{"type": "typing.start", "cid": "review:m1"})
	// Reaction authors counts: others get counts without the author; rae sees her own reaction.
	own := rae.must(http.StatusOK, "POST", "/v1/messages/"+id+"/reactions", map[string]any{"type": "like"}).JSON(t)
	if own["reaction"].(map[string]any)["user"] == nil {
		t.Fatalf("rae's own reaction has no author: %v", own)
	}
	for name, s := range map[string]*socket{"ana": anaS, "eve": eveS} {
		r := s.waitFor("reaction.new", 5*time.Second)
		if _, ok := r["reaction"].(map[string]any)["user"]; ok {
			t.Fatalf("%s sees the author of a reaction: %v", name, r)
		}
		if r["message"].(map[string]any)["reaction_counts"].(map[string]any)["like"] != float64(1) {
			t.Fatalf("%s sees counts %v", name, r["message"])
		}
	}
	// Receipts count: a read gives the count of readers, never the reader.
	rae.must(http.StatusOK, "POST", "/v1/channels/review/m1/read", map[string]any{})
	for name, s := range map[string]*socket{"ana": anaS, "eve": eveS} {
		r := s.waitFor("message.read", 5*time.Second)
		if _, ok := r["user"]; ok || r["read_count"] == nil {
			t.Fatalf("%s gets message.read %v", name, r)
		}
	}
	// user.updated about rae reaches eve (full) but never ana.
	rf.Server.must(http.StatusOK, "PATCH", "/v1/users/"+string(testkit.ID("rae")), map[string]any{"name": "Cnry91c2 Rae Voss"})
	eveS.waitFor("user.updated", 5*time.Second)
	for name, s := range map[string]*socket{"ana": anaS, "eve": eveS} {
		for {
			f, err := s.read(time.Second)
			if err != nil {
				break
			}
			switch f["type"] {
			case "typing.start", "typing.stop", "user.presence.changed":
				t.Fatalf("%s gets %v", name, f)
			case "user.updated":
				if name == "ana" {
					t.Fatalf("ana gets user.updated about rae: %v", f)
				}
			}
		}
	}
}

func TestSCN_DSC_011_AudienceRestrictedMessages(t *testing.T) {
	rf := newReviewFixture(t)
	anaS := connect(t, rf.N, rf.Acme, ana)
	eveS := connect(t, rf.N, rf.Acme, eve)
	raeC, anaC, rexC, eveC := rf.user(t, rae), rf.user(t, ana), rf.user(t, rex), rf.user(t, eve)
	open := raeC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "open"}).JSON(t)
	anaS.waitFor("message.new", 5*time.Second)
	eveS.waitFor("message.new", 5*time.Second)
	up := raeC.upload("review:m1", "notes.pdf", pdfBytes(t, 2048))
	if up.Status != http.StatusOK {
		t.Fatalf("upload: %d %s", up.Status, up.Body)
	}
	upID := up.JSON(t)["id"].(string)
	secret := raeC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{
		"text": "confidential comments", "audience": []string{"editor"}, "attachments": []map[string]any{{"upload_id": upID}}}).JSON(t)
	sid, seq := secret["id"].(string), secret["seq"].(float64)
	if got := eveS.waitFor("message.new", 5*time.Second); got["message"].(map[string]any)["text"] != "confidential comments" {
		t.Fatalf("eve gets %v", got)
	}
	skip := anaS.next(5 * time.Second)
	if skip["type"] != "seq.skip" || skip["seq"] != seq || len(skip) != 3 {
		t.Fatalf("ana gets %v", skip)
	}
	for name, c := range map[string]*client{"ana": anaC, "rex": rexC} {
		page := c.must(http.StatusOK, "GET", "/v1/channels/review/m1/messages", nil)
		if strings.Contains(string(page.Body), "confidential") || !strings.Contains(string(page.Body), `"seq.skip"`) {
			t.Fatalf("%s history: %s", name, page.Body)
		}
		c.must(http.StatusNotFound, "GET", "/v1/messages/"+sid, nil)
		if st, _, _ := c.download("/v1/uploads/" + upID); st != http.StatusNotFound {
			t.Fatalf("%s downloads the restricted upload: %d", name, st)
		}
		item := c.must(http.StatusOK, "GET", "/v1/channels/review/m1", nil).JSON(t)
		if item["last_message"].(map[string]any)["id"] != open["id"] {
			t.Fatalf("%s's channel shows %v", name, item["last_message"])
		}
	}
	if st, _, _ := eveC.download("/v1/uploads/" + upID); st != http.StatusOK {
		t.Fatalf("eve downloads: %d", st)
	}
	// Unread counts: the restricted message counts only for the audience.
	waitFor(t, 5*time.Second, func() bool {
		return unread(t, rf, eve, "review:m1") == 2
	})
	if n := unread(t, rf, ana, "review:m1"); n != 1 {
		t.Fatalf("ana's unread count is %d, want 1", n)
	}
	// Replies keep the audience; another audience is refused.
	reply := eveC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "noted", "parent_id": sid}).JSON(t)
	if toJSON(t, reply["audience"]) != `["editor"]` {
		t.Fatalf("reply audience %v", reply["audience"])
	}
	eveC.must(http.StatusBadRequest, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "x", "parent_id": sid, "audience": []string{"editor", "reviewer"}})
	if p := eveC.must(http.StatusConflict, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "quote", "quoted_message_id": sid}).JSON(t); p["code"] != "quote_audience" {
		t.Fatalf("quote answers %v", p)
	}
	// An edit cannot change the audience: the edit route has no audience field.
	if r := raeC.do("PATCH", "/v1/messages/"+sid, map[string]any{"text": "changed", "audience": []string{"author"}}); r.Status != http.StatusBadRequest {
		t.Fatalf("edit with an audience: %d %s", r.Status, r.Body)
	}
	// An author may not post to an audience; reviewers only to [editor].
	anaC.must(http.StatusForbidden, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "x", "audience": []string{"editor"}})
	raeC.must(http.StatusForbidden, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "x", "audience": []string{"author"}})
}

func unread(t *testing.T, rf *reviewFixture, u ids.UserID, cid string) int {
	t.Helper()
	typ, id, _ := cut(cid)
	item := rf.user(t, u).must(http.StatusOK, "GET", "/v1/channels/"+typ+"/"+id, nil).JSON(t)
	return int(item["unread_count"].(float64))
}

// waitFor polls cond until it holds or the timeout passes.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("condition not met within %s", timeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
