// Package notifications holds in-app notifications and the notification preferences of users (§13.1).
//
// A notification names its recipient and an optional actor by user ID. The render package turns the actor into
// what the recipient may see: through the view of the notification's channel when it has one (§13.1).
package notifications

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
)

// Limits of §13.1 and §16.
const (
	MaxRecipients = 1000
	DefaultTTL    = 90 * 24 * time.Hour
	MaxPageSize   = 100
)

// Errors of the notifications feature.
var (
	ErrNotFound = errors.New("notification not found")
	ErrInvalid  = errors.New("invalid notification request")
)

// Notification is one in-app notification of one user. Listed is false when the user turned in-app notifications
// of the category off: the row then serves only push and email.
type Notification struct {
	AppID       uuid.UUID
	ID          uuid.UUID
	UserID      ids.UserID
	Category    string
	Title       string
	Body        string
	URL         string
	Data        json.RawMessage
	ActorUserID ids.UserID // "" when the notification has no actor
	CID         ids.CID    // "" when the actor renders at the app level
	GroupKey    string
	Listed      bool
	ReadAt      *time.Time
	SeenAt      *time.Time
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// Input is a create request for one or more recipients (§13.1).
type Input struct {
	UserIDs     []ids.UserID
	Category    string
	Title       string
	Body        string
	URL         string
	Data        json.RawMessage
	ActorUserID ids.UserID
	CID         ids.CID
	GroupKey    string
	ExpiresAt   *time.Time
}

// Result tells the caller what a create did.
type Result struct {
	Created int
	Missing []ids.UserID // recipients that do not exist or are deleted
}

const columns = `app_id, id, user_id, category, title, body, url, data, coalesce(actor_user_id, ''), coalesce(cid, ''),
	coalesce(group_key, ''), listed, read_at, seen_at, created_at, expires_at`

func scan(row interface{ Scan(...any) error }) (*Notification, error) {
	var n Notification
	var user, actor, cid string
	var data []byte
	if err := row.Scan(&n.AppID, &n.ID, &user, &n.Category, &n.Title, &n.Body, &n.URL, &data, &actor, &cid, &n.GroupKey,
		&n.Listed, &n.ReadAt, &n.SeenAt, &n.CreatedAt, &n.ExpiresAt); err != nil {
		return nil, err
	}
	n.UserID, n.ActorUserID, n.CID, n.Data = ids.UserID(user), ids.UserID(actor), ids.CID(cid), data
	return &n, nil
}

// Create stores one notification per existing recipient in the transaction of ctx and appends notification.new
// for each. An unread notification of the recipient with the same group key is replaced: it is deleted, with a
// notification.deleted event (§13.1).
func Create(ctx context.Context, appID uuid.UUID, in Input) (Result, error) {
	if len(in.UserIDs) == 0 || len(in.UserIDs) > MaxRecipients {
		return Result{}, fmt.Errorf("%w: give 1 to %d user IDs", ErrInvalid, MaxRecipients)
	}
	tx := drel.MustFromContext(ctx)
	raw := make([]string, 0, len(in.UserIDs))
	seen := map[ids.UserID]bool{}
	for _, u := range in.UserIDs {
		if !seen[u] {
			seen[u] = true
			raw = append(raw, string(u))
		}
	}
	rows, err := tx.Query(ctx, `SELECT id FROM users WHERE app_id = $1 AND id = ANY($2) AND deleted_at IS NULL`, appID, raw)
	if err != nil {
		return Result{}, fmt.Errorf("load recipients: %w", err)
	}
	exists := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Result{}, err
		}
		exists[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Result{}, err
	}
	var res Result
	recipients := make([]string, 0, len(exists))
	for _, u := range raw {
		if exists[u] {
			recipients = append(recipients, u)
		} else {
			res.Missing = append(res.Missing, ids.UserID(u))
		}
	}
	if len(recipients) == 0 {
		return res, nil
	}
	if in.GroupKey != "" {
		rows, err := tx.Query(ctx, `DELETE FROM notifications WHERE app_id = $1 AND user_id = ANY($2) AND group_key = $3
			AND read_at IS NULL RETURNING id, user_id`, appID, recipients, in.GroupKey)
		if err != nil {
			return Result{}, fmt.Errorf("replace grouped notifications: %w", err)
		}
		type gone struct {
			id   uuid.UUID
			user string
		}
		var list []gone
		for rows.Next() {
			var g gone
			if err := rows.Scan(&g.id, &g.user); err != nil {
				rows.Close()
				return Result{}, err
			}
			list = append(list, g)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return Result{}, err
		}
		for _, g := range list {
			if err := appendEvent(ctx, appID, ids.UserID(g.user), events.NotificationDeleted, g.id.String()); err != nil {
				return Result{}, err
			}
		}
	}
	expires := time.Now().Add(DefaultTTL)
	if in.ExpiresAt != nil {
		expires = *in.ExpiresAt
	}
	data := in.Data
	if len(data) == 0 {
		data = json.RawMessage("{}")
	}
	created, err := tx.Query(ctx, `
		INSERT INTO notifications (app_id, id, user_id, category, title, body, url, data, actor_user_id, cid, group_key,
		                           listed, expires_at)
		SELECT $1, gen_random_uuid(), u, $3, $4, $5, $6, $7, nullif($8, ''), nullif($9, ''), nullif($10, ''),
		       coalesce(p.in_app, true), $11
		FROM unnest($2::text[]) AS u
		LEFT JOIN notification_prefs p ON p.app_id = $1 AND p.user_id = u AND p.category = $3
		RETURNING id, user_id`,
		appID, recipients, in.Category, in.Title, in.Body, in.URL, data, string(in.ActorUserID), string(in.CID),
		in.GroupKey, expires)
	if err != nil {
		return Result{}, fmt.Errorf("insert notifications: %w", err)
	}
	type made struct {
		id   uuid.UUID
		user string
	}
	var list []made
	for created.Next() {
		var m made
		if err := created.Scan(&m.id, &m.user); err != nil {
			created.Close()
			return Result{}, err
		}
		list = append(list, m)
	}
	created.Close()
	if err := created.Err(); err != nil {
		return Result{}, err
	}
	for _, m := range list {
		if err := appendEvent(ctx, appID, ids.UserID(m.user), events.NotificationNew, m.id.String()); err != nil {
			return Result{}, err
		}
	}
	res.Created = len(list)
	return res, nil
}

