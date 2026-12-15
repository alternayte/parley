// Package timeline holds the channel list, sync and inbox reads (§7.4).
package timeline

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
)

// Sorts of the channel list.
const (
	SortLastVisible = "last_visible_at"
	SortCreated     = "created_at"
	SortUnread      = "unread_count"
)

// MaxPage is the largest channel list page.
const MaxPage = 50

// ErrInvalid is returned for a bad filter, sort or cursor.
var ErrInvalid = errors.New("invalid channel list request")

// Filter selects channels for a viewer (§7.4).
type Filter struct {
	Types             []string
	CIDs              []string
	HasUnread         *bool
	LastVisibleAfter  *time.Time
	LastVisibleBefore *time.Time
	Member            ids.UserID
	Custom            map[string]json.RawMessage
	Sort              string
	Limit             int
	Cursor            string
}

// ChannelItem is one channel list entry as the viewer sees it.
type ChannelItem struct {
	Channel        render.Channel     `json:"channel"`
	Membership     *render.Membership `json:"membership,omitempty"`
	LastMessage    *render.Message    `json:"last_message,omitempty"`
	LastVisibleAt  *time.Time         `json:"last_visible_at,omitempty"`
	Members        []render.Member    `json:"members"`
	UnreadCount    int                `json:"unread_count"`
	UnreadMentions int                `json:"unread_mentions"`
}

func (ChannelItem) parleyPayload() {}

