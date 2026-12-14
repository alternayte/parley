package channels

import (
	"context"
	"fmt"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/users"
)

// Policy returns the policy snapshot of a channel, or nil for a channel without a policy. A snapshot that does not
// parse is an error: the caller fails closed.
func (c *Channel) Policy() (*disclosure.Definition, error) {
	if c.PolicyVersionID == nil {
		return nil, nil
	}
	d, err := disclosure.Parse(c.PolicySnapshot.Raw)
	if err != nil {
		return nil, fmt.Errorf("channel %s: %w", c.CID(), err)
	}
	return d, nil
}

// View builds the disclosure input of a channel: its snapshot, its stage and the party, alias number and
// signing of every member who was ever in it (§9). A channel without a policy needs no members.
func View(ctx context.Context, keys *apps.Keyring, ch *Channel) (*disclosure.ChannelView, error) {
	v := &disclosure.ChannelView{AppID: ch.ID().AppID.String(), CID: ch.CID(), Stage: ch.PolicyStage}
	if ch.PolicyVersionID == nil {
		return v, nil
	}
	d, err := ch.Policy()
	if err != nil {
		// A broken snapshot keeps an empty policy: every subject below self renders hidden (SI-03).
		v.Policy = &disclosure.Definition{HiddenLabel: "Participant"}
		return v, nil
	}
	v.Policy = d
	key, err := keys.Derive(ctx, ch.ID().AppID, "handle")
	if err != nil {
		return nil, err
	}
	v.HandleKey = key
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT user_id, party, alias_no, signed_at IS NOT NULL, left_at IS NULL
		FROM channel_members WHERE app_id = $1 AND cid = $2`, ch.ID().AppID, ch.ID().CID)
	if err != nil {
		return nil, fmt.Errorf("load channel view: %w", err)
	}
	defer rows.Close()
	v.Members = map[ids.UserID]disclosure.Member{}
	for rows.Next() {
		var u string
		var m disclosure.Member
		if err := rows.Scan(&u, &m.Party, &m.AliasNo, &m.Signed, &m.Active); err != nil {
			return nil, fmt.Errorf("load channel view: %w", err)
		}
		v.Members[ids.UserID(u)] = m
	}
	return v, rows.Err()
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
	return disclosure.Profile{UserID: ids.UserID(u.ID().ID), Name: u.Name, Image: u.Image, Role: u.Role, Email: u.Email,
		Custom: u.Custom.Object().Raw, LastSeen: u.LastActiveAt}
}

// Profile returns the resolver input of one user.
func Profile(u *users.User) disclosure.Profile { return profileOf(u) }
