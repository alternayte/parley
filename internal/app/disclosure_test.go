package app_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_DSC_001_TemplateReadsBackEqual(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	def := disclosure.Preset("recruiting_blind")
	r := rf.Server.must(http.StatusCreated, "POST", "/v1/policy-templates", map[string]any{"name": "hiring", "definition": def})
	id := r.JSON(t)["id"].(string)
	var got struct {
		Name       string                 `json:"name"`
		Version    int                    `json:"version"`
		Definition *disclosure.Definition `json:"definition"`
	}
	rf.Server.must(http.StatusOK, "GET", "/v1/policy-templates/"+id, nil).Decode(t, &got)
	if got.Name != "hiring" || got.Version != 1 || !reflect.DeepEqual(got.Definition, def) {
		t.Fatalf("read back %+v, want the definition that was sent", got)
	}
	list := rf.Server.must(http.StatusOK, "GET", "/v1/policy-templates", nil)
	if !strings.Contains(string(list.Body), `"name":"hiring"`) {
		t.Fatalf("the list does not show the template: %s", list.Body)
	}
	bad := disclosure.Preset("recruiting_blind")
	bad.Aliases["candidate"] = "Candidate"
	p := rf.Server.must(http.StatusBadRequest, "POST", "/v1/policy-templates", map[string]any{"name": "bad", "definition": bad}).JSON(t)
	if p["code"] != "validation_failed" || p["field"] != "aliases.candidate" {
		t.Fatalf("invalid definition answer %v", p)
	}
}

func TestSCN_DSC_003_ChannelKeepsItsSnapshot(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	v2 := disclosure.Preset("peer_review_double_blind")
	for _, st := range v2.Stages {
		v2.Matrix[st]["author"]["reviewer"] = disclosure.Full
	}
	rf.Server.must(http.StatusCreated, "POST", "/v1/policy-templates/"+rf.Templates["double"]+"/versions", map[string]any{"definition": v2})
	seen := rf.members(t, ana, "review:m1")
	if byName(seen, "Reviewer 1") == nil || seen[string(rae)] != nil {
		t.Fatalf("after version 2, ana sees %v", seen)
	}
	// A new channel takes the latest version.
	rf.Server.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "review", "id": "m3",
		"members": []map[string]any{{"user_id": ana, "party": "author"}, {"user_id": rae, "party": "reviewer"}}})
	if rf.members(t, ana, "review:m3")[string(rae)] == nil {
		t.Fatal("a channel created after version 2 does not use it")
	}
}

func TestSCN_DSC_004_StageMovesForwardOnly(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	s := connect(t, rf.N, rf.Acme, ana)
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review/m1/stage", map[string]any{"stage": "decided"})
	f := s.waitFor("channel.stage_changed", 5e9)
	if f["cid"] != "review:m1" {
		t.Fatalf("stage event %v", f)
	}
	p := rf.Server.must(http.StatusConflict, "POST", "/v1/channels/review/m1/stage", map[string]any{"stage": "review"}).JSON(t)
	if p["code"] != "stage_not_forward" {
		t.Fatalf("move back answers %v", p)
	}
	rows := auditRows(t, rf.Fixture, "channel.stage_changed")
	if len(rows) != 1 || rows[0].Target != "review:m1" {
		t.Fatalf("audit rows %+v", rows)
	}

	// The history re-renders with the levels of the new stage: open review shows reviewers at published.
	tpl := rf.Server.must(http.StatusCreated, "POST", "/v1/policy-templates", map[string]any{"name": "open", "preset": "peer_review_open"}).JSON(t)
	rf.Server.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": "review-open", "policy_template_id": tpl["id"]})
	rf.Server.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "review-open", "id": "p1", "members": []map[string]any{
		{"user_id": ana, "party": "author"}, {"user_id": rae, "party": "reviewer"}, {"user_id": eve, "party": "editor"}}})
	rf.user(t, rae).must(http.StatusOK, "POST", "/v1/channels/review-open/p1/messages", map[string]any{"text": "my review"})
	author := func() map[string]any {
		h := rf.user(t, ana).must(http.StatusOK, "GET", "/v1/channels/review-open/p1/messages", nil).JSON(t)
		return h["items"].([]any)[0].(map[string]any)["message"].(map[string]any)["user"].(map[string]any)
	}
	if u := author(); u["level"] != "alias" || u["id"] == string(rae) {
		t.Fatalf("in stage review ana sees rae as %v", u)
	}
	for _, st := range []string{"decided", "published"} {
		rf.Server.must(http.StatusOK, "POST", "/v1/channels/review-open/p1/stage", map[string]any{"stage": st})
	}
	if u := author(); u["level"] != "full" || u["id"] != string(rae) {
		t.Fatalf("in stage published ana sees rae as %v", u)
	}
}

