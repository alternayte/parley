// Package delivery holds the dispatcher (D-24), the outbox writer, the internal deliver endpoint and webhooks.
package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/disclosure"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/messages"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/tracing"
	"github.com/alternayte/parley/internal/users"
)

// Consumer is the checkpoint name of the dispatcher.
const Consumer = "dispatcher"

// Batch limits of D-24.
const (
	BatchEvents = 200
	BatchRows   = 2000
	BatchTime   = 200 * time.Millisecond
)

// Dispatcher turns events into counter updates and outbox rows exactly once.
type Dispatcher struct {
	DB   *db.DB
	Keys *apps.Keyring
	Log  *slog.Logger
	Wake <-chan struct{} // optional: a NOTIFY wake-up
	Poll time.Duration   // default 25 ms
	// PushWindow is the push throttle per user and channel; default PushWindow. A test sets it to 1 ns so that
	// every message makes an alert.
	PushWindow time.Duration
	// Trace exports one span per event, in the trace of the request that wrote the event; nil records none.
	Trace *tracing.Provider

	saved sync.Map // partition → time of its last checkpoint save on this node
}

// CheckpointIdle is how long a partition without events keeps its stored checkpoint. A poll that handles nothing
// does not write: the next poll reads the same empty range again, which is safe. The save at this interval keeps the
// read range of a quiet partition short.
const CheckpointIdle = 5 * time.Second

func lockKey(partition int) int64 {
	h := fnv.New64a()
	h.Write([]byte("parley:dispatch:" + strconv.Itoa(partition)))
	return int64(h.Sum64() >> 1)
}

// Run processes every partition until ctx ends.
func (d *Dispatcher) Run(ctx context.Context) error {
	poll := d.Poll
	if poll == 0 {
		poll = 25 * time.Millisecond
	}
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	for {
		var n int
		err := d.DB.InInstance(ctx, func(ctx context.Context) error {
			var err error
			n, err = events.Partitions(ctx)
			return err
		})
		if err != nil && ctx.Err() == nil {
			log.Error("dispatcher: read partitions", "error", err)
		}
		busy := false
		for p := 0; p < n; p++ {
			done, err := d.Batch(ctx, p)
			if err != nil && ctx.Err() == nil {
				log.Error("dispatcher batch failed", "partition", p, "error", err)
			}
			if done == BatchEvents {
				busy = true
			}
		}
		if busy {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-d.Wake:
		case <-time.After(poll):
		}
	}
}

// Batch handles up to BatchEvents events of one partition in one transaction and returns how many it handled.
// It returns 0 when another node holds the partition.
func (d *Dispatcher) Batch(ctx context.Context, partition int) (int, error) {
	handled := 0
	err := d.DB.AsInstanceReader(ctx, func(ctx context.Context) error {
		tx := drel.MustFromContext(ctx)
		ok, err := tx.TryAdvisoryLock(ctx, lockKey(partition))
		if err != nil || !ok {
			return err
		}
		cur, err := events.LoadCheckpoint(ctx, Consumer, partition)
		if err != nil {
			return err
		}
		rows, next, err := events.Read(ctx, cur, events.Filter{Partition: partition}, BatchEvents)
		if err != nil {
			return err
		}
		start := time.Now()
		written := 0
		hooks := map[uuid.UUID][]target{}
		var inst apps.InstanceSettings
		if len(rows) > 0 {
			if inst, _, err = apps.LoadInstanceSettings(ctx); err != nil {
				return err
			}
		}
		for i, r := range rows {
			if err := events.SetApp(ctx, r.AppID.String()); err != nil {
				return err
			}
			n, err := d.apply(ctx, hooks, inst.Bridges.Events, r)
			if err != nil {
				return fmt.Errorf("event %d (%s): %w", r.ID, r.Kind, err)
			}
			written += n
			handled++
			if (written >= BatchRows || time.Since(start) >= BatchTime) && i < len(rows)-1 {
				used := next.Cur
				if used == "" { // the read closed the range: its snapshot is now next.Prev
					used = next.Prev
				}
				next = events.Cursor{Prev: cur.Prev, Cur: used, After: r.ID, At: cur.At}
				break
			}
		}
		if handled == 0 {
			if last, ok := d.saved.Load(partition); ok && time.Since(last.(time.Time)) < CheckpointIdle {
				return nil
			}
		}
		if err := events.SaveCheckpoint(ctx, Consumer, partition, next); err != nil {
			return err
		}
		d.saved.Store(partition, time.Now())
		return nil
	})
	return handled, err
}

