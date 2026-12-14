package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/channeltypes"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/users"
)

// Typing timings (§7.5).
const (
	TypingTTL      = 6 * time.Second // a typing.start without a stop ends after this
	TypingInterval = 2 * time.Second // at most one typing.start per user per channel in this time
)

type typingKey struct {
	app    uuid.UUID
	cid    string
	user   ids.UserID
	parent string
}

// relayFrame is a typing frame between nodes. It holds IDs only.
type relayFrame struct {
	Kind   string     `json:"k"`
	App    uuid.UUID  `json:"app"`
	CID    string     `json:"cid"`
	User   ids.UserID `json:"user"`
	Parent string     `json:"parent,omitempty"`
	Start  bool       `json:"start"`
}

type typingState struct {
	mu     sync.Mutex
	gate   map[typingKey]time.Time   // last forwarded start, on the node of the typer
	active map[typingKey]*typingOpen // open typing.start on this node, with the stop frames
}

type typingOpen struct {
	timer *time.Timer
	stops map[ids.UserID][]byte
}

// clientTyping handles typing.start and typing.stop from a socket: it checks membership and the type feature,
// limits starts, and relays the frame to every node.
func (h *Hub) clientTyping(ctx context.Context, s *Socket, cid, parent string, start bool) {
	if h.Relay == nil {
		return
	}
	k := typingKey{s.app.ID(), cid, s.user, parent}
	if start {
		h.typing.mu.Lock()
		if h.typing.gate == nil {
			h.typing.gate = map[typingKey]time.Time{}
		}
		last, ok := h.typing.gate[k]
		if ok && time.Since(last) < TypingInterval {
			h.typing.mu.Unlock()
			return
		}
		h.typing.gate[k] = time.Now()
		h.typing.mu.Unlock()
	} else {
		h.typing.mu.Lock()
		delete(h.typing.gate, k)
		h.typing.mu.Unlock()
	}
	allowed := false
	err := h.DB.InApp(ctx, s.app.ID(), func(ctx context.Context) error {
		ch, err := channels.Get(ctx, s.app.ID(), ids.CID(cid))
		if err != nil {
			return err
		}
		if _, err := channels.GetMember(ctx, s.app.ID(), ch.CID(), s.user); err != nil {
			return err
		}
		ct, err := channeltypes.Get(ctx, s.app.ID(), ch.Type)
		if err != nil {
			return err
		}
		allowed = ct.Config.Features.Typing
		return nil
	}, drel.WithReadOnly())
	if err != nil || !allowed {
		if err != nil && !errors.Is(err, channels.ErrNotFound) && !errors.Is(err, channels.ErrNotMember) {
			h.log().Warn("typing check failed", "error", err)
		}
		return
	}
	b, _ := json.Marshal(relayFrame{Kind: "typing", App: s.app.ID(), CID: cid, User: s.user, Parent: parent, Start: start})
	h.Relay.Publish(b)
}

// HandleRelay receives a frame that a node relayed (the Listener's OnRelay).
func (h *Hub) HandleRelay(payload []byte) {
	var f relayFrame
	if json.Unmarshal(payload, &f) != nil || f.Kind != "typing" {
		return
	}
	k := typingKey{f.App, f.CID, f.User, f.Parent}
	if !f.Start {
		h.typing.mu.Lock()
		open := h.typing.active[k]
		delete(h.typing.active, k)
		h.typing.mu.Unlock()
		if open != nil {
			open.timer.Stop()
			h.sendFrames(f.App, open.stops)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	starts, stops, err := h.renderTyping(ctx, f)
	if err != nil {
		h.log().Warn("typing render failed", "error", err)
		return
	}
	h.sendFrames(f.App, starts)
	h.typing.mu.Lock()
	if h.typing.active == nil {
		h.typing.active = map[typingKey]*typingOpen{}
	}
	if old := h.typing.active[k]; old != nil {
		old.timer.Stop()
	}
	open := &typingOpen{stops: stops}
	open.timer = time.AfterFunc(TypingTTL, func() {
		h.typing.mu.Lock()
		cur := h.typing.active[k]
		if cur == open {
			delete(h.typing.active, k)
		}
		h.typing.mu.Unlock()
		if cur == open {
			h.sendFrames(f.App, open.stops)
		}
	})
	h.typing.active[k] = open
	h.typing.mu.Unlock()
}

func (h *Hub) sendFrames(app uuid.UUID, frames map[ids.UserID][]byte) {
	for v, b := range frames {
		h.deliver(app, v, b)
	}
}

// renderTyping renders typing.start and typing.stop for the local members who may see the typer.
func (h *Hub) renderTyping(ctx context.Context, f relayFrame) (starts, stops map[ids.UserID][]byte, err error) {
	members, err := h.channelMembers(ctx, f.App, f.CID, 0)
	if err != nil {
		return nil, nil, err
	}
	var viewers []ids.UserID
	for _, v := range h.local(f.App, members) {
		if v != f.User {
			viewers = append(viewers, v)
		}
	}
	starts, stops = map[ids.UserID][]byte{}, map[ids.UserID][]byte{}
	if len(viewers) == 0 {
		return starts, stops, nil
	}
	err = h.DB.InApp(ctx, f.App, func(ctx context.Context) error {
		ch, err := channels.Get(ctx, f.App, ids.CID(f.CID))
		if err != nil {
			return err
		}
		set, err := render.Load(ctx, h.Keys, f.App, ch, []ids.UserID{f.User})
		if err != nil {
			return err
		}
		if set.View.Policy != nil && set.View.Policy.Metadata.Typing != "rendered" {
			return nil // typing none: no typing events between members (§9.6)
		}
		var parent *messages.Message
		if f.Parent != "" {
			if id, err := uuid.Parse(f.Parent); err == nil {
				if parent, err = messages.Get(ctx, f.App, id); err != nil && !errors.Is(err, messages.ErrNotFound) {
					return err
				}
			}
		}
		blocks, err := users.LoadBlocks(ctx, f.App, viewers, []ids.UserID{f.User})
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, v := range viewers {
			if parent != nil && !messages.InAudience(set.View, v, parent) {
				continue // typing in a restricted thread reaches only its audience (§9.7)
			}
			ref := set.Ref(render.Viewer{UserID: v}, f.User)
			if ref.Level() == disclosure.Hidden || (blocks.Has(v, f.User) && ref.Level() == disclosure.Full) {
				continue
			}
			for typ, into := range map[string]map[ids.UserID][]byte{"typing.start": starts, "typing.stop": stops} {
				b, err := json.Marshal(render.Event{Type: typ, CID: f.CID, CreatedAt: now, User: &ref, ParentID: f.Parent})
				if err != nil {
					return err
				}
				into[v] = b
			}
		}
		return nil
	}, drel.WithReadOnly())
	return starts, stops, err
}
