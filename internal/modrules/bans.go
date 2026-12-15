package modrules

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/ids"
)

// Errors of bans.
var (
	ErrBanned      = errors.New("the user is banned")
	ErrBanNotFound = errors.New("ban not found")
)

// Ban keeps a user from writing in one channel, or in every channel of the app when CID is empty (§14).
type Ban struct {
	ID        uuid.UUID
	UserID    ids.UserID
	CID       string
	Reason    string
	ExpiresAt *time.Time
	CreatedBy string
	CreatedAt time.Time
}

const banCols = `id, user_id, coalesce(cid, ''), reason, expires_at, created_by, created_at`

func scanBan(row pgx.Row) (*Ban, error) {
	var b Ban
	var user string
	if err := row.Scan(&b.ID, &user, &b.CID, &b.Reason, &b.ExpiresAt, &b.CreatedBy, &b.CreatedAt); err != nil {
		return nil, err
	}
	b.UserID = ids.UserID(user)
	return &b, nil
}

// SaveBan creates a ban or replaces the reason and end of the same user and scope.
func SaveBan(ctx context.Context, appID uuid.UUID, b Ban) (*Ban, error) {
	out, err := scanBan(drel.MustFromContext(ctx).QueryRow(ctx, `
		INSERT INTO bans (app_id, id, user_id, cid, reason, expires_at, created_by) VALUES ($1, $2, $3, nullif($4, ''), $5, $6, $7)
		ON CONFLICT (app_id, user_id, coalesce(cid, '')) DO UPDATE
			SET reason = EXCLUDED.reason, expires_at = EXCLUDED.expires_at, created_by = EXCLUDED.created_by, created_at = now()
		RETURNING `+banCols, appID, uuid.New(), string(b.UserID), b.CID, b.Reason, b.ExpiresAt, b.CreatedBy))
	if err != nil {
		return nil, fmt.Errorf("save ban: %w", err)
	}
	return out, nil
}

// DeleteBan removes the ban of a user in a scope (cid empty = app-wide).
func DeleteBan(ctx context.Context, user ids.UserID, cid string) (*Ban, error) {
	b, err := scanBan(drel.MustFromContext(ctx).QueryRow(ctx, `DELETE FROM bans WHERE user_id = $1 AND coalesce(cid, '') = $2
		RETURNING `+banCols, string(user), cid))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrBanNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("delete ban: %w", err)
	}
	return b, nil
}

// ActiveBan returns the ban that keeps a user from writing in a channel now: an app-wide ban, or a ban in that
// channel (cid empty checks app-wide bans only). It returns nil when none applies.
func ActiveBan(ctx context.Context, user ids.UserID, cid string) (*Ban, error) {
	b, err := scanBan(drel.MustFromContext(ctx).QueryRow(ctx, `SELECT `+banCols+` FROM bans
		WHERE user_id = $1 AND (cid IS NULL OR cid = nullif($2, '')) AND (expires_at IS NULL OR expires_at > now())
		ORDER BY cid NULLS FIRST LIMIT 1`, string(user), cid))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load ban: %w", err)
	}
	return b, nil
}

// CheckBan refuses a write of a banned user in a channel.
func CheckBan(ctx context.Context, user ids.UserID, cid string) error {
	if user == "" {
		return nil
	}
	b, err := ActiveBan(ctx, user, cid)
	if err != nil || b == nil {
		return err
	}
	if b.CID == "" {
		return fmt.Errorf("%w in this app", ErrBanned)
	}
	return fmt.Errorf("%w in this channel", ErrBanned)
}

// BanFilter selects bans.
type BanFilter struct {
	UserID ids.UserID
	CID    string
	Active bool
	Limit  int
}

// ListBans returns bans, newest first.
func ListBans(ctx context.Context, f BanFilter) ([]*Ban, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 100
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT `+banCols+` FROM bans
		WHERE ($1 = '' OR user_id = $1) AND ($2 = '' OR cid = $2) AND (NOT $3 OR expires_at IS NULL OR expires_at > now())
		ORDER BY created_at DESC, id LIMIT $4`, string(f.UserID), f.CID, f.Active, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("list bans: %w", err)
	}
	defer rows.Close()
	out := []*Ban{}
	for rows.Next() {
		b, err := scanBan(rows)
		if err != nil {
			return nil, fmt.Errorf("list bans: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ForgetUser deletes the bans of a deleted user (§16).
func ForgetUser(ctx context.Context, user ids.UserID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM bans WHERE user_id = $1`, string(user)); err != nil {
		return fmt.Errorf("delete bans: %w", err)
	}
	return nil
}
