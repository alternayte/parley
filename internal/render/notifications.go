package render

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/notifications"
)

// Notification is an in-app notification as its recipient sees it (§13.1).
type Notification struct {
	ID        string                     `json:"id"`
	Category  string                     `json:"category"`
	Title     string                     `json:"title"`
	Body      string                     `json:"body"`
	URL       string                     `json:"url,omitempty"`
	Data      json.RawMessage            `json:"data" parley:"opaque"`
	Actor     *disclosure.ParticipantRef `json:"actor,omitempty" doc:"Through the view of cid when the notification has one, else at full"`
	CID       string                     `json:"cid,omitempty"`
	GroupKey  string                     `json:"group_key,omitempty"`
	ReadAt    *time.Time                 `json:"read_at,omitempty"`
	SeenAt    *time.Time                 `json:"seen_at,omitempty"`
	CreatedAt time.Time                  `json:"created_at"`
	ExpiresAt time.Time                  `json:"expires_at"`
}

func (Notification) parleyPayload() {}

// Notifications renders notifications for one viewer. The actor of a notification with a channel resolves through
// that channel's view; a channel that no longer exists renders the actor hidden (SI-03).
func Notifications(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, v Viewer, list []*notifications.Notification) ([]Notification, error) {
	people := map[ids.CID][]ids.UserID{}
	for _, n := range list {
		if n.ActorUserID != "" {
			people[n.CID] = append(people[n.CID], n.ActorUserID)
		}
	}
	sets := map[ids.CID]*Set{}
	var app map[ids.UserID]disclosure.Profile
	for cid, us := range people {
		if cid == "" {
			var err error
			if app, err = channels.Profiles(ctx, appID, us); err != nil {
				return nil, err
			}
			continue
		}
		ch, err := channels.Get(ctx, appID, cid)
		if errors.Is(err, channels.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if sets[cid], err = Load(ctx, keys, appID, ch, us); err != nil {
			return nil, err
		}
	}
	out := make([]Notification, 0, len(list))
	for _, n := range list {
		r := Notification{ID: n.ID.String(), Category: n.Category, Title: n.Title, Body: n.Body, URL: n.URL, Data: n.Data,
			CID: string(n.CID), GroupKey: n.GroupKey, ReadAt: n.ReadAt, SeenAt: n.SeenAt, CreatedAt: n.CreatedAt,
			ExpiresAt: n.ExpiresAt}
		if len(r.Data) == 0 {
			r.Data = json.RawMessage("{}")
		}
		if n.ActorUserID != "" {
			var ref disclosure.ParticipantRef
			switch set := sets[n.CID]; {
			case n.CID == "":
				p, ok := app[n.ActorUserID]
				if !ok {
					p = disclosure.Profile{UserID: n.ActorUserID, Deleted: true}
				}
				ref = AppRef(p)
			case set == nil:
				ref = disclosure.HiddenRef("")
			default:
				ref = set.Ref(v, n.ActorUserID)
			}
			r.Actor = &ref
		}
		out = append(out, r)
	}
	return out, nil
}
