package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/timeline"
	"github.com/alternayte/parley/internal/tokens"
	"github.com/alternayte/parley/internal/users"
)

type ChannelPath struct {
	Type string `path:"type" pattern:"^[a-z0-9_-]{1,64}$"`
	ID   string `path:"id" pattern:"^[a-zA-Z0-9_-]{1,64}$"`
}

// cid joins the path parts; Huma has checked both patterns.
func (p ChannelPath) cid() ids.CID { return ids.CID(p.Type + ":" + p.ID) }

type listChannelsIn struct {
	AsUser
	Type              []string  `query:"type" doc:"Channel types"`
	CID               []string  `query:"cid" doc:"Channel IDs in type:id form"`
	HasUnread         string    `query:"has_unread" enum:"true,false"`
	LastVisibleAfter  time.Time `query:"last_visible_after"`
	LastVisibleBefore time.Time `query:"last_visible_before"`
	Member            string    `query:"member" maxLength:"255"`
	Custom            string    `query:"custom" doc:"A JSON object; each top-level key must be equal"`
	Sort              string    `query:"sort" enum:"last_visible_at,created_at,unread_count"`
	Limit             int       `query:"limit" minimum:"1" maximum:"50" default:"20"`
	Cursor            string    `query:"cursor"`
}

type channelAsIn struct {
	ChannelPath
	AsUser
}

type channelListOut struct{ Body timeline.ChannelPage }

type memberIn struct {
	UserID      string `json:"user_id" minLength:"1" maxLength:"255"`
	ChannelRole string `json:"channel_role,omitempty" enum:"member,moderator,owner"`
	Party       string `json:"party,omitempty" maxLength:"32" doc:"Policy channels: the party of the member. Leave out for the policy's default party."`
}

type createChannelIn struct {
	Body struct {
		Type    string          `json:"type" pattern:"^[a-z0-9_-]{1,64}$"`
		ID      string          `json:"id,omitempty" pattern:"^[a-zA-Z0-9_-]{0,64}$" doc:"Leave out for a distinct channel of the members"`
		Name    string          `json:"name,omitempty" maxLength:"255"`
		Image   string          `json:"image,omitempty" maxLength:"2048"`
		Custom  json.RawMessage `json:"custom,omitempty"`
		Members []memberIn      `json:"members,omitempty" maxItems:"5000"`
		UserID  string          `json:"created_by,omitempty" doc:"With a server token: the user who creates the channel"`
	}
}

type channelItemOut struct{ Body timeline.ChannelItem }

type updateChannelIn struct {
	ChannelPath
	Body struct {
		Name   *string         `json:"name,omitempty" maxLength:"255"`
		Image  *string         `json:"image,omitempty" maxLength:"2048"`
		Custom json.RawMessage `json:"custom,omitempty"`
		Frozen *bool           `json:"frozen,omitempty"`
		// SlowModeS needs the freeze_channel grant, like frozen.
		SlowModeS *int `json:"slow_mode_s,omitempty" minimum:"0" maximum:"3600" doc:"Slow mode: seconds between two messages of one user who is not a moderator; 0 turns it off. Needs the freeze_channel grant."`
	}
}

type addMembersIn struct {
	ChannelPath
	Body struct {
		Members []memberIn `json:"members" minItems:"1" maxItems:"100"`
	}
}

type MemberPath struct {
	ChannelPath
	UserID string `path:"user_id" minLength:"1" maxLength:"255"`
}

type setRoleIn struct {
	MemberPath
	Body struct {
		ChannelRole string `json:"channel_role" enum:"member,moderator,owner"`
	}
}

type membersOut struct {
	Body struct {
		Members []render.Member `json:"members"`
	}
}

type readIn struct {
	ChannelPath
	Body struct {
		Seq int64 `json:"seq,omitempty" minimum:"0" doc:"Read up to this seq. Leave out to read to the latest message."`
	}
}

type readOut struct {
	Body struct {
		LastReadSeq      int64 `json:"last_read_seq"`
		TotalUnreadCount int   `json:"total_unread_count"`
	}
}

