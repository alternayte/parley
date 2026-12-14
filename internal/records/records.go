// Package records holds record channels (§10): record subjects and their content keys (D-22), the append-only,
// hash-chained record_log, anchors and the chain check. People appear in record rows only as subject IDs.
package records

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/ids"
)

// System is the subject of system messages, server actions and ingest with no user. Each record channel has one,
// with its own content key.
const System = "s_system"

// ErrErased means a subject's content key is gone: its content cannot be read.
var ErrErased = errors.New("the subject is erased")

var subjectEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// newSubjectID returns s_ and 22 random base32 characters (D-22).
func newSubjectID() string {
	b := make([]byte, 14)
	_, _ = rand.Read(b)
	return "s_" + strings.ToLower(subjectEncoding.EncodeToString(b))[:22]
}

// IsSubject reports whether s has the form of a subject ID.
func IsSubject(s string) bool { return s == System || (len(s) == 24 && strings.HasPrefix(s, "s_")) }

func keyAAD(appID uuid.UUID, cid, subject string) []byte {
	return []byte("parley:content_key:" + appID.String() + ":" + cid + ":" + subject)
}

// SubjectOf returns the subject ID of a user in a record channel. The first call creates the subject and its
// content key (§10.1). An empty user is the system subject.
func SubjectOf(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid string, user ids.UserID) (string, error) {
	tx := drel.MustFromContext(ctx)
	var id string
	err := tx.QueryRow(ctx, `SELECT subject_id FROM record_subjects WHERE app_id = $1 AND cid = $2 AND user_id = $3`,
		appID, cid, string(user)).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("load subject: %w", err)
	}
	id = newSubjectID()
	if user == "" {
		id = System
	}
	key, err := apps.NewKey()
	if err != nil {
		return "", err
	}
	sealed, err := keys.Seal(ctx, appID, key, keyAAD(appID, cid, id))
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO record_subjects (app_id, cid, user_id, subject_id, wrapped_key, key_nonce, key_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (app_id, cid, user_id) DO NOTHING`,
		appID, cid, string(user), id, sealed.Ciphertext, sealed.Nonce, sealed.KeyVersion); err != nil {
		return "", fmt.Errorf("create subject: %w", err)
	}
	// A concurrent transaction can have created it first; read back the stored one.
	if err := tx.QueryRow(ctx, `SELECT subject_id FROM record_subjects WHERE app_id = $1 AND cid = $2 AND user_id = $3`,
		appID, cid, string(user)).Scan(&id); err != nil {
		return "", fmt.Errorf("load subject: %w", err)
	}
	return id, nil
}

// Ref returns how the rows of a channel name a person: the user ID in a standard channel, the subject ID in a
// record channel (D-22). An empty user stays empty in a standard channel and is the system subject in a record one.
func Ref(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid string, record bool, user ids.UserID) (string, error) {
	if !record {
		return string(user), nil
	}
	return SubjectOf(ctx, keys, appID, cid, user)
}

// Users maps subject IDs of a record channel to user IDs. Erased subjects and the system subject are missing.
func Users(ctx context.Context, appID uuid.UUID, cid string, subjects []string) (map[string]ids.UserID, error) {
	out := map[string]ids.UserID{}
	if len(subjects) == 0 {
		return out, nil
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT subject_id, user_id FROM record_subjects
		WHERE app_id = $1 AND cid = $2 AND subject_id = ANY($3) AND user_id <> ''`, appID, cid, subjects)
	if err != nil {
		return nil, fmt.Errorf("load subjects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var s, u string
		if err := rows.Scan(&s, &u); err != nil {
			return nil, fmt.Errorf("load subjects: %w", err)
		}
		out[s] = ids.UserID(u)
	}
	return out, rows.Err()
}

