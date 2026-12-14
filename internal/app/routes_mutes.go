package app

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/users"
)

type muteIn struct {
	Body struct {
		CID        string `json:"cid,omitempty" maxLength:"130" doc:"The channel to mute. Give cid or user_id."`
		UserID     string `json:"user_id,omitempty" maxLength:"255" doc:"The user to mute. Give cid or user_id."`
		Expiration int    `json:"expiration,omitempty" minimum:"0" maximum:"31536000" doc:"Seconds until the mute ends. Leave out for no end."`
	}
}

type unmuteIn struct {
	CID    string `query:"cid" maxLength:"130" doc:"The channel to unmute. Give cid or user_id."`
	UserID string `query:"user_id" maxLength:"255" doc:"The user to unmute. Give cid or user_id."`
}

type blockIn struct {
	Body struct {
		UserID string `json:"user_id" minLength:"1" maxLength:"255" doc:"The user to block, by real user ID"`
	}
}

type unblockIn struct {
	UserID string `query:"user_id" required:"true" minLength:"1" maxLength:"255"`
}

func oneTarget(cid, userID string) error {
	if (cid == "") == (userID == "") {
		return NewProblem("validation_failed", "give exactly one of cid and user_id", "cid")
	}
	return nil
}

// muteChannel checks that the caller is a member of a channel whose type allows mutes.
func muteChannel(ctx context.Context, c *Caller, raw string) (ids.CID, error) {
	typ, id := channels.SplitCID(raw)
	cid, err := ids.NewCID(typ, id)
	if err != nil {
		return "", channels.ErrNotFound
	}
	ch, err := loadChannel(ctx, c, cid, channeltypes.ReadChannel)
	if err != nil {
		return "", err
	}
	ct, err := channeltypes.Get(ctx, c.App.ID(), ch.Type)
	if err != nil {
		return "", err
	}
	if !ct.Config.Features.Mutes {
		return "", NewProblem("forbidden", "mutes are off for this channel type", "cid")
	}
	return cid, nil
}

func (s *Server) muteRoutes(api huma.API) {
	tags := []string{"Mutes and blocks"}
	handle(s, api, needUser, huma.Operation{OperationID: "mute", Method: http.MethodPost, Path: "/v1/mutes", Tags: tags,
		DefaultStatus: http.StatusNoContent,
		Summary:       "Mute a channel or a user",
		Description: "A muted channel counts no unread and gives no push. A muted user's messages give no push. " +
			"In a policy channel, a user mute applies only to a member whom the caller sees at full there."},
		func(ctx context.Context, c *Caller, in *muteIn) (*struct{}, error) {
			b := in.Body
			if err := oneTarget(b.CID, b.UserID); err != nil {
				return nil, err
			}
			var until *time.Time
			if b.Expiration > 0 {
				t := time.Now().UTC().Add(time.Duration(b.Expiration) * time.Second)
				until = &t
			}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if b.UserID != "" {
					target, err := ids.ParseUserID(b.UserID)
					if err != nil {
						return NewProblem("validation_failed", "user_id is not valid", "user_id")
					}
					return users.MuteUser(ctx, c.App.ID(), c.UserID, target, until)
				}
				cid, err := muteChannel(ctx, c, b.CID)
				if err != nil {
					return err
				}
				if until == nil {
					until = &channels.MutedForever
				}
				return channels.SetMuted(ctx, c.App.ID(), cid, c.UserID, until)
			})
			return nil, err
		})
	handle(s, api, needUser, huma.Operation{OperationID: "unmute", Method: http.MethodDelete, Path: "/v1/mutes", Tags: tags,
		DefaultStatus: http.StatusNoContent, Summary: "Unmute a channel or a user"},
		func(ctx context.Context, c *Caller, in *unmuteIn) (*struct{}, error) {
			if err := oneTarget(in.CID, in.UserID); err != nil {
				return nil, err
			}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if in.UserID != "" {
					return users.UnmuteUser(ctx, c.App.ID(), c.UserID, ids.UserID(in.UserID))
				}
				cid, err := muteChannel(ctx, c, in.CID)
				if err != nil {
					return err
				}
				return channels.SetMuted(ctx, c.App.ID(), cid, c.UserID, nil)
			})
			return nil, err
		})
	handle(s, api, needUser, huma.Operation{OperationID: "block", Method: http.MethodPost, Path: "/v1/blocks", Tags: tags,
		DefaultStatus: http.StatusNoContent,
		Summary:       "Block a user",
		Description: "The blocked user cannot send in a distinct 1:1 channel with the caller. In channels without a policy, " +
			"the caller gets seq.skip for the blocked user's messages. In a policy channel, a block applies only to a member " +
			"whom the caller sees at full there; flag or report a message to act on other members."},
		func(ctx context.Context, c *Caller, in *blockIn) (*struct{}, error) {
			target, err := ids.ParseUserID(in.Body.UserID)
			if err != nil {
				return nil, NewProblem("validation_failed", "user_id is not valid", "user_id")
			}
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return users.Block(ctx, c.App.ID(), c.UserID, target)
			})
		})
	handle(s, api, needUser, huma.Operation{OperationID: "unblock", Method: http.MethodDelete, Path: "/v1/blocks", Tags: tags,
		DefaultStatus: http.StatusNoContent, Summary: "Unblock a user"},
		func(ctx context.Context, c *Caller, in *unblockIn) (*struct{}, error) {
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return users.Unblock(ctx, c.App.ID(), c.UserID, ids.UserID(in.UserID))
			})
		})
}
