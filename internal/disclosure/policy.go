package disclosure

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Party is a named side of a policy (§9.1).
type Party struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// Metadata are the metadata controls of a policy (§9.6).
type Metadata struct {
	Receipts        string `json:"receipts" enum:"none,count,rendered"`
	Typing          string `json:"typing" enum:"none,rendered"`
	Presence        string `json:"presence" enum:"none,rendered"`
	ReactionAuthors string `json:"reaction_authors" enum:"counts,rendered"`
	MemberList      string `json:"member_list" enum:"own_party_only,rendered"`
	EditHistory     string `json:"edit_history" enum:"none,auditors"`
	Timestamps      string `json:"timestamps" enum:"hour,minute,exact"`
	FileNames       string `json:"file_names" enum:"replace,keep"`
}

// Definition is one version of a policy template (Appendix D.1).
type Definition struct {
	Parties      []Party                                `json:"parties"`
	Stages       []string                               `json:"stages"`
	Matrix       map[string]map[string]map[string]Level `json:"matrix" doc:"stage, then viewer party, then subject party"`
	Aliases      map[string]string                      `json:"aliases" doc:"per party, a pattern with {n}"`
	HiddenLabel  string                                 `json:"hidden_label"`
	DefaultParty *string                                `json:"default_party"`
	Metadata     Metadata                               `json:"metadata"`
	Audiences    map[string][][]string                  `json:"audiences" doc:"per sender party, the audiences it may choose"`
	Signing      []string                               `json:"signing" doc:"the parties that may sign"`
	NameGuard    string                                 `json:"name_guard" enum:"off,warn,block"`
	ServerView   string                                 `json:"server_view" enum:"full,handles"`
}

// PolicyProblem is one reason why a definition is not valid, or why a change would lower disclosure.
type PolicyProblem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Orders of the metadata options, from least to most disclosing (§9.6).
var metaOrders = []struct {
	field string
	order []string
	get   func(Metadata) string
}{
	{"receipts", []string{"none", "count", "rendered"}, func(m Metadata) string { return m.Receipts }},
	{"typing", []string{"none", "rendered"}, func(m Metadata) string { return m.Typing }},
	{"presence", []string{"none", "rendered"}, func(m Metadata) string { return m.Presence }},
	{"reaction_authors", []string{"counts", "rendered"}, func(m Metadata) string { return m.ReactionAuthors }},
	{"member_list", []string{"own_party_only", "rendered"}, func(m Metadata) string { return m.MemberList }},
	{"edit_history", []string{"none", "auditors"}, func(m Metadata) string { return m.EditHistory }},
	{"timestamps", []string{"hour", "minute", "exact"}, func(m Metadata) string { return m.Timestamps }},
	{"file_names", []string{"replace", "keep"}, func(m Metadata) string { return m.FileNames }},
}

var (
	nameGuardOrder  = []string{"off", "warn", "block"}
	serverViewOrder = []string{"handles", "full"}
)

// rank returns the order of a level: hidden < alias < full. An unknown level ranks below hidden.
func rank(l Level) int {
	switch l {
	case Hidden:
		return 0
	case Alias:
		return 1
	case Full:
		return 2
	}
	return -1
}

// PartyNames returns the names of the parties in order.
func (d *Definition) PartyNames() []string {
	out := make([]string, 0, len(d.Parties))
	for _, p := range d.Parties {
		out = append(out, p.Name)
	}
	return out
}

// HasParty reports whether the definition defines a party.
func (d *Definition) HasParty(name string) bool { return slices.Contains(d.PartyNames(), name) }

// PartyLabel returns the display label of a party.
func (d *Definition) PartyLabel(name string) string {
	for _, p := range d.Parties {
		if p.Name == name {
			return p.Label
		}
	}
	return ""
}

// StageIndex returns the position of a stage, or -1.
func (d *Definition) StageIndex(stage string) int { return slices.Index(d.Stages, stage) }

// Cell returns the level of a matrix cell and whether it exists.
func (d *Definition) Cell(stage, viewer, subject string) (Level, bool) {
	l, ok := d.Matrix[stage][viewer][subject]
	if !ok || rank(l) < 0 {
		return "", false
	}
	return l, true
}