// dbRow scans one row of a query in the transaction of ctx.
func dbRow(ctx context.Context, q string, args []any, dest ...any) error {
	return drel.MustFromContext(ctx).QueryRow(ctx, q, args...).Scan(dest...)
}

func auditRows(t *testing.T, f *testkit.Fixture, action string) []audit.AuditRow {
	t.Helper()
	var rows []audit.AuditRow
	f.Must(t, func(ctx context.Context) error {
		var err error
		rows, err = audit.List(ctx, audit.Filter{Action: action})
		return err
	})
	return rows
}

func TestSCN_DSC_005_UpgradeOnlyWhenMonotonic(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	path := "/v1/policy-templates/" + rf.Templates["double"] + "/versions"
	addVersion := func(d *disclosure.Definition) int {
		r := rf.Server.must(http.StatusCreated, "POST", path, map[string]any{"definition": d})
		return int(r.JSON(t)["version"].(float64))
	}
	up := disclosure.Preset("peer_review_double_blind")
	up.Matrix["published"]["author"]["reviewer"] = disclosure.Full
	v2 := addVersion(up)
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review/m1/policy/upgrade", map[string]any{"version": v2})

	lower := disclosure.Preset("peer_review_double_blind")
	lower.Matrix["published"]["author"]["reviewer"] = disclosure.Full
	for _, st := range lower.Stages {
		lower.Matrix[st]["editor"]["reviewer"] = disclosure.Alias
	}
	p := rf.Server.must(http.StatusConflict, "POST", "/v1/channels/review/m1/policy/upgrade", map[string]any{"version": addVersion(lower)}).JSON(t)
	if p["code"] != "disclosure_would_decrease" || p["field"] != "matrix.review.editor.reviewer" {
		t.Fatalf("lowering upgrade answers %v", p)
	}
	receipts := disclosure.Preset("peer_review_double_blind")
	receipts.Matrix["published"]["author"]["reviewer"] = disclosure.Full
	receipts.Metadata.Receipts = "none"
	p = rf.Server.must(http.StatusConflict, "POST", "/v1/channels/review/m1/policy/upgrade", map[string]any{"version": addVersion(receipts)}).JSON(t)
	if p["code"] != "disclosure_would_decrease" || p["field"] != "metadata.receipts" {
		t.Fatalf("receipts upgrade answers %v", p)
	}
	keep := disclosure.Preset("peer_review_double_blind")
	keep.Matrix["published"]["author"]["reviewer"] = disclosure.Full
	keep.Metadata.FileNames = "keep"
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review/m1/policy/upgrade", map[string]any{"version": addVersion(keep)})
	rows := auditRows(t, rf.Fixture, "channel.policy_upgraded")
	if len(rows) != 2 || !strings.Contains(string(rows[0].Details), "metadata.file_names: replace → keep") {
		t.Fatalf("audit rows %+v", rows)
	}
	raeC := rf.user(t, rae)
	file := raeC.upload("review:m1", "Review_Canary_Rae_Voss.pdf", testkit.ReviewPDF(t)).JSON(t)
	m := raeC.must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "file",
		"attachments": []map[string]any{{"upload_id": file["id"]}}, "confirm_name_guard": true}).JSON(t)
	seen := rf.user(t, ana).must(http.StatusOK, "GET", "/v1/messages/"+m["id"].(string), nil).JSON(t)
	if n := seen["attachments"].([]any)[0].(map[string]any)["name"]; n != "Review_Canary_Rae_Voss.pdf" {
		t.Fatalf("after the upgrade to keep, ana sees %v", n)
	}
}

