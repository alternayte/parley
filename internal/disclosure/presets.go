package disclosure

import "slices"

// PresetNames lists the presets of Appendix D.2 in order.
var PresetNames = []string{
	"peer_review_single_blind", "peer_review_double_blind", "peer_review_triple_blind", "peer_review_open",
	"marketplace_masked", "recruiting_blind", "whistleblower",
}

// Preset returns a fresh copy of a preset definition, or nil for an unknown name.
func Preset(name string) *Definition {
	switch name {
	case "peer_review_single_blind":
		d := base(review3(), []string{"review", "decided", "published"})
		d.all(cells{{"author", "reviewer", Alias}, {"reviewer", "reviewer", Alias}})
		d.Signing = []string{"reviewer"}
		d.Audiences = map[string][][]string{"reviewer": {{"editor"}}, "editor": {{"editor"}, {"editor", "reviewer"}}}
		return d
	case "peer_review_double_blind":
		d := base(review3(), []string{"review", "decided", "published"})
		d.all(cells{{"author", "reviewer", Alias}, {"reviewer", "author", Alias}, {"reviewer", "reviewer", Alias}})
		d.Signing = []string{"reviewer"}
		d.Audiences = map[string][][]string{"reviewer": {{"editor"}}, "editor": {{"editor"}, {"editor", "reviewer"}}}
		return d
	case "peer_review_triple_blind":
		d := base(append(review3(), Party{"office", "Office"}), []string{"review", "decided", "published"})
		d.all(cells{{"author", "reviewer", Alias}, {"reviewer", "author", Alias}, {"reviewer", "reviewer", Alias}, {"editor", "author", Alias}})
		d.Audiences = map[string][][]string{"reviewer": {{"editor", "office"}}}
		return d
	case "peer_review_open":
		d := base(review3(), []string{"review", "decided", "published"})
		d.stages([]string{"review", "decided"}, cells{{"author", "reviewer", Alias}, {"reviewer", "reviewer", Alias}})
		d.Signing = []string{"reviewer"}
		d.Audiences = map[string][][]string{"reviewer": {{"editor"}}, "editor": {{"editor"}, {"editor", "reviewer"}}}
		return d
	case "marketplace_masked":
		d := base([]Party{{"buyer", "Buyer"}, {"seller", "Seller"}, {"agent", "Agent"}}, []string{"inquiry", "ordered"})
		d.stages([]string{"inquiry"}, cells{{"buyer", "seller", Alias}, {"seller", "buyer", Alias}, {"buyer", "buyer", Alias}, {"seller", "seller", Alias}})
		d.NameGuard = "block"
		d.Metadata.Receipts, d.Metadata.Typing = "rendered", "rendered"
		return d
	case "recruiting_blind":
		d := base([]Party{{"candidate", "Candidate"}, {"recruiter", "Recruiter"}, {"hiring_manager", "Hiring manager"}},
			[]string{"screening", "interview", "offer"})
		d.stages([]string{"screening"}, cells{{"hiring_manager", "candidate", Alias}, {"candidate", "hiring_manager", Alias}, {"candidate", "candidate", Hidden}})
		d.stages([]string{"interview", "offer"}, cells{{"candidate", "candidate", Hidden}})
		d.Metadata.Receipts, d.Metadata.Typing = "rendered", "rendered"
		return d
	case "whistleblower":
		d := base([]Party{{"reporter", "Reporter"}, {"investigator", "Investigator"}, {"case_manager", "Case manager"}}, []string{"open", "closed"})
		d.all(cells{{"investigator", "reporter", Alias}, {"case_manager", "reporter", Alias}, {"reporter", "reporter", Hidden}})
		d.Signing = []string{"reporter"}
		d.NameGuard = "block"
		d.Metadata.Timestamps = "hour"
		return d
	}
	return nil
}

type cells [][3]any

func review3() []Party {
	return []Party{{"author", "Author"}, {"reviewer", "Reviewer"}, {"editor", "Editor"}}
}

// base builds a definition with every cell at full and the metadata block of Appendix D.1.
func base(parties []Party, stages []string) *Definition {
	d := &Definition{Parties: parties, Stages: stages, Matrix: map[string]map[string]map[string]Level{},
		Aliases: map[string]string{}, HiddenLabel: "Participant", Audiences: map[string][][]string{}, Signing: []string{},
		Metadata: Metadata{Receipts: "count", Typing: "none", Presence: "none", ReactionAuthors: "counts", MemberList: "rendered",
			EditHistory: "auditors", Timestamps: "minute", FileNames: "replace"},
		NameGuard: "warn", ServerView: "full"}
	for _, s := range stages {
		d.Matrix[s] = map[string]map[string]Level{}
		for _, v := range parties {
			d.Matrix[s][v.Name] = map[string]Level{}
			for _, sub := range parties {
				d.Matrix[s][v.Name][sub.Name] = Full
			}
		}
	}
	for _, p := range parties {
		d.Aliases[p.Name] = p.Label + " {n}"
	}
	return d
}

func (d *Definition) all(c cells) { d.stages(d.Stages, c) }

func (d *Definition) stages(stages []string, c cells) {
	for _, s := range stages {
		if !slices.Contains(d.Stages, s) {
			continue
		}
		for _, cell := range c {
			d.Matrix[s][cell[0].(string)][cell[1].(string)] = cell[2].(Level)
		}
	}
}
