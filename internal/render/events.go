package render

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/moderation"
	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/users"
)

// Events renders one event for each viewer, in the app transaction of ctx. A viewer without an entry receives
// nothing. A message that the viewer may not see becomes a seq.skip (§8.3).
func Events(ctx context.Context, keys *apps.Keyring, r events.Row, users []ids.UserID) (map[ids.UserID]Event, error) {
	viewers := make([]Viewer, len(users))
	for i, u := range users {
		viewers[i] = Viewer{UserID: u}
	}
	got, err := eventsFor(ctx, keys, r, viewers)
	if err != nil {
		return nil, err
	}
	out := make(map[ids.UserID]Event, len(got))
	for v, e := range got {
		out[v.UserID] = e
	}
	return out, nil
}

// NewMessages renders message.new events of one channel for one member, in order, with one read of the channel,
// the messages, the people and the blocks for all of them. Each event renders as Events renders it alone: a message
// that is gone or that the viewer may not see is a seq.skip. Sync uses it for the runs of new messages it returns.
func NewMessages(ctx context.Context, keys *apps.Keyring, rows []events.Row, viewer ids.UserID) ([]Event, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	app, cid := rows[0].AppID, rows[0].CID
	idList := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		if r.Kind != events.MessageNew || r.AppID != app || r.CID != cid {
			return nil, fmt.Errorf("render new messages: event %d is not a message.new of %s", r.ID, cid)
		}
		id, err := uuid.Parse(r.Refs["message_id"])
		if err != nil {
			return nil, err
		}
		idList[i] = id
	}
	found, err := messages.GetMany(ctx, app, idList)
	if err != nil {
		return nil, err
	}
	var list []*messages.Message
	var authors []ids.UserID
	for _, id := range idList {
		if m := found[id]; m != nil {
			list = append(list, m)
			if m.UserID != nil {
				authors = append(authors, ids.UserID(*m.UserID))
			}
		}
	}
	out := make([]Event, 0, len(rows))
	if len(list) == 0 {
		for _, r := range rows {
			out = append(out, Event{Type: "seq.skip", CID: r.CID, Seq: r.Seq})
		}
		return out, nil
	}
	ch, err := channels.Get(ctx, app, ids.CID(cid))
	if err != nil {
		return nil, err
	}
	set, err := Load(ctx, keys, app, ch, People(list...))
	if err != nil {
		return nil, err
	}
	if err := set.LoadNewMessages(ctx, list); err != nil {
		return nil, err
	}
	blocks := users.Blocks{}
	if len(authors) > 0 {
		if blocks, err = users.LoadBlocks(ctx, app, []ids.UserID{viewer}, authors); err != nil {
			return nil, err
		}
	}
	v := Viewer{UserID: viewer}
	for i, r := range rows {
		m := found[idList[i]]
		if m == nil || !set.Visible(v, blocks, m) {
			out = append(out, Event{Type: "seq.skip", CID: r.CID, Seq: r.Seq})
			continue
		}
		msg := set.Message(v, m)
		e := Event{Type: string(r.Kind), CID: r.CID, Seq: r.Seq, CreatedAt: r.CreatedAt}
		e.Message = &msg
		out = append(out, e)
	}
	return out, nil
}

// Backend renders one event for the customer's backend (a webhook or a bridge): at full, or with handles when
// handles is set (D-20, REQ-INT-007). ok is false when the event renders to nothing for the backend.
func Backend(ctx context.Context, keys *apps.Keyring, r events.Row, handles bool) (e Event, ok bool, err error) {
	v := Viewer{Server: !handles, Handles: handles}
	got, err := eventsFor(ctx, keys, r, []Viewer{v})
	if err != nil {
		return Event{}, false, err
	}
	e, ok = got[v]
	return e, ok, nil
}