// apply runs the effects of one event and returns the number of rows it wrote.
func (d *Dispatcher) apply(ctx context.Context, hooks map[uuid.UUID][]target, bridges []string, r events.Row) (n int, err error) {
	ctx, span := d.Trace.Tracer("parley/dispatch").Start(tracing.WithParent(ctx, r.Trace), "dispatch "+string(r.Kind),
		trace.WithAttributes(attribute.Int64("parley.event_id", r.ID)))
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()
	switch r.Kind {
	case events.MessageNew:
		var err error
		if n, err = d.applyMessageNew(ctx, r); err != nil {
			return n, err
		}
	case events.NotificationNew:
		var err error
		if n, err = pushForNotification(ctx, r); err != nil {
			return n, err
		}
	}
	w, err := queueWebhooks(ctx, hooks, r)
	if err != nil {
		return n + w, err
	}
	b, err := queueBridge(ctx, d.Keys, bridges, r)
	return n + w + b, err
}

// applyMessageNew updates unread counters and last-visible positions (D-09) of the members who can see the
// message: a restricted message counts only for its audience (§9.7).
func (d *Dispatcher) applyMessageNew(ctx context.Context, r events.Row) (int, error) {
	tx := drel.MustFromContext(ctx)
	inChannel := r.Refs["parent_id"] == "" || r.Refs["show_in_channel"] == "true"
	if !inChannel {
		return 0, nil
	}
	silent := r.Refs["silent"] == "true"
	id, err := uuid.Parse(r.Refs["message_id"])
	if err != nil {
		return 0, fmt.Errorf("event %d: message_id: %w", r.ID, err)
	}
	// The message names its sender and mentions by user ID once loaded (record rows hold subject IDs, D-22).
	msg, err := messages.Get(ctx, r.AppID, id)
	if errors.Is(err, messages.ErrNotFound) {
		return 0, nil // removed since
	}
	if err != nil {
		return 0, err
	}
	sender := ids.UserID("")
	if msg.UserID != nil {
		sender = ids.UserID(*msg.UserID)
	}
	mentions := msg.Mentions
	if mentions == nil {
		mentions = []string{}
	}
	skip, err := d.effectiveBlockers(ctx, r, sender)
	if err != nil {
		return 0, err
	}
	n, err := tx.Exec(ctx, `
		UPDATE channel_members m SET
			unread_count = m.unread_count + CASE WHEN $5 OR m.user_id = $4 OR m.last_read_seq >= $3
			                                    OR (m.muted_until IS NOT NULL AND m.muted_until > now()) THEN 0 ELSE 1 END,
			unread_mentions = m.unread_mentions + CASE WHEN $5 OR m.user_id = $4 OR m.last_read_seq >= $3
			                                    OR (m.muted_until IS NOT NULL AND m.muted_until > now())
			                                    OR NOT (m.user_id = ANY($8)) THEN 0 ELSE 1 END,
			last_visible_seq = GREATEST(m.last_visible_seq, $3),
			last_visible_at = GREATEST(coalesce(m.last_visible_at, msg.created_at), msg.created_at),
			hidden = false
		FROM messages msg
		WHERE m.app_id = $1 AND m.cid = $2 AND m.left_at IS NULL
		  AND msg.app_id = $1 AND msg.id = $6
		  AND (m.banned_until IS NULL OR m.banned_until < now())
		  AND NOT (m.user_id = ANY($7))
		  AND (msg.audience IS NULL OR m.party = ANY(msg.audience) OR m.user_id = $4)`,
		r.AppID, r.CID, r.Seq, string(sender), silent, id, skip, mentions)
	if err != nil {
		return 0, fmt.Errorf("update counters: %w", err)
	}
	p, err := pushForMessage(ctx, d.Keys, r, msg, sender, skip, cmp.Or(d.PushWindow, PushWindow))
	return int(n) + p, err
}

// effectiveBlockers returns the members who blocked the sender of a message and for whom the block applies:
// they cannot see the message, so it counts nothing for them (§7.3, §7.5).
func (d *Dispatcher) effectiveBlockers(ctx context.Context, r events.Row, sender ids.UserID) ([]string, error) {
	if sender == "" {
		return []string{}, nil
	}
	ms, err := channels.ListMembers(ctx, r.AppID, ids.CID(r.CID), 0)
	if err != nil {
		return nil, err
	}
	candidates := make([]ids.UserID, 0, len(ms))
	for _, m := range ms {
		candidates = append(candidates, ids.UserID(m.ID().UserID))
	}
	blockers, err := users.Blockers(ctx, r.AppID, sender, candidates)
	if err != nil || len(blockers) == 0 {
		return []string{}, err
	}
	ch, err := channels.Get(ctx, r.AppID, ids.CID(r.CID))
	if err != nil {
		return nil, err
	}
	set, err := render.Load(ctx, d.Keys, r.AppID, ch, []ids.UserID{sender})
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, b := range blockers {
		if set.Ref(render.Viewer{UserID: b}, sender).Level() == disclosure.Full {
			out = append(out, string(b))
		}
	}
	return out, nil
}
