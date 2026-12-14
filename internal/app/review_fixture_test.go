package app_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/fakes/web"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/testkit"
)

// reviewFixture holds the policy channel types and channels of §23 in app acme.
type reviewFixture struct {
	*testkit.Fixture
	N         *node
	Server    *client
	Templates map[string]string // template name → ID
	Web       *web.Server
}

var (
	ana = testkit.ID("ana")
	rae = testkit.ID("rae")
	rex = testkit.ID("rex")
	eve = testkit.ID("eve")
	ben = testkit.ID("ben")
)

// observerPolicy is the test policy of review-obs: four parties and default_party observer.
func observerPolicy() *disclosure.Definition {
	d := disclosure.Preset("peer_review_double_blind")
	d.Parties = append(d.Parties, disclosure.Party{Name: "observer", Label: "Observer"})
	d.Aliases["observer"] = "Observer {n}"
	for _, s := range d.Stages {
		d.Matrix[s]["observer"] = map[string]disclosure.Level{}
		for _, v := range d.PartyNames() {
			d.Matrix[s][v]["observer"] = disclosure.Alias
			d.Matrix[s]["observer"][v] = disclosure.Alias
		}
	}
	obs := "observer"
	d.DefaultParty = &obs
	return d
}

// newReviewFixture builds the review, review-rec, review-sb, review-obs and market types and the channels review:m1,
// review:m2, review-rec:r1, review-sb:s1 and review-obs:o1 through the API.
func newReviewFixture(t *testing.T, tunes ...func(*app.Server)) *reviewFixture {
	t.Helper()
	f := testkit.NewFixture(t)
	tools := testkit.ScrubTools(t)
	fx, err := web.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fx.Close)
	testkit.Secret("deliver token", testDeliverToken)
	n := startNode(t, f.Env, "all", func(s *app.Server) {
		s.Tools = tools
		s.Enricher.Guard = &outbound.Guard{Lookup: fx.Lookup, Dial: fx.Dial, RootCAs: fx.RootCAs()}
		s.Deliverer.Token = testDeliverToken
		s.Deliverer.Guard.AllowPrivate = true // the webhook receiver listens on loopback
		for _, tune := range tunes {
			tune(s)
		}
	})
	rf := &reviewFixture{Fixture: f, N: n, Server: n.server(t, f.Acme), Templates: map[string]string{}, Web: fx}
	for name, body := range map[string]map[string]any{
		"double": {"name": "double", "preset": "peer_review_double_blind"},
		"single": {"name": "single", "preset": "peer_review_single_blind"},
		"market": {"name": "market", "preset": "marketplace_masked"},
		"obs":    {"name": "obs", "definition": observerPolicy()},
	} {
		r := rf.Server.must(http.StatusCreated, "POST", "/v1/policy-templates", body)
		rf.Templates[name] = r.JSON(t)["id"].(string)
	}
	for typ, tpl := range map[string]string{"review": "double", "review-sb": "single", "review-obs": "obs", "market": "market"} {
		rf.Server.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": typ, "policy_template_id": rf.Templates[tpl]})
	}
	rf.Server.must(http.StatusCreated, "POST", "/v1/channel-types", map[string]any{"name": "review-rec", "policy_template_id": rf.Templates["double"],
		"record": true})
	members := []map[string]any{
		{"user_id": ana, "party": "author"}, {"user_id": rae, "party": "reviewer"},
		{"user_id": rex, "party": "reviewer"}, {"user_id": eve, "party": "editor"},
	}
	for _, cid := range []string{"review:m1", "review:m2", "review-sb:s1", "review-rec:r1"} {
		typ, id, _ := cut(cid)
		rf.Server.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": typ, "id": id, "members": members})
	}
	rf.Server.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "review-obs", "id": "o1",
		"members": []map[string]any{{"user_id": ana, "party": "author"}, {"user_id": eve, "party": "editor"}}})
	return rf
}

func cut(cid string) (string, string, bool) {
	for i := range cid {
		if cid[i] == ':' {
			return cid[:i], cid[i+1:], true
		}
	}
	return cid, "", false
}

// user returns a client of a fixture user in acme.
func (rf *reviewFixture) user(t *testing.T, id ids.UserID) *client { return rf.N.user(t, rf.Acme, id) }

// memberNames returns the rendered names of the members that viewer sees in a channel, by rendered ID.
func (rf *reviewFixture) members(t *testing.T, viewer ids.UserID, cid string) map[string]map[string]any {
	t.Helper()
	typ, id, _ := cut(cid)
	r := rf.user(t, viewer).must(http.StatusOK, "GET", "/v1/channels/"+typ+"/"+id+"/members", nil)
	var body struct {
		Members []struct {
			User map[string]any `json:"user"`
		} `json:"members"`
	}
	r.Decode(t, &body)
	out := map[string]map[string]any{}
	for _, m := range body.Members {
		out[m.User["id"].(string)] = m.User
	}
	return out
}

// byName finds the member with a rendered name.
func byName(list map[string]map[string]any, name string) map[string]any {
	for _, u := range list {
		if u["name"] == name {
			return u
		}
	}
	return nil
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
