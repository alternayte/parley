// Package privacy holds legal holds, user erasure, retention and user export (§10.3, §10.4, §16).
package privacy

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/delivery"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/moderation"
	"github.com/alternayte/parley/internal/modrules"
	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/records/export"
	"github.com/alternayte/parley/internal/users"
)

// Delete modes (§16).
const (
	ModeHard      = "hard"
	ModeAnonymize = "anonymize"
)

// Erasure request states.
const (
	StatusErasing     = "erasing"      // subjects in unheld channels are being erased
	StatusPendingHold = "pending_hold" // the rest waits for a legal hold
	StatusDone        = "done"
)

// ErrInvalidMode refuses a delete mode other than hard and anonymize.
var ErrInvalidMode = errors.New("mode must be hard or anonymize")

// Request is an erasure request. It names the user only by a keyed hash.
type Request struct {
	ID       uuid.UUID
	Status   string
	Mode     string
	Whole    bool     // the user is under a legal hold: the whole delete waits
	Waiting  []string // the record channels whose subject is not erased yet
	UserHash string
}

// userHash is the keyed hash that names the user of an erasure request.
func userHash(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, user ids.UserID) (string, error) {
	key, err := keys.Derive(ctx, appID, "erasure")
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(user))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func tombstone() ids.UserID {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return ids.UserID("x_" + hex.EncodeToString(b))
}

// DeleteUser deletes or anonymizes a user (§16) in the transaction of ctx and records an erasure request. Under a
// user hold nothing changes and the whole request waits. Otherwise the standard data changes now; the record subjects
// stay for Process, which erases each in its own transaction. It returns the request and the object keys to delete
// after the commit.
func DeleteUser(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, user ids.UserID, mode, actor string) (*Request, []string, error) {
	if mode != ModeHard && mode != ModeAnonymize {
		return nil, nil, ErrInvalidMode
	}
	u, err := users.Get(ctx, appID, user)
	if err != nil {
		return nil, nil, err
	}
	hash, err := userHash(ctx, keys, appID, user)
	if err != nil {
		return nil, nil, err
	}
	subjects, err := records.SubjectsOfUser(ctx, appID, user)
	if err != nil {
		return nil, nil, err
	}
	req := &Request{ID: uuid.New(), Mode: mode, UserHash: hash, Waiting: []string{}}
	for _, s := range subjects {
		req.Waiting = append(req.Waiting, s.CID)
	}
	var objects []string
	if u.LegalHold {
		req.Status, req.Whole = StatusPendingHold, true
	} else {
		req.Status = StatusErasing
		if objects, err = export.DeleteForUser(ctx, appID, user); err != nil {
			return nil, nil, err
		}
		if mode == ModeHard {
			if err := messages.RemoveUser(ctx, appID, user); err != nil {
				return nil, nil, err
			}
			objs, err := files.RemoveUser(ctx, appID, user)
			if err != nil {
				return nil, nil, err
			}
			objects = append(objects, objs...)
			if err := channels.RemoveUser(ctx, appID, user); err != nil {
				return nil, nil, err
			}
			if err := delivery.ForgetUser(ctx, appID, user); err != nil {
				return nil, nil, err
			}
			if err := notifications.Remove(ctx, appID, user); err != nil {
				return nil, nil, err
			}
			if err := moderation.ForgetUser(ctx, user, ""); err != nil {
				return nil, nil, err
			}
			if err := modrules.ForgetUser(ctx, user); err != nil {
				return nil, nil, err
			}
			if err := users.Remove(ctx, appID, user); err != nil {
				return nil, nil, err
			}
		} else {
			tomb := tombstone()
			if err := users.Anonymize(ctx, appID, user, tomb); err != nil {
				return nil, nil, err
			}
			if err := messages.AnonymizeUser(ctx, appID, user, tomb); err != nil {
				return nil, nil, err
			}
			if err := files.AnonymizeUser(ctx, appID, user, tomb); err != nil {
				return nil, nil, err
			}
			if err := channels.AnonymizeUser(ctx, appID, user, tomb); err != nil {
				return nil, nil, err
			}
			if err := delivery.ForgetUser(ctx, appID, user); err != nil {
				return nil, nil, err
			}
			if err := notifications.Anonymize(ctx, appID, user, tomb); err != nil {
				return nil, nil, err
			}
			if err := moderation.ForgetUser(ctx, user, tomb); err != nil {
				return nil, nil, err
			}
			if err := modrules.ForgetUser(ctx, user); err != nil {
				return nil, nil, err
			}
			if err := users.DropAnonymized(ctx, appID, user); err != nil {
				return nil, nil, err
			}
		}
	}
	if !u.LegalHold {
		// Webhooks and bridges learn of the delete (Appendix C.3); sockets never get this event.
		if _, err := events.Append(ctx, events.Event{AppID: appID, UserID: string(user), Kind: events.UserDeleted}); err != nil {
			return nil, nil, err
		}
	}
	if _, err := drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO erasure_requests (app_id, id, user_id_hash, mode, status, whole,
		channels_waiting, requested_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		appID, req.ID, hash, mode, req.Status, req.Whole, req.Waiting, actor); err != nil {
		return nil, nil, fmt.Errorf("record erasure request: %w", err)
	}
	if err := audit.App(ctx, appID, actor, "user.erasure_requested", "erasure:"+req.ID.String(),
		map[string]any{"mode": mode, "status": req.Status, "user_id_hash": hash}); err != nil {
		return nil, nil, err
	}
	return req, objects, nil
}

