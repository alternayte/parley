package channels

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/records"
)

// recorder names people as the rows of one channel do, and appends the record rows of its changes (§10.1). In a
// standard channel it passes user IDs through and appends nothing. In a record channel every person is a record
// subject (D-22): event refs, audit rows and party history hold subject IDs.
type recorder struct {
	ctx   context.Context
	keys  *apps.Keyring
	appID uuid.UUID
	ch    *Channel
}

func newRecorder(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, ch *Channel) recorder {
	return recorder{ctx: ctx, keys: keys, appID: appID, ch: ch}
}

// ref returns how the rows of the channel name a user. An empty user stays empty in a standard channel.
func (r recorder) ref(u ids.UserID) (string, error) {
	if !r.ch.Record {
		return string(u), nil
	}
	return records.SubjectOf(r.ctx, r.keys, r.appID, r.ch.ID().CID, u)
}

// actor maps an audit actor ("user:<id>", "server", "dashboard:<email>") to the form of the channel's rows.
func (r recorder) actor(a string) (string, error) {
	if !r.ch.Record {
		return a, nil
	}
	if id, ok := strings.CutPrefix(a, "user:"); ok {
		s, err := r.ref(ids.UserID(id))
		return "user:" + s, err
	}
	return a, nil
}

// subject is the record subject of an actor: the user's subject, or the system subject for server and dashboard
// actions.
func (r recorder) subject(a string) (string, error) {
	if id, ok := strings.CutPrefix(a, "user:"); ok {
		return r.ref(ids.UserID(id))
	}
	return records.System, nil
}

// actorAndSubject returns actor (an audit actor) in the form of the channel's rows, and its record subject.
func (r recorder) actorAndSubject(a string) (string, string, error) {
	mapped, err := r.actor(a)
	if err != nil {
		return "", "", err
	}
	subject, err := r.subject(a)
	return mapped, subject, err
}

// append adds a record row in a record channel.
func (r recorder) append(row records.Row) error {
	if !r.ch.Record {
		return nil
	}
	_, err := records.Append(r.ctx, r.keys, r.appID, r.ch.ID().CID, row)
	return err
}