// loadChannel reads a channel and checks a grant for a user caller. A non-member gets 404 (§6.3).
func loadChannel(ctx context.Context, c *Caller, cid ids.CID, action channeltypes.Action) (*channels.Channel, error) {
	ch, err := channels.Get(ctx, c.App.ID(), cid)
	if err != nil {
		return nil, err
	}
	if c.Kind == KindToken && ch.Record && !c.Token.Has(tokens.ScopeRecords) {
		p := NewProblem("forbidden", "record channel content needs an access token with the records scope", "")
		p.NextAction = "Create a token with the records scope (parley tokens create --scopes read,records)."
		return nil, p
	}
	if c.AsServer() {
		return ch, nil
	}
	if _, err := messages.Authorize(ctx, c.App.ID(), ch, c.Messages(), action); err != nil {
		if errors.Is(err, channels.ErrNotMember) {
			return nil, channels.ErrNotFound
		}
		return nil, err
	}
	return ch, nil
}

// refuseBlockedDistinct refuses a client's distinct 1:1 channel with a user who blocked the creator (§7.5).
func refuseBlockedDistinct(ctx context.Context, c *Caller, creator ids.UserID, members []channels.MemberInput) error {
	var others []ids.UserID
	for _, m := range members {
		if m.UserID != creator && !slices.Contains(others, m.UserID) {
			others = append(others, m.UserID)
		}
	}
	if len(others) != 1 {
		return nil
	}
	blockers, err := users.Blockers(ctx, c.App.ID(), creator, others)
	if err != nil {
		return err
	}
	if len(blockers) > 0 {
		return NewProblem("forbidden", "the action is not allowed", "members")
	}
	return nil
}

func partied(list []channels.MemberInput) bool {
	for _, m := range list {
		if m.Party != "" {
			return true
		}
	}
	return false
}

func unreadTotal(ctx context.Context, c *Caller) (int, int, error) {
	return messages.UnreadTotal(ctx, c.App.ID(), c.UserID)
}

func (s *Server) channelItem(ctx context.Context, c *Caller, cid ids.CID) (*channelItemOut, error) {
	item, err := timeline.LoadChannelItem(ctx, s.Keys, c.App.ID(), c.Viewer(), cid, 100)
	if err != nil {
		return nil, err
	}
	return &channelItemOut{Body: *item}, nil
}