// InTx runs fn in an app transaction.
type InTx func(ctx context.Context, fn func(ctx context.Context) error) error

// Process erases the subjects of an erasure request in channels without a legal hold, each subject in its own
// transaction (§16), and returns the object keys to delete. Subjects of held channels keep waiting.
func Process(ctx context.Context, inTx InTx, keys *apps.Keyring, appID uuid.UUID, requestID uuid.UUID) ([]string, error) {
	var req *Request
	if err := inTx(ctx, func(ctx context.Context) error {
		var err error
		req, err = Get(ctx, appID, requestID)
		return err
	}); err != nil || req.Whole || req.Status == StatusDone {
		return nil, err
	}
	var objects []string
	for _, cid := range req.Waiting {
		err := inTx(ctx, func(ctx context.Context) error {
			held, err := channels.HeldCIDs(ctx, appID, []string{cid})
			if err != nil || held[cid] {
				return err
			}
			objs, err := eraseMatching(ctx, appID, cid, req.UserHash, keys)
			if err != nil {
				return err
			}
			objects = append(objects, objs...)
			_, err = drel.MustFromContext(ctx).Exec(ctx, `UPDATE erasure_requests SET channels_waiting = array_remove(channels_waiting, $3)
				WHERE app_id = $1 AND id = $2`, appID, requestID, cid)
			return err
		})
		if err != nil {
			return objects, err
		}
	}
	return objects, inTx(ctx, func(ctx context.Context) error {
		_, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE erasure_requests SET
			status = CASE WHEN cardinality(channels_waiting) = 0 THEN 'done' ELSE 'pending_hold' END,
			done_at = CASE WHEN cardinality(channels_waiting) = 0 THEN now() END
			WHERE app_id = $1 AND id = $2 AND NOT whole`, appID, requestID)
		return err
	})
}

// eraseMatching erases the subject of a channel whose user matches the request's hash.
func eraseMatching(ctx context.Context, appID uuid.UUID, cid, hash string, keys *apps.Keyring) ([]string, error) {
	subjects, err := records.ChannelSubjects(ctx, appID, cid)
	if err != nil {
		return nil, err
	}
	for subject, user := range subjects {
		h, err := userHash(ctx, keys, appID, user)
		if err != nil {
			return nil, err
		}
		if h == hash {
			return EraseSubject(ctx, appID, cid, subject, user)
		}
	}
	return nil, nil
}

// EraseSubject erases one record subject in the transaction of ctx (§16): it destroys the content key and the
// mapping, deletes the search rows and the membership, and marks the subject's messages erased. It returns the
// object keys of the subject's uploads, which the caller deletes after the commit.
func EraseSubject(ctx context.Context, appID uuid.UUID, cid, subject string, user ids.UserID) ([]string, error) {
	return eraseSubject(ctx, appID, cid, subject, user, true)
}

// eraseSubject erases a subject; dropMember also deletes the user's membership (an erasure, not a retention).
func eraseSubject(ctx context.Context, appID uuid.UUID, cid, subject string, user ids.UserID, dropMember bool) ([]string, error) {
	objects, err := files.SubjectObjects(ctx, appID, cid, subject)
	if err != nil {
		return nil, err
	}
	if err := records.DeleteSubject(ctx, appID, cid, subject); err != nil {
		return nil, err
	}
	if dropMember && user != "" {
		if err := channels.DropMember(ctx, appID, cid, user); err != nil {
			return nil, err
		}
	}
	if err := messages.EraseSubject(ctx, appID, cid, subject); err != nil {
		return nil, err
	}
	return objects, nil
}

// Get returns an erasure request.
func Get(ctx context.Context, appID, id uuid.UUID) (*Request, error) {
	r := &Request{ID: id}
	err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT status, mode, whole, channels_waiting, user_id_hash FROM erasure_requests
		WHERE app_id = $1 AND id = $2`, appID, id).Scan(&r.Status, &r.Mode, &r.Whole, &r.Waiting, &r.UserHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("erasure request %s does not exist", id)
	}
	return r, err
}

// Waiting returns the open requests that wait for a channel, or for a user hold when cid is empty and hash is set.
func Waiting(ctx context.Context, appID uuid.UUID, cid, hash string) ([]*Request, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id, status, mode, whole, channels_waiting, user_id_hash FROM erasure_requests
		WHERE app_id = $1 AND status <> 'done' AND (($2 <> '' AND $2 = ANY(channels_waiting) AND NOT whole) OR ($3 <> '' AND user_id_hash = $3 AND whole)
			OR ($2 = '' AND $3 = '' AND status = 'erasing'))
		ORDER BY at`, appID, cid, hash)
	if err != nil {
		return nil, fmt.Errorf("load erasure requests: %w", err)
	}
	defer rows.Close()
	var out []*Request
	for rows.Next() {
		r := &Request{}
		if err := rows.Scan(&r.ID, &r.Status, &r.Mode, &r.Whole, &r.Waiting, &r.UserHash); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Close marks a request done: a user hold request whose delete ran again under a new request.
func Close(ctx context.Context, appID, id uuid.UUID) error {
	_, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE erasure_requests SET status = 'done', done_at = now() WHERE app_id = $1 AND id = $2`,
		appID, id)
	return err
}

