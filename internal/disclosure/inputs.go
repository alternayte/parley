package disclosure

import (
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	"github.com/alternayte/parley/internal/ids"
)

// Subject maps a request input that names a person in a policy channel to a user ID (§9.4, no oracles). The input
// is a handle of this channel, or a real user ID of an active member that the caller sees at full. Every other
// input names nobody, whether it is a member below full, a handle of another channel or a non-member, so the caller
// learns nothing (SI-20). minLevel is the lowest level at which a handle may name a subject: Alias for search and
// mentions. A server caller sees every member at full. In a channel without a policy the input is the user ID.
func (v *ChannelView) Subject(caller ids.UserID, server bool, input string, minLevel Level) (ids.UserID, bool) {
	if v == nil || v.Policy == nil {
		return ids.UserID(input), input != ""
	}
	if strings.HasPrefix(input, "h_") {
		for u, m := range v.Members {
			if m.Active && v.Handle(u) == input {
				if server || rank(v.Level(caller, u)) >= rank(minLevel) {
					return u, true
				}
				return "", false
			}
		}
		return "", false
	}
	u := ids.UserID(input)
	if m, ok := v.Members[u]; ok && m.Active && (server || v.Level(caller, u) == Full) {
		return u, true
	}
	return "", false
}

// NameGuardResult is the outcome of a name guard check.
type NameGuardResult int

// Name guard outcomes.
const (
	GuardPass NameGuardResult = iota
	GuardWarn
	GuardBlock
)

// NameGuard checks texts against the identifiers of every member that the sender sees at full and who is below full
// for at least one other member, the sender included (§9.9). It never uses an identifier that the sender does not
// see at full, so its result cannot confirm a guess (SI-20). Matching ignores case and diacritics and matches whole
// words.
func (v *ChannelView) NameGuard(sender ids.UserID, profiles map[ids.UserID]Profile, texts ...string) NameGuardResult {
	if v == nil || v.Policy == nil || sender == "" || v.Policy.NameGuard == "off" || v.Policy.NameGuard == "" {
		return GuardPass
	}
	joined := " " + strings.Join(tokens(strings.Join(texts, " ")), " ") + " "
	for u, m := range v.Members {
		if !m.Active || v.Level(sender, u) != Full || v.FullForAll(u) {
			continue
		}
		p, ok := profiles[u]
		if !ok {
			continue
		}
		for _, id := range identifiers(p) {
			toks := tokens(id)
			if len(toks) > 0 && strings.Contains(joined, " "+strings.Join(toks, " ")+" ") {
				if v.Policy.NameGuard == "block" {
					return GuardBlock
				}
				return GuardWarn
			}
		}
	}
	return GuardPass
}

// identifiers are the strings that identify a person: the name, its parts of 3 or more letters, the email, its
// local part and the user ID.
func identifiers(p Profile) []string {
	out := []string{string(p.UserID)}
	if p.Name != "" {
		out = append(out, p.Name)
		for _, part := range strings.Fields(p.Name) {
			if len([]rune(part)) >= 3 {
				out = append(out, part)
			}
		}
	}
	if p.Email != "" {
		out = append(out, p.Email)
		if local, _, ok := strings.Cut(p.Email, "@"); ok && local != "" {
			out = append(out, local)
		}
	}
	return out
}

// tokens folds case and diacritics and splits text into words of letters and digits. The characters that join the
// parts of an email or an ID also split, so an email or an ID matches as a sequence of words.
func tokens(s string) []string {
	folded, _, err := transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), s)
	if err != nil {
		folded = s
	}
	return strings.FieldsFunc(strings.ToLower(folded), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