func eventsFor(ctx context.Context, keys *apps.Keyring, r events.Row, viewers []Viewer) (map[Viewer]Event, error) {
	out := map[Viewer]Event{}
	err := func() error {
		base := Event{Type: string(r.Kind), CID: r.CID, Seq: r.Seq, CreatedAt: r.CreatedAt}
		put := func(v Viewer, e Event) error {
			out[v] = e
			return nil
		}
		switch r.Kind {
		case events.MessageNew, events.MessageUpdated, events.MessageDeleted:
			id, err := uuid.Parse(r.Refs["message_id"])
			if err != nil {
				return err
			}
			m, err := messages.Get(ctx, r.AppID, id)
			if errors.Is(err, messages.ErrNotFound) {
				if r.Kind == events.MessageNew {
					// Removed since (hard delete, truncate): the history shows seq.skip, so the event does too.
					for _, v := range viewers {
						if err := put(v, Event{Type: "seq.skip", CID: r.CID, Seq: r.Seq}); err != nil {
							return err
						}
					}
					return nil
				}
				if r.Kind != events.MessageDeleted {
					return nil
				}
				for _, v := range viewers {
					e := base
					empty := ""
					e.Message = &Message{ID: id.String(), CID: r.CID, Seq: r.Seq, Type: messages.TypeDeleted, Text: &empty,
						Attachments: []Attachment{}, Custom: json.RawMessage("{}")}
					if err := put(v, e); err != nil {
						return err
					}
				}
				return nil
			}
			if err != nil {
				return err
			}
			ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
			if err != nil {
				return err
			}
			set, err := Load(ctx, keys, r.AppID, ch, People(m))
			if err != nil {
				return err
			}
			if r.Kind == events.MessageNew {
				err = set.LoadNewMessages(ctx, []*messages.Message{m})
			} else {
				err = set.LoadMessages(ctx, []*messages.Message{m}, userIDs(viewers)...)
			}
			if err != nil {
				return err
			}
			blocks, err := blocksOf(ctx, r.AppID, viewers, m)
			if err != nil {
				return err
			}
			for _, v := range viewers {
				if !set.Visible(v, blocks, m) {
					if r.Kind == events.MessageNew {
						if err := put(v, Event{Type: "seq.skip", CID: r.CID, Seq: r.Seq}); err != nil {
							return err
						}
					}
					continue
				}
				msg := set.Message(v, m)
				e := base
				e.Message = &msg
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.ReactionNew, events.ReactionDeleted:
			id, err := uuid.Parse(r.Refs["message_id"])
			if err != nil {
				return err
			}
			m, err := messages.Get(ctx, r.AppID, id)
			if errors.Is(err, messages.ErrNotFound) {
				return nil // removed since
			}
			if err != nil {
				return err
			}
			ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
			if err != nil {
				return err
			}
			who, err := RefUser(ctx, r.AppID, ch, r.Refs["user"])
			if err != nil {
				return err
			}
			set, err := Load(ctx, keys, r.AppID, ch, append(People(m), who))
			if err != nil {
				return err
			}
			if err := set.LoadMessages(ctx, []*messages.Message{m}, userIDs(viewers)...); err != nil {
				return err
			}
			blocks, err := blocksOf(ctx, r.AppID, viewers, m)
			if err != nil {
				return err
			}
			for _, v := range viewers {
				if !set.Visible(v, blocks, m) {
					continue
				}
				msg := set.Message(v, m)
				e := base
				e.Message = &msg
				e.Reaction = &Reaction{MessageID: id.String(), Type: r.Refs["type"], User: set.ReactionAuthor(v, who)}
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.MessageRead:
			ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
			if err != nil {
				return err
			}
			reader, err := RefUser(ctx, r.AppID, ch, r.Refs["user"])
			if err != nil || reader == "" {
				return err // an erased reader names no one
			}
			set, err := Load(ctx, keys, r.AppID, ch, []ids.UserID{reader})
			if err != nil {
				return err
			}
			seq, _ := strconv.ParseInt(r.Refs["last_read_seq"], 10, 64)
			receipts := "rendered"
			if set.View.Policy != nil {
				receipts = set.View.Policy.Metadata.Receipts
			}
			var count *int
			if receipts == "count" {
				n, err := channels.ReadCount(ctx, r.AppID, ids.CID(r.CID), seq)
				if err != nil {
					return err
				}
				count = &n
			}
			for _, v := range viewers {
				e := base
				e.LastReadSeq = seq
				ref := set.Ref(v, reader)
				switch {
				case v.UserID == reader && !v.backend(), v.Server:
					e.User = &ref
				case receipts == "none":
					continue // no read state of others (§9.6)
				case receipts == "count":
					e.ReadCount = count
				case ref.Level() == disclosure.Hidden:
					// A hidden reader is counted only: the event names no reader.
				default:
					e.User = &ref
				}
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.ChannelCreated, events.ChannelUpdated, events.ChannelTruncated, events.ChannelDeleted, events.ChannelStageChanged,
			events.ChannelLegalHoldChanged:
			base.Reason = r.Refs["reason"]
			ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
			if errors.Is(err, channels.ErrNotFound) {
				for _, v := range viewers {
					if err := put(v, base); err != nil {
						return err
					}
				}
				return nil
			}
			if err != nil {
				return err
			}
			set, err := Load(ctx, keys, r.AppID, ch, []ids.UserID{ids.UserID(ch.CreatedBy)})
			if err != nil {
				return err
			}
			for _, v := range viewers {
				c := set.Channel(v, ch)
				e := base
				e.Channel = &c
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.MemberAdded, events.MemberRemoved, events.MemberUpdated:
			ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
			if err != nil {
				return err
			}
			who, err := RefUser(ctx, r.AppID, ch, r.Refs["member"])
			if err != nil || who == "" {
				return err // an erased member names no one
			}
			set, err := Load(ctx, keys, r.AppID, ch, []ids.UserID{who})
			if err != nil {
				return err
			}
			role := ""
			if m, err := channels.GetMember(ctx, r.AppID, ids.CID(r.CID), who); err == nil {
				role = m.ChannelRole
			}
			for _, v := range viewers {
				ref := set.Ref(v, who)
				if ref.Level() == "hidden" && v.UserID != who {
					continue
				}
				e := base
				e.Member = &Member{User: ref, ChannelRole: role}
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.ChannelHidden, events.ChannelVisible:
			e := base
			e.CID = r.Refs["cid"]
			for _, v := range viewers {
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.NotificationNew:
			id, err := uuid.Parse(r.Refs["notification_id"])
			if err != nil {
				return err
			}
			n, err := notifications.Get(ctx, r.AppID, id)
			if errors.Is(err, notifications.ErrNotFound) {
				return nil // deleted since: the client learns it from notification.deleted
			}
			if err != nil {
				return err
			}
			for _, v := range viewers {
				// A member viewer sees only its own listed notifications.
				if !v.backend() && (v.UserID != n.UserID || !n.Listed) {
					continue
				}
				list, err := Notifications(ctx, keys, r.AppID, v, []*notifications.Notification{n})
				if err != nil {
					return err
				}
				e := base
				e.Notification = &list[0]
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.NotificationRead, events.NotificationDeleted:
			for _, v := range viewers {
				if !v.backend() && string(v.UserID) != r.UserID {
					continue
				}
				e := base
				e.NotificationID = r.Refs["notification_id"]
				e.All = r.Refs["all"] == "true"
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.NotificationPushRequested:
			return pushRequested(ctx, keys, r, base, viewers, put)
		case events.NotificationEmailRequested:
			return emailRequested(ctx, keys, r, base, viewers, put)
		case events.FlagNew, events.ReportNew:
			id, err := uuid.Parse(r.Refs["flag_id"])
			if err != nil {
				return err
			}
			f, err := moderation.Get(ctx, id)
			if errors.Is(err, moderation.ErrNotFound) {
				return nil // deleted since (user delete)
			}
			if err != nil {
				return err
			}
			for _, v := range viewers {
				if !v.backend() {
					continue
				}
				items, err := Flags(ctx, keys, r.AppID, v, []*moderation.Flag{f})
				if err != nil {
					return err
				}
				if len(items) == 0 {
					continue
				}
				e := base
				e.Flag = &items[0]
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.UserBanned, events.UserUnbanned:
			if t, err := time.Parse(time.RFC3339, r.Refs["expires_at"]); err == nil {
				base.ExpiresAt = &t
			}
			if r.CID == "" {
				profiles, err := channels.Profiles(ctx, r.AppID, []ids.UserID{ids.UserID(r.UserID)})
				if err != nil {
					return err
				}
				ref := AppRef(profileOf(profiles, ids.UserID(r.UserID)))
				for _, v := range viewers {
					e := base
					e.User = &ref
					if err := put(v, e); err != nil {
						return err
					}
				}
				return nil
			}
			// A channel ban names the member through the channel's view; a hidden member is left out (§9.5).
			ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
			if err != nil {
				return err
			}
			who, err := RefUser(ctx, r.AppID, ch, r.Refs["member"])
			if err != nil || who == "" {
				return err
			}
			set, err := Load(ctx, keys, r.AppID, ch, []ids.UserID{who})
			if err != nil {
				return err
			}
			for _, v := range viewers {
				ref := set.Ref(v, who)
				if ref.Level() == disclosure.Hidden && v.UserID != who {
					continue
				}
				e := base
				e.User = &ref
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.UserUpdated, events.UserDeleted, events.UserPresenceChanged:
			profiles, err := channels.Profiles(ctx, r.AppID, []ids.UserID{ids.UserID(r.UserID)})
			if err != nil {
				return err
			}
			ref := AppRef(profiles[ids.UserID(r.UserID)])
			if r.Kind == events.UserPresenceChanged {
				online := r.Refs["online"] == "true"
				base.Online = &online
			}
			for _, v := range viewers {
				e := base
				e.User = &ref
				if err := put(v, e); err != nil {
					return err
				}
			}
		}
		return nil
	}()
	return out, err
}

// RefUser maps a person in the refs of a channel event to a user ID: in a record channel the refs hold subject IDs
// (D-22). An erased subject maps to "".
func RefUser(ctx context.Context, appID uuid.UUID, ch *channels.Channel, ref string) (ids.UserID, error) {
	if !ch.Record || ref == "" {
		return ids.UserID(ref), nil
	}
	m, err := records.Users(ctx, appID, ch.ID().CID, []string{ref})
	if err != nil {
		return "", err
	}
	return m[ref], nil
}

// blocksOf loads the blocks of the viewers against the sender of m.
func blocksOf(ctx context.Context, app uuid.UUID, viewers []Viewer, m *messages.Message) (users.Blocks, error) {
	us := userIDs(viewers)
	if m.UserID == nil || len(us) == 0 {
		return users.Blocks{}, nil
	}
	return users.LoadBlocks(ctx, app, us, []ids.UserID{ids.UserID(*m.UserID)})
}

// userIDs returns the user IDs of the member viewers.
func userIDs(viewers []Viewer) []ids.UserID {
	out := make([]ids.UserID, 0, len(viewers))
	for _, v := range viewers {
		if !v.backend() {
			out = append(out, v.UserID)
		}
	}
	return out
}

// pushRequested renders a delegate push (§13.4) for full backends only: the content renders through the resolver
// for the recipient, as a built-in push would. Nothing renders when the recipient may no longer see the cause.
func pushRequested(ctx context.Context, keys *apps.Keyring, r events.Row, base Event, viewers []Viewer, put func(Viewer, Event) error) error {
	recipient := ids.UserID(r.Refs["recipient"])
	causeID, err := strconv.ParseInt(r.Refs["event_log_id"], 10, 64)
	if err != nil {
		return fmt.Errorf("event %d: event_log_id: %w", r.ID, err)
	}
	cause, err := events.Get(ctx, causeID)
	if errors.Is(err, events.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	e := base
	e.Recipient, e.CauseEventID, e.CID = string(recipient), causeID, cause.CID
	if r.Refs["badge_only"] != "true" {
		content, ok, err := Push(ctx, keys, cause, recipient)
		if err != nil || !ok {
			return err
		}
		e.Push = &content
	}
	badge, err := Badge(ctx, r.AppID, recipient)
	if err != nil {
		return err
	}
	e.Badge = &badge
	for _, v := range viewers {
		if v.Server {
			if err := put(v, e); err != nil {
				return err
			}
		}
	}
	return nil
}

// emailRequested renders a delegate digest (§13.4) for full backends only, through the resolver for the recipient
// at send time. Nothing renders when nothing is unread now.
func emailRequested(ctx context.Context, keys *apps.Keyring, r events.Row, base Event, viewers []Viewer, put func(Viewer, Event) error) error {
	recipient := ids.UserID(r.Refs["recipient"])
	d, err := Digest(ctx, keys, r.AppID, recipient)
	if err != nil || len(d.Channels) == 0 {
		return err
	}
	subject, text, html, err := DigestMessage(d, "")
	if err != nil {
		return err
	}
	e := base
	e.Recipient = string(recipient)
	e.Email = &EmailContent{DigestID: r.Refs["digest_id"], Subject: subject, Text: text, HTML: html, Digest: d}
	for _, v := range viewers {
		if v.Server {
			if err := put(v, e); err != nil {
				return err
			}
		}
	}
	return nil
}
