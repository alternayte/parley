package timeline

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/render"
)

// Sync limits (§7.4).
const (
	MaxSyncChannels = 100
	MaxSyncEvents   = 10000
	MaxCursorAge    = 30 * 24 * time.Hour
	syncPage        = 1000
)

// ErrResyncRequired means the cursor is too old or too far behind: the client reloads its channels.
var ErrResyncRequired = errors.New("the cursor is too old or too far behind; reload the channels")

// SyncResult holds the missed events of a viewer, in order, and the cursor for the next sync.
type SyncResult struct {
	Events []render.Event `json:"events" doc:"Missed events in order, rendered for the caller; seq.skip items stand for messages the caller may not see"`
	Cursor string         `json:"cursor" doc:"Give this cursor to the next sync"`
}

func (SyncResult) parleyPayload() {}

// Sync returns the events after cursor in the viewer's channels among cids, and the viewer's own user events (§7.4).
// Run it in a read-only app transaction.
func Sync(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, v render.Viewer, cids []string, cursor string) (*SyncResult, error) {
	if len(cids) > MaxSyncChannels {
		return nil, fmt.Errorf("%w: channel_cids holds at most %d channels", ErrInvalid, MaxSyncChannels)
	}
	c, err := events.DecodeCursor(cursor)
	if err != nil {
		return nil, fmt.Errorf("%w: cursor is not valid", ErrInvalid)
	}
	if time.Since(time.Unix(c.At, 0)) > MaxCursorAge {
		return nil, ErrResyncRequired
	}
	// A cursor from before parley dispatch reset belongs to another snapshot history (a restore or a moved cluster).
	if reset, err := events.ResetAt(ctx); err != nil {
		return nil, err
	} else if !reset.IsZero() && time.Unix(c.At, 0).Before(reset) {
		return nil, ErrResyncRequired
	}
	mine, err := channels.MemberCIDs(ctx, appID, v.UserID, cids)
	if err != nil {
		return nil, err
	}
	out := &SyncResult{Events: []render.Event{}}
	read := 0
	for {
		rows, next, err := events.Read(ctx, c, events.Filter{Partition: -1, AppID: appID, CIDs: mine, UserID: string(v.UserID)}, syncPage)
		if err != nil {
			return nil, err
		}
		read += len(rows)
		if read > MaxSyncEvents {
			return nil, ErrResyncRequired
		}
		for i := 0; i < len(rows); i++ {
			r := rows[i]
			if r.Kind == events.UserPresenceChanged || r.Kind.BackendOnly() {
				continue // the caller's own presence, and webhook-only events (the hub does not send them either)
			}
			// A run of new messages in one channel renders with one read of the channel, messages and people: a
			// client back from a lost node syncs hundreds of them at once.
			if r.Kind == events.MessageNew {
				j := i + 1
				for j < len(rows) && rows[j].Kind == events.MessageNew && rows[j].CID == r.CID && rows[j].AppID == r.AppID {
					j++
				}
				if j-i > 1 {
					got, err := render.NewMessages(ctx, keys, rows[i:j], v.UserID)
					if err != nil {
						return nil, err
					}
					out.Events = append(out.Events, got...)
					i = j - 1
					continue
				}
			}
			got, err := render.Events(ctx, keys, r, []ids.UserID{v.UserID})
			if err != nil {
				return nil, err
			}
			if e, ok := got[v.UserID]; ok {
				out.Events = append(out.Events, e)
			}
		}
		c = next
		if len(rows) < syncPage {
			break
		}
	}
	out.Cursor = c.Encode()
	return out, nil
}
