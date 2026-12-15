package app

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/dashboard"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/moderation"
	"github.com/alternayte/parley/internal/modrules"
	"github.com/alternayte/parley/internal/render"
)

// FlagReceipt answers a flag or a report. It names no person.
type FlagReceipt struct {
	ID     string `json:"id"`
	Status string `json:"status" enum:"open,dismissed,actioned"`
}

type flagReceiptOut struct{ Body FlagReceipt }

type flagMessageIn struct {
	Body struct {
		MessageID string `json:"message_id" format:"uuid"`
		Reason    string `json:"reason,omitempty" maxLength:"500"`
	}
}

type reportUserIn struct {
	Body struct {
		UserID string `json:"user_id" minLength:"1" maxLength:"255" doc:"The user to report. In a policy channel: a handle, or a real user ID only of a member whom the caller sees at full."`
		CID    string `json:"cid,omitempty" maxLength:"130" doc:"The channel where the user behaved badly"`
		Reason string `json:"reason,omitempty" maxLength:"500"`
	}
}

type flagListIn struct {
	Status string    `query:"status" enum:"open,dismissed,actioned" doc:"Leave out for every status"`
	Kind   string    `query:"kind" enum:"flag,report" doc:"Leave out for both"`
	CID    string    `query:"cid" maxLength:"130"`
	Before time.Time `query:"before" doc:"Cursor: the created_at of the last item of the previous page"`
	Limit  int       `query:"limit" minimum:"1" maximum:"100" default:"50"`
}

// FlagList is a page of the review queue.
type FlagList struct {
	Flags []render.Flag `json:"flags"`
	Next  *time.Time    `json:"next,omitempty" doc:"The before value of the next page; left out on the last page"`
}

type flagListOut struct{ Body FlagList }

// FlagPath names a flag.
type FlagPath struct {
	FlagID string `path:"flag_id" format:"uuid"`
}

type flagOut struct{ Body render.Flag }

type decideIn struct {
	FlagPath
	Body struct {
		Action     string `json:"action" enum:"dismiss,delete_message,ban_user,freeze_channel"`
		BanScope   string `json:"ban_scope,omitempty" enum:"channel,app" doc:"ban_user: channel (the default when the flag has a channel) or app"`
		BanSeconds int    `json:"ban_seconds,omitempty" minimum:"0" maximum:"31536000" doc:"ban_user: the length of the ban; leave out for no end"`
		Reason     string `json:"reason,omitempty" maxLength:"500"`
	}
}

type banIn struct {
	Body struct {
		UserID     string `json:"user_id" minLength:"1" maxLength:"255" doc:"The user to ban. A user token in a policy channel names a member as for reports."`
		CID        string `json:"cid,omitempty" maxLength:"130" doc:"The channel of a channel ban; leave out for an app-wide ban"`
		Reason     string `json:"reason,omitempty" maxLength:"500"`
		ExpiresInS int    `json:"expires_in_s,omitempty" minimum:"0" maximum:"31536000" doc:"Seconds until the ban ends; leave out for no end"`
	}
}

type unbanIn struct {
	UserID string `query:"user_id" required:"true" minLength:"1" maxLength:"255"`
	CID    string `query:"cid" maxLength:"130" doc:"The channel of a channel ban; leave out for an app-wide ban"`
}

