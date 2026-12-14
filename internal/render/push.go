package render

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/notifications"
)

// PushContent is the text of a push or a delegate request for one recipient (§13.2, §13.4).
type PushContent struct {
	Title string            `json:"title"`
	Body  string            `json:"body"`
	Data  map[string]string `json:"data" doc:"IDs only: cid, message_id or notification_id"`
}

// Default texts of the push content modes (§13.2).
const (
	pushNewMessage = "New message"
	pushChannel    = "a conversation"
)

// Push renders the push for one recipient of an event: a new message or a notification. ok is false when the
// recipient may not see it now (removed, deleted, outside the audience, blocked). The sender renders through the
// resolver for the recipient (SI-19); content mode hidden shows neither the sender nor the text.
func Push(ctx context.Context, keys *apps.Keyring, r events.Row, recipient ids.UserID) (PushContent, bool, error) {
	switch r.Kind {
	case events.NotificationNew:
		id, err := uuid.Parse(r.Refs["notification_id"])
		if err != nil {
			return PushContent{}, false, err
		}
		n, err := notifications.Get(ctx, r.AppID, id)
		if errors.Is(err, notifications.ErrNotFound) {
			return PushContent{}, false, nil
		}
		if err != nil || n.UserID != recipient {
			return PushContent{}, false, err
		}
		data := map[string]string{"notification_id": n.ID.String()}
		if n.CID != "" {
			data["cid"] = string(n.CID)
		}
		return PushContent{Title: n.Title, Body: n.Body, Data: data}, true, nil
	case events.MessageNew:
	default:
		return PushContent{}, false, nil
	}
	id, err := uuid.Parse(r.Refs["message_id"])
	if err != nil {
		return PushContent{}, false, err
	}
	m, err := messages.Get(ctx, r.AppID, id)
	if errors.Is(err, messages.ErrNotFound) {
		return PushContent{}, false, nil
	}
	if err != nil {
		return PushContent{}, false, err
	}
	if m.DeletedAt != nil || m.Erased || m.Type == messages.TypeDeleted {
		return PushContent{}, false, nil
	}
	ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
	if errors.Is(err, channels.ErrNotFound) {
		return PushContent{}, false, nil
	}
	if err != nil {
		return PushContent{}, false, err
	}
	ct, err := channeltypes.Get(ctx, r.AppID, ch.Type)
	if err != nil {
		return PushContent{}, false, err
	}
	set, err := Load(ctx, keys, r.AppID, ch, People(m))
	if err != nil {
		return PushContent{}, false, err
	}
	if err := set.LoadMessages(ctx, []*messages.Message{m}, recipient); err != nil {
		return PushContent{}, false, err
	}
	v := Viewer{UserID: recipient}
	blocks, err := blocksOf(ctx, r.AppID, []Viewer{v}, m)
	if err != nil {
		return PushContent{}, false, err
	}
	if !set.Visible(v, blocks, m) {
		return PushContent{}, false, nil
	}
	channel := ch.Name
	mode := ct.Config.PushContentMode
	sender, text := contentOf(set.Message(v, m), mode)
	if channel == "" {
		channel = sender
		if channel == "" {
			channel = pushChannel
		}
	}
	tpl := ct.Config.PushTemplate
	if tpl == "" {
		tpl = "New message in {{channel}}"
	}
	body := strings.NewReplacer("{{sender}}", sender, "{{channel}}", channel, "{{text}}", text).Replace(tpl)
	body = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(body), ":"))
	if body == "" {
		body = pushNewMessage
	}
	if r := []rune(body); len(r) > 500 {
		body = string(r[:500])
	}
	title := channel
	return PushContent{Title: title, Body: body, Data: map[string]string{"cid": r.CID, "message_id": m.ID().String()}}, true, nil
}

// Badge is the number on the app icon: unread messages in channels that are not muted, and unread notifications
// (§13.2), at most 999.
func Badge(ctx context.Context, appID uuid.UUID, user ids.UserID) (int, error) {
	total, _, err := messages.UnreadTotal(ctx, appID, user)
	if err != nil {
		return 0, err
	}
	_, unread, err := notifications.Counts(ctx, appID, user)
	if err != nil {
		return 0, err
	}
	return min(total+unread, 999), nil
}

// contentOf returns the sender and text of a message that a push or a digest may show in a content mode: full shows
// both, sender_only shows the sender with "New message", hidden (the default) shows neither (§13.2).
func contentOf(msg Message, mode string) (sender, text string) {
	if msg.User != nil {
		sender = msg.User.Name()
	}
	if msg.Text != nil {
		text = *msg.Text
	}
	if text == "" && len(msg.Attachments) > 0 {
		text = "Sent a file"
	}
	switch mode {
	case "full":
		return sender, text
	case "sender_only":
		return sender, pushNewMessage
	default:
		return "", ""
	}
}
