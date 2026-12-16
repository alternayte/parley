package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/auth"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/modrules"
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
	until   time.Time // the earliest end of a channel ban in the list; the entry is stale after it
}

// Hub holds the sockets of this node and sends each event to the sockets of its recipients (§8.2).
type Hub struct {
	DB     *db.DB
	Keys   *apps.Keyring
	Auth   *auth.Authenticator
	Source Source
	Tailer *Tailer // gives connection.ok its cursor; may be nil in tests
	Log    *slog.Logger
	// AuthWait and Idle override AuthTimeout and IdleTimeout (tests only).
	AuthWait, Idle time.Duration
	// NodeID names this node in the presence table.
	NodeID uuid.UUID
	// Relay sends typing frames to every node; nil turns typing off.
	Relay *Relay
	// OnFrames counts the frames queued to sockets, and OnLag gets the age of the newest event of each delivered
	// batch (the metrics parley_events_sent_total and parley_fanout_lag_seconds). Either may be nil.
	OnFrames func(n int)
	OnLag    func(time.Duration)

	typing   typingState
	presence presenceState

	mu      sync.RWMutex
	sockets map[userKey]map[*Socket]struct{}
	// appUsers counts the users with a socket on this node per app.
	appUsers map[uuid.UUID]int
	members  map[channelKey]memberEntry
	closed   bool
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
		h.appUsers = map[uuid.UUID]int{}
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
			h.Broadcast(ResyncRequired{Type: "resync.required", Reason: "event_source_outage"})
		}
		h.dispatchAll(ctx, rows)
		if h.OnLag != nil && len(rows) > 0 {
			h.OnLag(time.Since(rows[len(rows)-1].CreatedAt))
		}
	}
}

// laneKey is the lane of an event that is not a barrier: its channel, or for a user event its subject. The NUL byte
// keeps a subject apart from every cid.
func laneKey(r events.Row) channelKey {
	if r.CID != "" {
		return channelKey{r.AppID, r.CID}
	}
	return channelKey{r.AppID, "\x00" + r.UserID}
}

func barrier(r events.Row) bool {
	if r.CID != "" {
		return false
	}
	return r.UserID == "" || (r.Kind != events.UserUpdated && r.Kind != events.UserPresenceChanged)
}

// dispatchLane sends the events of one channel in order, in one read-only transaction: each render joins it, so an
// event costs its queries and not a transaction of its own. A failed event aborts that transaction; then the events
// from the failed one on go out one by one, each in its own transaction, as before. The events before it are already
// sent, so none goes out twice.
func (h *Hub) dispatchLane(ctx context.Context, lane []events.Row, one func(events.Row)) {
	if len(lane) == 1 {
		one(lane[0])
		return
	}
	done := 0
	err := h.DB.InApp(ctx, lane[0].AppID, func(ctx context.Context) error {
		for _, r := range lane {
			if err := h.dispatch(ctx, r); err != nil {
				return err
			}
			done++
		}
		return nil
	}, drel.WithReadOnly())
	if err == nil || ctx.Err() != nil {
		return
	}
	for _, r := range lane[done:] {
		one(r)
	}
}

// HubWorkersPerCPU is the number of dispatch workers per CPU; db.RealtimePoolSize gives each its own connection.
const HubWorkersPerCPU = 4

// dispatchAll sends a batch of events. Ordering is per channel (each channel event carries its seq, D-08), so the
// events of different channels render in parallel, and the events of one channel go out in log order. A user event
// (user.updated, presence) has a lane of its subject: a burst of connects must not hold up the messages behind it. An
// app-wide ban, unban or user deletion, and any other event without a channel, is a barrier: the events before it
// finish first, and the events after it wait. Every event of the batch is handled when dispatchAll returns, so the
// tailer's delivered cursor stays exact.
func (h *Hub) dispatchAll(ctx context.Context, rows []events.Row) {
	// A render waits on database round trips more than on the CPU: 4 workers per CPU keep 2,000 events per second
	// within one node's reach on 4 CPUs (NFR-004).
	workers := HubWorkersPerCPU * runtime.GOMAXPROCS(0)
	one := func(r events.Row) {
		if err := h.dispatch(ctx, r); err != nil && ctx.Err() == nil {
			h.log().Error("hub dispatch failed", "event_id", r.ID, "kind", r.Kind, "error", err)
		}
	}
	flush := func(segment []events.Row) {
		if len(segment) == 0 {
			return
		}
		var order []channelKey
		lanes := map[channelKey][]events.Row{}
		for _, r := range segment {
			k := laneKey(r)
			if _, ok := lanes[k]; !ok {
				order = append(order, k)
			}
			lanes[k] = append(lanes[k], r)
		}
		if len(order) == 1 {
			h.dispatchLane(ctx, lanes[order[0]], one)
			return
		}
		var wg sync.WaitGroup
		next := make(chan []events.Row)
		for range min(workers, len(order)) {
			wg.Go(func() {
				for lane := range next {
					h.dispatchLane(ctx, lane, one)
				}
			})
		}
		for _, k := range order {
			next <- lanes[k]
		}
		close(next)
		wg.Wait()
	}
	start := 0
	for i, r := range rows {
		if barrier(r) {
			flush(rows[start:i])
			one(r)
			start = i + 1
		}
	}
	flush(rows[start:])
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
	// Wait (bounded) until the writers have sent the close frames, so a stopping node still tells its clients.
	deadline := time.After(5 * time.Second)
	for _, s := range all {
		select {
		case <-s.written:
		case <-deadline:
			return
		}
	}
}