func TestSCN_DSC_006_PartyRequiredOrDefault(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	p := rf.Server.must(http.StatusBadRequest, "POST", "/v1/channels/review/m1/members",
		map[string]any{"members": []map[string]any{{"user_id": ben}}}).JSON(t)
	if p["code"] != "party_required" {
		t.Fatalf("member without party answers %v", p)
	}
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review-obs/o1/members", map[string]any{"members": []map[string]any{{"user_id": ben}}})
	seen := rf.members(t, eve, "review-obs:o1")
	if u := byName(seen, "Observer 1"); u == nil || u["party"] != "observer" {
		t.Fatalf("eve sees %v", seen)
	}
}

func TestSCN_DSC_007_AliasNumbersInJoinOrder(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	seen := rf.members(t, ana, "review:m1")
	if byName(seen, "Reviewer 1") == nil || byName(seen, "Reviewer 2") == nil {
		t.Fatalf("ana sees %v", seen)
	}
	r1 := byName(seen, "Reviewer 1")["id"]
	rf.Server.must(http.StatusNoContent, "DELETE", "/v1/channels/review/m1/members/"+string(rae), nil)
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review/m1/members", map[string]any{"members": []map[string]any{{"user_id": ben, "party": "reviewer"}}})
	seen = rf.members(t, ana, "review:m1")
	if byName(seen, "Reviewer 3") == nil || byName(seen, "Reviewer 1") != nil {
		t.Fatalf("after rae left and ben joined, ana sees %v", seen)
	}
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review/m1/members", map[string]any{"members": []map[string]any{{"user_id": rae, "party": "reviewer"}}})
	seen = rf.members(t, ana, "review:m1")
	if u := byName(seen, "Reviewer 1"); u == nil || u["id"] != r1 {
		t.Fatalf("after rae re-joined, ana sees %v", seen)
	}
}

func TestSCN_DSC_016_PartyChangesAreMonotonic(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	rf.Server.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "review", "id": "m9",
		"members": []map[string]any{{"user_id": ana, "party": "author"}, {"user_id": rae, "party": "editor"}}})
	p := rf.Server.must(http.StatusConflict, "PUT", "/v1/channels/review/m9/members/"+string(rae)+"/party", map[string]any{"party": "reviewer"}).JSON(t)
	if p["code"] != "disclosure_would_decrease" {
		t.Fatalf("editor to reviewer answers %v", p)
	}
	rf.Server.must(http.StatusNoContent, "DELETE", "/v1/channels/review/m9/members/"+string(rae), nil)
	p = rf.Server.must(http.StatusConflict, "POST", "/v1/channels/review/m9/members",
		map[string]any{"members": []map[string]any{{"user_id": rae, "party": "reviewer"}}}).JSON(t)
	if p["code"] != "disclosure_would_decrease" {
		t.Fatalf("re-join as reviewer answers %v", p)
	}
	// rex starts as reviewer and becomes editor.
	rf.Server.must(http.StatusOK, "PUT", "/v1/channels/review/m1/members/"+string(rex)+"/party", map[string]any{"party": "editor"})
	if u := rf.members(t, ana, "review:m1")[string(rex)]; u == nil || u["party"] != "editor" {
		t.Fatal("ana does not see rex at full as an editor")
	}
	if rows := auditRows(t, rf.Fixture, "channel.party_set"); len(rows) != 1 {
		t.Fatalf("audit rows %+v", rows)
	}
	var n int
	rf.Must(t, func(ctx context.Context) error {
		return dbRow(ctx, `SELECT count(*) FROM party_history WHERE cid = 'review:m1' AND user_id = $1`, []any{string(rex)}, &n)
	})
	if n != 2 {
		t.Fatalf("party_history has %d rows for rex, want 2", n)
	}
}

