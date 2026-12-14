package disclosure

import "github.com/alternayte/parley/internal/ids"

type Profile struct {
	UserID ids.UserID
	Name   string
	Email  string
}

type ParticipantRef struct {
	id   string
	name string
}

// The resolver itself may read identity fields and build references.
func Resolve(p Profile) ParticipantRef {
	return ParticipantRef{id: string(p.UserID), name: p.Name + p.Email}
}