// Draining reports whether the node is stopping: CloseAll ran, and the hub takes no new sockets.
func (h *Hub) Draining() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.closed
}

// errDraining and errTooMany are why register refuses a socket.
var (
	errDraining = errors.New("the node is stopping")
	errTooMany  = errors.New("too many sockets for this user")
)

// register adds a socket. It refuses one when the node is stopping or the user has too many sockets.
func (h *Hub) register(s *Socket, limit int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.init()
	if h.closed {
		return errDraining
	}
	k := userKey{s.app.ID(), s.user}
	set := h.sockets[k]
	if set == nil {
		set = map[*Socket]struct{}{}
		h.sockets[k] = set
		h.appUsers[k.app]++
	}
	if len(set) >= limit {
		return errTooMany
	}
	set[s] = struct{}{}
	h.markPresence(k)
	return nil
}

func (h *Hub) unregister(s *Socket) {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := userKey{s.app.ID(), s.user}
	delete(h.sockets[k], s)
	if set, ok := h.sockets[k]; ok && len(set) == 0 {
		delete(h.sockets, k)
		if h.appUsers[k.app]--; h.appUsers[k.app] <= 0 {
			delete(h.appUsers, k.app)
		}
	}
	h.markPresence(k)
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

// hasUsers reports whether a user of app has a socket on this node.
func (h *Hub) hasUsers(app uuid.UUID) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.appUsers[app] > 0
}

// isLocal reports whether user has a socket on this node.
func (h *Hub) isLocal(app uuid.UUID, user ids.UserID) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.sockets[userKey{app, user}]) > 0
}

func (h *Hub) deliver(app uuid.UUID, user ids.UserID, frame []byte) {
	h.mu.RLock()
	n := 0
	for s := range h.sockets[userKey{app, user}] {
		s.send(frame)
		n++
	}
	h.mu.RUnlock()
	if h.OnFrames != nil && n > 0 {
		h.OnFrames(n)
	}
}

// channelMembers returns the members of a channel at a members version, from the cache or the database (§8.2).
func (h *Hub) channelMembers(ctx context.Context, app uuid.UUID, cid string, version int64) ([]ids.UserID, error) {
	k := channelKey{app, cid}
	h.mu.RLock()
	e, ok := h.members[k]
	h.mu.RUnlock()
	if ok && version != 0 && e.version == version && (e.until.IsZero() || time.Now().Before(e.until)) {
		return e.users, nil
	}
	var list []ids.UserID
	var current int64
	var until time.Time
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
				if until.IsZero() || m.BannedUntil.Before(until) {
					until = *m.BannedUntil
				}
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
	h.members[k] = memberEntry{version: current, users: list, until: until}
	h.mu.Unlock()
	return list, nil
}

