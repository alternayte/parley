package messages

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/records"
)

// person returns how the rows of a channel name a user: the user ID, or the record subject ID (D-22).
func person(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, ch *channels.Channel, user ids.UserID) (string, error) {
	return records.Ref(ctx, keys, appID, ch.ID().CID, ch.Record, user)
}

// actingUser is the user who acts, or empty for the server (the system subject in a record channel).
func actingUser(c Caller) ids.UserID {
	if c.Server {
		return ""
	}
	return c.UserID
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func uuidOrNil(id *uuid.UUID) any {
	if id == nil {
		return nil
	}
	return id.String()
}

func anyList(list []string) any {
	if list == nil {
		return nil
	}
	out := make([]any, len(list))
	for i, v := range list {
		out[i] = v
	}
	return out
}

// attachmentIDs lists the upload IDs of stored attachments.
func attachmentIDs(raw []byte) []any {
	var list []StoredAttachment
	_ = json.Unmarshal(raw, &list)
	out := []any{}
	for _, a := range list {
		if a.UploadID != "" {
			out = append(out, a.UploadID)
		}
	}
	return out
}

// displayNames returns the display names of the uploads of stored attachments, in order.
func displayNames(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, raw []byte) ([]string, error) {
	var list []StoredAttachment
	_ = json.Unmarshal(raw, &list)
	var idList []uuid.UUID
	for _, a := range list {
		if id, err := uuid.Parse(a.UploadID); err == nil {
			idList = append(idList, id)
		}
	}
	ups, err := files.GetMany(ctx, appID, idList)
	if err != nil {
		return nil, err
	}
	if err := files.OpenNames(ctx, keys, appID, ups); err != nil {
		return nil, err
	}
	var out []string
	for _, id := range idList {
		if u := ups[id]; u != nil {
			out = append(out, u.DisplayName)
		}
	}
	return out, nil
}

// hydrate maps the record subjects of record messages back to user IDs (§10.1): the sender, mentions and thread
// participants. The rows hold subject IDs only; an erased subject maps to nothing. Text and custom data stay empty
// until Decrypt.
func hydrate(ctx context.Context, appID uuid.UUID, list ...*Message) error {
	byCID := map[string][]*Message{}
	for _, m := range list {
		if m != nil && m.Record {
			byCID[m.CID] = append(byCID[m.CID], m)
		}
	}
	for cid, ms := range byCID {
		var subjects []string
		for _, m := range ms {
			if m.SubjectID != nil {
				subjects = append(subjects, *m.SubjectID)
			}
			subjects = append(subjects, m.Mentions...)
			subjects = append(subjects, m.ThreadParticipants...)
		}
		users, err := records.Users(ctx, appID, cid, subjects)
		if err != nil {
			return err
		}
		mapList := func(in []string) []string {
			out := make([]string, 0, len(in))
			for _, s := range in {
				if u, ok := users[s]; ok {
					out = append(out, string(u))
				}
			}
			return out
		}
		for _, m := range ms {
			m.UserID = nil
			if m.SubjectID != nil {
				if u, ok := users[*m.SubjectID]; ok {
					v := string(u)
					m.UserID = &v
				}
			}
			m.Mentions = mapList(m.Mentions)
			m.ThreadParticipants = mapList(m.ThreadParticipants)
		}
	}
	return nil
}

// Decrypt fills the text, custom data and attachment display names of record messages from the record log
// (§10.1). A message whose author is erased reads as erased, with no text.
func Decrypt(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, list ...*Message) error {
	byCID := map[string][]*Message{}
	for _, m := range list {
		if m != nil && m.Record && !m.decrypted {
			byCID[m.CID] = append(byCID[m.CID], m)
		}
	}
	for cid, ms := range byCID {
		want := make([]records.Want, 0, len(ms))
		for _, m := range ms {
			if m.SubjectID != nil {
				want = append(want, records.Want{MessageID: m.ID(), Revision: m.CurrentRevision, Author: *m.SubjectID})
			}
		}
		got, err := records.Contents(ctx, keys, appID, cid, want)
		if err != nil {
			return err
		}
		for _, m := range ms {
			m.decrypted = true
			var c *records.Content
			if m.SubjectID != nil {
				c = got[records.Want{MessageID: m.ID(), Revision: m.CurrentRevision, Author: *m.SubjectID}]
			}
			if c == nil {
				m.Erased = true
				m.Text, m.Custom = "", db.JSON{Raw: json.RawMessage("{}")}
				continue
			}
			m.Text = c.Text
			m.Custom = db.JSON{Raw: c.Custom}.Object()
		}
	}
	return nil
}

// Revision is one stored revision of a record message.
type Revision struct {
	Revision int
	Text     string
	Custom   json.RawMessage
}

// RecordRevisions returns every revision of a record message, oldest first (§10.2). Revisions of an erased author
// are missing.
func RecordRevisions(ctx context.Context, keys *apps.Keyring, appID uuid.UUID, m *Message) ([]Revision, error) {
	if !m.Record || m.SubjectID == nil {
		return []Revision{}, nil
	}
	n, err := records.Revisions(ctx, appID, m.CID, m.ID())
	if err != nil {
		return nil, err
	}
	want := make([]records.Want, 0, n)
	for r := 1; r <= n; r++ {
		want = append(want, records.Want{MessageID: m.ID(), Revision: r, Author: *m.SubjectID})
	}
	got, err := records.Contents(ctx, keys, appID, m.CID, want)
	if err != nil {
		return nil, err
	}
	out := []Revision{}
	for _, w := range want {
		if c := got[w]; c != nil {
			out = append(out, Revision{Revision: w.Revision, Text: c.Text, Custom: db.JSON{Raw: c.Custom}.Object().Raw})
		}
	}
	return out, nil
}
