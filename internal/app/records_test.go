package app_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alternayte/drel"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/privacy"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/testkit"
)

// canaries are the strings that name the fixture people: IDs, names, name parts and emails.
func canaries() []string {
	var out []string
	for _, label := range []string{"ana", "rae", "rex", "eve"} {
		p := testkit.People[label]
		out = append(out, string(p.ID), p.Name, p.Email)
		out = append(out, strings.Fields(p.Name)...)
	}
	return out
}

var recordVolatile = regexp.MustCompile(`"(id|message_id|cid|created_at|updated_at|deleted_at|parent_id|quoted_message_id|url|upload_id)":"[^"]*"|review(-rec)?:(m1|r1)|"h_[a-z0-9]+"|hsl%28[0-9]+`)

// recordRows returns every record_log row of a channel as JSON text, without the content columns.
func recordRows(t *testing.T, rf *reviewFixture, cid string) []string {
	t.Helper()
	var out []string
	rf.Must(t, func(ctx context.Context) error {
		rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT kind, (to_jsonb(r) - 'ciphertext' - 'nonce' - 'hash' - 'prev_hash')::text
			FROM record_log r WHERE cid = $1 ORDER BY rseq`, cid)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind, row string
			if err := rows.Scan(&kind, &row); err != nil {
				return err
			}
			out = append(out, kind+" "+row)
		}
		return rows.Err()
	})
	return out
}

func TestSCN_REC_001_RecordLogOfAChannel(t *testing.T) {
	rf := newReviewFixture(t)
	act := func(cid string) string {
		typ, id, _ := cut(cid)
		raeC, anaC := rf.user(t, rae), rf.user(t, ana)
		sent := raeC.must(http.StatusOK, "POST", "/v1/channels/"+typ+"/"+id+"/messages",
			map[string]any{"text": "First notes, Cnry91c2 Rae Voss", "custom": map[string]any{"round": 1}, "confirm_name_guard": true}).JSON(t)
		mid := sent["id"].(string)
		raeC.must(http.StatusOK, "PATCH", "/v1/messages/"+mid, map[string]any{"text": "Second notes", "confirm_name_guard": true})
		anaC.must(http.StatusOK, "POST", "/v1/messages/"+mid+"/reactions", map[string]any{"type": "like"})
		h := anaC.must(http.StatusOK, "GET", "/v1/channels/"+typ+"/"+id+"/messages", nil)
		return recordVolatile.ReplaceAllString(string(h.Body), "")
	}
	standard, record := act("review:m1"), act("review-rec:r1")
	if standard != record {
		t.Fatalf("the client view of a record channel differs:\nstandard %s\nrecord   %s", standard, record)
	}
	if !strings.Contains(record, "Second notes") || !strings.Contains(record, `"revision":2`) {
		t.Fatalf("history does not show the latest revision: %s", record)
	}

	rows := recordRows(t, rf, "review-rec:r1")
	var kinds []string
	for _, r := range rows {
		kinds = append(kinds, strings.Fields(r)[0])
	}
	want := []string{"channel_opened", "member_joined", "party_assigned", "message_posted", "message_revised", "reaction_added"}
	i := 0
	for _, k := range kinds {
		if i < len(want) && k == want[i] {
			i++
		}
	}
	if i != len(want) || slices.Index(kinds, "member_joined") != 1 {
		t.Fatalf("record kinds %v do not hold %v in order", kinds, want)
	}
	subject := regexp.MustCompile(`"subject_id": "([^"]*)"`)
	for _, r := range rows {
		for _, c := range canaries() {
			if strings.Contains(r, c) {
				t.Fatalf("a plain column of the record log holds %q: %s", c, r)
			}
		}
		if m := subject.FindStringSubmatch(r); m == nil || !records.IsSubject(m[1]) {
			t.Fatalf("a row names no subject: %s", r)
		}
	}
	rf.Must(t, func(ctx context.Context) error {
		var plain, msgText int
		err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE kind IN ('message_posted', 'message_revised') AND (ciphertext IS NULL OR position('notes'::bytea in ciphertext) > 0)),
			(SELECT count(*) FROM messages WHERE cid = 'review-rec:r1' AND (text <> '' OR user_id IS NOT NULL OR custom <> '{}'))
			FROM record_log WHERE cid = 'review-rec:r1'`).Scan(&plain, &msgText)
		if err == nil && (plain > 0 || msgText > 0) {
			t.Fatalf("content is in plain form: %d record rows, %d message rows", plain, msgText)
		}
		return err
	})
	rep := rf.Server.must(http.StatusOK, "GET", "/v1/channels/review-rec/r1/record/verify", nil).JSON(t)
	if rep["valid"] != true || rep["rows"].(float64) != float64(len(rows)) {
		t.Fatalf("verify reports %v", rep)
	}
}

// auditorClient signs in a dashboard account with the app_auditor role of acme.
func auditorClient(t *testing.T, rf *reviewFixture, email string) *client {
	t.Helper()
	testkit.Secret("dashboard password", "correct horse battery staple")
	ctx := context.Background()
	id, err := rf.N.S.Accounts.CreateAccount(ctx, email, "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	app := rf.Acme.ID()
	if err := dashboard.Grant(ctx, rf.N.S.DB, id, &app, dashboard.RoleAppAuditor, "test"); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	http.DefaultClient.Jar = jar
	t.Cleanup(func() { http.DefaultClient.Jar = nil })
	c := &client{t: t, base: rf.N.URL, header: http.Header{"Origin": {rf.N.URL}}}
	c.must(http.StatusOK, "POST", "/auth/sign-in/email", map[string]string{"email": email, "password": "correct horse battery staple"})
	c.header.Set("Parley-Api-Key", rf.Acme.APIKey)
	return c
}

// recordMessage sends a message as rae in review-rec:r1 and returns its ID.
func recordMessage(t *testing.T, rf *reviewFixture, text string) string {
	t.Helper()
	return rf.user(t, rae).must(http.StatusOK, "POST", "/v1/channels/review-rec/r1/messages", map[string]any{"text": text}).JSON(t)["id"].(string)
}

func TestSCN_REC_002_RevisionsForAuditors(t *testing.T) {
	rf := newReviewFixture(t)
	mid := recordMessage(t, rf, "draft one")
	for _, text := range []string{"draft two", "draft three"} {
		rf.user(t, rae).must(http.StatusOK, "PATCH", "/v1/messages/"+mid, map[string]any{"text": text})
	}
	seen := rf.user(t, ana).must(http.StatusOK, "GET", "/v1/messages/"+mid, nil).JSON(t)
	if seen["revision"].(float64) != 3 || seen["text"] != "draft three" {
		t.Fatalf("members see %v", seen)
	}
	auditor := auditorClient(t, rf, "auditor@example.test")
	for _, c := range []*client{rf.Server, auditor} {
		body := c.must(http.StatusOK, "GET", "/v1/messages/"+mid+"/revisions", nil).JSON(t)
		var texts []string
		for _, r := range body["revisions"].([]any) {
			texts = append(texts, r.(map[string]any)["text"].(string))
		}
		if strings.Join(texts, "|") != "draft one|draft two|draft three" {
			t.Fatalf("revisions %v", texts)
		}
	}
	checkProblem(t, rf.user(t, ana).do("GET", "/v1/messages/"+mid+"/revisions", nil), http.StatusForbidden, "forbidden")
	rows := auditRows(t, rf.Fixture, "record.revisions_read")
	if len(rows) != 2 {
		t.Fatalf("audit rows %+v", rows)
	}
}

func TestSCN_REC_003_RetractionsStayForAuditors(t *testing.T) {
	rf := newReviewFixture(t)
	mid := recordMessage(t, rf, "a remark to retract")
	rf.user(t, rae).must(http.StatusOK, "DELETE", "/v1/messages/"+mid, nil)
	seen := rf.user(t, ana).must(http.StatusOK, "GET", "/v1/messages/"+mid, nil).JSON(t)
	if seen["type"] != "deleted" || seen["text"] != "" {
		t.Fatalf("members see %v", seen)
	}
	body := rf.Server.must(http.StatusOK, "GET", "/v1/messages/"+mid+"/revisions", nil).JSON(t)
	if r := body["revisions"].([]any); len(r) != 1 || r[0].(map[string]any)["text"] != "a remark to retract" {
		t.Fatalf("auditor reads %v", body)
	}
	// No route changes or removes a stored event: hard delete is refused, and the runtime role has no UPDATE or DELETE.
	checkProblem(t, rf.Server.do("DELETE", "/v1/messages/"+mid+"?hard=true", nil), http.StatusConflict, "record_channel")
	rf.Must(t, func(ctx context.Context) error {
		for _, q := range []string{`UPDATE record_log SET kind = kind`, `DELETE FROM record_log`} {
			if _, err := drel.MustFromContext(ctx).Exec(ctx, "SAVEPOINT s; "+q); err == nil {
				t.Fatalf("parley_app may run %s", q)
			}
			if _, err := drel.MustFromContext(ctx).Exec(ctx, "ROLLBACK TO SAVEPOINT s"); err != nil {
				return err
			}
		}
		return nil
	})
	if r := recordRows(t, rf, "review-rec:r1"); !strings.HasPrefix(r[len(r)-1], "message_retracted") {
		t.Fatalf("last record row %s", r[len(r)-1])
	}
}

// personRows returns the rows of the tables §16 names, for one channel, that hold one of the strings.
func personRows(t *testing.T, rf *reviewFixture, cid string, needles ...string) []string {
	t.Helper()
	var out []string
	rf.Must(t, func(ctx context.Context) error {
		for _, q := range []string{
			`SELECT (to_jsonb(r) - 'ciphertext' - 'nonce' - 'hash' - 'prev_hash')::text FROM record_log r WHERE cid = $1`,
			`SELECT to_jsonb(e)::text FROM event_log e WHERE cid = $1`,
			`SELECT to_jsonb(a)::text FROM audit_log a WHERE target = $1`,
			`SELECT to_jsonb(h)::text FROM party_history h WHERE cid = $1`,
			`SELECT to_jsonb(m)::text FROM messages m WHERE cid = $1`,
			`SELECT to_jsonb(u)::text FROM uploads u WHERE cid = $1`,
			`SELECT to_jsonb(s)::text FROM record_search s WHERE cid = $1`,
		} {
			rows, err := drel.MustFromContext(ctx).Query(ctx, q, cid)
			if err != nil {
				return err
			}
			for rows.Next() {
				var row string
				if err := rows.Scan(&row); err != nil {
					rows.Close()
					return err
				}
				for _, n := range needles {
					if strings.Contains(row, n) {
						out = append(out, row)
					}
				}
			}
			rows.Close()
		}
		return nil
	})
	return out
}

func countRows(t *testing.T, rf *reviewFixture, q string, args ...any) int {
	t.Helper()
	var n int
	rf.Must(t, func(ctx context.Context) error { return drel.MustFromContext(ctx).QueryRow(ctx, q, args...).Scan(&n) })
	return n
}

func TestSCN_REC_004_ErasureLeavesNothingLinkable(t *testing.T) {
	rf := newReviewFixture(t)
	raeC := rf.user(t, rae)
	mid := recordMessage(t, rf, "my review of the method")
	raeC.must(http.StatusOK, "PATCH", "/v1/messages/"+mid, map[string]any{"text": "my review, revised"})
	up := raeC.upload("review-rec:r1", "Review_Canary_Rae_Voss.jpg", testkit.ExifJPEG(t)).JSON(t)
	uid := up["id"].(string)
	if got := raeC.must(http.StatusOK, "GET", "/v1/uploads/"+uid, nil).Body; len(got) == 0 || int64(len(got)) != int64(up["size"].(float64)) {
		t.Fatalf("the record upload does not read back: %d bytes", len(got))
	}
	rf.user(t, ana).must(http.StatusOK, "POST", "/v1/messages/"+mid+"/reactions", map[string]any{"type": "like"})
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review-rec/r1/legal-hold", map[string]any{"reason": "audit"})
	rf.Server.must(http.StatusOK, "DELETE", "/v1/channels/review-rec/r1/legal-hold", map[string]any{})
	if n := countRows(t, rf, `SELECT count(*) FROM record_search WHERE cid = 'review-rec:r1'`); n == 0 {
		t.Fatal("the record type keeps no search rows: the erasure check proves nothing")
	}
	var objectKey string
	rf.Must(t, func(ctx context.Context) error {
		return drel.MustFromContext(ctx).QueryRow(ctx, `SELECT object_key FROM uploads WHERE id = $1`, uid).Scan(&objectKey)
	})

	er := rf.Server.must(http.StatusOK, "DELETE", "/v1/users/"+string(rae)+"?mode=hard", nil).JSON(t)
	if er["status"] != "done" {
		t.Fatalf("erasure %v", er)
	}
	h := rf.user(t, ana).must(http.StatusOK, "GET", "/v1/channels/review-rec/r1/messages", nil).JSON(t)
	found := false
	for _, it := range h["items"].([]any) {
		m, _ := it.(map[string]any)["message"].(map[string]any)
		if m != nil && m["id"] == mid {
			found = true
			if m["text"] != nil || m["erased"] != true {
				t.Fatalf("an erased message reads %v", m)
			}
		}
	}
	if !found {
		t.Fatal("the erased message is not in the history")
	}
	if n := countRows(t, rf, `SELECT count(*) FROM record_subjects WHERE cid = 'review-rec:r1' AND user_id = $1`, string(rae)); n != 0 {
		t.Fatal("the subject mapping and content key remain")
	}
	if _, err := rf.N.S.Store.Get(context.Background(), objectKey); err == nil {
		t.Fatal("the upload object remains")
	}
	p := testkit.People["rae"]
	if rows := personRows(t, rf, "review-rec:r1", string(rae), p.Name, p.Email, "Rae_Voss", "Cnry91c2"); len(rows) > 0 {
		t.Fatalf("rows still link the channel to rae: %v", rows)
	}
	if n := countRows(t, rf, `SELECT count(*) FROM uploads WHERE id = $1 AND original_name LIKE 'enc:v1:%' AND display_name LIKE 'enc:v1:%'`, uid); n != 1 {
		t.Fatal("the upload row does not hold only ciphertext")
	}
	rep := rf.Server.must(http.StatusOK, "GET", "/v1/channels/review-rec/r1/record/verify", nil).JSON(t)
	if rep["valid"] != true || rep["anchors"].(float64) < 2 {
		t.Fatalf("after erasure the chain reports %v", rep)
	}
}

func TestSCN_REC_005_LegalHoldMakesErasureWait(t *testing.T) {
	rf := newReviewFixture(t)
	rf.Server.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "review-rec", "id": "r2", "members": []map[string]any{
		{"user_id": ana, "party": "author"}, {"user_id": rae, "party": "reviewer"}, {"user_id": eve, "party": "editor"}}})
	held := recordMessage(t, rf, "held words")
	free := rf.user(t, rae).must(http.StatusOK, "POST", "/v1/channels/review-rec/r2/messages", map[string]any{"text": "free words"}).JSON(t)["id"].(string)
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review-rec/r1/legal-hold", map[string]any{"reason_code": "litigation", "reason": "case 12"})

	er := rf.Server.must(http.StatusOK, "DELETE", "/v1/users/"+string(rae), nil).JSON(t)
	if er["status"] != "pending_hold" || toJSON(t, er["channels_waiting"]) != `["review-rec:r1"]` {
		t.Fatalf("erasure %v", er)
	}
	read := func(id string) map[string]any {
		return rf.Server.must(http.StatusOK, "GET", "/v1/messages/"+id, nil).JSON(t)
	}
	if m := read(free); m["erased"] != true {
		t.Fatalf("content in the unheld channel is not erased: %v", m)
	}
	if m := read(held); m["erased"] == true || m["text"] != "held words" {
		t.Fatalf("content in the held channel is erased: %v", m)
	}
	checkProblem(t, rf.Server.do("DELETE", "/v1/channels/review-rec/r1", nil), http.StatusConflict, "legal_hold")

	rf.Server.must(http.StatusOK, "DELETE", "/v1/channels/review-rec/r1/legal-hold", map[string]any{"reason": "case closed"})
	if m := read(held); m["erased"] != true {
		t.Fatalf("after the release the waiting erasure did not run: %v", m)
	}
	list := rf.Server.must(http.StatusOK, "GET", "/v1/erasure-requests", nil).JSON(t)["requests"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["status"] != "done" {
		t.Fatalf("erasure requests %v", list)
	}
	rows := recordRows(t, rf, "review-rec:r1")
	var kinds []string
	for _, r := range rows {
		kinds = append(kinds, strings.Fields(r)[0])
	}
	if !slices.Contains(kinds, "legal_hold_set") || !slices.Contains(kinds, "legal_hold_released") {
		t.Fatalf("hold rows missing: %v", kinds)
	}
}

// channelType creates a channel type from the defaults with changes.
func channelType(t *testing.T, srv *client, name string, record bool, change func(map[string]any)) {
	t.Helper()
	var cfg map[string]any
	srv.must(http.StatusOK, "GET", "/v1/channel-types-defaults", nil).Decode(t, &cfg)
	delete(cfg, "$schema")
	change(cfg)
	srv.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": name, "config": cfg, "record": record})
}

func TestSCN_REC_006_RetentionAndIntegrity(t *testing.T) {
	rf := newReviewFixture(t)
	srv := rf.Server
	channelType(t, srv, "chat30", false, func(c map[string]any) { c["retention_days"] = 30 })
	channelType(t, srv, "rec30", true, func(c map[string]any) { c["record_retention_days"] = 30 })
	both := []map[string]any{{"user_id": ana}, {"user_id": rex}}
	for _, cid := range []string{"chat30:c", "rec30:a", "rec30:b"} {
		typ, id, _ := cut(cid)
		srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": typ, "id": id, "members": both})
	}
	send := func(who ids.UserID, cid, text string) string {
		typ, id, _ := cut(cid)
		return rf.user(t, who).must(http.StatusOK, "POST", "/v1/channels/"+typ+"/"+id+"/messages", map[string]any{"text": text}).JSON(t)["id"].(string)
	}
	chat := send(ana, "chat30:c", "old chat")
	anaA, rexA := send(ana, "rec30:a", "ana in a"), send(rex, "rec30:a", "rex in a")
	other := recordMessage(t, rf, "remarks in r1")
	anaR1 := rf.user(t, ana).must(http.StatusOK, "POST", "/v1/channels/review-rec/r1/messages", map[string]any{"text": "notes in r1"}).JSON(t)["id"].(string)
	srv.must(http.StatusOK, "POST", "/v1/users/"+string(rex)+"/legal-hold", map[string]any{"reason": "case"})
	time.Sleep(2 * time.Second)
	anaB := send(ana, "rec30:b", "ana in b")

	app := rf.Acme.ID()
	var last time.Time
	rf.Must(t, func(ctx context.Context) error {
		var err error
		last, err = records.LastActivity(ctx, app, "rec30:a")
		return err
	})
	// A clock 30 days and 1 second after the last activity of rec30:a: rec30:b had activity since.
	now := last.Add(30*24*time.Hour + time.Second)
	if _, err := privacy.Retention(context.Background(), rf.N.S.DB.InAppFunc(app), app, now); err != nil {
		t.Fatal(err)
	}
	read := func(id string) map[string]any {
		return srv.must(http.StatusOK, "GET", "/v1/messages/"+id, nil).JSON(t)
	}
	checkProblem(t, srv.do("GET", "/v1/messages/"+chat, nil), http.StatusNotFound, "not_found")
	if m := read(anaA); m["erased"] != true {
		t.Fatalf("the inactive channel keeps ana's content: %v", m)
	}
	if m := read(rexA); m["erased"] == true || m["text"] != "rex in a" {
		t.Fatalf("a subject under a user hold lost its key: %v", m)
	}
	for _, id := range []string{anaB, anaR1, other} {
		if m := read(id); m["erased"] == true {
			t.Fatalf("retention touched another channel: %v", m)
		}
	}

	// A row that the owner role changes breaks the chain at that row.
	conn, err := pgx.Connect(context.Background(), rf.DBT.OwnerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `SELECT set_config('parley.app_id', $1, false)`, app.String()); err != nil {
		t.Fatal(err)
	}
	if tag, err := conn.Exec(context.Background(), `UPDATE parley.record_log SET data = '{"party": "editor"}' WHERE cid = 'review-rec:r1' AND rseq = 3`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change a row as the owner: %v, %v", tag, err)
	}
	rep := srv.must(http.StatusOK, "GET", "/v1/channels/review-rec/r1/record/verify", nil).JSON(t)
	if rep["valid"] != false || rep["broken_rseq"].(float64) != 3 {
		t.Fatalf("verify after a change reports %v", rep)
	}
}

func TestSCN_REC_008_RecordChannelsRefuseChanges(t *testing.T) {
	rf := newReviewFixture(t)
	mid := recordMessage(t, rf, "kept words")
	checkProblem(t, rf.Server.do("POST", "/v1/channels/review-rec/r1/truncate", nil), http.StatusConflict, "record_channel")
	checkProblem(t, rf.Server.do("DELETE", "/v1/messages/"+mid+"?hard=true", nil), http.StatusConflict, "record_channel")
	rf.Server.must(http.StatusOK, "POST", "/v1/channels/review-rec/r1/legal-hold", map[string]any{"reason_code": "audit"})
	checkProblem(t, rf.Server.do("DELETE", "/v1/channels/review-rec/r1", nil), http.StatusConflict, "legal_hold")
	if m := rf.Server.must(http.StatusOK, "GET", "/v1/messages/"+mid, nil).JSON(t); m["text"] != "kept words" {
		t.Fatalf("the message changed: %v", m)
	}
	// No route changes a stored record row: the OpenAPI document has no write route under /record.
	doc := rf.Server.must(http.StatusOK, "GET", "/v1/openapi.json", nil).JSON(t)
	for path, ops := range doc["paths"].(map[string]any) {
		if strings.Contains(path, "/record") {
			for method := range ops.(map[string]any) {
				if method != "get" {
					t.Fatalf("%s %s changes the record", method, path)
				}
			}
		}
	}
}

func TestSCN_REC_007_TranscriptExport(t *testing.T) {
	rf := newReviewFixture(t)
	mid := recordMessage(t, rf, "first <b>draft</b>")
	rf.user(t, rae).must(http.StatusOK, "PATCH", "/v1/messages/"+mid, map[string]any{"text": "second draft"})
	rf.user(t, ana).must(http.StatusOK, "POST", "/v1/channels/review-rec/r1/messages", map[string]any{"text": "author note"})

	fullID, full := exportFiles(t, rf.Server, "/v1/channels/review-rec/r1/export", map[string]any{"view": "full", "include_record": true})
	checkSums(t, full)
	for _, name := range []string{"transcript.ndjson", "transcript.html", "record_log.ndjson", "anchors.ndjson"} {
		if len(full[name]) == 0 {
			t.Fatalf("the full export has no %s", name)
		}
	}
	nd := string(full["transcript.ndjson"])
	if !strings.Contains(nd, `"text":"first <b>draft</b>"`) || !strings.Contains(nd, `"text":"second draft"`) {
		t.Fatalf("the full export has no revisions: %s", nd)
	}
	html := string(full["transcript.html"])
	if strings.Contains(html, "<b>draft") || !strings.Contains(html, "second draft") || strings.Contains(html, "<script") {
		t.Fatalf("the HTML transcript is not escaped or not self-contained: %s", html)
	}

	anaID, member := exportFiles(t, rf.Server, "/v1/channels/review-rec/r1/export?as_user="+string(ana), map[string]any{"view": "member"})
	checkSums(t, member)
	if _, ok := member["record_log.ndjson"]; ok {
		t.Fatal("a member export carries the record log")
	}
	if strings.Contains(string(member["transcript.ndjson"]), "first <b>draft</b>") {
		t.Fatal("a member export carries revisions")
	}
	if !strings.Contains(string(member["transcript.ndjson"]), "author note") {
		t.Fatal("the member export misses the member's message")
	}
	p := testkit.People["rae"]
	for name, b := range member {
		for _, c := range []string{string(rae), p.Name, p.Email} {
			if strings.Contains(string(b), c) {
				t.Fatalf("ana's export shows the hidden reviewer in %s", name)
			}
		}
	}

	for _, id := range []string{fullID, anaID} {
		if n := countRows(t, rf, `SELECT count(*) FROM audit_log WHERE action = 'channel.exported' AND details->>'export_id' = $1`, id); n != 1 {
			t.Fatalf("export %s has %d audit rows", id, n)
		}
	}
	checkProblem(t, rf.user(t, eve).do("POST", "/v1/channels/review-rec/r1/export", map[string]any{"view": "full"}), http.StatusForbidden, "forbidden")
	checkProblem(t, rf.N.as(t, rf.Acme, "").do("GET", "/v1/exports/"+rf.Acme.ID().String()+"/"+fullID+"/download?expires=99999999999&sig=x", nil),
		http.StatusForbidden, "export_link_invalid")
}
