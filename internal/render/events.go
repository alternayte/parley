package render

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/records"
	"github.com/alternayte/parley/internal/users"
)

// Events renders one event for each viewer, in the app transaction of ctx. A viewer without an entry receives
// nothing. A message that the viewer may not see becomes a seq.skip (§8.3).
func Events(ctx context.Context, keys *apps.Keyring, r events.Row, viewers []ids.UserID) (map[ids.UserID]Event, error) {
	out := map[ids.UserID]Event{}
	err := func() error {
		base := Event{Type: string(r.Kind), CID: r.CID, Seq: r.Seq, CreatedAt: r.CreatedAt}
		put := func(v ids.UserID, e Event) error {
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
			if err := set.LoadMessages(ctx, []*messages.Message{m}, viewers...); err != nil {
				return err
			}
			blocks, err := blocksOf(ctx, r.AppID, viewers, m)
			if err != nil {
				return err
			}
			for _, v := range viewers {
				if !set.Visible(Viewer{UserID: v}, blocks, m) {
					if r.Kind == events.MessageNew {
						if err := put(v, Event{Type: "seq.skip", CID: r.CID, Seq: r.Seq}); err != nil {
							return err
						}
					}
					continue
				}
				msg := set.Message(Viewer{UserID: v}, m)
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
			if err := set.LoadMessages(ctx, []*messages.Message{m}, viewers...); err != nil {
				return err
			}
			blocks, err := blocksOf(ctx, r.AppID, viewers, m)
			if err != nil {
				return err
			}
			for _, v := range viewers {
				if !set.Visible(Viewer{UserID: v}, blocks, m) {
					continue
				}
				msg := set.Message(Viewer{UserID: v}, m)
				e := base
				e.Message = &msg
				e.Reaction = &Reaction{MessageID: id.String(), Type: r.Refs["type"], User: set.ReactionAuthor(Viewer{UserID: v}, who)}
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
				ref := set.Ref(Viewer{UserID: v}, reader)
				switch {
				case v == reader:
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
		case events.ChannelCreated, events.ChannelUpdated, events.ChannelTruncated, events.ChannelDeleted, events.ChannelStageChanged:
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
				c := set.Channel(Viewer{UserID: v}, ch)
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
				ref := set.Ref(Viewer{UserID: v}, who)
				if ref.Level() == "hidden" && v != who {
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
func blocksOf(ctx context.Context, app uuid.UUID, viewers []ids.UserID, m *messages.Message) (users.Blocks, error) {
	if m.UserID == nil {
		return users.Blocks{}, nil
	}
	return users.LoadBlocks(ctx, app, viewers, []ids.UserID{ids.UserID(*m.UserID)})
}
