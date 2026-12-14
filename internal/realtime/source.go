// Package realtime holds the WebSocket protocol (Appendix C), the hub and the event_log tailer (D-21).
package realtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/alternayte/drel"
	"github.com/jackc/pgx/v5"

	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/events"
)

// Source gives the hub the next events. The PostgreSQL tailer is one implementation; tests use an in-memory one.
type Source interface {
	Next(ctx context.Context) ([]events.Row, error)
}

// Tailer reads event_log with a snapshot cursor that starts at the node's start (D-21).
type Tailer struct {
	DB     *db.DB
	Wake   <-chan struct{}
	Poll   time.Duration // default 25 ms
	Limit  int           // default 1000
	Log    *slog.Logger
	mu     sync.Mutex
	cursor events.Cursor
	ready  bool
	// FailedFor reports how long reads failed before the last success. The hub sends resync.required above 5 s.
	failedSince time.Time
	lostFor     time.Duration
	delivered   events.Cursor // the cursor before the rows that Next returned last; the hub has handled them all
}

// Cursor returns the snapshot cursor that the tailer has fully delivered.
func (t *Tailer) Cursor() events.Cursor {
	t.mu.Lock()
	defer t.mu.Unlock()
	return events.Cursor{Prev: t.delivered.Prev, At: t.delivered.At}
}

// TakeOutage returns and clears the length of the last read outage.
func (t *Tailer) TakeOutage() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := t.lostFor
	t.lostFor = 0
	return d
}

// Start sets the cursor to the current snapshot.
func (t *Tailer) Start(ctx context.Context) error {
	return t.DB.InInstance(ctx, func(ctx context.Context) error {
		c, err := events.Now(ctx)
		if err != nil {
			return err
		}
		t.mu.Lock()
		t.cursor, t.delivered, t.ready = c, c, true
		t.mu.Unlock()
		return nil
	})
}

// Next blocks until events arrive or ctx ends.
func (t *Tailer) Next(ctx context.Context) ([]events.Row, error) {
	poll, limit := t.Poll, t.Limit
	if poll == 0 {
		poll = 25 * time.Millisecond
	}
	if limit == 0 {
		limit = 1000
	}
	if !t.ready {
		if err := t.Start(ctx); err != nil {
			return nil, err
		}
	}
	// The caller handles every row of one call before it calls again, so the last cursor is now delivered.
	t.mu.Lock()
	t.delivered = t.cursor
	t.mu.Unlock()
	for {
		var rows []events.Row
		t.mu.Lock()
		cur := t.cursor
		t.mu.Unlock()
		var next events.Cursor
		err := t.DB.AsInstanceReader(ctx, func(ctx context.Context) error {
			var err error
			rows, next, err = events.Read(ctx, cur, events.Filter{Partition: -1}, limit)
			return err
		}, drel.WithReadOnly())
		t.mu.Lock()
		firstFailure := false
		if err != nil {
			if t.failedSince.IsZero() {
				t.failedSince, firstFailure = time.Now(), true
			}
		} else {
			if !t.failedSince.IsZero() {
				t.lostFor = time.Since(t.failedSince)
				t.failedSince = time.Time{}
			}
			t.cursor = next
		}
		t.mu.Unlock()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if t.Log != nil && firstFailure {
				t.Log.Warn("tailer read failed; retrying", "error", err)
			}
		} else if len(rows) > 0 {
			return rows, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.Wake:
		case <-time.After(poll):
		}
	}
}

// Waker sends at most one NOTIFY parley_wake per interval from its own autocommit connection (D-21).
type Waker struct {
	DSN      string
	Interval time.Duration // default 10 ms
	Log      *slog.Logger
	poke     chan struct{}
	once     sync.Once
	pidMu    sync.Mutex
	pids     []uint32
}

// PIDs returns the backend process IDs of every connection that the waker has used.
// Every parley_wake notification must come from one of them (SCN-RT-003).
func (w *Waker) PIDs() []uint32 {
	w.pidMu.Lock()
	defer w.pidMu.Unlock()
	return append([]uint32(nil), w.pids...)
}

func (w *Waker) init() { w.once.Do(func() { w.poke = make(chan struct{}, 1) }) }

