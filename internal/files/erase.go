package files

import (
	"context"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

func objectKeys(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("load upload objects: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RemoveUser deletes a user's upload rows in standard channels and returns their object keys: the caller deletes
// the objects after the commit (§16 hard delete).
func RemoveUser(ctx context.Context, appID uuid.UUID, user ids.UserID) ([]string, error) {
	return objectKeys(ctx, `DELETE FROM uploads WHERE app_id = $1 AND user_id = $2 AND NOT encrypted RETURNING object_key`, appID, string(user))
}

// AnonymizeUser replaces a user ID by a tombstone ID on standard uploads (§16 anonymize).
func AnonymizeUser(ctx context.Context, appID uuid.UUID, user, tombstone ids.UserID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE uploads SET user_id = $3 WHERE app_id = $1 AND user_id = $2`,
		appID, string(user), string(tombstone)); err != nil {
		return fmt.Errorf("anonymize uploads: %w", err)
	}
	return nil
}

// SubjectObjects returns the object keys of the uploads of a record subject. The rows stay: they hold only
// ciphertext, and the key that opens it is gone after erasure (§16).
func SubjectObjects(ctx context.Context, appID uuid.UUID, cid, subject string) ([]string, error) {
	return objectKeys(ctx, `SELECT object_key FROM uploads WHERE app_id = $1 AND cid = $2 AND subject_id = $3`, appID, cid, subject)
}

// ByAuthor returns the uploads of one author in a channel: by user ID, or by subject ID in a record channel.
func ByAuthor(ctx context.Context, appID uuid.UUID, cid, author string, record bool) ([]*Upload, error) {
	col := Uploads.UserID
	if record {
		col = Uploads.SubjectID
	}
	list, err := drel.NewTxRepository(drel.MustFromContext(ctx), UploadMeta).AsNoTracking().
		Where(drel.And(Uploads.AppID.Eq(appID), Uploads.CID.Eq(cid), col.Eq(&author))).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("uploads by author: %w", err)
	}
	return list, hydrate(ctx, appID, list...)
}
