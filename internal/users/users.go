// Package users holds users, their profiles and their token revocation times.
package users

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
)

// Roles of a user in an app (§6.3).
const (
	RoleUser      = "user"
	RoleModerator = "moderator"
	RoleAdmin     = "admin"
)

// Limits of user fields.
const (
	MaxBatch       = 100
	MaxCustomBytes = 5 * 1024
	maxName        = 255
	maxImage       = 2048
)

// Errors of the users feature.
var (
	ErrNotFound    = errors.New("user not found")
	ErrInvalid     = errors.New("invalid user")
	ErrDeactivated = errors.New("user is deactivated")
	ErrTooMany     = errors.New("a batch holds at most 100 users")
)

// Input holds the fields of an upsert. A nil pointer leaves the field as it is on a partial update.
type Input struct {
	ID        string
	Name      *string
	Image     *string
	Role      *string
	Custom    json.RawMessage
	Email     *string
	Locale    *string
	Invisible *bool
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// ValidateCustom checks a custom object (≤ 5 KB, a JSON object).
func ValidateCustom(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > MaxCustomBytes {
		return invalid("custom is larger than 5 KB")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return invalid("custom must be a JSON object")
	}
	return nil
}

func (in Input) validate() error {
	if _, err := ids.ParseUserID(in.ID); err != nil {
		return invalid("id must have 1 to 255 characters")
	}
	if in.Name != nil && utf8.RuneCountInString(*in.Name) > maxName {
		return invalid("name has more than %d characters", maxName)
	}
	if in.Image != nil && len(*in.Image) > maxImage {
		return invalid("image is longer than %d bytes", maxImage)
	}
	if in.Role != nil && !slices.Contains([]string{RoleUser, RoleModerator, RoleAdmin}, *in.Role) {
		return invalid("role must be user, moderator or admin")
	}
	if in.Email != nil && *in.Email != "" {
		if a, err := mail.ParseAddress(*in.Email); err != nil || a.Address != *in.Email {
			return invalid("email is not a valid address")
		}
	}
	if in.Locale != nil && len(*in.Locale) > 35 {
		return invalid("locale is longer than 35 characters")
	}
	return ValidateCustom(in.Custom)
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Upsert creates or replaces users (REQ-CHAT-001). Fields not given are reset to their defaults.
// It runs in the app transaction of ctx.
func Upsert(ctx context.Context, appID uuid.UUID, in []Input) ([]*User, error) {
	if len(in) == 0 || len(in) > MaxBatch {
		return nil, ErrTooMany
	}
	seen := map[string]bool{}
	for _, u := range in {
		if err := u.validate(); err != nil {
			return nil, err
		}
		if seen[u.ID] {
			return nil, invalid("the batch holds user %q two times", u.ID)
		}
		seen[u.ID] = true
	}
	tx := drel.MustFromContext(ctx)
	out := make([]*User, 0, len(in))
	for _, u := range in {
		role := str(u.Role)
		if role == "" {
			role = RoleUser
		}
		custom := db.JSON{Raw: u.Custom}.Object()
		invisible := u.Invisible != nil && *u.Invisible
		var existed bool
		var wasInvisible *bool
		err := tx.QueryRow(ctx, `
			WITH old AS (SELECT invisible FROM users WHERE app_id = $1 AND id = $2)
			INSERT INTO users (app_id, id, name, image, role, custom, email, locale, invisible, legal_hold)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, false)
			ON CONFLICT (app_id, id) DO UPDATE SET
				name = EXCLUDED.name, image = EXCLUDED.image, role = EXCLUDED.role, custom = EXCLUDED.custom,
				email = EXCLUDED.email, locale = EXCLUDED.locale, invisible = EXCLUDED.invisible, updated_at = now()
			WHERE users.deleted_at IS NULL
			RETURNING (xmax <> 0), (SELECT invisible FROM old)`,
			appID, u.ID, str(u.Name), str(u.Image), role, custom.Raw, str(u.Email), str(u.Locale), invisible).Scan(&existed, &wasInvisible)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, invalid("user %q is deleted", u.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("upsert user: %w", err)
		}
		if existed {
			if _, err := events.Append(ctx, events.Event{AppID: appID, UserID: u.ID, Kind: events.UserUpdated}); err != nil {
				return nil, err
			}
			if wasInvisible != nil && *wasInvisible != invisible {
				if err := presenceOnVisibility(ctx, appID, ids.UserID(u.ID), invisible); err != nil {
					return nil, err
				}
			}
		}
		got, err := Get(ctx, appID, ids.UserID(u.ID))
		if err != nil {
			return nil, err
		}
		out = append(out, got)
	}
	return out, nil
}

// Update changes only the given fields of one user.
func Update(ctx context.Context, appID uuid.UUID, in Input) (*User, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	u, err := drel.NewTxRepository(drel.MustFromContext(ctx), UserMeta).
		Where(drel.And(Users.AppID.Eq(appID), Users.ID.Eq(in.ID), Users.DeletedAt.IsNull())).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load user: %w", err)
	}
	if u == nil {
		return nil, ErrNotFound
	}
	if in.Name != nil {
		u.Name = *in.Name
	}
	if in.Image != nil {
		u.Image = *in.Image
	}
	if in.Role != nil {
		u.Role = *in.Role
	}
	if len(in.Custom) > 0 {
		u.Custom = db.JSON{Raw: in.Custom}.Object()
	}
	if in.Email != nil {
		u.Email = *in.Email
	}
	if in.Locale != nil {
		u.Locale = *in.Locale
	}
	visibility := in.Invisible != nil && *in.Invisible != u.Invisible
	if in.Invisible != nil {
		u.Invisible = *in.Invisible
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, UserID: in.ID, Kind: events.UserUpdated}); err != nil {
		return nil, err
	}
	if visibility {
		if err := presenceOnVisibility(ctx, appID, ids.UserID(in.ID), u.Invisible); err != nil {
			return nil, err
		}
	}
	return u, nil
}