func (h *Hub) recipients(ctx context.Context, r events.Row) ([]ids.UserID, error) {
	if r.CID != "" {
		list, err := h.channelMembers(ctx, r.AppID, r.CID, r.MembersVersion)
		if err != nil {
			return nil, err
		}
		if r.Kind == events.MemberRemoved || r.Kind == events.UserBanned {
			// The removed or banned member gets the event that ends its view of the channel.
			var m ids.UserID
			err := h.DB.InApp(ctx, r.AppID, func(ctx context.Context) error {
				ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
				if err != nil {
					return err
				}
				m, err = render.RefUser(ctx, r.AppID, ch, r.Refs["member"])
				return err
			}, drel.WithReadOnly())
			if err != nil {
				return nil, err
			}
			if m != "" && !slices.Contains(list, m) {
				list = append(slices.Clone(list), m)
			}
		}
		return list, nil
	}
	subject := ids.UserID(r.UserID)
	switch r.Kind {
	case events.UserUpdated, events.UserDeleted, events.UserPresenceChanged, events.UserBanned, events.UserUnbanned:
		// §8.4: the subject, and viewers who share a channel without a policy with the subject.
		if !h.hasUsers(r.AppID) {
			return nil, nil
		}
		var out []ids.UserID
		err := h.DB.InApp(ctx, r.AppID, func(ctx context.Context) error {
			// §8.4: viewers who share a channel without a policy with the subject, or who see the subject at full in
			// a shared policy channel (and, for presence, one whose policy renders presence, §9.6). The query reads the
			// subject's co-members and the node keeps those with a socket here; a list of the node's users per event
			// costs time and memory in the number of sockets, for each connect.
			rows, err := drel.MustFromContext(ctx).Query(ctx, `
				SELECT DISTINCT o.user_id, c.cid, c.policy_version_id IS NOT NULL FROM channel_members s
				JOIN channel_members o ON o.app_id = s.app_id AND o.cid = s.cid AND o.left_at IS NULL
				JOIN channels c ON c.app_id = s.app_id AND c.cid = s.cid AND c.deleted_at IS NULL
				WHERE s.app_id = $1 AND s.user_id = $2 AND s.left_at IS NULL`,
				r.AppID, string(subject))
			if err != nil {
				return err
			}
			policy := map[string][]ids.UserID{}
			for rows.Next() {
				var u, cid string
				var isPolicy bool
				if err := rows.Scan(&u, &cid, &isPolicy); err != nil {
					rows.Close()
					return err
				}
				if !h.isLocal(r.AppID, ids.UserID(u)) {
					continue
				}
				if isPolicy {
					policy[cid] = append(policy[cid], ids.UserID(u))
				} else if !slices.Contains(out, ids.UserID(u)) {
					out = append(out, ids.UserID(u))
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for cid, viewers := range policy {
				ch, err := channels.Get(ctx, r.AppID, ids.CID(cid))
				if err != nil {
					return err
				}
				view, err := channels.View(ctx, h.Keys, ch)
				if err != nil {
					return err
				}
				if r.Kind == events.UserPresenceChanged && view.Policy.Metadata.Presence != "rendered" {
					continue
				}
				for _, v := range viewers {
					if view.Level(v, subject) == disclosure.Full && !slices.Contains(out, v) {
						out = append(out, v)
					}
				}
			}
			return nil
		}, drel.WithReadOnly())
		if r.Kind == events.UserPresenceChanged {
			// The subject knows its own state.
			out = slices.DeleteFunc(out, func(u ids.UserID) bool { return u == subject })
		} else if !slices.Contains(out, subject) {
			out = append(out, subject)
		}
		return out, err
	default:
		return []ids.UserID{subject}, nil
	}
}

func (h *Hub) dispatch(ctx context.Context, r events.Row) error {
	if r.Kind.BackendOnly() {
		return nil
	}
	if r.Kind == events.UserPresenceChanged {
		users.ForgetLive(r.AppID, ids.UserID(r.UserID))
	}
	all, err := h.recipients(ctx, r)
	if err != nil {
		return err
	}
	viewers := h.local(r.AppID, all)
	if len(viewers) == 0 {
		return nil
	}
	frames, err := RenderEvent(ctx, h.DB, h.Keys, r, viewers)
	if err != nil {
		return err
	}
	for _, v := range viewers {
		if f, ok := frames[v]; ok {
			h.deliver(r.AppID, v, f)
		}
	}
	if r.Kind == events.UserBanned && r.CID == "" {
		// An app-wide ban ends the user's sockets after the event (Appendix C.2, 4003).
		h.closeUser(r.AppID, ids.UserID(r.UserID), CloseForbidden, "banned in this app")
	}
	return nil
}

// closeUser closes every local socket of a user.
func (h *Hub) closeUser(app uuid.UUID, user ids.UserID, code int, reason string) {
	h.mu.RLock()
	var list []*Socket
	for s := range h.sockets[userKey{app, user}] {
		list = append(list, s)
	}
	h.mu.RUnlock()
	for _, s := range list {
		s.close(code, reason)
	}
}

// RenderEvent renders one event for each viewer and returns the encoded frames.
// A viewer without a frame receives nothing.
func RenderEvent(ctx context.Context, d *db.DB, keys *apps.Keyring, r events.Row, viewers []ids.UserID) (map[ids.UserID][]byte, error) {
	var payloads map[ids.UserID]render.Event
	err := d.InApp(ctx, r.AppID, func(ctx context.Context) error {
		var err error
		payloads, err = render.Events(ctx, keys, r, viewers)
		return err
	}, drel.WithReadOnly())
	if err != nil {
		return nil, err
	}
	out := make(map[ids.UserID][]byte, len(payloads))
	for v, e := range payloads {
		b, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		out[v] = b
	}
	return out, nil
}

// appBanned reports whether an app-wide ban applies to a user now (§14).
func (h *Hub) appBanned(ctx context.Context, app uuid.UUID, user ids.UserID) (bool, error) {
	var banned bool
	err := h.DB.InApp(ctx, app, func(ctx context.Context) error {
		b, err := modrules.ActiveBan(ctx, user, "")
		banned = b != nil
		return err
	}, drel.WithReadOnly())
	return banned, err
}
