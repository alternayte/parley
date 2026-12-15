package app

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
)

type sendIn struct {
	ChannelPath
	Body struct {
		Text             string                     `json:"text,omitempty" maxLength:"20000"`
		Custom           json.RawMessage            `json:"custom,omitempty"`
		Mentions         []string                   `json:"mentions,omitempty" maxItems:"100"`
		ParentID         string                     `json:"parent_id,omitempty" format:"uuid"`
		ShowInChannel    bool                       `json:"show_in_channel,omitempty"`
		QuotedMessageID  string                     `json:"quoted_message_id,omitempty" format:"uuid"`
		Silent           bool                       `json:"silent,omitempty"`
		ClientMsgID      string                     `json:"client_msg_id,omitempty" maxLength:"64"`
		UserID           string                     `json:"user_id,omitempty" maxLength:"255" doc:"With a server token: the sender. Leave out with system."`
		System           bool                       `json:"system,omitempty" doc:"With a server token: a system message without a user"`
		Attachments      []messages.AttachmentInput `json:"attachments,omitempty" maxItems:"30" doc:"Uploads of this channel, or external URLs in channels without a policy"`
		Audience         []string                   `json:"audience,omitempty" maxItems:"32" doc:"Policy channels: the parties that may see the message. A reply has the audience of its parent."`
		ConfirmNameGuard bool                       `json:"confirm_name_guard,omitempty" doc:"Send a text that the name guard warns about"`
	}
}

type messageOut struct{ Body render.Message }

// HistoryItem is a message or a seq that the caller may not see.
type HistoryItem struct {
	Type    string          `json:"type" enum:"message,seq.skip"`
	Seq     int64           `json:"seq"`
	Message *render.Message `json:"message,omitempty"`
}

type historyIn struct {
	ChannelPath
	AsUser
	Before int64 `query:"before" minimum:"0"`
	After  int64 `query:"after" minimum:"0"`
	Around int64 `query:"around" minimum:"0"`
	Limit  int   `query:"limit" minimum:"1" maximum:"100" default:"50"`
}

type historyPageOut struct {
	Body struct {
		CID   string        `json:"cid"`
		Items []HistoryItem `json:"items" doc:"Newest first"`
	}
}

type MessagePath struct {
	MessageID string `path:"message_id" format:"uuid"`
}

type getMessageIn struct {
	MessagePath
	AsUser
}

func (p MessagePath) id() (uuid.UUID, error) {
	id, err := uuid.Parse(p.MessageID)
	if err != nil {
		return uuid.Nil, NewProblem("not_found", "message not found", "message_id")
	}
	return id, nil
}

type editIn struct {
	MessagePath
	Body struct {
		Text             *string                     `json:"text,omitempty" maxLength:"20000"`
		Custom           json.RawMessage             `json:"custom,omitempty"`
		Attachments      *[]messages.AttachmentInput `json:"attachments,omitempty" maxItems:"30" doc:"Replaces the attachments when given"`
		ConfirmNameGuard bool                        `json:"confirm_name_guard,omitempty" doc:"Save a text that the name guard warns about"`
	}
}

type deleteIn struct {
	MessagePath
	Hard bool `query:"hard" doc:"Remove the row (server token, standard channels only)"`
}

type repliesIn struct {
	MessagePath
	AsUser
	After int64 `query:"after" minimum:"0"`
	Limit int   `query:"limit" minimum:"1" maximum:"100" default:"50"`
}

type repliesOut struct {
	Body struct {
		Messages []render.Message `json:"messages"`
	}
}

type reactionIn struct {
	MessagePath
	Body struct {
		Type          string `json:"type" minLength:"1" maxLength:"30"`
		Score         int    `json:"score,omitempty" minimum:"0" doc:"Default 1"`
		EnforceUnique bool   `json:"enforce_unique,omitempty" doc:"Replace the user's earlier reactions on the message"`
		UserID        string `json:"user_id,omitempty" maxLength:"255" doc:"With a server token: the user who reacts"`
	}
}

type reactionDeleteIn struct {
	MessagePath
	Type   string `query:"type" required:"true" minLength:"1" maxLength:"30"`
	UserID string `query:"user_id" maxLength:"255" doc:"With a server token: the user whose reaction to remove"`
}

type reactionOut struct {
	Body struct {
		Message  render.Message   `json:"message"`
		Reaction *render.Reaction `json:"reaction,omitempty"`
	}
}

