// Package search is PostgreSQL full-text search over messages (D-14, §11.2).
package search

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/users"
)

// ErrInvalid is a search request that is not valid.
var ErrInvalid = errors.New("invalid search")

// Query is a search request of one viewer.
type Query struct {
	Viewer ids.UserID
	Text   string
	CID    ids.CID    // optional
	UserID string     // optional: a user ID, or a handle in a policy channel
	From   *time.Time // optional
	To     *time.Time // optional
	Limit  int
	Cursor string
}

// Hit is one result: the message and its channel.
type Hit struct {
	Message *messages.Message
	Channel *channels.Channel
}

// Result is one page of hits.
type Result struct {
	Hits       []Hit
	NextCursor string
}

type cursor struct {
	At time.Time `json:"t"`
	ID uuid.UUID `json:"i"`
}

const maxRounds = 10 // pages of candidates that one request reads at most

// Run searches the messages that the viewer can see: in channels where the viewer is a member, of types with search
// on, without the messages that the audience or a block hides, deleted or erased ones (§11.2). In a policy channel
// the user filter follows the no-oracle rule (§9.4): a real user ID names only a subject that the viewer sees at
// full, a handle of that channel a subject that the viewer sees at alias or full, and anything else names nobody.
func Run(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, q Query) (*Result, error) {
	q.Text = strings.TrimSpace(q.Text)
	if utf8.RuneCountInString(q.Text) < 2 {
		return nil, fmt.Errorf("%w: query needs at least 2 characters", ErrInvalid)
	}
	if q.Limit <= 0 || q.Limit > 50 {
		q.Limit = 20
	}
	var after *cursor
	if q.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		var c cursor
		if err != nil || json.Unmarshal(raw, &c) != nil {
			return nil, fmt.Errorf("%w: the cursor is not valid", ErrInvalid)
		}
		after = &c
	}
	views := map[string]*disclosure.ChannelView{}
	chans := map[string]*channels.Channel{}
	blocks, err := users.LoadBlocks(ctx, appID, []ids.UserID{q.Viewer}, nil)
	if err != nil {
		return nil, err
	}
	res := &Result{Hits: []Hit{}}
	for round := 0; round < maxRounds && len(res.Hits) < q.Limit; round++ {
		batch, err := candidates(ctx, appID, q, after, q.Limit*2)
		if err != nil {
			return nil, err
		}
		for _, m := range batch {
			after = &cursor{At: m.CreatedAt(), ID: m.ID()}
			ch, ok := chans[m.CID]
			if !ok {
				if ch, err = channels.Get(ctx, appID, ids.CID(m.CID)); err != nil {
					return nil, err
				}
				chans[m.CID] = ch
			}
			v, ok := views[m.CID]
			if !ok {
				if v, err = channels.View(ctx, keys, ch); err != nil {
					return nil, err
				}
				views[m.CID] = v
			}
			if !visible(v, blocks, q, m) {
				continue
			}
			res.Hits = append(res.Hits, Hit{Message: m, Channel: ch})
			if len(res.Hits) == q.Limit {
				break
			}
		}
		if len(batch) < q.Limit*2 || len(res.Hits) == q.Limit {
			if len(res.Hits) == q.Limit && after != nil {
				b, _ := json.Marshal(after)
				res.NextCursor = base64.RawURLEncoding.EncodeToString(b)
			}
			return res, nil
		}
	}
	if after != nil {
		b, _ := json.Marshal(after)
		res.NextCursor = base64.RawURLEncoding.EncodeToString(b)
	}
	return res, nil
}

// visible applies the per-viewer rules that SQL does not: the audience, blocks and the user filter.
func visible(v *disclosure.ChannelView, blocks users.Blocks, q Query, m *messages.Message) bool {
	own := m.UserID != nil && *m.UserID == string(q.Viewer)
	if !own && !messages.InAudience(v, q.Viewer, m) {
		return false
	}
	if !own && m.UserID != nil && blocks.Has(q.Viewer, ids.UserID(*m.UserID)) && v.Level(q.Viewer, ids.UserID(*m.UserID)) == disclosure.Full {
		return false
	}
	if q.UserID != "" {
		u, ok := v.Subject(q.Viewer, false, q.UserID, disclosure.Alias)
		if !ok || m.UserID == nil || *m.UserID != string(u) {
			return false
		}
	}
	return true
}

func candidates(ctx context.Context, appID uuid.UUID, q Query, after *cursor, n int) ([]*messages.Message, error) {
	// A record channel keeps no text in messages: it matches its record_search vectors (§10.1).
	where := []string{"msg.app_id = $1", `(CASE WHEN c.record THEN EXISTS (SELECT 1 FROM record_search rs
			WHERE rs.app_id = msg.app_id AND rs.message_id = msg.id AND rs.tsv @@ plainto_tsquery('simple'::regconfig, parley.search_text($2)))
		ELSE msg.search @@ plainto_tsquery('simple'::regconfig, parley.search_text($2)) END)`,
		"msg.type <> 'deleted'", "NOT msg.erased", "msg.deleted_at IS NULL"}
	args := []any{appID, q.Text, string(q.Viewer)}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if q.CID != "" {
		where = append(where, "msg.cid = "+arg(string(q.CID)))
	}
	if q.UserID != "" {
		// Channels without a policy match the user ID here; policy channels map the input per channel.
		where = append(where, "(c.policy_version_id IS NOT NULL OR c.record OR msg.user_id = "+arg(q.UserID)+")")
	}
	if q.From != nil {
		where = append(where, "msg.created_at >= "+arg(*q.From))
	}
	if q.To != nil {
		where = append(where, "msg.created_at < "+arg(*q.To))
	}
	if after != nil {
		where = append(where, fmt.Sprintf("(msg.created_at, msg.id) < (%s, %s)", arg(after.At), arg(after.ID)))
	}
	sql := `SELECT msg.id FROM messages msg
		JOIN channel_members m ON m.app_id = msg.app_id AND m.cid = msg.cid AND m.user_id = $3 AND m.left_at IS NULL
		JOIN channels c ON c.app_id = msg.app_id AND c.cid = msg.cid AND c.deleted_at IS NULL
		JOIN channel_types t ON t.app_id = c.app_id AND t.name = c.type AND (t.config->'features'->>'search')::boolean
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY msg.created_at DESC, msg.id DESC LIMIT ` + arg(n)
	rows, err := drel.MustFromContext(ctx).Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	var list []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("search: %w", err)
		}
		list = append(list, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]*messages.Message, 0, len(list))
	for _, id := range list {
		m, err := messages.Get(ctx, appID, id)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}
