package app

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
)

type stageIn struct {
	ChannelPath
	Body struct {
		Stage string `json:"stage" minLength:"1" maxLength:"32" doc:"A later stage of the channel's policy"`
	}
}

type upgradeIn struct {
	ChannelPath
	Body struct {
		Version int `json:"version,omitempty" minimum:"0" doc:"The template version. Leave out for the latest."`
	}
}

type setPartyIn struct {
	MemberPath
	Body struct {
		Party string `json:"party" minLength:"1" maxLength:"32"`
	}
}

func (s *Server) stageRoutes(api huma.API) {
	tags := []string{"Disclosure"}
	handle(s, api, needAppCaller, huma.Operation{OperationID: "moveChannelStage", Method: http.MethodPost, Path: "/v1/channels/{type}/{id}/stage",
		Tags: tags, Summary: "Move a policy channel to a later stage"},
		func(ctx context.Context, c *Caller, in *stageIn) (*channelItemOut, error) {
			var out *channelItemOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := loadChannel(ctx, c, in.cid(), channeltypes.ChangeStage); err != nil {
					return err
				}
				if _, err := channels.MoveStage(ctx, s.Keys, c.App.ID(), in.cid(), in.Body.Stage, c.Actor()); err != nil {
					return err
				}
				var err error
				out, err = s.channelItem(ctx, c, in.cid())
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "upgradeChannelPolicy", Method: http.MethodPost,
		Path: "/v1/channels/{type}/{id}/policy/upgrade", Tags: tags,
		Summary: "Move a policy channel to a newer version of its template, when nothing goes down"},
		func(ctx context.Context, c *Caller, in *upgradeIn) (*channelItemOut, error) {
			var out *channelItemOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				ch, err := loadChannel(ctx, c, in.cid(), channeltypes.UpgradePolicy)
				if err != nil {
					return err
				}
				ct, err := channeltypes.Get(ctx, c.App.ID(), ch.Type)
				if err != nil {
					return err
				}
				if ct.PolicyTemplateID == nil {
					return channels.ErrNoPolicy
				}
				if _, err := channels.UpgradePolicy(ctx, s.Keys, c.App.ID(), in.cid(), *ct.PolicyTemplateID, in.Body.Version, c.Actor()); err != nil {
					return err
				}
				out, err = s.channelItem(ctx, c, in.cid())
				return err
			})
			return out, err
		})
	handle(s, api, needUser, huma.Operation{OperationID: "signChannel", Method: http.MethodPost, Path: "/v1/channels/{type}/{id}/sign", Tags: tags,
		Summary: "Reveal the caller to every member of a policy channel. Signing cannot be undone."},
		func(ctx context.Context, c *Caller, in *ChannelPath) (*channelItemOut, error) {
			var out *channelItemOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := loadChannel(ctx, c, in.cid(), channeltypes.Sign); err != nil {
					return err
				}
				if _, err := channels.Sign(ctx, s.Keys, c.App.ID(), in.cid(), c.UserID, c.Actor()); err != nil {
					return err
				}
				var err error
				out, err = s.channelItem(ctx, c, in.cid())
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "setChannelMemberParty", Method: http.MethodPut,
		Path: "/v1/channels/{type}/{id}/members/{user_id}/party", Tags: tags,
		Summary: "Move a member to another party, when no viewer sees the member at a lower level"},
		func(ctx context.Context, c *Caller, in *setPartyIn) (*membersOut, error) {
			out := &membersOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := loadChannel(ctx, c, in.cid(), channeltypes.SetParty); err != nil {
					return err
				}
				if _, err := channels.SetParty(ctx, s.Keys, c.App.ID(), in.cid(), ids.UserID(in.UserID), in.Body.Party, c.Actor()); err != nil {
					return err
				}
				ch, err := channels.Get(ctx, c.App.ID(), in.cid())
				if err != nil {
					return err
				}
				out.Body.Members, err = s.renderMembers(ctx, c, ch)
				return err
			})
			return out, err
		})
}