// Validate lists every problem of a definition (§9.2). An empty list means the definition is valid.
func (d *Definition) Validate() []PolicyProblem {
	var out []PolicyProblem
	add := func(field, format string, a ...any) {
		out = append(out, PolicyProblem{Field: field, Message: fmt.Sprintf(format, a...)})
	}
	parties := d.PartyNames()
	if len(parties) == 0 {
		add("parties", "a policy needs at least one party")
	}
	seen := map[string]bool{}
	for i, p := range d.Parties {
		if !partyName(p.Name) {
			add(fmt.Sprintf("parties[%d].name", i), "a party name has 1 to 32 characters of a-z, 0-9 and _")
		}
		if seen[p.Name] {
			add(fmt.Sprintf("parties[%d].name", i), "the party %q is defined two times", p.Name)
		}
		seen[p.Name] = true
		if strings.TrimSpace(p.Label) == "" {
			add(fmt.Sprintf("parties[%d].label", i), "the label of party %q is empty", p.Name)
		}
	}
	if len(d.Stages) == 0 {
		add("stages", "a policy needs at least one stage")
	}
	stageSeen := map[string]bool{}
	for i, s := range d.Stages {
		if !partyName(s) {
			add(fmt.Sprintf("stages[%d]", i), "a stage name has 1 to 32 characters of a-z, 0-9 and _")
		}
		if stageSeen[s] {
			add(fmt.Sprintf("stages[%d]", i), "the stage %q is listed two times", s)
		}
		stageSeen[s] = true
	}
	for stage := range d.Matrix {
		if !stageSeen[stage] {
			add("matrix."+stage, "the matrix has a stage %q that stages does not list", stage)
		}
	}
	for si, stage := range d.Stages {
		for _, v := range parties {
			for _, s := range parties {
				field := fmt.Sprintf("matrix.%s.%s.%s", stage, v, s)
				l, ok := d.Cell(stage, v, s)
				if !ok {
					add(field, "the cell %s → %s in stage %s has no level (full, alias or hidden)", v, s, stage)
					continue
				}
				if si == 0 {
					continue
				}
				prev := d.Stages[si-1]
				if pl, ok := d.Cell(prev, v, s); ok && rank(l) < rank(pl) {
					add(field, "the cell %s → %s goes down from %s in stage %s to %s in stage %s", v, s, pl, prev, l, stage)
				}
			}
			for s := range d.Matrix[stage][v] {
				if !seen[s] {
					add(fmt.Sprintf("matrix.%s.%s.%s", stage, v, s), "the matrix names an unknown party %q", s)
				}
			}
		}
		for v := range d.Matrix[stage] {
			if !seen[v] {
				add(fmt.Sprintf("matrix.%s.%s", stage, v), "the matrix names an unknown party %q", v)
			}
		}
	}
	for _, p := range parties {
		pattern, ok := d.Aliases[p]
		if !ok || strings.TrimSpace(pattern) == "" {
			add("aliases."+p, "the alias pattern of party %q is empty", p)
			continue
		}
		if !strings.Contains(pattern, "{n}") {
			add("aliases."+p, "the alias pattern of party %q does not contain {n}", p)
		}
	}
	for p := range d.Aliases {
		if !seen[p] {
			add("aliases."+p, "aliases names an unknown party %q", p)
		}
	}
	if strings.TrimSpace(d.HiddenLabel) == "" {
		add("hidden_label", "the hidden label is empty")
	}
	if d.DefaultParty != nil && !seen[*d.DefaultParty] {
		add("default_party", "the default party %q is not defined", *d.DefaultParty)
	}
	for _, m := range metaOrders {
		if !slices.Contains(m.order, m.get(d.Metadata)) {
			add("metadata."+m.field, "metadata.%s must be one of %s", m.field, strings.Join(m.order, ", "))
		}
	}
	for sender, sets := range d.Audiences {
		if !seen[sender] {
			add("audiences."+sender, "audiences names an unknown party %q", sender)
		}
		for i, set := range sets {
			if len(set) == 0 {
				add(fmt.Sprintf("audiences.%s[%d]", sender, i), "an audience needs at least one party")
			}
			for _, p := range set {
				if !seen[p] {
					add(fmt.Sprintf("audiences.%s[%d]", sender, i), "the audience names an unknown party %q", p)
				}
			}
		}
	}
	for i, p := range d.Signing {
		if !seen[p] {
			add(fmt.Sprintf("signing[%d]", i), "signing names an unknown party %q", p)
		}
	}
	if !slices.Contains(nameGuardOrder, d.NameGuard) {
		add("name_guard", "name_guard must be off, warn or block")
	}
	if !slices.Contains(serverViewOrder, d.ServerView) {
		add("server_view", "server_view must be full or handles")
	}
	return out
}