func TestSCN_APP_006_GrantsInAPolicyChannel(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	r := rf.user(t, rae).must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "first note"})
	id := r.JSON(t)["id"].(string)
	rex := rf.user(t, rex)
	if p := rex.must(http.StatusForbidden, "DELETE", "/v1/messages/"+id, nil).JSON(t); p["code"] != "forbidden" {
		t.Fatalf("member delete answers %v", p)
	}
	rex.must(http.StatusForbidden, "PUT", "/v1/channels/review/m1/members/"+string(ana)+"/party", map[string]any{"party": "editor"})
	rex.must(http.StatusForbidden, "POST", "/v1/channels/review/m1/stage", map[string]any{"stage": "decided"})
	rf.Server.must(http.StatusOK, "PATCH", "/v1/channels/review/m1/members/"+string(testkit.ID("rex")), map[string]any{"channel_role": "moderator"})
	rex.must(http.StatusOK, "DELETE", "/v1/messages/"+id, nil)

	rf.Server.must(http.StatusOK, "PATCH", "/v1/channels/review/m1/members/"+string(eve), map[string]any{"channel_role": "owner"})
	eveC := rf.user(t, eve)
	eveC.must(http.StatusForbidden, "POST", "/v1/channels/review/m1/stage", map[string]any{"stage": "decided"})
	var ct struct {
		Config map[string]any `json:"config"`
	}
	rf.Server.must(http.StatusOK, "GET", "/v1/channel-types/review", nil).Decode(t, &ct)
	grants := ct.Config["grants"].(map[string]any)
	grants["channel:owner"] = append(grants["channel:owner"].([]any), "change_stage")
	rf.Server.must(http.StatusOK, "PUT", "/v1/channel-types/review", map[string]any{"config": ct.Config})
	eveC.must(http.StatusOK, "POST", "/v1/channels/review/m1/stage", map[string]any{"stage": "decided"})
}

// SCN-SEC-004: the routes that change who sees whom, and notification create, act for the customer's backend only.
func TestSCN_SEC_004_ServerOnlyRoutes(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	eveC := rf.user(t, eve) // the editor: the most trusted member
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/v1/channels/review/m1/members/" + string(rae) + "/party", map[string]any{"party": "editor"}},
		{"POST", "/v1/channels/review/m1/stage", map[string]any{"stage": "decision"}},
		{"POST", "/v1/channels/review/m1/policy/upgrade", map[string]any{}},
		{"GET", "/v1/channels/review/m1/messages?as_user=" + string(rae), nil},
		{"GET", "/v1/channels/review/m1?as_user=" + string(rae), nil},
		{"GET", "/v1/search?query=xx&as_user=" + string(rae), nil},
		{"POST", "/v1/users", map[string]any{"users": []map[string]any{{"id": string(eve), "name": "Eve"}}}},
		{"PATCH", "/v1/users/" + string(rae), map[string]any{"name": "Rae"}},
		{"POST", "/v1/channels/review-rec/r1/legal-hold", map[string]any{"reason": "x"}},
		{"DELETE", "/v1/channels/review-rec/r1/legal-hold", map[string]any{}},
		{"POST", "/v1/users/" + string(rae) + "/legal-hold", map[string]any{"reason": "x"}},
		{"DELETE", "/v1/users/" + string(rae), nil},
		{"POST", "/v1/notifications", map[string]any{"user_ids": []string{string(ana)}, "category": "x", "title": "x"}},
	} {
		r := eveC.do(c.method, c.path, c.body)
		if r.Status != http.StatusForbidden {
			t.Errorf("%s %s with a user token: %d %s", c.method, c.path, r.Status, r.Body)
		}
	}
}
