// Package modrules holds the moderation rules that the send path checks: blocklists, bans and slow mode (§14).
package modrules

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// substitutions are the common character substitutions that matching undoes (§14).
var substitutions = map[rune]rune{'0': 'o', '1': 'i', '3': 'e', '4': 'a', '5': 's', '@': 'a', '$': 's'}

// folded is a text after normalization: one rune per kept rune of the original, and the index of that original rune.
type folded struct {
	runes []rune
	orig  []int
}

// fold lowercases a text, removes diacritics and undoes the substitutions. Each kept rune maps to one rune of the
// original, so a match maps back to the original text for masking. Combining marks are dropped.
func fold(s string) (folded, []rune) {
	src := []rune(s)
	f := folded{runes: make([]rune, 0, len(src)), orig: make([]int, 0, len(src))}
	for i, r := range src {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		base := r
		for _, d := range norm.NFD.String(string(r)) {
			if !unicode.Is(unicode.Mn, d) {
				base = d
				break
			}
		}
		base = unicode.ToLower(base)
		if sub, ok := substitutions[base]; ok {
			base = sub
		}
		f.runes = append(f.runes, base)
		f.orig = append(f.orig, i)
	}
	return f, src
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// span is a match in folded rune indexes, end exclusive.
type span struct{ from, to int }

// words splits a folded text into word spans.
func (f folded) words() []span {
	var out []span
	start := -1
	for i, r := range f.runes {
		switch {
		case isWord(r) && start < 0:
			start = i
		case !isWord(r) && start >= 0:
			out = append(out, span{start, i})
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, span{start, len(f.runes)})
	}
	return out
}

// foldWords normalizes a list entry into its words.
func foldWords(entry string) []string {
	f, _ := fold(entry)
	var out []string
	for _, w := range f.words() {
		out = append(out, string(f.runes[w.from:w.to]))
	}
	return out
}

// matcher finds the spans of one blocklist in a folded text.
type matcher struct {
	phrases [][]string // word mode: each entry as its folded words
	regexes []*regexp.Regexp
}

func newMatcher(mode string, words []string) (*matcher, error) {
	m := &matcher{}
	for _, w := range words {
		if mode == ModeRegex {
			re, err := regexp.Compile("(?i)" + w)
			if err != nil {
				return nil, err
			}
			m.regexes = append(m.regexes, re)
			continue
		}
		if p := foldWords(w); len(p) > 0 {
			m.phrases = append(m.phrases, p)
		}
	}
	return m, nil
}

// find returns every span of the text that the list matches. Word entries match whole words; a phrase matches a
// run of whole words.
func (m *matcher) find(f folded) []span {
	var out []span
	if len(m.phrases) > 0 {
		ws := f.words()
		text := make([]string, len(ws))
		for i, w := range ws {
			text[i] = string(f.runes[w.from:w.to])
		}
		for _, p := range m.phrases {
			for i := 0; i+len(p) <= len(text); i++ {
				if equalWords(text[i:i+len(p)], p) {
					out = append(out, span{ws[i].from, ws[i+len(p)-1].to})
				}
			}
		}
	}
	if len(m.regexes) > 0 {
		s := string(f.runes)
		// byteToRune maps a byte offset of s (a rune start, as regexp returns) to a rune index of f.runes.
		byteToRune := make([]int, len(s)+1)
		ri := 0
		for bi := range s {
			byteToRune[bi] = ri
			ri++
		}
		byteToRune[len(s)] = ri
		for _, re := range m.regexes {
			for _, loc := range re.FindAllStringIndex(s, -1) {
				if loc[1] > loc[0] {
					out = append(out, span{byteToRune[loc[0]], byteToRune[loc[1]]})
				}
			}
		}
	}
	return out
}

func equalWords(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// mask replaces the original runes of each span with asterisks. Spaces stay, and combining marks inside a span
// are removed with the letter they belong to.
func mask(f folded, src []rune, spans []span) string {
	if len(spans) == 0 {
		return string(src)
	}
	hide := make([]bool, len(src))
	for _, sp := range spans {
		from := f.orig[sp.from]
		to := len(src)
		if sp.to < len(f.orig) {
			to = f.orig[sp.to]
		}
		for i := from; i < to; i++ {
			hide[i] = true
		}
	}
	var b strings.Builder
	for i, r := range src {
		switch {
		case !hide[i] || unicode.IsSpace(r):
			b.WriteRune(r)
		case unicode.Is(unicode.Mn, r):
		default:
			b.WriteRune('*')
		}
	}
	return b.String()
}