func (s *Server) channelRoutes(api huma.API) {
	tags := []string{"Channels"}
	handle(s, api, needAppCaller, huma.Operation{OperationID: "listChannels", Method: http.MethodGet, Path: "/v1/channels", Tags: tags,
		Summary: "List the caller's channels with filters, sorts and a cursor"},
		func(ctx context.Context, c *Caller, in *listChannelsIn) (*channelListOut, error) {
			f := timeline.Filter{Types: in.Type, CIDs: in.CID, Member: ids.UserID(in.Member), Sort: in.Sort, Limit: in.Limit, Cursor: in.Cursor}
			if in.HasUnread != "" {
				v := in.HasUnread == "true"
				f.HasUnread = &v
			}
			if !in.LastVisibleAfter.IsZero() {
				f.LastVisibleAfter = &in.LastVisibleAfter
			}
			if !in.LastVisibleBefore.IsZero() {
				f.LastVisibleBefore = &in.LastVisibleBefore
			}
			if in.Custom != "" {
				if err := json.Unmarshal([]byte(in.Custom), &f.Custom); err != nil {
					return nil, NewProblem("validation_failed", "custom must be a JSON object", "custom")
				}
			}
			var page *timeline.ChannelPage
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				c, err := s.viewAs(ctx, c, in.AsUser, "")
				if err != nil {
					return err
				}
				page, err = timeline.List(ctx, s.Keys, c.App.ID(), c.Viewer(), f)
				return err
			})
			if errors.Is(err, timeline.ErrInvalid) {
				return nil, NewProblem("validation_failed", err.Error(), "")
			}
			if err != nil {
				return nil, err
			}
			return &channelListOut{Body: *page}, nil
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "createChannel", Method: http.MethodPost, Path: "/v1/channels", Tags: tags,
		Summary: "Create a channel by type and ID, or get or create the distinct channel of a member set"},
		func(ctx context.Context, c *Caller, in *createChannelIn) (*channelItemOut, error) {
			b := in.Body
			creator := ids.UserID(b.UserID)
			if !c.AsServer() {
				switch c.App.Settings.ClientChannelCreation {
				case "any", "contacts":
				default:
					return nil, NewProblem("forbidden", "the app does not let clients create channels", "")
				}
				if b.UserID != "" && ids.UserID(b.UserID) != c.UserID {
					return nil, NewProblem("forbidden", "created_by must be the caller", "created_by")
				}
				creator = c.UserID
			}
			members := make([]channels.MemberInput, 0, len(b.Members))
			for _, m := range b.Members {
				uid, err := ids.ParseUserID(m.UserID)
				if err != nil {
					return nil, NewProblem("validation_failed", "a member user_id is not valid", "members")
				}
				role := m.ChannelRole
				if !c.AsServer() && role != "" && role != "member" {
					return nil, NewProblem("forbidden", "clients add members with the member role only", "members")
				}
				if !c.AsServer() && m.Party != "" {
					return nil, NewProblem("forbidden", "clients cannot assign parties; a server token sets them", "members")
				}
				members = append(members, channels.MemberInput{UserID: uid, ChannelRole: role, Party: m.Party})
			}
			var out *channelItemOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if !c.AsServer() && c.App.Settings.ClientChannelCreation == "contacts" {
					others := make([]ids.UserID, len(members))
					for i, m := range members {
						others[i] = m.UserID
					}
					if err := users.RequireContacts(ctx, c.App.ID(), creator, others); err != nil {
						return err
					}
				}
				if !c.AsServer() && b.ID == "" {
					if err := refuseBlockedDistinct(ctx, c, creator, members); err != nil {
						return err
					}
				}
				created, err := channels.Create(ctx, s.Keys, c.App.ID(), channels.CreateInput{Type: b.Type, ID: b.ID, Name: b.Name,
					Image: b.Image, Custom: b.Custom, Members: members, CreatedBy: creator})
				if err != nil {
					return err
				}
				if !c.AsServer() && !created.New {
					if _, err := loadChannel(ctx, c, created.Channel.CID(), channeltypes.ReadChannel); err != nil {
						return err
					}
				}
				out, err = s.channelItem(ctx, c, created.Channel.CID())
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getChannel", Method: http.MethodGet, Path: "/v1/channels/{type}/{id}", Tags: tags,
		Summary: "Get a channel with the caller's membership, the last message and members"},
		func(ctx context.Context, c *Caller, in *channelAsIn) (*channelItemOut, error) {
			var out *channelItemOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := loadChannel(ctx, c, in.cid(), channeltypes.ReadChannel); err != nil {
					return err
				}
				c, err := s.viewAs(ctx, c, in.AsUser, in.cid())
				if err != nil {
					return err
				}
				out, err = s.channelItem(ctx, c, in.cid())
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "updateChannel", Method: http.MethodPatch, Path: "/v1/channels/{type}/{id}", Tags: tags,
		Summary: "Change the name, image, custom data, frozen state or slow mode of a channel"},
		func(ctx context.Context, c *Caller, in *updateChannelIn) (*channelItemOut, error) {
			var out *channelItemOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if in.Body.Name != nil || in.Body.Image != nil || in.Body.Custom != nil {
					if _, err := loadChannel(ctx, c, in.cid(), channeltypes.UpdateChannel); err != nil {
						return err
					}
				}
				if in.Body.Frozen != nil || in.Body.SlowModeS != nil {
					if _, err := loadChannel(ctx, c, in.cid(), channeltypes.FreezeChannel); err != nil {
						return err
					}
				}
				if _, err := channels.Update(ctx, s.Keys, c.App.ID(), in.cid(), channels.Patch{Name: in.Body.Name, Image: in.Body.Image,
					Custom: in.Body.Custom, Frozen: in.Body.Frozen, SlowModeS: in.Body.SlowModeS}, c.UserID); err != nil {
					return err
				}
				var err error
				out, err = s.channelItem(ctx, c, in.cid())
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "deleteChannel", Method: http.MethodDelete, Path: "/v1/channels/{type}/{id}", Tags: tags,
		Summary: "Soft delete a channel", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, c *Caller, in *ChannelPath) (*emptyOut, error) {
			return &emptyOut{}, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := loadChannel(ctx, c, in.cid(), channeltypes.DeleteChannel); err != nil {
					return err
				}
				return channels.SoftDelete(ctx, s.Keys, c.App.ID(), in.cid(), c.UserID)
			})
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "truncateChannel", Method: http.MethodPost, Path: "/v1/channels/{type}/{id}/truncate",
		Tags: tags, Summary: "Remove every message of a standard channel", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, c *Caller, in *ChannelPath) (*emptyOut, error) {
			return &emptyOut{}, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := loadChannel(ctx, c, in.cid(), channeltypes.TruncateChannel); err != nil {
					return err
				}
				return messages.Truncate(ctx, c.App.ID(), in.cid())
			})
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "listChannelMembers", Method: http.MethodGet, Path: "/v1/channels/{type}/{id}/members",
		Tags: tags, Summary: "List the members of a channel that the caller may see"},
		func(ctx context.Context, c *Caller, in *channelAsIn) (*membersOut, error) {
			out := &membersOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				ch, err := loadChannel(ctx, c, in.cid(), channeltypes.ReadChannel)
				if err != nil {
					return err
				}
				if c, err = s.viewAs(ctx, c, in.AsUser, in.cid()); err != nil {
					return err
				}
				out.Body.Members, err = s.renderMembers(ctx, c, ch)
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "addChannelMembers", Method: http.MethodPost, Path: "/v1/channels/{type}/{id}/members",
		Tags: tags, Summary: "Add members to a channel"},
		func(ctx context.Context, c *Caller, in *addMembersIn) (*membersOut, error) {
			list := make([]channels.MemberInput, 0, len(in.Body.Members))
			for _, m := range in.Body.Members {
				uid, err := ids.ParseUserID(m.UserID)
				if err != nil {
					return nil, NewProblem("validation_failed", "a member user_id is not valid", "members")
				}
				if !c.AsServer() && m.ChannelRole != "" && m.ChannelRole != "member" {
					return nil, NewProblem("forbidden", "set a channel role with the members route of a member", "members")
				}
				list = append(list, channels.MemberInput{UserID: uid, ChannelRole: m.ChannelRole, Party: m.Party})
			}
			out := &membersOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := loadChannel(ctx, c, in.cid(), channeltypes.AddMembers); err != nil {
					return err
				}
				if partied(list) {
					if _, err := loadChannel(ctx, c, in.cid(), channeltypes.SetParty); err != nil {
						return err
					}
				}
				ch, err := channels.AddMembers(ctx, s.Keys, c.App.ID(), in.cid(), list, c.UserID)
				if err != nil {
					return err
				}
				out.Body.Members, err = s.renderMembers(ctx, c, ch)
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "removeChannelMember", Method: http.MethodDelete,
		Path: "/v1/channels/{type}/{id}/members/{user_id}", Tags: tags, Summary: "Remove a member, or leave the channel", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, c *Caller, in *MemberPath) (*emptyOut, error) {
			return &emptyOut{}, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				action := channeltypes.RemoveMembers
				if ids.UserID(in.UserID) == c.UserID {
					action = channeltypes.ReadChannel // a member may always leave
				}
				if _, err := loadChannel(ctx, c, in.cid(), action); err != nil {
					return err
				}
				_, err := channels.RemoveMembers(ctx, s.Keys, c.App.ID(), in.cid(), []ids.UserID{ids.UserID(in.UserID)}, c.UserID)
				return err
			})
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "setChannelMemberRole", Method: http.MethodPatch,
		Path: "/v1/channels/{type}/{id}/members/{user_id}", Tags: tags, Summary: "Change the channel role of a member"},
		func(ctx context.Context, c *Caller, in *setRoleIn) (*membersOut, error) {
			out := &membersOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				ch, err := loadChannel(ctx, c, in.cid(), channeltypes.UpdateChannel)
				if err != nil {
					return err
				}
				if !c.AsServer() {
					own, err := channels.GetMember(ctx, c.App.ID(), in.cid(), c.UserID)
					if err != nil {
						return err
					}
					if own.ChannelRole != "owner" && c.User.Role != "admin" {
						return NewProblem("forbidden", "only a channel owner or an app admin changes channel roles", "")
					}
					if ch.PolicyVersionID != nil {
						return NewProblem("forbidden", "in a policy channel, channel roles change with a server token", "")
					}
				}
				if _, err := channels.SetRole(ctx, s.Keys, c.App.ID(), in.cid(), ids.UserID(in.UserID), in.Body.ChannelRole, c.UserID); err != nil {
					return err
				}
				out.Body.Members, err = s.renderMembers(ctx, c, ch)
				return err
			})
			return out, err
		})
	for _, hide := range []bool{true, false} {
		id, path, summary := "hideChannel", "hide", "Hide the channel for the caller until a new message arrives"
		if !hide {
			id, path, summary = "showChannel", "show", "Show a hidden channel again"
		}
		handle(s, api, needUser, huma.Operation{OperationID: id, Method: http.MethodPost, Path: "/v1/channels/{type}/{id}/" + path,
			Tags: tags, Summary: summary, DefaultStatus: http.StatusNoContent},
			func(ctx context.Context, c *Caller, in *ChannelPath) (*emptyOut, error) {
				return &emptyOut{}, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
					if _, err := loadChannel(ctx, c, in.cid(), channeltypes.ReadChannel); err != nil {
						return err
					}
					return channels.SetHidden(ctx, c.App.ID(), in.cid(), c.UserID, hide)
				})
			})
	}
	handle(s, api, needUser, huma.Operation{OperationID: "setNotifyLevel", Method: http.MethodPut, Path: "/v1/channels/{type}/{id}/notify-level",
		Tags: tags, Summary: "Set which new messages of the channel push to the caller", DefaultStatus: http.StatusNoContent,
		Description: "all: every message; mentions: messages that mention the caller; none: no push. Mutes and notification preferences apply as well."},
		func(ctx context.Context, c *Caller, in *notifyLevelIn) (*emptyOut, error) {
			return &emptyOut{}, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := loadChannel(ctx, c, in.cid(), channeltypes.ReadChannel); err != nil {
					return err
				}
				return channels.SetNotifyLevel(ctx, c.App.ID(), in.cid(), c.UserID, in.Body.Level)
			})
		})
	handle(s, api, needUser, huma.Operation{OperationID: "markRead", Method: http.MethodPost, Path: "/v1/channels/{type}/{id}/read", Tags: tags,
		Summary: "Mark the channel read up to a seq or the latest message"},
		func(ctx context.Context, c *Caller, in *readIn) (*readOut, error) {
			out := &readOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				ch, err := loadChannel(ctx, c, in.cid(), channeltypes.ReadChannel)
				if err != nil {
					return err
				}
				visible, err := render.Filter(ctx, s.Keys, c.App.ID(), ch, c.Viewer())
				if err != nil {
					return err
				}
				if out.Body.LastReadSeq, err = messages.MarkRead(ctx, s.Keys, c.App.ID(), in.cid(), c.UserID, in.Body.Seq, visible); err != nil {
					return err
				}
				out.Body.TotalUnreadCount, _, err = unreadTotal(ctx, c)
				return err
			})
			return out, err
		})
}

func (s *Server) renderMembers(ctx context.Context, c *Caller, ch *channels.Channel) ([]render.Member, error) {
	ms, err := channels.ListMembers(ctx, c.App.ID(), ch.CID(), 0)
	if err != nil {
		return nil, err
	}
	people := make([]ids.UserID, 0, len(ms))
	for _, m := range ms {
		people = append(people, ids.UserID(m.ID().UserID))
	}
	set, err := render.Load(ctx, s.Keys, c.App.ID(), ch, people)
	if err != nil {
		return nil, err
	}
	return set.Members(c.Viewer(), ms), nil
}

type notifyLevelIn struct {
	ChannelPath
	Body struct {
		Level string `json:"level" enum:"all,mentions,none"`
	}
}
