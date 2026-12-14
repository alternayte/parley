package realtime

import (
	"context"
	"sync"
	"time"

	"github.com/alternayte/drel"

	"github.com/alternayte/parley/internal/notifications"
	"github.com/alternayte/parley/internal/users"
)

// Presence timings (§8.2).
const (
	HeartbeatEvery = users.NodeHeartbeatS * time.Second
	ReapEvery      = 10 * time.Second
	ReconcileEvery = 30 * time.Second
	reapLock       = int64(7283420101)
)

type presenceState struct {
	mu    sync.Mutex
	dirty map[userKey]struct{}
	kick  chan struct{}
}

func (p *presenceState) init() {
	if p.kick == nil {
		p.kick = make(chan struct{}, 1)
		p.dirty = map[userKey]struct{}{}
	}
}

// markPresence asks the presence writer to store the socket count of a user on this node.
func (h *Hub) markPresence(k userKey) {
	h.presence.mu.Lock()
	h.presence.init()
	h.presence.dirty[k] = struct{}{}
	h.presence.mu.Unlock()
	select {
	case h.presence.kick <- struct{}{}:
	default:
	}
}

func (h *Hub) localCount(k userKey) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.sockets[k])
}

// RunPresence keeps this node's heartbeat and presence rows, and reaps the rows of dead nodes (§8.2), until ctx ends.
// At the end it removes this node's rows, so its users go offline at once.
func (h *Hub) RunPresence(ctx context.Context) error {
	h.presence.mu.Lock()
	h.presence.init()
	kick := h.presence.kick
	h.presence.mu.Unlock()
	h.heartbeat(ctx)
	beat := time.NewTicker(HeartbeatEvery)
	defer beat.Stop()
	reap := time.NewTicker(ReapEvery)
	defer reap.Stop()
	reconcile := time.NewTicker(ReconcileEvery)
	defer reconcile.Stop()
	for {
		select {
		case <-ctx.Done():
			h.leave()
			return nil
		case <-beat.C:
			h.heartbeat(ctx)
		case <-reap.C:
			h.reap(ctx)
		case <-reconcile.C:
			h.reconcile(ctx)
		case <-kick:
			h.flushPresence(ctx)
		}
	}
}

func (h *Hub) heartbeat(ctx context.Context) {
	err := h.DB.InInstance(ctx, func(ctx context.Context) error { return users.NodeHeartbeat(ctx, h.NodeID) })
	if err != nil && ctx.Err() == nil {
		h.log().Warn("node heartbeat failed", "error", err)
	}
}

func (h *Hub) flushPresence(ctx context.Context) {
	h.presence.mu.Lock()
	dirty := h.presence.dirty
	h.presence.dirty = map[userKey]struct{}{}
	h.presence.mu.Unlock()
	for k := range dirty {
		n := h.localCount(k)
		err := h.DB.InApp(ctx, k.app, func(ctx context.Context) error {
			if err := users.SetSockets(ctx, k.app, k.user, h.NodeID, n); err != nil || n == 0 {
				return err
			}
			// An open socket shows the user what is unread: no email digest for it (§13.3).
			return notifications.ClearPending(ctx, k.app, k.user)
		})
		if err != nil && ctx.Err() == nil {
			h.log().Warn("presence write failed", "error", err)
			h.markPresence(k)
		}
	}
}

// reap removes presence rows of dead nodes under an advisory lock, one user per transaction.
func (h *Hub) reap(ctx context.Context) {
	var stale []users.Stale
	err := h.DB.InInstance(ctx, func(ctx context.Context) error {
		ok, err := drel.MustFromContext(ctx).TryAdvisoryLock(ctx, reapLock)
		if err != nil || !ok {
			return err
		}
		if stale, err = users.StalePresence(ctx, nil, 1000); err != nil {
			return err
		}
		return users.DeleteDeadNodes(ctx)
	})
	if err != nil {
		if ctx.Err() == nil {
			h.log().Warn("presence reaper failed", "error", err)
		}
		return
	}
	for _, s := range stale {
		if err := h.DB.InApp(ctx, s.AppID, func(ctx context.Context) error { return users.ReapUser(ctx, s) }); err != nil && ctx.Err() == nil {
			h.log().Warn("presence reaper failed", "error", err)
		}
	}
}

// reconcile marks every user whose stored row differs from the sockets that this node holds.
func (h *Hub) reconcile(ctx context.Context) {
	var rows []users.Stale
	err := h.DB.InInstance(ctx, func(ctx context.Context) error {
		var err error
		rows, err = users.StalePresence(ctx, &h.NodeID, 100000)
		return err
	}, drel.WithReadOnly())
	if err != nil {
		return
	}
	stored := map[userKey]bool{}
	for _, r := range rows {
		k := userKey{r.AppID, r.UserID}
		stored[k] = true
		if h.localCount(k) == 0 {
			h.markPresence(k)
		}
	}
	h.mu.RLock()
	var missing []userKey
	for k := range h.sockets {
		if !stored[k] {
			missing = append(missing, k)
		}
	}
	h.mu.RUnlock()
	for _, k := range missing {
		h.markPresence(k)
	}
}

// leave removes this node's presence rows and its node row at shutdown.
func (h *Hub) leave() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var rows []users.Stale
	if err := h.DB.InInstance(ctx, func(ctx context.Context) error {
		var err error
		rows, err = users.StalePresence(ctx, &h.NodeID, 100000)
		return err
	}); err != nil {
		return
	}
	for _, r := range rows {
		_ = h.DB.InApp(ctx, r.AppID, func(ctx context.Context) error { return users.ReapUser(ctx, r) })
	}
	_ = h.DB.InInstance(ctx, func(ctx context.Context) error { return users.RemoveNode(ctx, h.NodeID) })
}
