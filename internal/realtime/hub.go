package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/users"
)

type userKey struct {
	app  uuid.UUID
	user ids.UserID
}

type channelKey struct {
	app uuid.UUID
	cid string
}

type memberEntry struct {
	version int64
	users   []ids.UserID
}

// Hub holds the sockets of this node and sends each event to the sockets of its recipients (§8.2).
type Hub struct {
	DB     *db.DB
	Auth   *auth.Authenticator
	Source Source
	Tailer *Tailer // gives connection.ok its cursor; may be nil in tests
	Log    *slog.Logger
	// AuthWait and Idle override AuthTimeout and IdleTimeout (tests only).
	AuthWait, Idle time.Duration

	mu      sync.RWMutex
	sockets map[userKey]map[*Socket]struct{}
	members map[channelKey]memberEntry
	closed  bool
}

func (h *Hub) log() *slog.Logger {
	if h.Log == nil {
		return slog.Default()
	}
	return h.Log
}

func (h *Hub) init() {
	if h.sockets == nil {
		h.sockets = map[userKey]map[*Socket]struct{}{}
		h.members = map[channelKey]memberEntry{}
	}
}

// Run reads events from the source and fans them out until ctx ends.
func (h *Hub) Run(ctx context.Context) error {
	h.mu.Lock()
	h.init()
	h.mu.Unlock()
	for {
		rows, err := h.Source.Next(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			h.log().Warn("hub source failed", "error", err)
			continue
		}
		if h.Tailer != nil && h.Tailer.TakeOutage() > 5*time.Second {
			h.Broadcast(map[string]string{"type": "resync.required", "reason": "event_source_outage"})
		}
		for _, r := range rows {
			if err := h.dispatch(ctx, r); err != nil && ctx.Err() == nil {
				h.log().Error("hub dispatch failed", "event_id", r.ID, "kind", r.Kind, "error", err)
			}
		}
	}
}

// Broadcast sends one frame to every socket of this node.
func (h *Hub) Broadcast(frame any) {
	b, err := json.Marshal(frame)
	if err != nil {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, set := range h.sockets {
		for s := range set {
			s.send(b)
		}
	}
}

// CloseAll closes every socket with a code (1012 at shutdown).
func (h *Hub) CloseAll(code int, reason string) {
	h.mu.Lock()
	h.closed = true
	var all []*Socket
	for _, set := range h.sockets {
		for s := range set {
			all = append(all, s)
		}
	}
	h.mu.Unlock()
	for _, s := range all {
		s.close(code, reason)
	}
}

// register adds a socket; it returns false when the user has too many sockets.
func (h *Hub) register(s *Socket, limit int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.init()
	if h.closed {
		return false
	}
	k := userKey{s.app.ID(), s.user}
	set := h.sockets[k]
	if set == nil {
		set = map[*Socket]struct{}{}
		h.sockets[k] = set
	}
	if len(set) >= limit {
		return false
	}
	set[s] = struct{}{}
	return true
}

func (h *Hub) unregister(s *Socket) {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := userKey{s.app.ID(), s.user}
	delete(h.sockets[k], s)
	if len(h.sockets[k]) == 0 {
		delete(h.sockets, k)
	}
}

// Count returns the number of open sockets.
func (h *Hub) Count() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for _, set := range h.sockets {
		n += len(set)
	}
	return n
}

func (h *Hub) local(app uuid.UUID, list []ids.UserID) []ids.UserID {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []ids.UserID
	for _, u := range list {
		if len(h.sockets[userKey{app, u}]) > 0 {
			out = append(out, u)
		}
	}
	return out
}

func (h *Hub) localUsers(app uuid.UUID) []ids.UserID {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []ids.UserID
	for k := range h.sockets {
		if k.app == app {
			out = append(out, k.user)
		}
	}
	return out
}

func (h *Hub) deliver(app uuid.UUID, user ids.UserID, frame []byte) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for s := range h.sockets[userKey{app, user}] {
		s.send(frame)
	}
}

