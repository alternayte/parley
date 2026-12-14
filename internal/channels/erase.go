package channels

import (
	"context"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

// SetLegalHold sets or releases the legal hold of a channel (§10.3). It reports whether the flag changed.
func SetLegalHold(ctx context.Context, appID uuid.UUID, cid ids.CID, on bool) (*Channel, bool, error) {
	ch, err := lock(ctx, appID, cid)
	if err != nil {
		return nil, false, err
	}
	if ch.LegalHold == on {
		return ch, false, nil
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE channels SET legal_hold = $3, updated_at = now() WHERE app_id = $1 AND cid = $2`,
		appID, string(cid), on); err != nil {
		return nil, false, fmt.Errorf("set legal hold: %w", err)
	}
	ch.LegalHold = on
	return ch, true, nil
}

// HeldCIDs returns which of the channels are under a legal hold.
func HeldCIDs(ctx context.Context, appID uuid.UUID, cids []string) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT cid FROM channels WHERE app_id = $1 AND cid = ANY($2) AND legal_hold`, appID, cids)
	if err != nil {
		return nil, fmt.Errorf("load legal holds: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, err
		}
		out[cid] = true
	}
	return out, rows.Err()
}

// RemoveUser deletes a user's memberships and party history in standard channels, and the creator field of every
// channel (§16 hard delete). Record channel memberships go with the erasure of each subject.
func RemoveUser(ctx context.Context, appID uuid.UUID, user ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	for _, q := range []string{
		`DELETE FROM party_history h USING channels c WHERE h.app_id = $1 AND h.user_id = $2 AND c.app_id = h.app_id AND c.cid = h.cid AND NOT c.record`,
		`UPDATE channels SET created_by = '' WHERE app_id = $1 AND created_by = $2`,
	} {
		if _, err := tx.Exec(ctx, q, appID, string(user)); err != nil {
			return fmt.Errorf("remove user from channels: %w", err)
		}
	}
	return changeMembers(ctx, appID, `DELETE FROM channel_members m USING channels c WHERE m.app_id = $1 AND m.user_id = $2
		AND c.app_id = m.app_id AND c.cid = m.cid AND NOT c.record RETURNING m.cid`, string(user))
}

// AnonymizeUser replaces a user ID by a tombstone ID in memberships and party history of standard channels and in
// the creator field of every channel (§16 anonymize).
func AnonymizeUser(ctx context.Context, appID uuid.UUID, user, tombstone ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `UPDATE party_history h SET user_id = $3 FROM channels c WHERE h.app_id = $1 AND h.user_id = $2
		AND c.app_id = h.app_id AND c.cid = h.cid AND NOT c.record`, appID, string(user), string(tombstone)); err != nil {
		return fmt.Errorf("anonymize user in channels: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE channels SET created_by = '' WHERE app_id = $1 AND created_by = $2`, appID, string(user)); err != nil {
		return fmt.Errorf("anonymize user in channels: %w", err)
	}
	return changeMembers(ctx, appID, `UPDATE channel_members m SET user_id = $3 FROM channels c WHERE m.app_id = $1 AND m.user_id = $2
		AND c.app_id = m.app_id AND c.cid = m.cid AND NOT c.record RETURNING m.cid`, string(user), string(tombstone))
}

// changeMembers runs a statement on member rows that returns the cid of each changed row, then moves the
// members_version of those channels, so every node reloads their members (§8.2).
func changeMembers(ctx context.Context, appID uuid.UUID, q string, args ...any) error {
	rows, err := drel.MustFromContext(ctx).Query(ctx, q, append([]any{appID}, args...)...)
	if err != nil {
		return fmt.Errorf("change members: %w", err)
	}
	var cids []string
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			rows.Close()
			return err
		}
		cids = append(cids, cid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("change members: %w", err)
	}
	for _, cid := range cids {
		if _, err := bumpMembers(ctx, appID, ids.CID(cid)); err != nil {
			return err
		}
	}
	return nil
}

// DropMember deletes the membership row of a user in one channel (record erasure, §16) and moves the channel's
// members_version.
func DropMember(ctx context.Context, appID uuid.UUID, cid string, user ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM channel_members WHERE app_id = $1 AND cid = $2 AND user_id = $3`, appID, cid, string(user)); err != nil {
		return fmt.Errorf("drop member: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE channels SET created_by = '' WHERE app_id = $1 AND cid = $2 AND created_by = $3`, appID, cid, string(user)); err != nil {
		return fmt.Errorf("drop member: %w", err)
	}
	_, err := bumpMembers(ctx, appID, ids.CID(cid))
	return err
}

// OfType lists the CIDs of the live channels of a type.
func OfType(ctx context.Context, appID uuid.UUID, typ string) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT cid FROM channels WHERE app_id = $1 AND type = $2 AND deleted_at IS NULL ORDER BY cid`,
		appID, typ)
	if err != nil {
		return nil, fmt.Errorf("list channels of a type: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, err
		}
		out = append(out, cid)
	}
	return out, rows.Err()
}

// HeldUserMembers lists the members of a channel who are under a user legal hold.
func HeldUserMembers(ctx context.Context, appID uuid.UUID, cid string) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT m.user_id FROM channel_members m JOIN users u ON u.app_id = m.app_id AND u.id = m.user_id
		WHERE m.app_id = $1 AND m.cid = $2 AND u.legal_hold`, appID, cid)
	if err != nil {
		return nil, fmt.Errorf("list held members: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UserCIDs lists the live channels where a user is a member.
func UserCIDs(ctx context.Context, appID uuid.UUID, user ids.UserID) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT m.cid FROM channel_members m
		JOIN channels c ON c.app_id = m.app_id AND c.cid = m.cid AND c.deleted_at IS NULL
		WHERE m.app_id = $1 AND m.user_id = $2 AND m.left_at IS NULL ORDER BY m.cid`, appID, string(user))
	if err != nil {
		return nil, fmt.Errorf("list memberships: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, err
		}
		out = append(out, cid)
	}
	return out, rows.Err()
}