func optUUID(s, field string) (*uuid.UUID, error) {
	if s == "" {
		return nil, nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return nil, NewProblem("validation_failed", field+" is not a UUID", field)
	}
	return &id, nil
}

// renderOne renders one message for the caller after a read check on its channel.
func (s *Server) renderOne(ctx context.Context, c *Caller, m *messages.Message) (render.Message, error) {
	return s.renderMessage(ctx, c, m, false)
}

// renderMessage renders one message for the caller; isNew skips the reaction queries for a message that the same
// transaction created, which has none.
func (s *Server) renderMessage(ctx context.Context, c *Caller, m *messages.Message, isNew bool) (render.Message, error) {
	ch, err := loadChannel(ctx, c, ids.CID(m.CID), channeltypes.ReadChannel)
	if err != nil {
		return render.Message{}, err
	}
	visible, err := render.Filter(ctx, s.Keys, c.App.ID(), ch, c.Viewer())
	if err != nil {
		return render.Message{}, err
	}
	if visible != nil && !visible(m) {
		return render.Message{}, messages.ErrNotFound
	}
	set, err := render.Load(ctx, s.Keys, c.App.ID(), ch, render.People(m))
	if err != nil {
		return render.Message{}, err
	}
	if isNew {
		err = set.LoadNewMessages(ctx, []*messages.Message{m})
	} else {
		err = set.LoadMessages(ctx, []*messages.Message{m}, c.Viewer().UserID)
	}
	if err != nil {
		return render.Message{}, err
	}
	return set.Message(c.Viewer(), m), nil
}

// requireVisible returns not found unless the caller may see the message (§8.3 filters).
func (s *Server) requireVisible(ctx context.Context, c *Caller, id uuid.UUID) error {
	m, err := messages.Get(ctx, c.App.ID(), id)
	if err != nil {
		return err
	}
	_, err = s.renderOne(ctx, c, m)
	return err
}

