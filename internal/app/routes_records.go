package app

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/records"
)

type verifyOut struct{ Body records.ChainReport }

// RevisionView is one stored revision of a record message.
type RevisionView struct {
	Revision int             `json:"revision"`
	Text     string          `json:"text"`
	Custom   json.RawMessage `json:"custom" parley:"opaque"`
}

// RevisionList holds the revisions of a record message, oldest first.
type RevisionList struct {
	MessageID string         `json:"message_id"`
	Revisions []RevisionView `json:"revisions"`
}

func (RevisionList) parleyPayload() {}

type revisionsOut struct{ Body RevisionList }

// recordChannel loads a record channel for an auditor: a server token, or a dashboard app admin or auditor.
// Other callers need the grant of the action on the channel type (Appendix B.2).
func recordChannel(ctx context.Context, c *Caller, cid ids.CID, action channeltypes.Action) (*channels.Channel, error) {
	var ch *channels.Channel
	var err error
	if c.auditor() {
		ch, err = channels.Get(ctx, c.App.ID(), cid)
	} else {
		ch, err = loadChannel(ctx, c, cid, action)
	}
	if err != nil {
		return nil, err
	}
	if !ch.Record {
		return nil, NewProblem("not_record_channel", "the channel is not a record channel", "")
	}
	return ch, nil
}

// readerActor is how an audit row about a record channel names the reader: a user by subject (D-22).
func (s *Server) readerActor(ctx context.Context, c *Caller, ch *channels.Channel) (string, error) {
	if c.Kind != KindUser {
		return c.Actor(), nil
	}
	sub, err := records.SubjectOf(ctx, s.Keys, c.App.ID(), ch.ID().CID, c.UserID)
	return "user:" + sub, err
}

func (s *Server) recordRoutes(api huma.API) {
	tags := []string{"Records"}
	handle(s, api, needAppCaller, huma.Operation{OperationID: "verifyRecordChannel", Method: http.MethodGet,
		Path: "/v1/channels/{type}/{id}/record/verify", Tags: tags,
		Summary: "Check the hash chain and the anchors of a record channel (a server token or an auditor)"},
		func(ctx context.Context, c *Caller, in *ChannelPath) (*verifyOut, error) {
			if !c.auditor() {
				return nil, NewProblem("forbidden", "only a server token or an auditor checks a record chain", "")
			}
			var out *verifyOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				ch, err := recordChannel(ctx, c, in.cid(), channeltypes.ReadChannel)
				if err != nil {
					return err
				}
				rep, err := records.Verify(ctx, c.App.ID(), ch.ID().CID, s.anchorPublic())
				out = &verifyOut{Body: rep}
				return err
			})
			return out, err
		})
	handle(s, api, needAppCaller, huma.Operation{OperationID: "getMessageRevisions", Method: http.MethodGet,
		Path: "/v1/messages/{message_id}/revisions", Tags: tags,
		Summary: "Read every revision of a record message (auditors, when the policy keeps edit history for them)"},
		func(ctx context.Context, c *Caller, in *MessagePath) (*revisionsOut, error) {
			id, err := uuid.Parse(in.MessageID)
			if err != nil {
				return nil, messages.ErrNotFound
			}
			var out *revisionsOut
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				m, err := messages.Get(ctx, c.App.ID(), id)
				if err != nil {
					return err
				}
				ch, err := recordChannel(ctx, c, ids.CID(m.CID), channeltypes.ReadRevisions)
				if err != nil {
					return err
				}
				def, err := ch.Policy()
				if err != nil {
					return err
				}
				if def != nil && def.Metadata.EditHistory != "auditors" {
					return NewProblem("forbidden", "the policy of the channel keeps no edit history for readers", "")
				}
				list, err := messages.RecordRevisions(ctx, s.Keys, c.App.ID(), m)
				if err != nil {
					return err
				}
				actor, err := s.readerActor(ctx, c, ch)
				if err != nil {
					return err
				}
				// SI-11: each read of record content by an auditor writes an audit row.
				if err := audit.App(ctx, c.App.ID(), actor, "record.revisions_read", ch.ID().CID,
					map[string]any{"message_id": id.String()}); err != nil {
					return err
				}
				body := RevisionList{MessageID: id.String(), Revisions: []RevisionView{}}
				for _, r := range list {
					body.Revisions = append(body.Revisions, RevisionView{Revision: r.Revision, Text: r.Text, Custom: r.Custom})
				}
				out = &revisionsOut{Body: body}
				return nil
			})
			return out, err
		})
}
