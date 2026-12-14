package messages

import (
	"context"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

// RemoveUser deletes a user's messages and reactions in standard channels, and takes the user out of the mentions
// and thread participants of other messages (§16 hard delete).
func RemoveUser(ctx context.Context, appID uuid.UUID, user ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	for _, q := range []string{
		`DELETE FROM reactions WHERE app_id = $1 AND user_id = $2`,
		`DELETE FROM messages WHERE app_id = $1 AND user_id = $2 AND NOT record`,
		`UPDATE messages SET mentions = array_remove(mentions, $2), thread_participants = array_remove(thread_participants, $2)
			WHERE app_id = $1 AND NOT record AND ($2 = ANY(mentions) OR $2 = ANY(thread_participants))`,
	} {
		if _, err := tx.Exec(ctx, q, appID, string(user)); err != nil {
			return fmt.Errorf("remove user messages: %w", err)
		}
	}
	return nil
}

// AnonymizeUser replaces a user ID by a tombstone ID in standard messages and reactions (§16 anonymize).
func AnonymizeUser(ctx context.Context, appID uuid.UUID, user, tombstone ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	for _, q := range []string{
		`UPDATE reactions SET user_id = $3 WHERE app_id = $1 AND user_id = $2`,
		`UPDATE messages SET user_id = $3 WHERE app_id = $1 AND user_id = $2 AND NOT record`,
		`UPDATE messages SET mentions = array_replace(mentions, $2, $3), thread_participants = array_replace(thread_participants, $2, $3)
			WHERE app_id = $1 AND NOT record AND ($2 = ANY(mentions) OR $2 = ANY(thread_participants))`,
	} {
		if _, err := tx.Exec(ctx, q, appID, string(user), string(tombstone)); err != nil {
			return fmt.Errorf("anonymize user messages: %w", err)
		}
	}
	return nil
}

// EraseSubject marks the record messages of an erased subject: they read text null and erased true (§16).
func EraseSubject(ctx context.Context, appID uuid.UUID, cid, subject string) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE messages SET erased = true, updated_at = now()
		WHERE app_id = $1 AND cid = $2 AND subject_id = $3`, appID, cid, subject); err != nil {
		return fmt.Errorf("erase record messages: %w", err)
	}
	return nil
}

// PurgeOlder deletes at most 1,000 messages of a standard channel created before a time, except messages of the
// users in keep (users under a legal hold). It returns the number deleted (§10.4 retention).
func PurgeOlder(ctx context.Context, appID uuid.UUID, cid string, before time.Time, keep []string) (int64, error) {
	if keep == nil {
		keep = []string{}
	}
	n, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM messages WHERE app_id = $1 AND id IN (
		SELECT id FROM messages WHERE app_id = $1 AND cid = $2 AND NOT record AND created_at < $3
			AND (user_id IS NULL OR NOT (user_id = ANY($4))) LIMIT 1000)`, appID, cid, before, keep)
	if err != nil {
		return 0, fmt.Errorf("purge messages: %w", err)
	}
	return n, nil
}

// ByAuthor returns the messages of one author in a channel, oldest first: by user ID in a standard channel, by
// subject ID in a record channel. Record messages come hydrated, for Decrypt.
func ByAuthor(ctx context.Context, appID uuid.UUID, cid, author string, record bool) ([]*Message, error) {
	col := Messages.UserID
	if record {
		col = Messages.SubjectID
	}
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), MessageMeta).AsNoTracking().
		Where(drel.And(Messages.AppID.Eq(appID), Messages.CID.Eq(cid), col.Eq(&author))).
		OrderBy(Messages.Seq.Asc()).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("messages by author: %w", err)
	}
	return list, hydrate(ctx, appID, list...)
}

// ReactionsBy returns the reactions of one author in a channel: by user ID, or by subject ID in a record channel.
func ReactionsBy(ctx context.Context, appID uuid.UUID, cid, author string) ([]*Reaction, error) {
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), ReactionMeta).AsNoTracking().
		Where(drel.And(Reactions.AppID.Eq(appID), Reactions.CID.Eq(cid), drel.Or(Reactions.UserID.Eq(&author), Reactions.SubjectID.Eq(&author)))).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("reactions by author: %w", err)
	}
	return list, nil
}

// AuthorChannels lists the channels where a user wrote a message, by user ID (standard channels only).
func AuthorChannels(ctx context.Context, appID uuid.UUID, user ids.UserID) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT DISTINCT cid FROM messages WHERE app_id = $1 AND user_id = $2 ORDER BY cid`,
		appID, string(user))
	if err != nil {
		return nil, fmt.Errorf("author channels: %w", err)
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
