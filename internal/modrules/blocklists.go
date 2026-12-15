package modrules

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channeltypes"
)

// Blocklist modes (§5 blocklists).
const (
	ModeWord  = "word"
	ModeRegex = "regex"
)

// Blocklist actions on a channel type (§14).
const (
	ActionBlock = "block"
	ActionFlag  = "flag"
	ActionMask  = "mask"
)

// Limits of blocklists.
const (
	MaxBlocklists = 50
	MaxWords      = 10000
	MaxWordLength = 200
)

// Errors of blocklists.
var (
	ErrBlocklistNotFound = errors.New("blocklist not found")
	ErrBlocklistInvalid  = errors.New("invalid blocklist")
	ErrBlocklistInUse    = errors.New("a channel type uses this blocklist")
	ErrBlocked           = errors.New("the text matches a blocklist that blocks it")
)

var nameRE = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// Blocklist is a word or regex list of an app (§14).
type Blocklist struct {
	Name      string    `json:"name"`
	Mode      string    `json:"mode" enum:"word,regex"`
	Words     []string  `json:"words"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Validate checks the name, the mode and every entry. A regex entry must compile.
func (b *Blocklist) Validate() error {
	var problems []string
	if !nameRE.MatchString(b.Name) {
		problems = append(problems, "name must be 1 to 64 characters of a-z, 0-9, _ and -")
	}
	if b.Mode != ModeWord && b.Mode != ModeRegex {
		problems = append(problems, "mode must be word or regex")
	}
	if len(b.Words) > MaxWords {
		problems = append(problems, fmt.Sprintf("a blocklist has at most %d entries", MaxWords))
	}
	for _, w := range b.Words {
		switch {
		case utf8.RuneCountInString(w) > MaxWordLength:
			problems = append(problems, fmt.Sprintf("an entry has at most %d characters", MaxWordLength))
		case b.Mode == ModeRegex:
			if _, err := regexp.Compile(w); err != nil {
				problems = append(problems, fmt.Sprintf("the regex %q does not compile: %v", w, err))
			}
		case len(foldWords(w)) == 0:
			problems = append(problems, fmt.Sprintf("the entry %q has no letters or digits", w))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrBlocklistInvalid, joinProblems(problems))
	}
	return nil
}

func joinProblems(p []string) string {
	if len(p) > 5 {
		p = append(p[:5], fmt.Sprintf("and %d more", len(p)-5))
	}
	out := p[0]
	for _, s := range p[1:] {
		out += "; " + s
	}
	return out
}

const blocklistCols = `name, mode, words, created_at, updated_at`

func scanBlocklist(row pgx.Row) (*Blocklist, error) {
	var b Blocklist
	if err := row.Scan(&b.Name, &b.Mode, &b.Words, &b.CreatedAt, &b.UpdatedAt); err != nil {
		return nil, err
	}
	if b.Words == nil {
		b.Words = []string{}
	}
	return &b, nil
}

// ListBlocklists returns the blocklists of the app of the transaction, by name.
func ListBlocklists(ctx context.Context) ([]*Blocklist, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT `+blocklistCols+` FROM blocklists ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list blocklists: %w", err)
	}
	defer rows.Close()
	out := []*Blocklist{}
	for rows.Next() {
		b, err := scanBlocklist(rows)
		if err != nil {
			return nil, fmt.Errorf("list blocklists: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// GetBlocklist returns one blocklist.
func GetBlocklist(ctx context.Context, name string) (*Blocklist, error) {
	b, err := scanBlocklist(drel.MustFromContext(ctx).QueryRow(ctx, `SELECT `+blocklistCols+` FROM blocklists WHERE name = $1`, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrBlocklistNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load blocklist: %w", err)
	}
	return b, nil
}

// PutBlocklist creates or replaces a blocklist and writes an audit row. created reports a new list.
func PutBlocklist(ctx context.Context, appID uuid.UUID, actor string, b Blocklist) (out *Blocklist, created bool, err error) {
	if b.Words == nil {
		b.Words = []string{}
	}
	if err := b.Validate(); err != nil {
		return nil, false, err
	}
	tx := drel.MustFromContext(ctx)
	prev, err := GetBlocklist(ctx, b.Name)
	if err != nil && !errors.Is(err, ErrBlocklistNotFound) {
		return nil, false, err
	}
	if prev == nil {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM blocklists`).Scan(&n); err != nil {
			return nil, false, fmt.Errorf("count blocklists: %w", err)
		}
		if n >= MaxBlocklists {
			return nil, false, fmt.Errorf("%w: an app has at most %d blocklists", ErrBlocklistInvalid, MaxBlocklists)
		}
	}
	out, err = scanBlocklist(tx.QueryRow(ctx, `
		INSERT INTO blocklists (app_id, name, mode, words) VALUES ($1, $2, $3, $4)
		ON CONFLICT (app_id, name) DO UPDATE SET mode = EXCLUDED.mode, words = EXCLUDED.words, updated_at = now()
		RETURNING `+blocklistCols, appID, b.Name, b.Mode, b.Words))
	if err != nil {
		return nil, false, fmt.Errorf("save blocklist: %w", err)
	}
	action := "blocklist.updated"
	if prev == nil {
		action = "blocklist.created"
	}
	if prev != nil && prev.Mode == out.Mode && slices.Equal(prev.Words, out.Words) {
		return out, false, nil
	}
	return out, prev == nil, audit.App(ctx, appID, actor, action, "blocklist:"+b.Name,
		map[string]any{"mode": out.Mode, "entries": len(out.Words)})
}