// channelMembers returns the members of a channel at a members version, from the cache or the database (§8.2).
func (h *Hub) channelMembers(ctx context.Context, app uuid.UUID, cid string, version int64) ([]ids.UserID, error) {
	k := channelKey{app, cid}
	h.mu.RLock()
	e, ok := h.members[k]
	h.mu.RUnlock()
	if ok && version != 0 && e.version == version {
		return e.users, nil
	}
	var list []ids.UserID
	var current int64
	err := h.DB.InApp(ctx, app, func(ctx context.Context) error {
		ch, err := channels.Get(ctx, app, ids.CID(cid))
		if errors.Is(err, channels.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		current = ch.MembersVersion
		ms, err := channels.ListMembers(ctx, app, ids.CID(cid), 0)
		if err != nil {
			return err
		}
		for _, m := range ms {
			if m.BannedUntil != nil && m.BannedUntil.After(time.Now()) {
				continue
			}
			list = append(list, ids.UserID(m.ID().UserID))
		}
		return nil
	}, drel.WithReadOnly())
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.members[k] = memberEntry{version: current, users: list}
	h.mu.Unlock()
	return list, nil
}

func (h *Hub) recipients(ctx context.Context, r events.Row) ([]ids.UserID, error) {
	if r.CID != "" {
		list, err := h.channelMembers(ctx, r.AppID, r.CID, r.MembersVersion)
		if err != nil {
			return nil, err
		}
		if r.Kind == events.MemberRemoved {
			if m := ids.UserID(r.Refs["member"]); m != "" && !slices.Contains(list, m) {
				list = append(slices.Clone(list), m)
			}
		}
		return list, nil
	}
	subject := ids.UserID(r.UserID)
	switch r.Kind {
	case events.UserUpdated, events.UserDeleted:
		// §8.4: the subject, and viewers who share a channel without a policy with the subject.
		candidates := h.localUsers(r.AppID)
		if len(candidates) == 0 {
			return nil, nil
		}
		var out []ids.UserID
		err := h.DB.InApp(ctx, r.AppID, func(ctx context.Context) error {
			raw := make([]string, len(candidates))
			for i, c := range candidates {
				raw[i] = string(c)
			}
			rows, err := drel.MustFromContext(ctx).Query(ctx, `
				SELECT DISTINCT o.user_id FROM channel_members s
				JOIN channel_members o ON o.app_id = s.app_id AND o.cid = s.cid AND o.left_at IS NULL
				JOIN channels c ON c.app_id = s.app_id AND c.cid = s.cid AND c.deleted_at IS NULL AND c.policy_version_id IS NULL
				WHERE s.app_id = $1 AND s.user_id = $2 AND s.left_at IS NULL AND o.user_id = ANY($3)`,
				r.AppID, string(subject), raw)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var u string
				if err := rows.Scan(&u); err != nil {
					return err
				}
				out = append(out, ids.UserID(u))
			}
			return rows.Err()
		}, drel.WithReadOnly())
		if !slices.Contains(out, subject) {
			out = append(out, subject)
		}
		return out, err
	default:
		return []ids.UserID{subject}, nil
	}
}

func (h *Hub) dispatch(ctx context.Context, r events.Row) error {
	all, err := h.recipients(ctx, r)
	if err != nil {
		return err
	}
	viewers := h.local(r.AppID, all)
	if len(viewers) == 0 {
		return nil
	}
	frames, err := RenderEvent(ctx, h.DB, r, viewers)
	if err != nil {
		return err
	}
	for _, v := range viewers {
		if f, ok := frames[v]; ok {
			h.deliver(r.AppID, v, f)
		}
	}
	return nil
}

