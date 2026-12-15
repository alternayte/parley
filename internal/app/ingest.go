package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/ingest"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/privacy"
	"github.com/alternayte/parley/internal/users"
)

// ingestActor is the audit actor of ingest commands.
const ingestActor = "ingest"

// The data of each ingest command (Appendix F). The JSON Schemas at /v1/schemas/ come from these types.

// IngestUser is the data of user.upsert.
type IngestUser struct {
	ID     string          `json:"id"`
	Name   *string         `json:"name,omitempty"`
	Image  *string         `json:"image,omitempty"`
	Role   *string         `json:"role,omitempty"`
	Custom json.RawMessage `json:"custom,omitempty"`
	Email  *string         `json:"email,omitempty"`
	Locale *string         `json:"locale,omitempty"`
}

// IngestUserRef is the data of user.deactivate.
type IngestUserRef struct {
	ID string `json:"id"`
}

// IngestMember is one member of channel.upsert, and the data of member.add and member.remove.
type IngestMember struct {
	CID         string `json:"cid,omitempty"`
	UserID      string `json:"user_id"`
	ChannelRole string `json:"channel_role,omitempty"`
	Party       string `json:"party,omitempty"`
}

// IngestChannel is the data of channel.upsert.
type IngestChannel struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Name    *string         `json:"name,omitempty"`
	Image   *string         `json:"image,omitempty"`
	Custom  json.RawMessage `json:"custom,omitempty"`
	Members []IngestMember  `json:"members,omitempty"`
}

// IngestParty is the data of member.set_party.
type IngestParty struct {
	CID    string `json:"cid"`
	UserID string `json:"user_id"`
	Party  string `json:"party"`
}

// IngestStage is the data of channel.stage.
type IngestStage struct {
	CID   string `json:"cid"`
	Stage string `json:"stage"`
}

// IngestMessage is the data of message.send. A null or absent user_id sends a system message.
type IngestMessage struct {
	CID         string          `json:"cid"`
	UserID      *string         `json:"user_id"`
	Text        string          `json:"text"`
	Attachments []string        `json:"attachments,omitempty" doc:"External http(s) URLs"`
	Custom      json.RawMessage `json:"custom,omitempty"`
	ClientMsgID string          `json:"client_msg_id,omitempty"`
	Silent      bool            `json:"silent,omitempty"`
}