// DeleteBlocklist deletes a blocklist that no channel type uses, and writes an audit row.
func DeleteBlocklist(ctx context.Context, appID uuid.UUID, actor, name string) error {
	types, err := channeltypes.List(ctx, appID)
	if err != nil {
		return err
	}
	for _, t := range types {
		for _, ref := range t.Config.Blocklists {
			if ref.Name == name {
				return fmt.Errorf("%w: %s", ErrBlocklistInUse, t.ID().Name)
			}
		}
	}
	n, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM blocklists WHERE name = $1`, name)
	if err != nil {
		return fmt.Errorf("delete blocklist: %w", err)
	}
	if n == 0 {
		return ErrBlocklistNotFound
	}
	return audit.App(ctx, appID, actor, "blocklist.deleted", "blocklist:"+name, nil)
}

// CheckRefs reports the first blocklist that a channel type names and that does not exist.
func CheckRefs(ctx context.Context, refs []channeltypes.BlocklistRef) error {
	for _, r := range refs {
		if _, err := GetBlocklist(ctx, r.Name); err != nil {
			if errors.Is(err, ErrBlocklistNotFound) {
				return fmt.Errorf("%w: the channel type names the blocklist %q, which does not exist", ErrBlocklistInvalid, r.Name)
			}
			return err
		}
	}
	return nil
}

// Verdict is the result of the blocklists of a channel type on a text.
type Verdict struct {
	Text    string   // the text after mask lists
	Flagged []string // the names of flag lists that matched
}

// BlockedError names the blocklist that refused a text.
type BlockedError struct{ List string }

func (e *BlockedError) Error() string {
	return fmt.Sprintf("the text matches the blocklist %q, which blocks it", e.List)
}

func (e *BlockedError) Unwrap() error { return ErrBlocked }

// Check applies the blocklists of a channel type to a text (§14): a block list refuses it, mask lists replace
// their matches with asterisks, and flag lists name themselves in the verdict. Matching ignores case and
// diacritics and undoes common substitutions. A list that no longer exists refuses the text (fail closed).
func Check(ctx context.Context, refs []channeltypes.BlocklistRef, text string) (Verdict, error) {
	v := Verdict{Text: text}
	if len(refs) == 0 || text == "" {
		return v, nil
	}
	f, src := fold(text)
	var masks []span
	for _, r := range refs {
		b, err := GetBlocklist(ctx, r.Name)
		if errors.Is(err, ErrBlocklistNotFound) {
			return v, &BlockedError{List: r.Name}
		}
		if err != nil {
			return v, err
		}
		m, err := newMatcher(b.Mode, b.Words)
		if err != nil {
			return v, fmt.Errorf("blocklist %s: %w", b.Name, err)
		}
		spans := m.find(f)
		if len(spans) == 0 {
			continue
		}
		switch r.Action {
		case ActionBlock:
			return v, &BlockedError{List: r.Name}
		case ActionMask:
			masks = append(masks, spans...)
		case ActionFlag:
			v.Flagged = append(v.Flagged, r.Name)
		}
	}
	v.Text = mask(f, src, masks)
	return v, nil
}
