package app_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/dashboard"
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
