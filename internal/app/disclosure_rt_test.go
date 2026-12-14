package app_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/fakes/web"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	fk := newPushFakes(t)
	rf := newReviewFixture(t, fk.tune)
	_, port := testkit.ListenAll(t, rf.N.S.Deliverer)
	testkit.StartQueueBox(t, rf.DBT, testkit.HostURL(port), testDeliverToken, nil)
	fk.providers(t, rf.Server)
	anaS := connect(t, rf.N, rf.Acme, ana)
	eveS := connect(t, rf.N, rf.Acme, eve)
	raeC, anaC, rexC, eveC := rf.user(t, rae), rf.user(t, ana), rf.user(t, rex), rf.user(t, eve)
	rexC.must(http.StatusCreated, "POST", "/v1/devices", map[string]any{"kind": "fcm", "token": "fcm-rex"}) // rex stays offline
	open := raeC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "open"}).JSON(t)
	anaS.waitFor("message.new", 5*time.Second)
	eveS.waitFor("message.new", 5*time.Second)
	up := raeC.upload("review:m1", "notes.pdf", testkit.ReviewPDF(t))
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
		if hits := c.must(http.StatusOK, "GET", "/v1/search?query=confidential", nil); strings.Contains(string(hits.Body), "confidential") {
			t.Fatalf("%s finds the restricted message: %s", name, hits.Body)
		}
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
	// Push: rex, offline and outside the audience, gets nothing for the restricted message. The next open message
	// is inside the 10 s window of the first, so it updates the badge only; a push for the restricted message would
	// show as one more.
	raeC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "open again"})
	waitFor(t, 20*time.Second, func() bool { return len(pushMessageIDs(fk, "fcm-rex")) >= 2 })
	time.Sleep(time.Second)
	if got := pushMessageIDs(fk, "fcm-rex"); len(got) != 2 || got[0] != open["id"] || got[1] != "" {
		t.Fatalf("rex's pushes %q, want an alert for %v and one badge update", got, open["id"])
	}
	// Unread counts: the restricted message counts only for the audience.
	waitFor(t, 5*time.Second, func() bool {
		return unread(t, rf, eve, "review:m1") == 3
	})
	if n := unread(t, rf, ana, "review:m1"); n != 2 {
		t.Fatalf("ana's unread count is %d, want 2", n)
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

func TestSCN_DSC_012_SigningRevealsForGood(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	rexC := rf.user(t, rex)
	rexC.must(http.StatusOK, "POST", "/v1/channels/review-sb/s1/messages", map[string]any{"text": "a review"})
	anaS := connect(t, rf.N, rf.Acme, ana)
	if byName(rf.members(t, ana, "review-sb:s1"), "Reviewer 2") == nil {
		t.Fatal("ana does not see rex as Reviewer 2 before the signing")
	}
	// An author may not sign in this policy.
	rf.user(t, ana).must(http.StatusForbidden, "POST", "/v1/channels/review-sb/s1/sign", nil)
	item := rexC.must(http.StatusOK, "POST", "/v1/channels/review-sb/s1/sign", nil).JSON(t)
	if p := item["channel"].(map[string]any)["policy"].(map[string]any); p["signed"] != true {
		t.Fatalf("rex's policy block after signing: %v", p)
	}
	if f := anaS.waitFor("channel.stage_changed", 5*time.Second); f["reason"] != "signed" {
		t.Fatalf("event %v", f)
	}
	if u := rf.members(t, ana, "review-sb:s1")[string(rex)]; u == nil || u["level"] != "full" {
		t.Fatal("ana does not see rex at full after the signing")
	}
	page := rf.user(t, ana).must(http.StatusOK, "GET", "/v1/channels/review-sb/s1/messages", nil)
	if !strings.Contains(string(page.Body), testkit.People["rex"].Name) {
		t.Fatalf("history does not show rex at full: %s", page.Body)
	}
	if r := rexC.do("DELETE", "/v1/channels/review-sb/s1/sign", nil); r.Status != http.StatusMethodNotAllowed {
		t.Fatalf("unsign answers %d", r.Status)
	}
}

func TestSCN_DSC_013_NameGuard(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	raeC, rexC := rf.user(t, rae), rf.user(t, rex)
	p := raeC.must(http.StatusConflict, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "Best regards, Rae Voss"}).JSON(t)
	if p["code"] != "name_guard" || p["detail"] != "This text may identify a participant whose identity is hidden from others." {
		t.Fatalf("warn answers %v", p)
	}
	raeC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "Best regards, Rae Voss", "confirm_name_guard": true})
	// Accents and case do not matter.
	raeC.must(http.StatusConflict, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "signed: rAé"})
	// rex does not see ana's name: writing it is like any other name.
	rexC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "I think " + testkit.People["ana"].Name + " is right"})
	block := disclosure.Preset("peer_review_double_blind")
	block.NameGuard = "block"
	v := rf.Server.must(http.StatusCreated, "POST", "/v1/policy-templates/"+rf.Templates["double"]+"/versions", map[string]any{"definition": block}).JSON(t)
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review/m1/policy/upgrade", map[string]any{"version": v["version"]})
	p = raeC.must(http.StatusConflict, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "Rae Voss", "confirm_name_guard": true}).JSON(t)
	if p["code"] != "name_guard_blocked" {
		t.Fatalf("block answers %v", p)
	}
}