// Poke asks for a wake-up. It never blocks.
func (w *Waker) Poke() {
	w.init()
	select {
	case w.poke <- struct{}{}:
	default:
	}
}

// Run sends the NOTIFY statements until ctx ends.
func (w *Waker) Run(ctx context.Context) error {
	w.init()
	interval := w.Interval
	if interval == 0 {
		interval = 10 * time.Millisecond
	}
	var conn *pgx.Conn
	defer func() {
		if conn != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-w.poke:
		}
		if conn == nil || conn.IsClosed() {
			c, err := pgx.Connect(ctx, w.DSN)
			if err != nil {
				if w.Log != nil {
					w.Log.Warn("waker connect failed", "error", err)
				}
				continue // readers still poll every 25 ms
			}
			conn = c
			w.pidMu.Lock()
			w.pids = append(w.pids, c.PgConn().PID())
			w.pidMu.Unlock()
		}
		if _, err := conn.Exec(ctx, `NOTIFY parley_wake`); err != nil {
			if w.Log != nil && ctx.Err() == nil {
				w.Log.Warn("notify failed", "error", err)
			}
			_ = conn.Close(context.WithoutCancel(ctx))
			conn = nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

// Listener holds a LISTEN connection and fans wake-ups out to subscribers.
type Listener struct {
	DSN  string
	Log  *slog.Logger
	mu   sync.Mutex
	subs []chan struct{}
	// Block drops wake-ups (a test switch for SCN-RT-003).
	Block func() bool
	// OnRelay receives the payloads of the relay channel (typing frames between nodes).
	OnRelay func(payload []byte)
}

// Subscribe returns a channel that receives a value after each wake-up.
func (l *Listener) Subscribe() <-chan struct{} {
	ch := make(chan struct{}, 1)
	l.mu.Lock()
	l.subs = append(l.subs, ch)
	l.mu.Unlock()
	return ch
}

// Run listens until ctx ends, reconnecting after errors.
func (l *Listener) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		err := l.listen(ctx)
		if err != nil && ctx.Err() == nil && l.Log != nil {
			l.Log.Warn("listen connection lost", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return nil
}

func (l *Listener) listen(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, l.DSN)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, `LISTEN parley_wake; LISTEN `+RelayChannel); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
		if n.Channel == RelayChannel {
			if l.OnRelay != nil {
				l.OnRelay([]byte(n.Payload))
			}
			continue
		}
		if l.Block != nil && l.Block() {
			continue
		}
		l.mu.Lock()
		for _, s := range l.subs {
			select {
			case s <- struct{}{}:
			default:
			}
		}
		l.mu.Unlock()
	}
}

// RelayChannel is the NOTIFY channel of ephemeral frames between nodes. They are never stored (§7.5 typing).
const RelayChannel = "parley_relay"

// Relay sends ephemeral payloads to every node with NOTIFY from its own autocommit connection.
// A payload that does not fit the queue is dropped: typing is best effort.
type Relay struct {
	DSN  string
	Log  *slog.Logger
	once sync.Once
	out  chan []byte
}

func (r *Relay) init() { r.once.Do(func() { r.out = make(chan []byte, 1024) }) }

// Publish queues a payload. It never blocks.
func (r *Relay) Publish(payload []byte) {
	r.init()
	select {
	case r.out <- payload:
	default:
	}
}

// Run sends queued payloads until ctx ends.
func (r *Relay) Run(ctx context.Context) error {
	r.init()
	var conn *pgx.Conn
	defer func() {
		if conn != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
		}
	}()
	for {
		var p []byte
		select {
		case <-ctx.Done():
			return nil
		case p = <-r.out:
		}
		if conn == nil || conn.IsClosed() {
			c, err := pgx.Connect(ctx, r.DSN)
			if err != nil {
				if r.Log != nil && ctx.Err() == nil {
					r.Log.Warn("relay connect failed", "error", err)
				}
				continue
			}
			conn = c
		}
		if _, err := conn.Exec(ctx, `SELECT pg_notify($1, $2)`, RelayChannel, string(p)); err != nil {
			if r.Log != nil && ctx.Err() == nil {
				r.Log.Warn("relay notify failed", "error", err)
			}
			_ = conn.Close(context.WithoutCancel(ctx))
			conn = nil
		}
	}
}
