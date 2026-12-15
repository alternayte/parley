package messages

import (
	"context"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/modrules"
	"github.com/alternayte/parley/internal/records"
)

// MaxReactionType is the longest reaction type (§7.3).
const MaxReactionType = 30

// ReactionInput is a reaction to add.
type ReactionInput struct {
	Type          string
	Score         int
	EnforceUnique bool       // replace the user's earlier reactions on the message
	UserID        ids.UserID // with a server token: the user who reacts
}

// AddReaction adds one reaction type of a user to a message (§7.3). A repeat of the same type changes nothing.
// With EnforceUnique the user's other reactions on the message are removed first.
func AddReaction(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, c Caller, messageID uuid.UUID, in ReactionInput) (*Reaction, error) {
	if n := utf8.RuneCountInString(in.Type); n < 1 || n > MaxReactionType {
		return nil, invalid("type must be 1 to %d characters", MaxReactionType)
	}
	if in.Score == 0 {
		in.Score = 1
	}
	if in.Score < 1 {
		return nil, invalid("score must be at least 1")
	}
	m, ch, user, err := reactionTarget(ctx, appID, c, messageID, in.UserID, channeltypes.AddReaction)
	if err != nil {
		return nil, err
	}
	if ch.Frozen {
		return nil, ErrFrozen
	}
	if !c.Server {
		if err := modrules.CheckBan(ctx, user, ch.ID().CID); err != nil {
			return nil, err
		}
	}
	who, err := person(ctx, keys, appID, ch, user)
	if err != nil {
		return nil, err
	}
	tx := drel.MustFromContext(ctx)
	if in.EnforceUnique {
		rows, err := tx.Query(ctx, `DELETE FROM reactions WHERE app_id = $1 AND message_id = $2 AND coalesce(user_id, subject_id) = $3 AND type <> $4
			RETURNING type`, appID, messageID, who, in.Type)
		if err != nil {
			return nil, fmt.Errorf("replace reactions: %w", err)
		}
		var removed []string
		for rows.Next() {
			var t string
			if err := rows.Scan(&t); err != nil {
				rows.Close()
				return nil, err
			}
			removed = append(removed, t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("replace reactions: %w", err)
		}
		for _, t := range removed {
			if err := reactionEvent(ctx, keys, appID, ch, m, who, t, events.ReactionDeleted); err != nil {
				return nil, err
			}
		}
	}
	var tag int64
	if ch.Record {
		tag, err = tx.Exec(ctx, `INSERT INTO reactions (id, app_id, message_id, cid, subject_id, type, score)
			VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (app_id, message_id, subject_id, type) WHERE subject_id IS NOT NULL DO NOTHING`,
			uuid.New(), appID, messageID, m.CID, who, in.Type, in.Score)
	} else {
		tag, err = tx.Exec(ctx, `INSERT INTO reactions (id, app_id, message_id, cid, user_id, type, score)
			VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (app_id, message_id, user_id, type) WHERE user_id IS NOT NULL DO NOTHING`,
			uuid.New(), appID, messageID, m.CID, who, in.Type, in.Score)
	}
	if err != nil {
		return nil, fmt.Errorf("add reaction: %w", err)
	}
	if tag == 1 {
		if err := reactionEvent(ctx, keys, appID, ch, m, who, in.Type, events.ReactionNew); err != nil {
			return nil, err
		}
	}
	by := Reactions.UserID.Eq(ptr(who))
	if ch.Record {
		by = Reactions.SubjectID.Eq(ptr(who))
	}
	r, err := drel.NewTxRepository(tx, ReactionMeta).AsNoTracking().Where(drel.And(Reactions.AppID.Eq(appID),
		Reactions.MessageID.Eq(messageID), by, Reactions.Type.Eq(in.Type))).FirstOrNil(ctx)
	if err != nil || r == nil {
		return nil, fmt.Errorf("load reaction: %w", err)
	}
	if ch.Record {
		v := string(user)
		r.UserID, r.SubjectID = &v, nil
	}
	return r, nil
}

// RemoveReaction removes one reaction type of a user from a message. Removing a reaction that does not exist changes nothing.
// With a server token, as names the user.
func RemoveReaction(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, c Caller, messageID uuid.UUID, typ string, as ids.UserID) error {
	m, ch, user, err := reactionTarget(ctx, appID, c, messageID, as, channeltypes.AddReaction)
	if err != nil {
		return err
	}
	who, err := person(ctx, keys, appID, ch, user)
	if err != nil {
		return err
	}
	tag, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM reactions WHERE app_id = $1 AND message_id = $2
		AND coalesce(user_id, subject_id) = $3 AND type = $4`, appID, messageID, who, typ)
	if err != nil {
		return fmt.Errorf("remove reaction: %w", err)
	}
	if tag == 0 {
		return nil
	}
	return reactionEvent(ctx, keys, appID, ch, m, who, typ, events.ReactionDeleted)
}

func reactionTarget(ctx context.Context, appID uuid.UUID, c Caller, messageID uuid.UUID, as ids.UserID, action channeltypes.Action) (*Message, *channels.Channel, ids.UserID, error) {
	m, err := Get(ctx, appID, messageID)
	if err != nil {
		return nil, nil, "", err
	}
	if m.Type == TypeDeleted {
		return nil, nil, "", ErrNotFound
	}
	ch, err := channels.Get(ctx, appID, ids.CID(m.CID))
	if err != nil {
		return nil, nil, "", err
	}
	ct, err := channeltypes.Get(ctx, appID, ch.Type)
	if err != nil {
		return nil, nil, "", err
	}
	user := c.UserID
	if c.Server {
		if as == "" {
			return nil, nil, "", invalid("user_id is required with a server token")
		}
		user = as
		if _, err := channels.GetMember(ctx, appID, ids.CID(m.CID), user); err != nil {
			return nil, nil, "", invalid("user %s is not a member of the channel", user)
		}
	} else if _, err := Authorize(ctx, appID, ch, c, action); err != nil {
		return nil, nil, "", err
	}
	if !ct.Config.Features.Reactions {
		return nil, nil, "", fmt.Errorf("%w: reactions are off for this channel type", ErrForbidden)
	}
	return m, ch, user, nil
}

// reactionEvent appends the event of a reaction change, and in a record channel its record row. who is the user ID,
// or the subject ID in a record channel.
func reactionEvent(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, ch *channels.Channel, m *Message, who, typ string, kind events.Kind) error {
	if ch.Record {
		rk := records.ReactionAdded
		if kind == events.ReactionDeleted {
			rk = records.ReactionRemoved
		}
		mid := m.ID()
		if _, err := records.Append(ctx, keys, appID, m.CID, records.Row{Kind: rk, Subject: who, MessageID: &mid,
			Data: map[string]any{"message_id": mid.String(), "type": typ}}); err != nil {
			return err
		}
	}
	_, err := events.Append(ctx, events.Event{AppID: appID, CID: m.CID, Kind: kind, MembersVersion: ch.MembersVersion,
		Refs: map[string]string{"message_id": m.ID().String(), "user": who, "type": typ}})
	return err
}

// ReactionSet holds reaction counts of messages and the reactions of some viewers.
type ReactionSet struct {
	counts map[uuid.UUID]map[string]int
	own    map[uuid.UUID]map[ids.UserID][]string
}

// Counts returns the count per reaction type of a message.
func (r *ReactionSet) Counts(id uuid.UUID) map[string]int {
	if r == nil || r.counts[id] == nil {
		return map[string]int{}
	}
	return r.counts[id]
}

// Own returns the reaction types of a viewer on a message, sorted.
func (r *ReactionSet) Own(id uuid.UUID, viewer ids.UserID) []string {
	if r == nil || r.own[id] == nil || r.own[id][viewer] == nil {
		return []string{}
	}
	return r.own[id][viewer]
}

// LoadReactions loads the reaction counts of messages and the reactions of the viewers on them.
func LoadReactions(ctx context.Context, appID uuid.UUID, list []*Message, viewers []ids.UserID) (*ReactionSet, error) {
	out := &ReactionSet{counts: map[uuid.UUID]map[string]int{}, own: map[uuid.UUID]map[ids.UserID][]string{}}
	var msgIDs []uuid.UUID
	for _, m := range list {
		if m != nil {
			msgIDs = append(msgIDs, m.ID())
		}
	}
	if len(msgIDs) == 0 {
		return out, nil
	}
	tx := drel.MustFromContext(ctx)
	rows, err := tx.Query(ctx, `SELECT message_id, type, count(*)::int FROM reactions WHERE app_id = $1 AND message_id = ANY($2)
		GROUP BY message_id, type`, appID, msgIDs)
	if err != nil {
		return nil, fmt.Errorf("reaction counts: %w", err)
	}
	for rows.Next() {
		var id uuid.UUID
		var t string
		var n int
		if err := rows.Scan(&id, &t, &n); err != nil {
			rows.Close()
			return nil, err
		}
		if out.counts[id] == nil {
			out.counts[id] = map[string]int{}
		}
		out.counts[id][t] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reaction counts: %w", err)
	}
	if len(viewers) == 0 {
		return out, nil
	}
	// A record channel names viewers by their subjects (D-22).
	back := map[string]ids.UserID{}
	for _, v := range viewers {
		back[string(v)] = v
	}
	recordCIDs := map[string]bool{}
	for _, m := range list {
		if m != nil && m.Record {
			recordCIDs[m.CID] = true
		}
	}
	for cid := range recordCIDs {
		subjects, err := records.Subjects(ctx, appID, cid, viewers)
		if err != nil {
			return nil, err
		}
		for u, s := range subjects {
			back[s] = u
		}
	}
	names := make([]string, 0, len(back))
	for n := range back {
		names = append(names, n)
	}
	rows, err = tx.Query(ctx, `SELECT message_id, coalesce(user_id, subject_id), type FROM reactions WHERE app_id = $1 AND message_id = ANY($2)
		AND coalesce(user_id, subject_id) = ANY($3) ORDER BY type`, appID, msgIDs, names)
	if err != nil {
		return nil, fmt.Errorf("own reactions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var u, t string
		if err := rows.Scan(&id, &u, &t); err != nil {
			return nil, err
		}
		if out.own[id] == nil {
			out.own[id] = map[ids.UserID][]string{}
		}
		viewer := back[u]
		out.own[id][viewer] = append(out.own[id][viewer], t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("own reactions: %w", err)
	}
	for _, byUser := range out.own {
		for _, l := range byUser {
			slices.Sort(l)
		}
	}
	return out, nil
}
