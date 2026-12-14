package channels

import (
	"context"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

// PushCandidate is a member that a new message may notify (§13.2).
type PushCandidate struct {
	UserID      ids.UserID
	NotifyLevel string // all, mentions or none
}

// PushCandidates returns the members of a channel who can see a message and want to hear of it: not the sender,
// not left, not banned, not in a muted channel, in the audience of a restricted message, and not one of skip (the
// members whose block of the sender applies). notify_level none is left out.
func PushCandidates(ctx context.Context, appID uuid.UUID, cid ids.CID, sender ids.UserID, audience []string, skip []string) ([]PushCandidate, error) {
	if skip == nil {
		skip = []string{}
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT user_id, notify_level FROM channel_members
		WHERE app_id = $1 AND cid = $2 AND left_at IS NULL AND user_id <> $3 AND notify_level <> 'none'
		  AND (banned_until IS NULL OR banned_until < now()) AND (muted_until IS NULL OR muted_until <= now())
		  AND ($4::text[] IS NULL OR party = ANY($4)) AND NOT (user_id = ANY($5))`,
		appID, string(cid), string(sender), audience, skip)
	if err != nil {
		return nil, fmt.Errorf("load push candidates: %w", err)
	}
	defer rows.Close()
	var out []PushCandidate
	for rows.Next() {
		var c PushCandidate
		var u string
		if err := rows.Scan(&u, &c.NotifyLevel); err != nil {
			return nil, err
		}
		c.UserID = ids.UserID(u)
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetNotifyLevel sets which new messages of a channel may push to a member: all, mentions or none (§13.2).
func SetNotifyLevel(ctx context.Context, appID uuid.UUID, cid ids.CID, userID ids.UserID, level string) error {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channel_members SET notify_level = $4, updated_at = now()
		WHERE app_id = $1 AND cid = $2 AND user_id = $3 AND left_at IS NULL`, appID, string(cid), string(userID), level)
	if err != nil {
		return fmt.Errorf("set notify level: %w", err)
	}
	if n == 0 {
		return ErrNotMember
	}
	return nil
}
