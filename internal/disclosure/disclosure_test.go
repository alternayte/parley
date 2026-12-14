package disclosure_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

func TestSCN_DSC_002_ValidationListsEveryProblem(t *testing.T) {
	d := disclosure.Preset("peer_review_double_blind")
	delete(d.Matrix["review"]["editor"], "author")                  // a missing cell
	d.Matrix["decided"]["reviewer"]["author"] = disclosure.Hidden   // alias in review, hidden in decided
	d.Aliases["reviewer"] = "Reviewer"                              // no {n}
	d.Audiences["reviewer"] = [][]string{{"editor"}, {"publisher"}} // an unknown party
	problems := d.Validate()
	fields := map[string]bool{}
	for _, p := range problems {
		fields[p.Field] = true
	}
	for _, want := range []string{"matrix.review.editor.author", "matrix.decided.reviewer.author", "aliases.reviewer", "audiences.reviewer[1]"} {
		if !fields[want] {
			t.Errorf("no problem for %s in %+v", want, problems)
		}
	}
	if len(problems) != 4 {
		t.Errorf("got %d problems, want 4: %+v", len(problems), problems)
	}
}

func TestSCN_DSC_015_PresetsValidateAndMatchTheirTruthTables(t *testing.T) {
	for _, name := range disclosure.PresetNames {
		t.Run(name, func(t *testing.T) {
			d := disclosure.Preset(name)
			if p := d.Validate(); len(p) > 0 {
				t.Fatalf("preset does not validate: %+v", p)
			}
			f, err := os.Open(filepath.Join("testdata", "presets", name+".txt"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			want := map[[3]string]string{}
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				fs := strings.Fields(line)
				want[[3]string{fs[0], fs[1], fs[2]}] = fs[3]
			}
			got := map[[3]string]string{}
			for _, s := range d.Stages {
				for _, v := range d.PartyNames() {
					for _, sub := range d.PartyNames() {
						l, _ := d.Cell(s, v, sub)
						got[[3]string{s, v, sub}] = string(l)
					}
				}
			}
			if len(got) != len(want) {
				t.Fatalf("table has %d cells, preset has %d", len(want), len(got))
			}
			for k, w := range want {
				if got[k] != w {
					t.Errorf("%v: preset %s, table %s", k, got[k], w)
				}
			}
		})
	}
}

func view(t *testing.T, preset, stage string) *disclosure.ChannelView {
	t.Helper()
	return &disclosure.ChannelView{AppID: "app", CID: "review:m1", Policy: disclosure.Preset(preset), Stage: stage,
		HandleKey: []byte("0123456789abcdef0123456789abcdef"),
		Members: map[ids.UserID]disclosure.Member{
			"ana": {Party: "author", AliasNo: 1, Active: true},
			"rae": {Party: "reviewer", AliasNo: 1, Active: true},
			"rex": {Party: "reviewer", AliasNo: 2, Active: true},
			"eve": {Party: "editor", AliasNo: 1, Active: true},
		}}
}

func refJSON(t *testing.T, r disclosure.ParticipantRef) map[string]any {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func TestResolverLevelsAliasesAndHandles(t *testing.T) {
	v := view(t, "peer_review_double_blind", "review")
	rae := disclosure.Profile{UserID: "rae", Name: "Cnry91c2 Rae Voss", Image: "https://img.test/rae.png"}
	got := refJSON(t, disclosure.Resolve("ana", rae, v))
	if got["name"] != "Reviewer 1" || got["level"] != "alias" || got["party"] != "reviewer" {
		t.Fatalf("ana sees rae as %v", got)
	}
	id := got["id"].(string)
	if !strings.HasPrefix(id, "h_") || len(id) != 22 || strings.Contains(id, "rae") {
		t.Fatalf("handle %q", id)
	}
	b, _ := json.Marshal(disclosure.Resolve("ana", rae, v))
	if strings.Contains(string(b), "Cnry91c2") || strings.Contains(string(b), "img.test") {
		t.Fatalf("alias leaks: %s", b)
	}
	if got := refJSON(t, disclosure.Resolve("eve", rae, v)); got["id"] != "rae" || got["level"] != "full" {
		t.Fatalf("eve sees rae as %v", got)
	}
	if got := refJSON(t, disclosure.Resolve("rae", rae, v)); got["level"] != "full" {
		t.Fatalf("self is not full: %v", got)
	}
	other := *v
	other.CID = "review:m2"
	if other.Handle("rae") == v.Handle("rae") {
		t.Fatal("a handle is the same in two channels")
	}
}

func TestResolverFailsClosed(t *testing.T) {
	v := view(t, "peer_review_double_blind", "review")
	rae := disclosure.Profile{UserID: "rae", Name: "Cnry91c2 Rae Voss"}
	cases := map[string]func(v *disclosure.ChannelView){
		"unknown stage":         func(v *disclosure.ChannelView) { v.Stage = "nowhere" },
		"missing cell":          func(v *disclosure.ChannelView) { delete(v.Policy.Matrix["review"]["editor"], "reviewer") },
		"unknown subject party": func(v *disclosure.ChannelView) { v.Members["rae"] = disclosure.Member{Party: "ghost", Active: true} },
		"viewer not a member":   func(v *disclosure.ChannelView) { delete(v.Members, "eve") },
		"subject not a member":  func(v *disclosure.ChannelView) { delete(v.Members, "rae") },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			v := view(t, "peer_review_double_blind", "review")
			breakIt(v)
			if got := refJSON(t, disclosure.Resolve("eve", rae, v)); got["level"] != "hidden" || got["id"] != "hidden" {
				t.Fatalf("got %v", got)
			}
		})
	}
	disclosure.SetFault(v.CID, "eve", "rae")
	defer disclosure.SetFault("", "", "")
	if got := refJSON(t, disclosure.Resolve("eve", rae, v)); got["level"] != "hidden" {
		t.Fatalf("injected fault renders %v", got)
	}
}

func TestUpgradeAndPartyChangeRules(t *testing.T) {
	old := disclosure.Preset("peer_review_double_blind")
	up := disclosure.Preset("peer_review_double_blind")
	up.Matrix["published"]["author"]["reviewer"] = disclosure.Full
	if p := disclosure.UpgradeProblems(old, up, "review"); len(p) > 0 {
		t.Fatalf("a monotonic upgrade is refused: %+v", p)
	}
	down := disclosure.Preset("peer_review_double_blind")
	down.Matrix["decided"]["editor"]["reviewer"] = disclosure.Alias
	if p := disclosure.UpgradeProblems(old, down, "review"); len(p) != 1 || p[0].Field != "matrix.decided.editor.reviewer" {
		t.Fatalf("got %+v", p)
	}
	receipts := disclosure.Preset("peer_review_double_blind")
	receipts.Metadata.Receipts = "none"
	if p := disclosure.UpgradeProblems(old, receipts, "review"); len(p) != 1 || p[0].Field != "metadata.receipts" {
		t.Fatalf("got %+v", p)
	}
	if p := disclosure.PartyChangeProblems(old, "review", "editor", "reviewer"); len(p) == 0 {
		t.Fatal("editor to reviewer lowers authors' view and is allowed")
	}
	if p := disclosure.PartyChangeProblems(old, "review", "reviewer", "editor"); len(p) > 0 {
		t.Fatalf("reviewer to editor is refused: %+v", p)
	}
}
