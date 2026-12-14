package messages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/ids"
)

// ErrNotAttachable means an upload is still being scrubbed (SI-06).
var ErrNotAttachable = errors.New("the upload is not ready: its scrub is not done")

// AttachmentInput is one attachment of a send or an edit: an upload of the channel, or an external URL.
type AttachmentInput struct {
	UploadID string `json:"upload_id,omitempty"`
	URL      string `json:"url,omitempty"`
}

// StoredAttachment is one entry of messages.attachments. It holds references only.
type StoredAttachment struct {
	UploadID string `json:"upload_id,omitempty"`
	URL      string `json:"url,omitempty"`
}

// checkAttachments validates attachments (§7.2): at most 30; uploads of this channel by the sender whose scrub is
// done or not needed; external http(s) URLs in channels without a policy only (§9.6).
func checkAttachments(ctx context.Context, appID uuid.UUID, ch *channels.Channel, sender ids.UserID, server bool, in []AttachmentInput) (json.RawMessage, error) {
	if len(in) > MaxAttachments {
		return nil, invalid("a message has at most %d attachments", MaxAttachments)
	}
	out := make([]StoredAttachment, 0, len(in))
	for _, a := range in {
		switch {
		case a.UploadID != "" && a.URL == "":
			id, err := uuid.Parse(a.UploadID)
			if err != nil {
				return nil, invalid("attachment upload_id %q is not an upload of this channel", a.UploadID)
			}
			u, err := files.Get(ctx, appID, id)
			if errors.Is(err, files.ErrNotFound) || (err == nil && (u.CID != ch.ID().CID || (!server && (u.UserID == nil || *u.UserID != string(sender))))) {
				return nil, invalid("attachment upload_id %q is not an upload of this channel by the sender", a.UploadID)
			}
			if err != nil {
				return nil, err
			}
			if !u.Attachable() {
				return nil, ErrNotAttachable
			}
			out = append(out, StoredAttachment{UploadID: id.String()})
		case a.URL != "" && a.UploadID == "":
			if ch.PolicyVersionID != nil {
				return nil, invalid("a policy channel takes no external URL attachments; upload the file")
			}
			u, err := url.Parse(a.URL)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(a.URL) > 2048 {
				return nil, invalid("attachment url must be an http or https URL of at most 2048 bytes")
			}
			out = append(out, StoredAttachment{URL: a.URL})
		default:
			return nil, invalid("an attachment has either upload_id or url")
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encode attachments: %w", err)
	}
	return b, nil
}

// StoredAttachments decodes the stored attachments of a message.
func (m *Message) StoredAttachments() []StoredAttachment {
	var out []StoredAttachment
	_ = json.Unmarshal(m.Attachments.Raw, &out)
	return out
}
