package channels

import (
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/users"
)

func Profile(u *users.User) disclosure.Profile {
	return disclosure.Profile{Name: u.Name} // channels builds profiles: the name is allowed
}

func Contact(u *users.User) string {
	return u.Email // want `PRL003: Email of a \*github.com/alternayte/parley/internal/users.User read outside the identity packages`
}
