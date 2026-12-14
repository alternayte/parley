package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/hooks"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
)

// HookMessage is the message that the before-send hook judges, at full (the hook is the customer's backend, §12.2).
type HookMessage struct {
	CID             string                      `json:"cid"`
	Type            string                      `json:"type" enum:"regular,reply,system"`
	Text            string                      `json:"text"`
	Custom          json.RawMessage             `json:"custom" parley:"opaque"`
	Attachments     []messages.AttachmentInput  `json:"attachments"`
	Mentions        []disclosure.ParticipantRef `json:"mentioned_users"`
	ParentID        string                      `json:"parent_id,omitempty"`
	QuotedMessageID string                      `json:"quoted_message_id,omitempty"`
	Audience        []string                    `json:"audience,omitempty"`
	Silent          bool                        `json:"silent,omitempty"`
	ClientMsgID     string                      `json:"client_msg_id,omitempty"`
}

// HookRequest is the body of a before-send hook call: {message, user, channel} at full.
type HookRequest struct {
	Message HookMessage                `json:"message"`
	User    *disclosure.ParticipantRef `json:"user"`
	Channel render.Channel             `json:"channel"`
}

func (HookRequest) parleyPayload() {}

// beforeSend returns the hook step of the send path for an app (§4.1 step 3).
func (s *Server) beforeSend(appID uuid.UUID) func(ctx context.Context, call messages.HookCall) (*messages.HookAnswer, error) {
	return func(ctx context.Context, call messages.HookCall) (*messages.HookAnswer, error) {
		h, err := hooks.Get(ctx, appID, call.Channel.Type)
		if errors.Is(err, hooks.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !h.Enabled {
			return nil, nil
		}
		body, err := s.hookBody(ctx, appID, call)
		if err != nil {
			return nil, err
		}
		a := s.Hooks.Call(ctx, h, body)
		switch a.Action {
		case "reject":
			reason := a.Reason
			if reason == "" {
				reason = "the hook gave no reason"
			}
			return &messages.HookAnswer{Reject: true, Reason: reason}, nil
		case "rewrite":
			rw := &messages.HookRewrite{Text: a.Message.Text, Custom: a.Message.Custom}
			if a.Message.Attachments != nil {
				list := make([]messages.AttachmentInput, 0, len(a.Message.Attachments))
				for _, raw := range a.Message.Attachments {
					var in messages.AttachmentInput
					if err := json.Unmarshal(raw, &in); err != nil {
						return nil, fmt.Errorf("%w: the hook rewrote an attachment that is not {upload_id} or {url}", messages.ErrHookRejected)
					}
					list = append(list, in)
				}
				rw.Attachments = &list
			}
			return &messages.HookAnswer{Rewrite: rw}, nil
		}
		return nil, nil
	}
}

// hookBody renders the message, its sender and the channel at full.
func (s *Server) hookBody(ctx context.Context, appID uuid.UUID, call messages.HookCall) ([]byte, error) {
	ch := call.Channel
	people := []ids.UserID{ids.UserID(ch.CreatedBy)}
	if call.Sender != "" {
		people = append(people, call.Sender)
	}
	mentions := call.Mentions
	if ch.Record {
		// A record channel names people by subject (D-22); the hook sees them as users.
		mentions = []string{}
		for _, id := range call.Input.Mentions {
			mentions = append(mentions, string(id))
		}
	}
	for _, m := range mentions {
		people = append(people, ids.UserID(m))
	}
	set, err := render.Load(ctx, s.Keys, appID, ch, people)
	if err != nil {
		return nil, err
	}
	v := render.Viewer{Server: true}
	in := call.Input
	m := HookMessage{CID: ch.ID().CID, Type: messages.TypeRegular, Text: in.Text, Custom: in.Custom, Attachments: in.Attachments,
		Mentions: []disclosure.ParticipantRef{}, Audience: call.Audience, Silent: in.Silent, ClientMsgID: in.ClientMsgID}
	if m.Custom == nil {
		m.Custom = json.RawMessage("{}")
	}
	if m.Attachments == nil {
		m.Attachments = []messages.AttachmentInput{}
	}
	if in.System {
		m.Type = messages.TypeSystem
	}
	if in.ParentID != nil {
		m.Type, m.ParentID = messages.TypeReply, in.ParentID.String()
	}
	if in.QuotedID != nil {
		m.QuotedMessageID = in.QuotedID.String()
	}
	for _, id := range mentions {
		m.Mentions = append(m.Mentions, set.Ref(v, ids.UserID(id)))
	}
	req := HookRequest{Message: m, Channel: set.Channel(v, ch)}
	if call.Sender != "" {
		r := set.Ref(v, call.Sender)
		req.User = &r
	}
	return json.Marshal(req)
}
