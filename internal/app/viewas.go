package app

import (
	"context"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/records"
)

// AsUser is the view-as parameter of the routes that return channel content (§9.10).
type AsUser struct {
	AsUser string `query:"as_user" maxLength:"255" doc:"With a server token or as a dashboard app admin: render the content as this member sees it. Each use writes an audit row."`
}

// viewAs returns the caller that renders as a member, in the transaction of ctx (§9.10). Only a server caller may
// use as_user (SI-09); the user must be a member of the channel; each use writes an audit row (SI-11). An empty cid
// is the channel list, which needs no membership.
func (s *Server) viewAs(ctx context.Context, c *Caller, a AsUser, cid ids.CID) (*Caller, error) {
	if a.AsUser == "" {
		return c, nil
	}
	if !c.AsServer() {
		return nil, NewProblem("forbidden", "as_user needs a server token", "as_user")
	}
	u, err := ids.ParseUserID(a.AsUser)
	if err != nil {
		return nil, NewProblem("validation_failed", "as_user is not a valid user ID", "as_user")
	}
	target, who := "channels", string(u)
	if cid != "" {
		if _, err := channels.GetMember(ctx, c.App.ID(), cid, u); err != nil {
			return nil, err
		}
		target = string(cid)
		ch, err := channels.Get(ctx, c.App.ID(), cid)
		if err != nil {
			return nil, err
		}
		// An audit row about a record channel names the member by subject (§10.1).
		if who, err = records.Ref(ctx, s.Keys, c.App.ID(), string(cid), ch.Record, u); err != nil {
			return nil, err
		}
	}
	if err := audit.App(ctx, c.App.ID(), c.Actor(), "channel.view_as", target, map[string]any{"user_id": who}); err != nil {
		return nil, err
	}
	as := *c
	as.asUser = u
	return &as, nil
}