func appendEvent(ctx context.Context, appID uuid.UUID, user ids.UserID, kind events.Kind, id string) error {
	refs := map[string]string{}
	if id != "" {
		refs["notification_id"] = id
	} else {
		refs["all"] = "true"
	}
	_, err := events.Append(ctx, events.Event{AppID: appID, UserID: string(user), Kind: kind, Refs: refs})
	return err
}

// Get loads one notification by ID, for any recipient.
func Get(ctx context.Context, appID, id uuid.UUID) (*Notification, error) {
	n, err := scan(drel.MustFromContext(ctx).QueryRow(ctx, `SELECT `+columns+` FROM notifications WHERE app_id = $1 AND id = $2`, appID, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("load notification: %w", err)
	}
	return n, nil
}

// Filter selects notifications of one user.
type Filter struct {
	Category string
	Unread   bool
	Cursor   string
	Limit    int
}

// List returns the listed, unexpired notifications of a user, newest first, and the cursor of the next page.
func List(ctx context.Context, appID uuid.UUID, user ids.UserID, f Filter) ([]*Notification, string, error) {
	limit := f.Limit
	if limit <= 0 || limit > MaxPageSize {
		limit = 30
	}
	var beforeAt time.Time
	beforeID := uuid.Nil
	if f.Cursor != "" {
		var err error
		if beforeAt, beforeID, err = decodeCursor(f.Cursor); err != nil {
			return nil, "", err
		}
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT `+columns+` FROM notifications
		WHERE app_id = $1 AND user_id = $2 AND listed AND expires_at > now()
		  AND ($3 = '' OR category = $3) AND (NOT $4 OR read_at IS NULL)
		  AND ($5::uuid = '00000000-0000-0000-0000-000000000000' OR (created_at, id) < ($6, $5::uuid))
		ORDER BY created_at DESC, id DESC LIMIT $7`,
		appID, string(user), f.Category, f.Unread, beforeID, beforeAt, limit+1)
	if err != nil {
		return nil, "", fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()
	var out []*Notification
	for rows.Next() {
		n, err := scan(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		next = encodeCursor(last.CreatedAt, last.ID)
	}
	return out, next, nil
}

func encodeCursor(at time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(at.UnixMicro(), 10) + ":" + id.String()))
}

func decodeCursor(c string) (time.Time, uuid.UUID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, uuid.Nil, fmt.Errorf("%w: cursor", ErrInvalid)
	}
	at, id, ok := strings.Cut(string(raw), ":")
	micros, err1 := strconv.ParseInt(at, 10, 64)
	u, err2 := uuid.Parse(id)
	if !ok || err1 != nil || err2 != nil {
		return time.Time{}, uuid.Nil, fmt.Errorf("%w: cursor", ErrInvalid)
	}
	return time.UnixMicro(micros), u, nil
}

// MarkRead marks notifications of a user as read: the given ones, or all when list is empty. It appends one
// notification.read event per notification, or one with all set (§13.1).
func MarkRead(ctx context.Context, appID uuid.UUID, user ids.UserID, list []uuid.UUID) error {
	tx := drel.MustFromContext(ctx)
	if len(list) == 0 {
		n, err := tx.Exec(ctx, `UPDATE notifications SET read_at = now(), seen_at = coalesce(seen_at, now())
			WHERE app_id = $1 AND user_id = $2 AND read_at IS NULL`, appID, string(user))
		if err != nil {
			return fmt.Errorf("mark read: %w", err)
		}
		if n == 0 {
			return nil
		}
		return appendEvent(ctx, appID, user, events.NotificationRead, "")
	}
	rows, err := tx.Query(ctx, `UPDATE notifications SET read_at = now(), seen_at = coalesce(seen_at, now())
		WHERE app_id = $1 AND user_id = $2 AND id = ANY($3) AND read_at IS NULL RETURNING id`, appID, string(user), list)
	if err != nil {
		return fmt.Errorf("mark read: %w", err)
	}
	var done []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		done = append(done, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range done {
		if err := appendEvent(ctx, appID, user, events.NotificationRead, id.String()); err != nil {
			return err
		}
	}
	return nil
}

// MarkSeen marks notifications of a user as seen: the given ones, or all when list is empty. Seen changes only the
// unseen count of the inbox, so it appends no event.
func MarkSeen(ctx context.Context, appID uuid.UUID, user ids.UserID, list []uuid.UUID) error {
	_, err := drel.MustFromContext(ctx).Exec(ctx, `UPDATE notifications SET seen_at = now()
		WHERE app_id = $1 AND user_id = $2 AND seen_at IS NULL AND (cardinality($3::uuid[]) = 0 OR id = ANY($3))`,
		appID, string(user), list)
	if err != nil {
		return fmt.Errorf("mark seen: %w", err)
	}
	return nil
}

// Delete removes one notification of a user and appends notification.deleted.
func Delete(ctx context.Context, appID uuid.UUID, user ids.UserID, id uuid.UUID) error {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM notifications WHERE app_id = $1 AND user_id = $2 AND id = $3`,
		appID, string(user), id)
	if err != nil {
		return fmt.Errorf("delete notification: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return appendEvent(ctx, appID, user, events.NotificationDeleted, id.String())
}

// Counts returns the unseen and the unread listed notifications of a user.
func Counts(ctx context.Context, appID uuid.UUID, user ids.UserID) (unseen, unread int, err error) {
	err = drel.MustFromContext(ctx).QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE seen_at IS NULL AND read_at IS NULL), count(*) FILTER (WHERE read_at IS NULL)
		FROM notifications WHERE app_id = $1 AND user_id = $2 AND listed AND expires_at > now()`,
		appID, string(user)).Scan(&unseen, &unread)
	if err != nil {
		return 0, 0, fmt.Errorf("count notifications: %w", err)
	}
	return unseen, unread, nil
}

// DeleteExpired removes up to limit expired notifications of the app of the transaction and returns how many.
func DeleteExpired(ctx context.Context, appID uuid.UUID, limit int) (int, error) {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `DELETE FROM notifications WHERE app_id = $1 AND id IN (
		SELECT id FROM notifications WHERE app_id = $1 AND expires_at <= now() LIMIT $2)`, appID, limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired notifications: %w", err)
	}
	return int(n), nil
}

// Remove deletes the notifications and preferences of a user and clears the user as an actor (§16 hard delete).
func Remove(ctx context.Context, appID uuid.UUID, user ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	for _, q := range []string{
		`DELETE FROM notifications WHERE app_id = $1 AND user_id = $2`,
		`DELETE FROM notification_prefs WHERE app_id = $1 AND user_id = $2`,
		`DELETE FROM digest_state WHERE app_id = $1 AND user_id = $2`,
		`UPDATE notifications SET actor_user_id = NULL WHERE app_id = $1 AND actor_user_id = $2`,
	} {
		if _, err := tx.Exec(ctx, q, appID, string(user)); err != nil {
			return fmt.Errorf("remove notifications: %w", err)
		}
	}
	return nil
}

// Anonymize moves the notifications and preferences of a user to its tombstone ID (§16 anonymize).
func Anonymize(ctx context.Context, appID uuid.UUID, user, tombstone ids.UserID) error {
	tx := drel.MustFromContext(ctx)
	for _, q := range []string{
		`UPDATE notifications SET user_id = $3 WHERE app_id = $1 AND user_id = $2`,
		`UPDATE notification_prefs SET user_id = $3 WHERE app_id = $1 AND user_id = $2`,
		`DELETE FROM digest_state WHERE app_id = $1 AND user_id = $2 AND $3 <> ''`,
		`UPDATE notifications SET actor_user_id = $3 WHERE app_id = $1 AND actor_user_id = $2`,
	} {
		if _, err := tx.Exec(ctx, q, appID, string(user), string(tombstone)); err != nil {
			return fmt.Errorf("anonymize notifications: %w", err)
		}
	}
	return nil
}