func TestSCN_DSC_014_ViewAs(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	rf.user(t, rae).must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "hello"})
	for _, path := range []string{"/v1/channels/review/m1/messages", "/v1/channels/review/m1", "/v1/channels/review/m1/members"} {
		own := rf.user(t, ana).must(http.StatusOK, "GET", path, nil)
		as := rf.Server.must(http.StatusOK, "GET", path+"?as_user="+string(ana), nil)
		if string(own.Body) != string(as.Body) {
			t.Fatalf("%s as ana differs:\nown %s\nas  %s", path, own.Body, as.Body)
		}
	}
	if rows := auditRows(t, rf.Fixture, "channel.view_as"); len(rows) != 3 || !strings.Contains(string(rows[0].Details), string(ana)) {
		t.Fatalf("audit rows %+v", rows)
	}
	rf.user(t, eve).must(http.StatusForbidden, "GET", "/v1/channels/review/m1/messages?as_user="+string(ana), nil)
}

func TestSCN_DSC_018_RemoteContent(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	raeC := rf.user(t, rae)
	anaWS := connect(t, rf.N, rf.Acme, ana)
	// An external URL attachment is refused in a policy channel.
	raeC.must(http.StatusBadRequest, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "see",
		"attachments": []map[string]any{{"url": "https://track.test/p.png"}}})
	m := raeC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{
		"text": "see https://docs.test/a and ![x](https://track.test/p.png)"}).JSON(t)
	ev := anaWS.waitFor("message.updated", 10*time.Second)
	msg := ev["message"].(map[string]any)
	p, _ := msg["preview"].(map[string]any)
	if msg["id"] != m["id"] || p == nil {
		t.Fatalf("message.updated %v", msg)
	}
	img, _ := p["image_url"].(string)
	if !strings.HasPrefix(img, "/v1/media/") {
		t.Fatalf("the preview image is %q, not the media proxy", img)
	}
	// The media route needs no token: an <img> tag loads it.
	res, err := http.Get(rf.N.URL + img)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("media: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if bytes.Contains(body, []byte(web.ExifArtist)) || bytes.Contains(body, []byte("Exif\x00\x00")) {
		t.Fatal("the proxied image keeps its EXIF")
	}
	// A changed signature is not found.
	bad := img[:len(img)-2] + "AA"
	if bad == img {
		bad = img[:len(img)-2] + "BB"
	}
	if res, err := http.Get(rf.N.URL + bad); err != nil || res.StatusCode != http.StatusNotFound {
		t.Fatalf("a forged media ID: %v %v", res.StatusCode, err)
	}
	// Parley fetched the page and the image once, and never the image of the Markdown.
	for _, r := range rf.Web.Requests() {
		if strings.HasPrefix(r, "track.test") {
			t.Fatalf("track.test got %s", r)
		}
	}
}