func (s *Server) messageRoutes(api huma.API) {
	tags := []string{"Messages"}
	handle(s, api, needAppCaller, huma.Operation{OperationID: "sendMessage", Method: http.MethodPost, Path: "/v1/channels/{type}/{id}/messages",
		Tags: tags, Summary: "Send a message"},
		func(ctx context.Context, c *Caller, in *sendIn) (*messageOut, error) {
			start := time.Now()
			if c.Kind == KindUser {
				if p := s.rateLimit("send:"+c.App.ID().String()+":"+string(c.UserID), c.App.Settings.Limits.SendsPer10s, 10*time.Second); p != nil {
					return nil, p
				}
			}
			b := in.Body
			parent, err := optUUID(b.ParentID, "parent_id")
			if err != nil {
				return nil, err
			}
			quoted, err := optUUID(b.QuotedMessageID, "quoted_message_id")
			if err != nil {
				return nil, err
			}
			mentions := make([]ids.UserID, 0, len(b.Mentions))
			for _, m := range b.Mentions {
				mentions = append(mentions, ids.UserID(m))
			}
			if !c.AsServer() && (b.UserID != "" && ids.UserID(b.UserID) != c.UserID) {
				return nil, NewProblem("forbidden", "user_id must be the caller", "user_id")
			}
			var out render.Message
			var enrich *messages.Message
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				enrich = nil
				sent, err := messages.Send(ctx, s.Keys, c.App.ID(), c.Messages(), messages.SendInput{CID: in.cid(), UserID: ids.UserID(b.UserID),
					Text: b.Text, Custom: b.Custom, Mentions: mentions, ParentID: parent, ShowInChannel: b.ShowInChannel, QuotedID: quoted,
					Silent: b.Silent, System: b.System, ClientMsgID: b.ClientMsgID, Attachments: b.Attachments, Audience: b.Audience,
					ConfirmNameGuard: b.ConfirmNameGuard, Hook: s.beforeSend(c.App.ID()), Flag: autoFlag(c.App.ID())})
				if err != nil {
					if err == channels.ErrNotMember {
						return channels.ErrNotFound
					}
					return err
				}
				if sent.New {
					enrich = sent.Message
				}
				out, err = s.renderMessage(ctx, c, sent.Message, sent.New)
				return err
			})
			if err != nil {
				return nil, err
			}
			if enrich != nil {
				s.Enricher.Queue(c.App.ID(), enrich.ID(), enrich.Text)
			}
			s.Metrics.SendLatency.Observe(time.Since(start).Seconds())
			return &messageOut{Body: out}, nil
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getHistory", Method: http.MethodGet, Path: "/v1/channels/{type}/{id}/messages",
		Tags: tags, Summary: "Read one page of channel history by seq"},
		func(ctx context.Context, c *Caller, in *historyIn) (*historyPageOut, error) {
			out := &historyPageOut{}
			out.Body.CID = string(in.cid())
			out.Body.Items = []HistoryItem{}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				ch, err := loadChannel(ctx, c, in.cid(), channeltypes.ReadChannel)
				if err != nil {
					return err
				}
				if c, err = s.viewAs(ctx, c, in.AsUser, in.cid()); err != nil {
					return err
				}
				visible, err := render.Filter(ctx, s.Keys, c.App.ID(), ch, c.Viewer())
				if err != nil {
					return err
				}
				items, err := messages.History(ctx, c.App.ID(), ch, messages.Page{Before: in.Before, After: in.After, Around: in.Around, Limit: in.Limit}, visible)
				if err != nil {
					return err
				}
				var list []*messages.Message
				for _, it := range items {
					if it.Message != nil {
						list = append(list, it.Message)
					}
				}
				set, err := render.Load(ctx, s.Keys, c.App.ID(), ch, render.People(list...))
				if err != nil {
					return err
				}
				if err := set.LoadMessages(ctx, list, c.Viewer().UserID); err != nil {
					return err
				}
				for _, it := range items {
					if it.Message == nil {
						out.Body.Items = append(out.Body.Items, HistoryItem{Type: "seq.skip", Seq: it.Seq})
						continue
					}
					m := set.Message(c.Viewer(), it.Message)
					out.Body.Items = append(out.Body.Items, HistoryItem{Type: "message", Seq: it.Seq, Message: &m})
				}
				return nil
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getMessage", Method: http.MethodGet, Path: "/v1/messages/{message_id}", Tags: tags,
		Summary: "Get a message"},
		func(ctx context.Context, c *Caller, in *getMessageIn) (*messageOut, error) {
			id, err := in.id()
			if err != nil {
				return nil, err
			}
			var out render.Message
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				m, err := messages.Get(ctx, c.App.ID(), id)
				if err != nil {
					return err
				}
				if c, err = s.viewAs(ctx, c, in.AsUser, ids.CID(m.CID)); err != nil {
					return err
				}
				out, err = s.renderOne(ctx, c, m)
				return err
			})
			return &messageOut{Body: out}, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "updateMessage", Method: http.MethodPatch, Path: "/v1/messages/{message_id}", Tags: tags,
		Summary: "Edit the text or custom data of a message"},
		func(ctx context.Context, c *Caller, in *editIn) (*messageOut, error) {
			id, err := in.id()
			if err != nil {
				return nil, err
			}
			var out render.Message
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				m, err := messages.Edit(ctx, s.Keys, c.App.ID(), c.Messages(), id, messages.EditInput{Text: in.Body.Text, Custom: in.Body.Custom, Attachments: in.Body.Attachments,
					ConfirmNameGuard: in.Body.ConfirmNameGuard, Flag: autoFlag(c.App.ID())})
				if err != nil {
					return err
				}
				out, err = s.renderOne(ctx, c, m)
				return err
			})
			return &messageOut{Body: out}, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "deleteMessage", Method: http.MethodDelete, Path: "/v1/messages/{message_id}", Tags: tags,
		Summary: "Delete a message (soft for clients)"},
		func(ctx context.Context, c *Caller, in *deleteIn) (*messageOut, error) {
			id, err := in.id()
			if err != nil {
				return nil, err
			}
			var out render.Message
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				m, err := messages.Delete(ctx, s.Keys, c.App.ID(), c.Messages(), id, in.Hard)
				if err != nil {
					return err
				}
				out, err = s.renderOne(ctx, c, m)
				return err
			})
			return &messageOut{Body: out}, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "addReaction", Method: http.MethodPost, Path: "/v1/messages/{message_id}/reactions",
		Tags: tags, Summary: "Add a reaction to a message"},
		func(ctx context.Context, c *Caller, in *reactionIn) (*reactionOut, error) {
			id, err := in.id()
			if err != nil {
				return nil, err
			}
			if !c.AsServer() && in.Body.UserID != "" && ids.UserID(in.Body.UserID) != c.UserID {
				return nil, NewProblem("forbidden", "user_id must be the caller", "user_id")
			}
			if c.Kind == KindUser {
				if p := s.rateLimit("react:"+c.App.ID().String()+":"+string(c.UserID), c.App.Settings.Limits.ReactionsPer10s, 10*time.Second); p != nil {
					return nil, p
				}
			}
			out := &reactionOut{}
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if err := s.requireVisible(ctx, c, id); err != nil {
					return err
				}
				r, err := messages.AddReaction(ctx, s.Keys, c.App.ID(), c.Messages(), id, messages.ReactionInput{Type: in.Body.Type,
					Score: in.Body.Score, EnforceUnique: in.Body.EnforceUnique, UserID: ids.UserID(in.Body.UserID)})
				if err != nil {
					return err
				}
				m, err := messages.Get(ctx, c.App.ID(), id)
				if err != nil {
					return err
				}
				ch, err := loadChannel(ctx, c, ids.CID(m.CID), channeltypes.ReadChannel)
				if err != nil {
					return err
				}
				who := ids.UserID(*r.UserID)
				set, err := render.Load(ctx, s.Keys, c.App.ID(), ch, append(render.People(m), who))
				if err != nil {
					return err
				}
				if err := set.LoadMessages(ctx, []*messages.Message{m}, c.Viewer().UserID); err != nil {
					return err
				}
				out.Body.Message = set.Message(c.Viewer(), m)
				out.Body.Reaction = &render.Reaction{MessageID: id.String(), Type: r.Type, User: set.ReactionAuthor(c.Viewer(), who)}
				return nil
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "removeReaction", Method: http.MethodDelete, Path: "/v1/messages/{message_id}/reactions",
		Tags: tags, Summary: "Remove a reaction from a message"},
		func(ctx context.Context, c *Caller, in *reactionDeleteIn) (*reactionOut, error) {
			id, err := in.id()
			if err != nil {
				return nil, err
			}
			if !c.AsServer() && in.UserID != "" && ids.UserID(in.UserID) != c.UserID {
				return nil, NewProblem("forbidden", "user_id must be the caller", "user_id")
			}
			out := &reactionOut{}
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if err := s.requireVisible(ctx, c, id); err != nil {
					return err
				}
				if err := messages.RemoveReaction(ctx, s.Keys, c.App.ID(), c.Messages(), id, in.Type, ids.UserID(in.UserID)); err != nil {
					return err
				}
				m, err := messages.Get(ctx, c.App.ID(), id)
				if err != nil {
					return err
				}
				out.Body.Message, err = s.renderOne(ctx, c, m)
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "listReplies", Method: http.MethodGet, Path: "/v1/messages/{message_id}/replies", Tags: tags,
		Summary: "List the replies of a thread, oldest first"},
		func(ctx context.Context, c *Caller, in *repliesIn) (*repliesOut, error) {
			id, err := in.id()
			if err != nil {
				return nil, err
			}
			out := &repliesOut{}
			out.Body.Messages = []render.Message{}
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				parent, err := messages.Get(ctx, c.App.ID(), id)
				if err != nil {
					return err
				}
				ch, err := loadChannel(ctx, c, ids.CID(parent.CID), channeltypes.ReadChannel)
				if err != nil {
					return err
				}
				if c, err = s.viewAs(ctx, c, in.AsUser, ids.CID(parent.CID)); err != nil {
					return err
				}
				visible, err := render.Filter(ctx, s.Keys, c.App.ID(), ch, c.Viewer())
				if err != nil {
					return err
				}
				if visible != nil && !visible(parent) {
					return messages.ErrNotFound
				}
				all, err := messages.Replies(ctx, c.App.ID(), parent, in.After, in.Limit)
				if err != nil {
					return err
				}
				list := make([]*messages.Message, 0, len(all))
				for _, m := range all {
					if visible == nil || visible(m) {
						list = append(list, m)
					}
				}
				set, err := render.Load(ctx, s.Keys, c.App.ID(), ch, render.People(list...))
				if err != nil {
					return err
				}
				if err := set.LoadMessages(ctx, list, c.Viewer().UserID); err != nil {
					return err
				}
				for _, m := range list {
					out.Body.Messages = append(out.Body.Messages, set.Message(c.Viewer(), m))
				}
				return nil
			})
			return out, err
		})
}
