package users

import (
	"context"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

// Block makes target's messages invisible to user in channels where the block applies (§7.5).
// The target is a user ID as the caller wrote it: Block gives the same result whether or not such a user exists,
// so the response is never an oracle (§9.4).
func Block(ctx context.Context, appID uuid.UUID, user, target ids.UserID) error {
	if user == target {
		return invalid("a user cannot block themselves")
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO blocks (app_id, user_id, target_user_id) VALUES ($1, $2, $3)
		ON CONFLICT DO NOTHING`, appID, string(user), string(target)); err != nil {
		return fmt.Errorf("block: %w", err)
	}
	return nil
}

// Unblock removes a block. Removing a block that does not exist is not an error.
func Unblock(ctx context.Context, appID uuid.UUID, user, target ids.UserID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM blocks WHERE app_id = $1 AND user_id = $2 AND target_user_id = $3`,
		appID, string(user), string(target)); err != nil {
		return fmt.Errorf("unblock: %w", err)
	}
	return nil
}

// Blocks holds, for each viewer, the users that the viewer blocked.
type Blocks map[ids.UserID]map[ids.UserID]bool

// Has reports whether viewer blocked subject.
func (b Blocks) Has(viewer, subject ids.UserID) bool { return b[viewer][subject] }

// Of returns the users that viewer blocked.
func (b Blocks) Of(viewer ids.UserID) []ids.UserID {
	out := make([]ids.UserID, 0, len(b[viewer]))
	for s := range b[viewer] {
		out = append(out, s)
	}
	return out
}

// LoadBlocks returns the blocks of the viewers. With subjects, it loads only blocks of those subjects.
func LoadBlocks(ctx context.Context, appID uuid.UUID, viewers []ids.UserID, subjects []ids.UserID) (Blocks, error) {
	out := Blocks{}
	if len(viewers) == 0 {
		return out, nil
	}
	q := `SELECT user_id, target_user_id FROM blocks WHERE app_id = $1 AND user_id = ANY($2)`
	args := []any{appID, rawIDs(viewers)}
	if subjects != nil {
		q += ` AND target_user_id = ANY($3)`
		args = append(args, rawIDs(subjects))
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("load blocks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var v, s string
		if err := rows.Scan(&v, &s); err != nil {
			return nil, fmt.Errorf("load blocks: %w", err)
		}
		if out[ids.UserID(v)] == nil {
			out[ids.UserID(v)] = map[ids.UserID]bool{}
		}
		out[ids.UserID(v)][ids.UserID(s)] = true
	}
	return out, rows.Err()
}

// Blockers returns the users among candidates who blocked subject.
func Blockers(ctx context.Context, appID uuid.UUID, subject ids.UserID, candidates []ids.UserID) ([]ids.UserID, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT user_id FROM blocks WHERE app_id = $1 AND target_user_id = $2
		AND user_id = ANY($3)`, appID, string(subject), rawIDs(candidates))
	if err != nil {
		return nil, fmt.Errorf("load blockers: %w", err)
	}
	defer rows.Close()
	var out []ids.UserID
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("load blockers: %w", err)
		}
		out = append(out, ids.UserID(v))
	}
	return out, rows.Err()
}

// MuteUser stops pushes for target's messages to user until expires (nil: until unmuted). Like Block, it gives
// the same result whether or not the target exists.
func MuteUser(ctx context.Context, appID uuid.UUID, user, target ids.UserID, expires *time.Time) error {
	if user == target {
		return invalid("a user cannot mute themselves")
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO mutes (app_id, user_id, target_user_id, expires_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (app_id, user_id, target_user_id) DO UPDATE SET expires_at = EXCLUDED.expires_at`,
		appID, string(user), string(target), expires); err != nil {
		return fmt.Errorf("mute user: %w", err)
	}
	return nil
}

// UnmuteUser removes a user mute.
func UnmuteUser(ctx context.Context, appID uuid.UUID, user, target ids.UserID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM mutes WHERE app_id = $1 AND user_id = $2 AND target_user_id = $3`,
		appID, string(user), string(target)); err != nil {
		return fmt.Errorf("unmute user: %w", err)
	}
	return nil
}

// Muters returns the users among candidates who muted subject now.
func Muters(ctx context.Context, appID uuid.UUID, subject ids.UserID, candidates []ids.UserID) ([]ids.UserID, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT user_id FROM mutes WHERE app_id = $1 AND target_user_id = $2
		AND user_id = ANY($3) AND (expires_at IS NULL OR expires_at > now())`, appID, string(subject), rawIDs(candidates))
	if err != nil {
		return nil, fmt.Errorf("load muters: %w", err)
	}
	defer rows.Close()
	var out []ids.UserID
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("load muters: %w", err)
		}
		out = append(out, ids.UserID(v))
	}
	return out, rows.Err()
}

func rawIDs(list []ids.UserID) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = string(v)
	}
	return out
}