type banListIn struct {
	UserID string `query:"user_id" maxLength:"255"`
	CID    string `query:"cid" maxLength:"130"`
	Active bool   `query:"active" doc:"Only bans that apply now"`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"100"`
}

type banListOut struct {
	Body struct {
		Bans []render.Ban `json:"bans"`
	}
}

// BlocklistPath names a blocklist.
type BlocklistPath struct {
	Name string `path:"name" pattern:"^[a-z0-9_-]{1,64}$"`
}

type putBlocklistIn struct {
	BlocklistPath
	Body struct {
		Mode  string   `json:"mode" enum:"word,regex"`
		Words []string `json:"words" maxItems:"10000"`
	}
}

type blocklistOut struct{ Body modrules.Blocklist }

type blocklistListOut struct {
	Body struct {
		Blocklists []*modrules.Blocklist `json:"blocklists"`
	}
}

// autoFlag files the flags of blocklists in flag mode on the send path (§14).
func autoFlag(appID uuid.UUID) messages.FlagFunc {
	return func(ctx context.Context, m *messages.Message, list string) error {
		return moderation.AutoFlag(ctx, appID, m, list)
	}
}

// moderationActor is the audit actor of a moderation call.
func moderationActor(c *Caller) string { return c.Actor() }

// banScope checks who may ban a user and maps the request's user reference to a user ID. A server caller or a
// moderator bans anyone. A user bans only in a channel where they hold ban_user, and names the member as that
// channel shows them (§9.4, SI-20); an app-wide ban by a user needs the app role moderator or admin.
func (s *Server) banTarget(ctx context.Context, c *Caller, input, cid string) (ids.UserID, error) {
	if c.Kind != KindUser {
		u, err := ids.ParseUserID(input)
		if err != nil {
			return "", NewProblem("validation_failed", "user_id is not valid", "user_id")
		}
		return u, nil
	}
	if cid == "" {
		if c.User.Role != "moderator" && c.User.Role != "admin" {
			return "", NewProblem("forbidden", "an app-wide ban needs the app role moderator or admin", "")
		}
		u, err := ids.ParseUserID(input)
		if err != nil {
			return "", NewProblem("validation_failed", "user_id is not valid", "user_id")
		}
		return u, nil
	}
	ch, err := loadChannel(ctx, c, ids.CID(cid), channeltypes.BanUser)
	if err != nil {
		return "", err
	}
	var view *disclosure.ChannelView
	if ch.PolicyVersionID != nil {
		if view, err = channels.View(ctx, s.Keys, ch); err != nil {
			return "", err
		}
	}
	u, ok := view.Subject(c.UserID, false, input, disclosure.Alias)
	if !ok {
		return "", channels.ErrNotMember
	}
	return u, nil
}

// auditPolicyReads writes one audit row for each policy channel whose identities a dashboard or token caller
// reads at full through the review queue (§14, SI-11).
func (s *Server) auditPolicyReads(ctx context.Context, c *Caller, list []*moderation.Flag) error {
	if c.Kind != KindDashboard && c.Kind != KindToken {
		return nil
	}
	seen := map[string]bool{}
	for _, f := range list {
		if f.CID == "" || seen[f.CID] {
			continue
		}
		seen[f.CID] = true
		ch, err := channels.Get(ctx, c.App.ID(), ids.CID(f.CID))
		if errors.Is(err, channels.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if ch.PolicyVersionID == nil {
			continue
		}
		if err := audit.App(ctx, c.App.ID(), c.Actor(), "moderation.policy_view", f.CID, map[string]any{"via": "review_queue"}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) moderationRoutes(api huma.API) {
	tags := []string{"Moderation"}
	handle(s, api, needAppCaller, huma.Operation{OperationID: "flagMessage", Method: http.MethodPost, Path: "/v1/flags", Tags: tags,
		DefaultStatus: http.StatusCreated, Summary: "Flag a message for the review queue",
		Description: "A user flags a message that they can see, with the flag_message grant. A second open flag of the same " +
			"user on the same message returns the first."},
		func(ctx context.Context, c *Caller, in *flagMessageIn) (*flagReceiptOut, error) {
			id, err := uuid.Parse(in.Body.MessageID)
			if err != nil {
				return nil, NewProblem("validation_failed", "message_id is not valid", "message_id")
			}
			var out *flagReceiptOut
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				f, err := moderation.FlagMessage(ctx, s.Keys, c.App.ID(), c.Messages(), id, in.Body.Reason)
				if err != nil {
					return err
				}
				out = &flagReceiptOut{Body: FlagReceipt{ID: f.ID.String(), Status: f.Status}}
				return nil
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "reportUser", Method: http.MethodPost, Path: "/v1/reports", Tags: tags,
		DefaultStatus: http.StatusCreated, Summary: "Report a user for the review queue",
		Description: "With cid, the user is a member of that channel, named as the channel shows them to the caller. " +
			"In a policy channel a real user ID names only a member whom the caller sees at full; use the handle for others."},
		func(ctx context.Context, c *Caller, in *reportUserIn) (*flagReceiptOut, error) {
			var out *flagReceiptOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				f, err := moderation.ReportUser(ctx, s.Keys, c.App.ID(), c.Messages(), in.Body.UserID, in.Body.CID, in.Body.Reason)
				if err != nil {
					return err
				}
				out = &flagReceiptOut{Body: FlagReceipt{ID: f.ID.String(), Status: f.Status}}
				return nil
			})
			return out, err
		})
	handle(s, api, needModerator, huma.Operation{OperationID: "listFlags", Method: http.MethodGet, Path: "/v1/flags", Tags: tags,
		Summary:     "List the review queue: flags of messages and reports of users",
		Description: "People are shown at full. A dashboard or token read of a policy channel's flags writes an audit row."},
		func(ctx context.Context, c *Caller, in *flagListIn) (*flagListOut, error) {
			f := moderation.Filter{Status: in.Status, CID: in.CID, Limit: in.Limit}
			switch in.Kind {
			case "flag":
				f.TargetKind = moderation.TargetMessage
			case "report":
				f.TargetKind = moderation.TargetUser
			}
			if !in.Before.IsZero() {
				f.Before = &in.Before
			}
			out := &flagListOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := moderation.List(ctx, f)
				if err != nil {
					return err
				}
				if err := s.auditPolicyReads(ctx, c, list); err != nil {
					return err
				}
				items, err := render.Flags(ctx, s.Keys, c.App.ID(), render.Viewer{Server: true}, list)
				if err != nil {
					return err
				}
				out.Body.Flags = items
				if len(list) == f.Limit {
					next := list[len(list)-1].CreatedAt
					out.Body.Next = &next
				}
				return nil
			})
			return out, err
		})
	handle(s, api, needModerator, huma.Operation{OperationID: "getFlag", Method: http.MethodGet, Path: "/v1/flags/{flag_id}", Tags: tags,
		Summary: "Get one flag or report"},
		func(ctx context.Context, c *Caller, in *FlagPath) (*flagOut, error) {
			return s.flagOut(ctx, c, in.FlagID, nil)
		})
	handle(s, api, needModerator, huma.Operation{OperationID: "decideFlag", Method: http.MethodPost, Path: "/v1/flags/{flag_id}/decision", Tags: tags,
		Summary: "Act on a flag: dismiss it, delete the message, ban the user or freeze the channel",
		Description: "Each action writes an audit row and its event. Deleting a message also closes the other open flags " +
			"of that message. A decided flag cannot be decided again."},
		func(ctx context.Context, c *Caller, in *decideIn) (*flagOut, error) {
			b := in.Body
			return s.flagOut(ctx, c, in.FlagID, func(ctx context.Context, id uuid.UUID) error {
				_, err := moderation.Decide(ctx, s.Keys, c.App.ID(), moderationActor(c), id, moderation.Decision{
					Action: b.Action, BanScope: b.BanScope, BanSeconds: b.BanSeconds, Reason: b.Reason})
				return err
			})
		})
	handle(s, api, needModerator, huma.Operation{OperationID: "listBans", Method: http.MethodGet, Path: "/v1/bans", Tags: tags,
		Summary: "List bans"},
		func(ctx context.Context, c *Caller, in *banListIn) (*banListOut, error) {
			out := &banListOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := modrules.ListBans(ctx, modrules.BanFilter{UserID: ids.UserID(in.UserID), CID: in.CID, Active: in.Active, Limit: in.Limit})
				if err != nil {
					return err
				}
				out.Body.Bans, err = render.Bans(ctx, c.App.ID(), list)
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "banUser", Method: http.MethodPost, Path: "/v1/bans", Tags: tags,
		DefaultStatus: http.StatusNoContent, Summary: "Ban a user in a channel or in the whole app",
		Description: "A channel ban keeps the member from writing in the channel and from its events. An app-wide ban keeps " +
			"the user from writing in any channel and closes the user's sockets with 4003. A user token bans in a channel " +
			"where it holds ban_user; an app-wide ban by a user token needs the app role moderator or admin."},
		func(ctx context.Context, c *Caller, in *banIn) (*struct{}, error) {
			if c.Kind == KindDashboard && c.AppRole != dashboard.RoleAppAdmin && c.AppRole != dashboard.RoleAppModerator {
				return nil, NewProblem("forbidden", "a ban needs the app_admin or app_moderator role", "")
			}
			b := in.Body
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				user, err := s.banTarget(ctx, c, b.UserID, b.CID)
				if err != nil {
					return err
				}
				var expires *time.Time
				if b.ExpiresInS > 0 {
					t := time.Now().Add(time.Duration(b.ExpiresInS) * time.Second).UTC()
					expires = &t
				}
				_, err = moderation.Ban(ctx, s.Keys, c.App.ID(), moderationActor(c), moderation.BanInput{UserID: user, CID: b.CID,
					Reason: b.Reason, ExpiresAt: expires})
				return err
			})
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "unbanUser", Method: http.MethodDelete, Path: "/v1/bans", Tags: tags,
		DefaultStatus: http.StatusNoContent, Summary: "Lift a ban", Description: "The same callers as banUser may lift a ban."},
		func(ctx context.Context, c *Caller, in *unbanIn) (*struct{}, error) {
			if c.Kind == KindDashboard && c.AppRole != dashboard.RoleAppAdmin && c.AppRole != dashboard.RoleAppModerator {
				return nil, NewProblem("forbidden", "lifting a ban needs the app_admin or app_moderator role", "")
			}
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				user, err := s.banTarget(ctx, c, in.UserID, in.CID)
				if err != nil {
					return err
				}
				return moderation.Unban(ctx, s.Keys, c.App.ID(), moderationActor(c), user, in.CID)
			})
		})
	btags := []string{"Blocklists"}
	handle(s, api, needModerator, huma.Operation{OperationID: "listBlocklists", Method: http.MethodGet, Path: "/v1/blocklists", Tags: btags,
		Summary: "List the blocklists of the app"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*blocklistListOut, error) {
			out := &blocklistListOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				var err error
				out.Body.Blocklists, err = modrules.ListBlocklists(ctx)
				return err
			})
			return out, err
		})
	handle(s, api, needModerator, huma.Operation{OperationID: "getBlocklist", Method: http.MethodGet, Path: "/v1/blocklists/{name}", Tags: btags,
		Summary: "Get a blocklist"},
		func(ctx context.Context, c *Caller, in *BlocklistPath) (*blocklistOut, error) {
			out := &blocklistOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				b, err := modrules.GetBlocklist(ctx, in.Name)
				if err == nil {
					out.Body = *b
				}
				return err
			})
			return out, err
		})
	handle(s, api, needModerator, huma.Operation{OperationID: "putBlocklist", Method: http.MethodPut, Path: "/v1/blocklists/{name}", Tags: btags,
		Summary: "Create or replace a blocklist",
		Description: "mode word matches whole words and phrases; mode regex matches each entry as a regular expression (RE2). " +
			"Matching ignores case and diacritics and undoes the substitutions 0→o, 1→i, 3→e, 4→a, 5→s, @→a, $→s. " +
			"A channel type assigns lists in its config with the action block, flag or mask."},
		func(ctx context.Context, c *Caller, in *putBlocklistIn) (*blocklistOut, error) {
			out := &blocklistOut{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				b, _, err := modrules.PutBlocklist(ctx, c.App.ID(), moderationActor(c), modrules.Blocklist{Name: in.Name, Mode: in.Body.Mode,
					Words: in.Body.Words})
				if err == nil {
					out.Body = *b
				}
				return err
			})
			return out, err
		})
	handle(s, api, needModerator, huma.Operation{OperationID: "deleteBlocklist", Method: http.MethodDelete, Path: "/v1/blocklists/{name}",
		Tags: btags, DefaultStatus: http.StatusNoContent, Summary: "Delete a blocklist that no channel type uses"},
		func(ctx context.Context, c *Caller, in *BlocklistPath) (*struct{}, error) {
			return nil, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return modrules.DeleteBlocklist(ctx, c.App.ID(), moderationActor(c), in.Name)
			})
		})
}

// flagOut runs an optional change on a flag and renders the flag at full.
func (s *Server) flagOut(ctx context.Context, c *Caller, raw string, change func(ctx context.Context, id uuid.UUID) error) (*flagOut, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, moderation.ErrNotFound
	}
	out := &flagOut{}
	err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
		if change != nil {
			if err := change(ctx, id); err != nil {
				return err
			}
		}
		f, err := moderation.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := s.auditPolicyReads(ctx, c, []*moderation.Flag{f}); err != nil {
			return err
		}
		items, err := render.Flags(ctx, s.Keys, c.App.ID(), render.Viewer{Server: true}, []*moderation.Flag{f})
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return moderation.ErrNotFound
		}
		out.Body = items[0]
		return nil
	})
	return out, err
}