// Subjects maps users to their existing subject IDs in a record channel. It creates nothing.
func Subjects(ctx context.Context, appID uuid.UUID, cid string, list []ids.UserID) (map[ids.UserID]string, error) {
	out := map[ids.UserID]string{}
	if len(list) == 0 {
		return out, nil
	}
	names := make([]string, len(list))
	for i, u := range list {
		names[i] = string(u)
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT user_id, subject_id FROM record_subjects
		WHERE app_id = $1 AND cid = $2 AND user_id = ANY($3)`, appID, cid, names)
	if err != nil {
		return nil, fmt.Errorf("load subjects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var u, s string
		if err := rows.Scan(&u, &s); err != nil {
			return nil, fmt.Errorf("load subjects: %w", err)
		}
		out[ids.UserID(u)] = s
	}
	return out, rows.Err()
}

// UserSubject is one record subject of a user.
type UserSubject struct {
	CID     string
	Subject string
}

// SubjectsOfUser lists every record subject of a user in the app of the transaction.
func SubjectsOfUser(ctx context.Context, appID uuid.UUID, user ids.UserID) ([]UserSubject, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT cid, subject_id FROM record_subjects WHERE app_id = $1 AND user_id = $2
		ORDER BY cid`, appID, string(user))
	if err != nil {
		return nil, fmt.Errorf("load subjects: %w", err)
	}
	defer rows.Close()
	var out []UserSubject
	for rows.Next() {
		var s UserSubject
		if err := rows.Scan(&s.CID, &s.Subject); err != nil {
			return nil, fmt.Errorf("load subjects: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ChannelSubjects lists the user subjects of a record channel (the system subject is left out).
func ChannelSubjects(ctx context.Context, appID uuid.UUID, cid string) (map[string]ids.UserID, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT subject_id, user_id FROM record_subjects
		WHERE app_id = $1 AND cid = $2 AND user_id <> ''`, appID, cid)
	if err != nil {
		return nil, fmt.Errorf("load subjects: %w", err)
	}
	defer rows.Close()
	out := map[string]ids.UserID{}
	for rows.Next() {
		var s, u string
		if err := rows.Scan(&s, &u); err != nil {
			return nil, fmt.Errorf("load subjects: %w", err)
		}
		out[s] = ids.UserID(u)
	}
	return out, rows.Err()
}

// contentKeys unwraps the content keys of subjects of a channel. Erased subjects are missing.
func contentKeys(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid string, subjects []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	if len(subjects) == 0 {
		return out, nil
	}
	type wrapped struct {
		subject    string
		ct, nonce  []byte
		keyVersion int
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT subject_id, wrapped_key, key_nonce, key_version FROM record_subjects
		WHERE app_id = $1 AND cid = $2 AND subject_id = ANY($3)`, appID, cid, subjects)
	if err != nil {
		return nil, fmt.Errorf("load content keys: %w", err)
	}
	var list []wrapped
	for rows.Next() {
		var w wrapped
		if err := rows.Scan(&w.subject, &w.ct, &w.nonce, &w.keyVersion); err != nil {
			rows.Close()
			return nil, fmt.Errorf("load content keys: %w", err)
		}
		list = append(list, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load content keys: %w", err)
	}
	for _, w := range list {
		key, err := keys.Open(ctx, appID, apps.Sealed{Ciphertext: w.ct, Nonce: w.nonce, KeyVersion: w.keyVersion}, keyAAD(appID, cid, w.subject))
		if err != nil {
			return nil, fmt.Errorf("open the content key of a subject of %s: %w", cid, err)
		}
		out[w.subject] = key
	}
	return out, nil
}

// ContentKey returns the content key of one subject, or ErrErased.
func ContentKey(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, cid, subject string) ([]byte, error) {
	m, err := contentKeys(ctx, keys, appID, cid, []string{subject})
	if err != nil {
		return nil, err
	}
	if m[subject] == nil {
		return nil, ErrErased
	}
	return m[subject], nil
}

// Index stores the search vector of a record message (§10.1, only when the channel type turns search on). A new
// revision replaces the vector of the message.
func Index(ctx context.Context, appID uuid.UUID, cid string, messageID uuid.UUID, subject, text string) error {
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM record_search WHERE app_id = $1 AND message_id = $2`, appID, messageID); err != nil {
		return fmt.Errorf("index record message: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO record_search (app_id, cid, message_id, subject_id, tsv)
		VALUES ($1, $2, $3, $4, to_tsvector('simple'::regconfig, parley.search_text($5)))`, appID, cid, messageID, subject, text); err != nil {
		return fmt.Errorf("index record message: %w", err)
	}
	return nil
}

// Unindex removes the search vector of a record message.
func Unindex(ctx context.Context, appID uuid.UUID, messageID uuid.UUID) error {
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM record_search WHERE app_id = $1 AND message_id = $2`, appID, messageID); err != nil {
		return fmt.Errorf("unindex record message: %w", err)
	}
	return nil
}

// DeleteSubject destroys a subject's content key and mapping row, and its search rows (D-22, §16). Nothing that
// remains links the subject to the user.
func DeleteSubject(ctx context.Context, appID uuid.UUID, cid, subject string) error {
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM record_search WHERE app_id = $1 AND cid = $2 AND subject_id = $3`, appID, cid, subject); err != nil {
		return fmt.Errorf("delete subject search rows: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM record_subjects WHERE app_id = $1 AND cid = $2 AND subject_id = $3`, appID, cid, subject); err != nil {
		return fmt.Errorf("delete subject: %w", err)
	}
	return nil
}

// LastActivity returns the time of the newest record row of a channel.
func LastActivity(ctx context.Context, appID uuid.UUID, cid string) (time.Time, error) {
	var at *time.Time
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT max(created_at) FROM record_log WHERE app_id = $1 AND cid = $2`, appID, cid).Scan(&at)
	if err != nil || at == nil {
		return time.Time{}, err
	}
	return *at, nil
}

// SystemSubjectExists reports whether a record channel still has its system subject.
func SystemSubjectExists(ctx context.Context, appID uuid.UUID, cid string) (bool, error) {
	var ok bool
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM record_subjects WHERE app_id = $1 AND cid = $2 AND subject_id = $3)`,
		appID, cid, System).Scan(&ok)
	return ok, err
}
