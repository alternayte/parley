package messages

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
)

var urlPattern = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+`)

// FirstURL returns the first http or https URL of a text, without trailing punctuation, or "".
func FirstURL(text string) string {
	u := urlPattern.FindString(text)
	u = strings.TrimRight(u, ".,;:!?)]}*_~")
	if len(u) > 2048 {
		return ""
	}
	return u
}

// Preview is the OpenGraph preview of the first URL of a message (§11.3).
type Preview struct {
	URL         string `json:"url"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	ImageURL    string `json:"image_url,omitempty"`
	SiteName    string `json:"site_name,omitempty"`
}

// StoredPreview decodes the preview of a message, or nil.
func (m *Message) StoredPreview() *Preview {
	if m.Preview == nil || m.Preview.IsNull() {
		return nil
	}
	var p Preview
	if json.Unmarshal(m.Preview.Raw, &p) != nil || p.URL == "" {
		return nil
	}
	return &p
}

// SetPreview adds a preview to a message and appends message.updated. It does nothing and returns false when the
// message was deleted or its first URL changed since the fetch started.
func SetPreview(ctx context.Context, appID, id uuid.UUID, p Preview) (bool, error) {
	tx := drel.MustFromContext(ctx)
	var text, typ string
	var erased bool
	err := tx.QueryRow(ctx, `SELECT text, type, erased FROM messages WHERE app_id = $1 AND id = $2 FOR UPDATE`, appID, id).
		Scan(&text, &typ, &erased)
	if err != nil {
		return false, fmt.Errorf("load message for preview: %w", err)
	}
	if typ == TypeDeleted || erased || FirstURL(text) != p.URL {
		return false, nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		return false, err
	}
	var seq int64
	var cid string
	if err := tx.QueryRow(ctx, `UPDATE messages SET preview = $3 WHERE app_id = $1 AND id = $2 RETURNING seq, cid`, appID, id, b).
		Scan(&seq, &cid); err != nil {
		return false, fmt.Errorf("store preview: %w", err)
	}
	ch, err := channels.Get(ctx, appID, ids.CID(cid))
	if err != nil {
		return false, err
	}
	if _, err := events.Append(ctx, events.Event{AppID: appID, CID: cid, Seq: seq, Kind: events.MessageUpdated,
		Refs: map[string]string{"message_id": id.String()}, MembersVersion: ch.MembersVersion}); err != nil {
		return false, err
	}
	return true, nil
}