// Get returns a user that is not deleted.
func Get(ctx context.Context, appID uuid.UUID, id ids.UserID) (*User, error) {
	u, err := drel.NewTxRepository(drel.MustFromContext(ctx), UserMeta).AsNoTracking().
		Where(drel.And(Users.AppID.Eq(appID), Users.ID.Eq(string(id)), Users.DeletedAt.IsNull())).FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load user: %w", err)
	}
	if u == nil {
		return nil, ErrNotFound
	}
	return u, nil
}

// GetMany returns the users that exist among ids, keyed by ID.
func GetMany(ctx context.Context, appID uuid.UUID, list []ids.UserID) (map[ids.UserID]*User, error) {
	raw := make([]string, len(list))
	for i, v := range list {
		raw[i] = string(v)
	}
	rows, err := drel.NewTxRepository(drel.MustFromContext(ctx), UserMeta).AsNoTracking().
		Where(drel.And(Users.AppID.Eq(appID), Users.ID.In(raw...), Users.DeletedAt.IsNull())).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load users: %w", err)
	}
	out := make(map[ids.UserID]*User, len(rows))
	for _, r := range rows {
		out[ids.UserID(r.ID().ID)] = r
	}
	return out, nil
}

func setTime(ctx context.Context, appID uuid.UUID, id ids.UserID, column string, value *time.Time) (*User, error) {
	n, err := drel.MustFromContext(ctx).Exec(ctx,
		`UPDATE users SET `+column+` = $3, updated_at = now() WHERE app_id = $1 AND id = $2 AND deleted_at IS NULL`,
		appID, string(id), value)
	if err != nil {
		return nil, fmt.Errorf("update user: %w", err)
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	return Get(ctx, appID, id)
}

// Deactivate stops a user from using the app until Reactivate.
func Deactivate(ctx context.Context, appID uuid.UUID, id ids.UserID) (*User, error) {
	now := time.Now().UTC()
	u, err := setTime(ctx, appID, id, "deactivated_at", &now)
	if err != nil {
		return nil, err
	}
	_, err = events.Append(ctx, events.Event{AppID: appID, UserID: string(id), Kind: events.UserUpdated})
	return u, err
}

// Reactivate restores a deactivated user.
func Reactivate(ctx context.Context, appID uuid.UUID, id ids.UserID) (*User, error) {
	u, err := setTime(ctx, appID, id, "deactivated_at", nil)
	if err != nil {
		return nil, err
	}
	_, err = events.Append(ctx, events.Event{AppID: appID, UserID: string(id), Kind: events.UserUpdated})
	return u, err
}

// RevokeTokens makes the user's tokens issued before now invalid.
func RevokeTokens(ctx context.Context, appID uuid.UUID, id ids.UserID) (*User, error) {
	now := time.Now().UTC().Truncate(time.Second)
	return setTime(ctx, appID, id, "tokens_revoked_before", &now)
}

// Touch records activity at most once per minute (§7.5).
func Touch(ctx context.Context, appID uuid.UUID, id ids.UserID) error {
	_, err := drel.MustFromContext(ctx).Exec(ctx, `
		UPDATE users SET last_active_at = now()
		WHERE app_id = $1 AND id = $2 AND (last_active_at IS NULL OR last_active_at < now() - interval '1 minute')`,
		appID, string(id))
	if err != nil {
		return fmt.Errorf("touch user: %w", err)
	}
	return nil
}

// List returns users that are not deleted, by ID, after a cursor. query matches the start of the ID or a part of the
// name, without case.
func List(ctx context.Context, appID uuid.UUID, query, after string, limit int) ([]*User, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT id FROM users
		WHERE app_id = $1 AND deleted_at IS NULL AND id > $3
		  AND ($2 = '' OR starts_with(lower(id), lower($2)) OR strpos(lower(name), lower($2)) > 0)
		ORDER BY id LIMIT $4`, appID, query, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	var list []ids.UserID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("list users: %w", err)
		}
		list = append(list, ids.UserID(id))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	found, err := GetMany(ctx, appID, list)
	if err != nil {
		return nil, err
	}
	out := make([]*User, 0, len(list))
	for _, id := range list {
		if u, ok := found[id]; ok {
			out = append(out, u)
		}
	}
	return out, nil
}