func partyName(s string) bool {
	if len(s) == 0 || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

// UpgradeProblems lists every item that a move from old to next at the current stage would lower (§9.3). An empty
// list means the upgrade is monotonic.
func UpgradeProblems(old, next *Definition, stage string) []PolicyProblem {
	var out []PolicyProblem
	add := func(field, format string, a ...any) {
		out = append(out, PolicyProblem{Field: field, Message: fmt.Sprintf(format, a...)})
	}
	from := old.StageIndex(stage)
	if next.StageIndex(stage) < 0 {
		add("stages", "the new version has no stage %q, the current stage of the channel", stage)
		return out
	}
	for _, p := range old.PartyNames() {
		if !next.HasParty(p) {
			add("parties", "the new version removes the party %q", p)
		}
	}
	if len(out) > 0 {
		return out
	}
	// Every stage from the current one on, in both versions, must stay at the same or a higher level.
	for _, s := range old.Stages[max(from, 0):] {
		if next.StageIndex(s) < 0 {
			add("stages", "the new version removes the stage %q", s)
			continue
		}
		if next.StageIndex(s) < next.StageIndex(stage) {
			add("stages", "the new version moves the stage %q before the current stage", s)
		}
		for _, v := range old.PartyNames() {
			for _, sub := range old.PartyNames() {
				ol, _ := old.Cell(s, v, sub)
				nl, ok := next.Cell(s, v, sub)
				if !ok || rank(nl) < rank(ol) {
					add(fmt.Sprintf("matrix.%s.%s.%s", s, v, sub), "the cell %s → %s in stage %s goes down from %s to %s", v, sub, s, ol, nl)
				}
			}
		}
	}
	// A stage that only the new version has, after the current stage, must not lower any level against the stage
	// before it in the new version: Validate checks that.
	for _, m := range metaOrders {
		o, n := slices.Index(m.order, m.get(old.Metadata)), slices.Index(m.order, m.get(next.Metadata))
		if n < o {
			add("metadata."+m.field, "metadata.%s goes down from %s to %s", m.field, m.get(old.Metadata), m.get(next.Metadata))
		}
	}
	if slices.Index(serverViewOrder, next.ServerView) < slices.Index(serverViewOrder, old.ServerView) {
		add("server_view", "server_view goes down from %s to %s", old.ServerView, next.ServerView)
	}
	if slices.Index(nameGuardOrder, next.NameGuard) < slices.Index(nameGuardOrder, old.NameGuard) {
		add("name_guard", "name_guard gets less strict: from %s to %s", old.NameGuard, next.NameGuard)
	}
	for _, p := range old.Signing {
		if !slices.Contains(next.Signing, p) {
			add("signing", "the new version stops party %q from signing", p)
		}
	}
	for sender, sets := range old.Audiences {
		for _, set := range sets {
			if !containsSet(next.Audiences[sender], set) {
				add("audiences."+sender, "the new version removes the audience [%s] for party %q", strings.Join(set, ", "), sender)
			}
		}
	}
	return out
}

func containsSet(sets [][]string, want []string) bool {
	for _, s := range sets {
		if sameSet(s, want) {
			return true
		}
	}
	return false
}

func sameSet(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

// PartyChangeProblems lists the viewers that would see a member at a lower level after a move from party from to
// party to (§9.4): at the current stage and every later stage, every viewer party must see the member at the same
// or a higher level.
func PartyChangeProblems(d *Definition, stage, from, to string) []PolicyProblem {
	var out []PolicyProblem
	i := d.StageIndex(stage)
	if i < 0 || !d.HasParty(from) || !d.HasParty(to) {
		return []PolicyProblem{{Field: "party", Message: "the party or the stage is not defined"}}
	}
	for _, s := range d.Stages[i:] {
		for _, v := range d.PartyNames() {
			ol, _ := d.Cell(s, v, from)
			nl, ok := d.Cell(s, v, to)
			if !ok || rank(nl) < rank(ol) {
				out = append(out, PolicyProblem{Field: "party", Message: fmt.Sprintf("in stage %s, party %s would see the member at %s instead of %s", s, v, nl, ol)})
			}
		}
	}
	return out
}

// CanUseAudience reports whether a sender party may post to an audience (§9.7).
func (d *Definition) CanUseAudience(sender string, audience []string) bool {
	return containsSet(d.Audiences[sender], audience)
}

// CanSign reports whether a party may sign (§9.8).
func (d *Definition) CanSign(party string) bool { return slices.Contains(d.Signing, party) }

// Parse reads a definition from JSON. Unknown fields are refused.
func Parse(raw []byte) (*Definition, error) {
	var d Definition
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("the policy definition is not valid JSON: %w", err)
	}
	return &d, nil
}

func hashID(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:6])
}

// Changes lists what differs between two versions, one line per item, for audit rows.
func Changes(old, next *Definition) []string {
	out := []string{}
	for _, s := range next.Stages {
		for _, v := range next.PartyNames() {
			for _, sub := range next.PartyNames() {
				ol, _ := old.Cell(s, v, sub)
				nl, _ := next.Cell(s, v, sub)
				if ol != nl {
					out = append(out, fmt.Sprintf("matrix.%s.%s.%s: %s → %s", s, v, sub, ol, nl))
				}
			}
		}
	}
	for _, m := range metaOrders {
		if o, n := m.get(old.Metadata), m.get(next.Metadata); o != n {
			out = append(out, fmt.Sprintf("metadata.%s: %s → %s", m.field, o, n))
		}
	}
	if old.ServerView != next.ServerView {
		out = append(out, fmt.Sprintf("server_view: %s → %s", old.ServerView, next.ServerView))
	}
	if old.NameGuard != next.NameGuard {
		out = append(out, fmt.Sprintf("name_guard: %s → %s", old.NameGuard, next.NameGuard))
	}
	if !sameSet(old.Signing, next.Signing) {
		out = append(out, fmt.Sprintf("signing: [%s] → [%s]", strings.Join(old.Signing, ", "), strings.Join(next.Signing, ", ")))
	}
	if !slices.Equal(old.Stages, next.Stages) {
		out = append(out, fmt.Sprintf("stages: [%s] → [%s]", strings.Join(old.Stages, ", "), strings.Join(next.Stages, ", ")))
	}
	return out
}
