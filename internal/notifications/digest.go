package notifications

import (
	"context"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

// DigestEvery is the least time between two digests to one user (§13.3).
const DigestEvery = time.Hour

func rawIDs(list []ids.UserID) []string {
	out := make([]string, len(list))
	for i, u := range list {
		out[i] = string(u)
	}
	return out
}

// MarkPending records that a message reached users while none of their sockets was open. It keeps the oldest
// time, and skips users without an email address. It writes the rows in user ID order: two deliveries whose
// recipients overlap then take the row locks in the same order and cannot deadlock.
func MarkPending(ctx context.Context, appID uuid.UUID, list []ids.UserID, at time.Time) error {
	if len(list) == 0 {
		return nil
	}
	_, err := drel.MustFromContext(ctx).Exec(ctx, `
		INSERT INTO digest_state (app_id, user_id, pending_since)
		SELECT $1, u.id, $3 FROM users u WHERE u.app_id = $1 AND u.id = ANY($2) AND u.email IS NOT NULL AND u.email <> ''
		ORDER BY u.id
		ON CONFLICT (app_id, user_id) DO UPDATE SET pending_since = coalesce(digest_state.pending_since, EXCLUDED.pending_since)`,
		appID, rawIDs(list), at)
	if err != nil {
		return fmt.Errorf("mark digest pending: %w", err)
	}
	return nil
}

// ClearPending records that a socket of the user is open: the user sees what is unread in the client.
func ClearPending(ctx context.Context, appID uuid.UUID, user ids.UserID) error {
	_, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE digest_state SET pending_since = NULL
		WHERE app_id = $1 AND user_id = $2 AND pending_since IS NOT NULL`, appID, string(user))
	if err != nil {
		return fmt.Errorf("clear digest pending: %w", err)
	}
	return nil
}

// ClaimDigests returns up to limit users whose pending time is older than delay, who got no digest in the last
// hour, have an email address, are not deleted or deactivated, have no open socket, and did not turn email off for
// messages. It marks them sent and clears their pending time in the same statement.
func ClaimDigests(ctx context.Context, appID uuid.UUID, delay time.Duration, limit int) ([]ids.UserID, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `
		WITH due AS (
			SELECT d.user_id FROM digest_state d
			JOIN users u ON u.app_id = d.app_id AND u.id = d.user_id
			WHERE d.app_id = $1 AND d.pending_since < now() - make_interval(secs => $2)
			  AND (d.last_sent_at IS NULL OR d.last_sent_at < now() - make_interval(secs => $3))
			  AND u.email IS NOT NULL AND u.email <> '' AND u.deleted_at IS NULL AND u.deactivated_at IS NULL
			  AND NOT EXISTS (SELECT 1 FROM notification_prefs p WHERE p.app_id = d.app_id AND p.user_id = d.user_id
			                  AND p.category = $5 AND NOT p.email)
			  AND NOT EXISTS (SELECT 1 FROM presence p JOIN nodes n ON n.id = p.node_id AND n.heartbeat_at > now() - interval '15 seconds'
			                  WHERE p.app_id = d.app_id AND p.user_id = d.user_id AND p.sockets > 0)
			ORDER BY d.pending_since LIMIT $4
			FOR UPDATE OF d SKIP LOCKED)
		UPDATE digest_state d SET last_sent_at = now(), pending_since = NULL FROM due
		WHERE d.app_id = $1 AND d.user_id = due.user_id
		RETURNING d.user_id`, appID, delay.Seconds(), DigestEvery.Seconds(), limit, CategoryMessages)
	if err != nil {
		return nil, fmt.Errorf("claim digests: %w", err)
	}
	defer rows.Close()
	var out []ids.UserID
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, ids.UserID(u))
	}
	return out, rows.Err()
}
