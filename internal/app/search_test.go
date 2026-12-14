package app_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_FILE_005_Search(t *testing.T) {
	t.Parallel()
	rf := newReviewFixture(t)
	srv := rf.Server
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "s1",
		"members": []map[string]any{{"user_id": ben}, {"user_id": ana}}})
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "s2",
		"members": []map[string]any{{"user_id": ana}, {"user_id": eve}}})
	srv.must(http.StatusOK, "POST", "/v1/channels/messaging/s1/messages", map[string]any{"user_id": ana, "text": "Le café est prêt"})
	srv.must(http.StatusOK, "POST", "/v1/channels/messaging/s2/messages", map[string]any{"user_id": ana, "text": "the cafe in s2"})
	search := func(c *client, q url.Values) string {
		t.Helper()
		return string(c.must(http.StatusOK, "GET", "/v1/search?"+q.Encode(), nil).Body)
	}
	got := search(rf.user(t, ben), url.Values{"query": {"cafe"}})
	if !strings.Contains(got, "Le café est prêt") || strings.Contains(got, "in s2") {
		t.Fatalf("ben's search: %s", got)
	}
	if got := search(rf.user(t, ben), url.Values{"query": {"PRET"}}); !strings.Contains(got, "prêt") {
		t.Fatalf("accents and case: %s", got)
	}
	rf.user(t, rae).must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "methods section"})
	rf.user(t, rex).must(http.StatusOK, "POST", "/v1/channels/review/m1/messages", map[string]any{"text": "methods are fine"})
	anaC := rf.user(t, ana)
	byID := search(anaC, url.Values{"query": {"methods"}, "cid": {"review:m1"}, "user_id": {string(rae)}})
	byNobody := search(anaC, url.Values{"query": {"methods"}, "cid": {"review:m1"}, "user_id": {"u_not_a_member"}})
	if byID != byNobody || !strings.Contains(byID, `"results":[]`) {
		t.Fatalf("search by a below-full user ID %s, by a non-member %s", byID, byNobody)
	}
	h := rf.handleOf(t, ana, "review:m1", "Reviewer 1")
	byHandle := search(anaC, url.Values{"query": {"methods"}, "cid": {"review:m1"}, "user_id": {h}})
	if !strings.Contains(byHandle, "methods section") || strings.Contains(byHandle, "methods are fine") {
		t.Fatalf("search by handle: %s", byHandle)
	}
	all := search(anaC, url.Values{"query": {"methods"}})
	p := testkit.People["rae"]
	for _, canary := range []string{string(p.ID), p.Name, p.Email, "Cnry91c2", "cnry91c2"} {
		if strings.Contains(all, canary) || strings.Contains(byHandle, canary) {
			t.Fatalf("a result holds %q: %s", canary, all)
		}
	}
	rf.user(t, ana).must(http.StatusBadRequest, "GET", "/v1/search?query=a", nil)
}
