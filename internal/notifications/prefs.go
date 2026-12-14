package notifications

import (
	"context"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

// CategoryMessages is the preference category of chat messages: its push flag turns message pushes off, and its
// email flag turns email digests off. Notifications use their own categories.
const CategoryMessages = "messages"

// Pref is the delivery choice of one user for one category (§13.1). A category without a stored row has every
// channel on.
type Pref struct {
	Category string
	InApp    bool
	Push     bool
	Email    bool
}

// Prefs returns the stored preferences of a user, by category.
func Prefs(ctx context.Context, appID uuid.UUID, user ids.UserID) ([]Pref, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT category, in_app, push, email FROM notification_prefs
		WHERE app_id = $1 AND user_id = $2 ORDER BY category`, appID, string(user))
	if err != nil {
		return nil, fmt.Errorf("load preferences: %w", err)
	}
	defer rows.Close()
	out := []Pref{}
	for rows.Next() {
		var p Pref
		if err := rows.Scan(&p.Category, &p.InApp, &p.Push, &p.Email); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PrefOf returns the preference of a user for one category, with every channel on when none is stored.
func PrefOf(ctx context.Context, appID uuid.UUID, user ids.UserID, category string) (Pref, error) {
	p := Pref{Category: category, InApp: true, Push: true, Email: true}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT in_app, push, email FROM notification_prefs
		WHERE app_id = $1 AND user_id = $2 AND category = $3`, appID, string(user), category)
	if err != nil {
		return p, fmt.Errorf("load preference: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&p.InApp, &p.Push, &p.Email); err != nil {
			return p, err
		}
	}
	return p, rows.Err()
}

// SetPrefs stores the given preferences of a user. Categories that the list does not name keep their state.
func SetPrefs(ctx context.Context, appID uuid.UUID, user ids.UserID, list []Pref) error {
	tx := drel.MustFromContext(ctx)
	for _, p := range list {
		if p.Category == "" {
			return fmt.Errorf("%w: a preference needs a category", ErrInvalid)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO notification_prefs (app_id, user_id, category, in_app, push, email)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (app_id, user_id, category) DO UPDATE SET in_app = $4, push = $5, email = $6, updated_at = now()`,
			appID, string(user), p.Category, p.InApp, p.Push, p.Email); err != nil {
			return fmt.Errorf("store preference: %w", err)
		}
	}
	return nil
}

// Off returns the users among list who turned one delivery channel (push or email) off for a category.
func Off(ctx context.Context, appID uuid.UUID, list []ids.UserID, category, channel string) (map[ids.UserID]bool, error) {
	out := map[ids.UserID]bool{}
	if len(list) == 0 {
		return out, nil
	}
	col := map[string]string{"push": "push", "email": "email", "in_app": "in_app"}[channel]
	if col == "" {
		return nil, fmt.Errorf("%w: delivery channel %q", ErrInvalid, channel)
	}
	raw := make([]string, len(list))
	for i, u := range list {
		raw[i] = string(u)
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT user_id FROM notification_prefs
		WHERE app_id = $1 AND category = $2 AND user_id = ANY($3) AND NOT `+col, appID, category, raw)
	if err != nil {
		return nil, fmt.Errorf("load preferences: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[ids.UserID(u)] = true
	}
	return out, rows.Err()
}
