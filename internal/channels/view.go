package channels

import (
	"context"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/users"
)

// View builds the disclosure input of a channel.
func View(ch *Channel) *disclosure.ChannelView {
	v := &disclosure.ChannelView{CID: ch.CID(), Stage: ch.PolicyStage}
	if ch.PolicyVersionID != nil {
		v.Policy = &disclosure.Policy{}
	}
	return v
}

// Profiles loads the resolver inputs of users. A user that no longer exists renders as deleted.
func Profiles(ctx context.Context, appID uuid.UUID, list []ids.UserID) (map[ids.UserID]disclosure.Profile, error) {
	found, err := users.GetMany(ctx, appID, list)
	if err != nil {
		return nil, err
	}
	online, err := users.Online(ctx, appID, list)
	if err != nil {
		return nil, err
	}
	out := make(map[ids.UserID]disclosure.Profile, len(list))
	for _, id := range list {
		u := found[id]
		if u == nil {
			out[id] = disclosure.Profile{UserID: id, Deleted: true}
			continue
		}
		p := profileOf(u)
		p.Online = online[id]
		p.Presence = true
		out[id] = p
	}
	return out, nil
}

func profileOf(u *users.User) disclosure.Profile {
	return disclosure.Profile{UserID: ids.UserID(u.ID().ID), Name: u.Name, Image: u.Image, Role: u.Role,
		Custom: u.Custom.Object().Raw, LastSeen: u.LastActiveAt}
}

// Profile returns the resolver input of one user.
func Profile(u *users.User) disclosure.Profile { return profileOf(u) }
