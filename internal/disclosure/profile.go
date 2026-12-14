package disclosure

import (
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/users"
)

// FromUser returns the resolver input of a stored user. It is the one place that copies identity fields out of
// users.User for rendering (PRL003).
func FromUser(u *users.User) Profile {
	return Profile{UserID: ids.UserID(u.ID().ID), Name: u.Name, Image: u.Image, Role: u.Role, Email: u.Email,
		Custom: u.Custom.Object().Raw, LastSeen: u.LastActiveAt}
}

// AppEmail returns the email of a user for an app-scoped caller: a server token or the dashboard. It never goes
// into a channel payload.
func AppEmail(p Profile) string { return p.Email }