// IngestHold is the data of legal_hold.set and legal_hold.release: a cid or a user_id.
type IngestHold struct {
	CID        string `json:"cid,omitempty"`
	UserID     string `json:"user_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
	ReasonCode string `json:"reason_code,omitempty"`
}

// IngestNotification is the data of notification.create (Appendix F).
type IngestNotification struct {
	UserIDs   []string        `json:"user_ids"`
	Category  string          `json:"category"`
	Title     string          `json:"title"`
	Body      string          `json:"body,omitempty"`
	URL       string          `json:"url,omitempty"`
	Data      json.RawMessage `json:"data,omitempty" parley:"opaque"`
	GroupKey  string          `json:"group_key,omitempty"`
	ExpiresAt *time.Time      `json:"expires_at,omitempty"`
}

// IngestCommand is the envelope of every ingest command.
type IngestCommand struct {
	ID    string          `json:"id" doc:"<app_id>:<key>; the idempotency key of the command"`
	AppID string          `json:"app_id"`
	Type  string          `json:"type" enum:"user.upsert,user.deactivate,channel.upsert,member.add,member.remove,member.set_party,channel.stage,message.send,notification.create,legal_hold.set,legal_hold.release"`
	Data  json.RawMessage `json:"data"`
}

func decodeData(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return ingest.Permanent("data does not match the command type: %v", err)
	}
	return nil
}

func parseCID(s string) (ids.CID, error) {
	typ, id, ok := strings.Cut(s, ":")
	cid, err := ids.NewCID(typ, id)
	if !ok || err != nil {
		return "", ingest.Permanent("cid %q is not <type>:<id>", s)
	}
	return cid, nil
}

// ingestError makes a rule error of the server API permanent, with the problem detail as the reason. Other errors
// retry.
func ingestError(err error) error {
	if err == nil || errors.Is(err, ingest.ErrPermanent) {
		return err
	}
	var p *Problem
	if errors.As(toProblem(err), &p) && p.Status >= 400 && p.Status < 500 {
		return ingest.Permanent("%s (%s)", p.Detail, p.Code)
	}
	return err
}

// execIngest runs one ingest command in the app transaction of ctx, with the rules of a server token.
func (s *Server) execIngest(ctx context.Context, appID uuid.UUID, c ingest.Command) (func(), error) {
	var done func()
	err := s.runIngest(ctx, appID, c, &done)
	return done, ingestError(err)
}

func (s *Server) runIngest(ctx context.Context, appID uuid.UUID, c ingest.Command, done *func()) error {
	switch c.Type {
	case "user.upsert":
		var d IngestUser
		if err := decodeData(c.Data, &d); err != nil {
			return err
		}
		_, err := users.Upsert(ctx, appID, []users.Input{{ID: d.ID, Name: d.Name, Image: d.Image, Role: d.Role, Custom: d.Custom,
			Email: d.Email, Locale: d.Locale}})
		return err
	case "user.deactivate":
		var d IngestUserRef
		if err := decodeData(c.Data, &d); err != nil {
			return err
		}
		_, err := users.Deactivate(ctx, appID, ids.UserID(d.ID))
		return err
	case "channel.upsert":
		var d IngestChannel
		if err := decodeData(c.Data, &d); err != nil {
			return err
		}
		if d.ID == "" {
			return ingest.Permanent("channel.upsert needs a channel id")
		}
		members := make([]channels.MemberInput, 0, len(d.Members))
		for _, m := range d.Members {
			members = append(members, channels.MemberInput{UserID: ids.UserID(m.UserID), ChannelRole: m.ChannelRole, Party: m.Party})
		}
		in := channels.CreateInput{Type: d.Type, ID: d.ID, Custom: d.Custom, Members: members}
		if d.Name != nil {
			in.Name = *d.Name
		}
		if d.Image != nil {
			in.Image = *d.Image
		}
		created, err := channels.Create(ctx, s.Keys, appID, in)
		if err != nil || created.New {
			return err
		}
		cid := created.Channel.CID()
		if d.Name != nil || d.Image != nil || d.Custom != nil {
			if _, err := channels.Update(ctx, s.Keys, appID, cid, channels.Patch{Name: d.Name, Image: d.Image, Custom: d.Custom}, ""); err != nil {
				return err
			}
		}
		var add []channels.MemberInput
		for _, m := range members {
			if _, err := channels.GetMember(ctx, appID, cid, m.UserID); errors.Is(err, channels.ErrNotMember) {
				add = append(add, m)
			} else if err != nil {
				return err
			}
		}
		if len(add) > 0 {
			_, err = channels.AddMembers(ctx, s.Keys, appID, cid, add, "")
		}
		return err
	case "member.add", "member.remove":
		var d IngestMember
		if err := decodeData(c.Data, &d); err != nil {
			return err
		}
		cid, err := parseCID(d.CID)
		if err != nil {
			return err
		}
		if c.Type == "member.add" {
			_, err = channels.AddMembers(ctx, s.Keys, appID, cid,
				[]channels.MemberInput{{UserID: ids.UserID(d.UserID), ChannelRole: d.ChannelRole, Party: d.Party}}, "")
			return err
		}
		_, err = channels.RemoveMembers(ctx, s.Keys, appID, cid, []ids.UserID{ids.UserID(d.UserID)}, "")
		return err
	case "member.set_party":
		var d IngestParty
		if err := decodeData(c.Data, &d); err != nil {
			return err
		}
		cid, err := parseCID(d.CID)
		if err != nil {
			return err
		}
		_, err = channels.SetParty(ctx, s.Keys, appID, cid, ids.UserID(d.UserID), d.Party, ingestActor)
		return err
	case "channel.stage":
		var d IngestStage
		if err := decodeData(c.Data, &d); err != nil {
			return err
		}
		cid, err := parseCID(d.CID)
		if err != nil {
			return err
		}
		_, err = channels.MoveStage(ctx, s.Keys, appID, cid, d.Stage, ingestActor)
		return err
	case "message.send":
		var d IngestMessage
		if err := decodeData(c.Data, &d); err != nil {
			return err
		}
		cid, err := parseCID(d.CID)
		if err != nil {
			return err
		}
		in := messages.SendInput{CID: cid, Text: d.Text, Custom: d.Custom, ClientMsgID: d.ClientMsgID, Silent: d.Silent,
			Hook: s.beforeSend(appID), Flag: autoFlag(appID)}
		if d.UserID == nil {
			in.System = true
		} else {
			in.UserID = ids.UserID(*d.UserID)
		}
		for _, u := range d.Attachments {
			in.Attachments = append(in.Attachments, messages.AttachmentInput{URL: u})
		}
		sent, err := messages.Send(ctx, s.Keys, appID, messages.Caller{Server: true}, in)
		if err != nil {
			return err
		}
		if sent.New {
			m := sent.Message
			*done = func() { s.Enricher.Queue(appID, m.ID(), m.Text) }
		}
		return nil
	case "notification.create":
		var d IngestNotification
		if err := decodeData(c.Data, &d); err != nil {
			return err
		}
		_, err := s.createNotifications(ctx, appID, NotificationCreate{UserIDs: d.UserIDs, Category: d.Category, Title: d.Title,
			Body: d.Body, URL: d.URL, Data: d.Data, GroupKey: d.GroupKey, ExpiresAt: d.ExpiresAt})
		return err
	case "legal_hold.set", "legal_hold.release":
		var d IngestHold
		if err := decodeData(c.Data, &d); err != nil {
			return err
		}
		on := c.Type == "legal_hold.set"
		r := HoldBody{Reason: d.Reason, ReasonCode: d.ReasonCode}.reason()
		switch {
		case d.CID != "" && d.UserID == "":
			cid, err := parseCID(d.CID)
			if err != nil {
				return err
			}
			_, err = privacy.SetChannelHold(ctx, s.Keys, s.Anchor, appID, cid, ingestActor, on, r)
			return err
		case d.UserID != "" && d.CID == "":
			_, err := privacy.SetUserHold(ctx, s.Keys, s.Anchor, appID, ids.UserID(d.UserID), ingestActor, on, r)
			return err
		}
		return ingest.Permanent("%s needs a cid or a user_id, not both", c.Type)
	}
	return ingest.Permanent("the command type %q is not known", c.Type)
}

// afterIngest runs the erasures that waited for a released hold. It is idempotent: only waiting erasures run.
func (s *Server) afterIngest(ctx context.Context, appID uuid.UUID, c ingest.Command) error {
	if c.Type != "legal_hold.release" {
		return nil
	}
	var d IngestHold
	if err := json.Unmarshal(c.Data, &d); err != nil {
		return fmt.Errorf("decode legal_hold.release: %w", err)
	}
	return s.eraseWaiting(ctx, appID, d.CID, ids.UserID(d.UserID), ingestActor)
}