// ChannelPage is a channel list page.
type ChannelPage struct {
	Items      []ChannelItem `json:"channels"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

func (ChannelPage) parleyPayload() {}

type cursor struct {
	Key string `json:"k"`
	CID string `json:"c"`
}

func encodeCursor(k, cid string) string {
	b, _ := json.Marshal(cursor{k, cid})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (cursor, error) {
	var c cursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil {
		return c, fmt.Errorf("%w: bad cursor", ErrInvalid)
	}
	return c, nil
}

// List returns the channels of a viewer (a member list), or of the app for a server viewer without a user.
func List(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, v render.Viewer, f Filter) (*ChannelPage, error) {
	if f.Limit == 0 {
		f.Limit = 20
	}
	if f.Limit < 1 || f.Limit > MaxPage {
		return nil, fmt.Errorf("%w: limit must be 1 to %d", ErrInvalid, MaxPage)
	}
	if f.Sort == "" {
		f.Sort = SortLastVisible
	}
	asMember := v.UserID != ""
	if !asMember && f.Sort != SortCreated {
		f.Sort = SortCreated
	}
	var keyExpr string
	switch f.Sort {
	case SortLastVisible:
		keyExpr = `to_char(coalesce(m.last_visible_at, m.joined_at) AT TIME ZONE 'UTC', 'YYYYMMDDHH24MISSUS')`
	case SortCreated:
		keyExpr = `to_char(c.created_at AT TIME ZONE 'UTC', 'YYYYMMDDHH24MISSUS')`
	case SortUnread:
		keyExpr = `lpad(m.unread_count::text, 10, '0')`
	default:
		return nil, fmt.Errorf("%w: sort must be last_visible_at, created_at or unread_count", ErrInvalid)
	}
	args := []any{appID}
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	where := []string{"c.app_id = $1", "c.deleted_at IS NULL"}
	from := "channels c"
	if asMember {
		from = "channels c JOIN channel_members m ON m.app_id = c.app_id AND m.cid = c.cid AND m.left_at IS NULL AND NOT m.hidden"
		where = append(where, "m.user_id = "+arg(string(v.UserID)))
	}
	if len(f.Types) > 0 {
		where = append(where, "c.type = ANY("+arg(f.Types)+")")
	}
	if len(f.CIDs) > 0 {
		where = append(where, "c.cid = ANY("+arg(f.CIDs)+")")
	}
	if f.HasUnread != nil {
		if !asMember {
			return nil, fmt.Errorf("%w: has_unread needs a user", ErrInvalid)
		}
		if *f.HasUnread {
			where = append(where, "m.unread_count > 0")
		} else {
			where = append(where, "m.unread_count = 0")
		}
	}
	// In a policy channel the filter compares last_visible_at at the policy's timestamp precision (§7.4).
	visibleAt := `CASE WHEN c.policy_version_id IS NULL THEN m.last_visible_at
		WHEN c.policy_snapshot->'metadata'->>'timestamps' = 'exact' THEN m.last_visible_at
		WHEN c.policy_snapshot->'metadata'->>'timestamps' = 'minute' THEN date_trunc('minute', m.last_visible_at)
		ELSE date_trunc('hour', m.last_visible_at) END`
	if f.LastVisibleAfter != nil && asMember {
		where = append(where, visibleAt+" >= "+arg(*f.LastVisibleAfter))
	}
	if f.LastVisibleBefore != nil && asMember {
		where = append(where, visibleAt+" < "+arg(*f.LastVisibleBefore))
	}
	if f.Member != "" {
		member := "EXISTS (SELECT 1 FROM channel_members x WHERE x.app_id = c.app_id AND x.cid = c.cid AND x.left_at IS NULL AND x.user_id = " +
			arg(string(f.Member)) + ")"
		if !v.Server {
			// A policy channel matches only when the caller sees that member at full there; the page loop checks it.
			// The query keeps every policy channel, so a member below full and a non-member cost the same work and
			// time (SI-20): a member filter in SQL would load and check only the channels of a hidden member.
			member = "(c.policy_version_id IS NOT NULL OR " + member + ")"
		}
		where = append(where, member)
	}
	for k, val := range f.Custom {
		obj, _ := json.Marshal(map[string]json.RawMessage{k: val})
		where = append(where, "c.custom @> "+arg(string(obj))+"::jsonb")
	}
	if f.Cursor != "" {
		cur, err := decodeCursor(f.Cursor)
		if err != nil {
			return nil, err
		}
		where = append(where, fmt.Sprintf("(%s, c.cid) < (%s, %s)", keyExpr, arg(cur.Key), arg(cur.CID)))
	}
	q := fmt.Sprintf(`SELECT c.cid, %s FROM %s WHERE %s ORDER BY 2 DESC, c.cid DESC LIMIT %s`,
		keyExpr, from, strings.Join(where, " AND "), arg(f.Limit+1))
	rows, err := drel.MustFromContext(ctx).Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("channel list: %w", err)
	}
	type hit struct{ cid, key string }
	var hits []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.cid, &h.key); err != nil {
			rows.Close()
			return nil, err
		}
		hits = append(hits, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	page := &ChannelPage{Items: []ChannelItem{}}
	if len(hits) > f.Limit {
		hits = hits[:f.Limit]
		last := hits[len(hits)-1]
		page.NextCursor = encodeCursor(last.key, last.cid)
	}
	for _, h := range hits {
		if f.Member != "" {
			ok, err := memberMatches(ctx, keys, appID, v, ids.CID(h.cid), f.Member)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		item, err := LoadChannelItem(ctx, keys, appID, v, ids.CID(h.cid), 100)
		if err != nil {
			return nil, err
		}
		page.Items = append(page.Items, *item)
	}
	return page, nil
}

// LoadChannelItem renders one channel with the viewer's membership, its last visible message and members.
func LoadChannelItem(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, v render.Viewer, cid ids.CID, memberLimit int) (*ChannelItem, error) {
	ch, err := channels.Get(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	ms, err := channels.ListMembers(ctx, appID, cid, memberLimit)
	if err != nil {
		return nil, err
	}
	visible, err := render.Filter(ctx, keys, appID, ch, v)
	if err != nil {
		return nil, err
	}
	last, err := messages.LastVisible(ctx, appID, string(cid), visible)
	if err != nil {
		return nil, err
	}
	people := render.People(last)
	for _, m := range ms {
		people = append(people, ids.UserID(m.ID().UserID))
	}
	people = append(people, ids.UserID(ch.CreatedBy))
	set, err := render.Load(ctx, keys, appID, ch, people)
	if err != nil {
		return nil, err
	}
	item := &ChannelItem{Channel: set.Channel(v, ch), Members: set.Members(v, ms)}
	if last != nil {
		if err := set.LoadMessages(ctx, []*messages.Message{last}, v.UserID); err != nil {
			return nil, err
		}
		lm := set.Message(v, last)
		item.LastMessage = &lm
	}
	if v.UserID != "" {
		own, err := channels.GetMember(ctx, appID, cid, v.UserID)
		if err != nil && !errors.Is(err, channels.ErrNotMember) {
			return nil, err
		}
		if own != nil {
			item.Membership = render.OwnMembership(own)
			item.UnreadCount, item.UnreadMentions = own.UnreadCount, own.UnreadMentions
			item.LastVisibleAt = own.LastVisibleAt
			if own.LastVisibleAt != nil && ch.PolicyVersionID != nil {
				t := set.Time(*own.LastVisibleAt)
				item.LastVisibleAt = &t
			}
		}
	}
	return item, nil
}

// memberMatches applies the member filter to a policy channel (§7.4, §9.4): it matches only by a real user ID of a
// member that the caller sees at full there. Any other case is treated as a non-member.
func memberMatches(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, v render.Viewer, cid ids.CID, member ids.UserID) (bool, error) {
	ch, err := channels.Get(ctx, appID, cid)
	if err != nil {
		return false, err
	}
	if ch.PolicyVersionID == nil || v.Server {
		return true, nil
	}
	view, err := channels.View(ctx, keys, ch)
	if err != nil {
		return false, err
	}
	u, ok := view.Subject(v.UserID, false, string(member), disclosure.Full)
	return ok && u == member, nil
}
