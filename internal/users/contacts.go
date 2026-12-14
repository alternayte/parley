package users

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/ids"
)

// MaxContacts is the largest contact list of one user. It equals the largest channel.
const MaxContacts = 5000

// ErrNotContact means a client named a user outside the creator's contacts.
var ErrNotContact = errors.New("a member is not a contact of the creator")

// SetContacts replaces the contact list of a user. The list is one-way: it says whom the user may start a channel with.
// Every contact must be an existing user of the app.
func SetContacts(ctx context.Context, appID uuid.UUID, user ids.UserID, list []ids.UserID) ([]ids.UserID, error) {
	list = slices.Clone(list)
	slices.Sort(list)
	list = slices.Compact(list)
	if len(list) > MaxContacts {
		return nil, invalid("a contact list holds at most %d users", MaxContacts)
	}
	if slices.Contains(list, user) {
		return nil, invalid("a user cannot be their own contact")
	}
	if _, err := Get(ctx, appID, user); err != nil {
		return nil, err
	}
	found, err := GetMany(ctx, appID, list)
	if err != nil {
		return nil, err
	}
	for _, id := range list {
		if found[id] == nil {
			return nil, invalid("contact %q is not a user of the app", id)
		}
	}
	raw := make([]string, len(list))
	for i, v := range list {
		raw[i] = string(v)
	}
	tx := drel.MustFromContext(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM user_contacts WHERE app_id = $1 AND user_id = $2 AND NOT (contact_id = ANY($3))`,
		appID, string(user), raw); err != nil {
		return nil, fmt.Errorf("remove contacts: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO user_contacts (app_id, user_id, contact_id)
		SELECT $1, $2, unnest($3::text[]) ON CONFLICT DO NOTHING`, appID, string(user), raw); err != nil {
		return nil, fmt.Errorf("add contacts: %w", err)
	}
	return list, nil
}

// Contacts returns the contact list of a user, sorted.
func Contacts(ctx context.Context, appID uuid.UUID, user ids.UserID) ([]ids.UserID, error) {
	if _, err := Get(ctx, appID, user); err != nil {
		return nil, err
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT contact_id FROM user_contacts
		WHERE app_id = $1 AND user_id = $2 ORDER BY contact_id`, appID, string(user))
	if err != nil {
		return nil, fmt.Errorf("load contacts: %w", err)
	}
	defer rows.Close()
	out := []ids.UserID{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("load contacts: %w", err)
		}
		out = append(out, ids.UserID(id))
	}
	return out, rows.Err()
}

// RequireContacts returns ErrNotContact unless every user in others, except the user, is a contact of the user.
func RequireContacts(ctx context.Context, appID uuid.UUID, user ids.UserID, others []ids.UserID) error {
	raw := make([]string, 0, len(others))
	for _, v := range others {
		if v != user {
			raw = append(raw, string(v))
		}
	}
	slices.Sort(raw)
	raw = slices.Compact(raw)
	if len(raw) == 0 {
		return nil
	}
	var n int
	if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT count(*) FROM user_contacts
		WHERE app_id = $1 AND user_id = $2 AND contact_id = ANY($3)`, appID, string(user), raw).Scan(&n); err != nil {
		return fmt.Errorf("check contacts: %w", err)
	}
	if n != len(raw) {
		return ErrNotContact
	}
	return nil
}