// RenderEvent renders one event for each viewer and returns the encoded frames.
// A viewer without a frame receives nothing.
func RenderEvent(ctx context.Context, d *db.DB, r events.Row, viewers []ids.UserID) (map[ids.UserID][]byte, error) {
	out := map[ids.UserID][]byte{}
	err := d.InApp(ctx, r.AppID, func(ctx context.Context) error {
		base := render.Event{Type: string(r.Kind), CID: r.CID, Seq: r.Seq, CreatedAt: r.CreatedAt}
		put := func(v ids.UserID, payload any) error {
			b, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			out[v] = b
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
				if r.Kind != events.MessageDeleted {
					return nil // removed since; the history shows seq.skip
				}
				for _, v := range viewers {
					e := base
					e.Message = &render.Message{ID: id.String(), CID: r.CID, Seq: r.Seq, Type: messages.TypeDeleted,
						Attachments: json.RawMessage("[]"), Custom: json.RawMessage("{}")}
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
			set, err := render.Load(ctx, r.AppID, ch, render.People(m))
			if err != nil {
				return err
			}
			if err := set.LoadReactions(ctx, []*messages.Message{m}, viewers...); err != nil {
				return err
			}
			blocks, err := blocksOf(ctx, r.AppID, viewers, m)
			if err != nil {
				return err
			}
			for _, v := range viewers {
				if !set.Visible(render.Viewer{UserID: v}, blocks, m) {
					if r.Kind == events.MessageNew {
						if err := put(v, render.NewSeqSkip(r.CID, r.Seq)); err != nil {
							return err
						}
					}
					continue
				}
				msg := set.Message(render.Viewer{UserID: v}, m)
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
			who := ids.UserID(r.Refs["user"])
			set, err := render.Load(ctx, r.AppID, ch, append(render.People(m), who))
			if err != nil {
				return err
			}
			if err := set.LoadReactions(ctx, []*messages.Message{m}, viewers...); err != nil {
				return err
			}
			blocks, err := blocksOf(ctx, r.AppID, viewers, m)
			if err != nil {
				return err
			}
			for _, v := range viewers {
				if !set.Visible(render.Viewer{UserID: v}, blocks, m) {
					continue
				}
				msg := set.Message(render.Viewer{UserID: v}, m)
				e := base
				e.Message = &msg
				e.Reaction = &render.Reaction{MessageID: id.String(), Type: r.Refs["type"], User: set.Ref(render.Viewer{UserID: v}, who)}
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.MessageRead:
			ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
			if err != nil {
				return err
			}
			reader := ids.UserID(r.Refs["user"])
			set, err := render.Load(ctx, r.AppID, ch, []ids.UserID{reader})
			if err != nil {
				return err
			}
			seq, _ := parseInt(r.Refs["last_read_seq"])
			for _, v := range viewers {
				ref := set.Ref(render.Viewer{UserID: v}, reader)
				e := base
				e.User, e.LastReadSeq = &ref, seq
				if err := put(v, e); err != nil {
					return err
				}
			}
		case events.ChannelCreated, events.ChannelUpdated, events.ChannelTruncated, events.ChannelDeleted:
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
			set, err := render.Load(ctx, r.AppID, ch, []ids.UserID{ids.UserID(ch.CreatedBy)})
			if err != nil {
				return err
			}
			for _, v := range viewers {
				c := set.Channel(render.Viewer{UserID: v}, ch)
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
			who := ids.UserID(r.Refs["member"])
			set, err := render.Load(ctx, r.AppID, ch, []ids.UserID{who})
			if err != nil {
				return err
			}
			role := ""
			if m, err := channels.GetMember(ctx, r.AppID, ids.CID(r.CID), who); err == nil {
				role = m.ChannelRole
			}
			for _, v := range viewers {
				ref := set.Ref(render.Viewer{UserID: v}, who)
				if ref.Level() == "hidden" && v != who {
					continue
				}
				e := base
				e.Member = &render.Member{User: ref, ChannelRole: role}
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
		case events.UserUpdated, events.UserDeleted:
			profiles, err := channels.Profiles(ctx, r.AppID, []ids.UserID{ids.UserID(r.UserID)})
			if err != nil {
				return err
			}
			ref := render.AppRef(profiles[ids.UserID(r.UserID)])
			for _, v := range viewers {
				e := base
				e.User = &ref
				if err := put(v, e); err != nil {
					return err
				}
			}
		}
		return nil
	}, drel.WithReadOnly())
	return out, err
}

// blocksOf loads the blocks of the viewers against the sender of m.
func blocksOf(ctx context.Context, app uuid.UUID, viewers []ids.UserID, m *messages.Message) (users.Blocks, error) {
	if m.UserID == nil {
		return users.Blocks{}, nil
	}
	return users.LoadBlocks(ctx, app, viewers, []ids.UserID{ids.UserID(*m.UserID)})
}