// List returns the erasure requests of the app of the transaction, newest first.
func List(ctx context.Context, appID uuid.UUID, limit int) ([]*Request, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id, status, mode, whole, channels_waiting, user_id_hash FROM erasure_requests
		WHERE app_id = $1 ORDER BY at DESC LIMIT $2`, appID, limit)
	if err != nil {
		return nil, fmt.Errorf("list erasure requests: %w", err)
	}
	defer rows.Close()
	var out []*Request
	for rows.Next() {
		r := &Request{}
		if err := rows.Scan(&r.ID, &r.Status, &r.Mode, &r.Whole, &r.Waiting, &r.UserHash); err != nil {
			return nil, err
		}
		slices.Sort(r.Waiting)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ProfileLine returns the first line of a user export: the user's own profile (§16).
func ProfileLine(ctx context.Context, appID uuid.UUID, user ids.UserID) ([]byte, error) {
	u, err := users.Get(ctx, appID, user)
	if err != nil {
		return nil, err
	}
	custom := json.RawMessage(u.Custom.Object().Raw)
	if len(custom) == 0 {
		custom = json.RawMessage("{}")
	}
	return json.Marshal(map[string]any{"type": "profile", "profile": map[string]any{
		"id": string(user), "name": u.Name, "image": u.Image, "email": u.Email, "role": u.Role, "locale": u.Locale,
		"custom": custom, "created_at": u.CreatedAt().UTC().Format(time.RFC3339), "legal_hold": u.LegalHold}})
}
