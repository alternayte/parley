package users

import (
	"context"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

// SetLegalHold sets or releases the legal hold of a user (§10.3). It reports whether the flag changed.
func SetLegalHold(ctx context.Context, appID uuid.UUID, id ids.UserID, on bool) (bool, error) {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE users SET legal_hold = $3, updated_at = now()
		WHERE app_id = $1 AND id = $2 AND legal_hold <> $3`, appID, string(id), on)
	if err != nil {
		return false, fmt.Errorf("set legal hold: %w", err)
	}
	if n == 0 {
		if _, err := Get(ctx, appID, id); err != nil {
			return false, err
		}
	}
	return n > 0, nil
}

// HeldUsers returns which of the users are under a legal hold.
func HeldUsers(ctx context.Context, appID uuid.UUID, list []ids.UserID) (map[ids.UserID]bool, error) {
	out := map[ids.UserID]bool{}
	names := make([]string, len(list))
	for i, u := range list {
		names[i] = string(u)
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id FROM users WHERE app_id = $1 AND id = ANY($2) AND legal_hold`, appID, names)
	if err != nil {
		return nil, fmt.Errorf("load legal holds: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[ids.UserID(id)] = true
	}
	return out, rows.Err()
}

// Remove deletes a user's profile, devices, blocks, mutes, contacts and presence rows in both directions (§16 hard
// delete). Activity rows keep counting the months in which the user was active, under a random tombstone ID each.
func Remove(ctx context.Context, appID uuid.UUID, id ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	for _, q := range []string{
		`DELETE FROM blocks WHERE app_id = $1 AND (user_id = $2 OR target_user_id = $2)`,
		`DELETE FROM mutes WHERE app_id = $1 AND (user_id = $2 OR target_user_id = $2)`,
		`DELETE FROM user_contacts WHERE app_id = $1 AND (user_id = $2 OR contact_id = $2)`,
		`DELETE FROM presence WHERE app_id = $1 AND user_id = $2`,
		`DELETE FROM devices WHERE app_id = $1 AND user_id = $2`,
		`UPDATE user_activity SET user_id = 'x_' || replace(gen_random_uuid()::text, '-', '') WHERE app_id = $1 AND user_id = $2`,
		`DELETE FROM users WHERE app_id = $1 AND id = $2`,
	} {
		if _, err := tx.Exec(ctx, q, appID, string(id)); err != nil {
			return fmt.Errorf("remove user: %w", err)
		}
	}
	return nil
}

// Anonymize replaces a user by a tombstone user "Deleted user" with the ID tombstone, in the profile, blocks,
// mutes, contacts, presence and activity (§16 anonymize). The user's devices are deleted: a deleted user gets no push.
func Anonymize(ctx context.Context, appID uuid.UUID, id, tombstone ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO users (app_id, id, name, image, role, custom, email, locale, invisible, legal_hold, deleted_at)
		SELECT app_id, $3, 'Deleted user', '', role, '{}', '', '', true, false, now() FROM users WHERE app_id = $1 AND id = $2`,
		appID, string(id), string(tombstone)); err != nil {
		return fmt.Errorf("anonymize user: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM devices WHERE app_id = $1 AND user_id = $2`, appID, string(id)); err != nil {
		return fmt.Errorf("anonymize user: %w", err)
	}
	for _, q := range []string{
		`UPDATE blocks SET user_id = $3 WHERE app_id = $1 AND user_id = $2`,
		`UPDATE blocks SET target_user_id = $3 WHERE app_id = $1 AND target_user_id = $2`,
		`UPDATE mutes SET user_id = $3 WHERE app_id = $1 AND user_id = $2`,
		`UPDATE mutes SET target_user_id = $3 WHERE app_id = $1 AND target_user_id = $2`,
		`UPDATE user_contacts SET user_id = $3 WHERE app_id = $1 AND user_id = $2`,
		`UPDATE user_contacts SET contact_id = $3 WHERE app_id = $1 AND contact_id = $2`,
		`UPDATE presence SET user_id = $3 WHERE app_id = $1 AND user_id = $2`,
		`UPDATE user_activity SET user_id = $3 WHERE app_id = $1 AND user_id = $2`,
	} {
		if _, err := tx.Exec(ctx, q, appID, string(id), string(tombstone)); err != nil {
			return fmt.Errorf("anonymize user: %w", err)
		}
	}
	return nil
}

// DropAnonymized deletes the old row of an anonymized user, after every package moved its references to the
// tombstone.
func DropAnonymized(ctx context.Context, appID uuid.UUID, id ids.UserID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM users WHERE app_id = $1 AND id = $2`, appID, string(id)); err != nil {
		return fmt.Errorf("anonymize user: %w", err)
	}
	return nil
}
