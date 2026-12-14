package events

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/jackc/pgx/v5"
)

// Start is the cursor that reads every row still in event_log.
var Start = Cursor{Prev: "1:1:"}

// LoadCheckpoint returns the stored cursor of a consumer partition, or Start.
func LoadCheckpoint(ctx context.Context, consumer string, partition int) (Cursor, error) {
	var raw string
	err := drel.MustFromContext(ctx).QueryRow(ctx,
		`SELECT cursor FROM consumer_checkpoints WHERE consumer = $1 AND partition = $2`, consumer, partition).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return Start, nil
	}
	if err != nil {
		return Cursor{}, fmt.Errorf("load checkpoint: %w", err)
	}
	return DecodeCursor(raw)
}

// SaveCheckpoint stores the cursor of a consumer partition in the transaction of ctx.
func SaveCheckpoint(ctx context.Context, consumer string, partition int, c Cursor) error {
	_, err := drel.MustFromContext(ctx).Exec(ctx, `
		INSERT INTO consumer_checkpoints (consumer, partition, cursor, updated_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (consumer, partition) DO UPDATE SET cursor = EXCLUDED.cursor, updated_at = now()`,
		consumer, partition, c.Encode())
	if err != nil {
		return fmt.Errorf("save checkpoint: %w", err)
	}
	return nil
}

// Partitions returns the number of dispatch partitions (D-24).
func Partitions(ctx context.Context) (int, error) {
	var n int
	if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT partitions FROM dispatch_config`).Scan(&n); err != nil {
		return 0, fmt.Errorf("dispatch partitions: %w", err)
	}
	return n, nil
}

// SetApp scopes the rest of the transaction to one app while it stays an instance reader.
func SetApp(ctx context.Context, appID string) error {
	_, err := drel.MustFromContext(ctx).Exec(ctx, `SELECT set_config('parley.app_id', $1, true)`, appID)
	if err != nil {
		return fmt.Errorf("set app: %w", err)
	}
	return nil
}

// pending selects the committed events of partition $1 that the cursor ($2 Prev, $3 Cur or Prev, $4 After) has
// not passed.
const pending = `WHERE dispatch_partition = $1 AND xid >= pg_snapshot_xmin($2::pg_snapshot)
	AND NOT pg_visible_in_snapshot(xid, $2::pg_snapshot)
	AND NOT (pg_visible_in_snapshot(xid, $3::pg_snapshot) AND id <= $4)`

// Lag returns, for one consumer, the age of the oldest committed event that no partition cursor has passed, or 0
// when every partition is current. Run it as an instance reader: it reads only created_at.
func Lag(ctx context.Context, consumer string) (time.Duration, error) {
	tx := drel.MustFromContext(ctx)
	n, err := Partitions(ctx)
	if err != nil {
		return 0, err
	}
	var oldest time.Time
	for p := 0; p < n; p++ {
		c, err := LoadCheckpoint(ctx, consumer, p)
		if err != nil {
			return 0, err
		}
		cur := c.Cur
		if cur == "" {
			cur = c.Prev
		}
		var at *time.Time
		err = tx.QueryRow(ctx, `SELECT min(created_at) FROM event_log `+pending, p, c.Prev, cur, c.After).Scan(&at)
		if err != nil {
			return 0, fmt.Errorf("read lag: %w", err)
		}
		if at != nil && (oldest.IsZero() || at.Before(oldest)) {
			oldest = *at
		}
	}
	if oldest.IsZero() {
		return 0, nil
	}
	return time.Since(oldest), nil
}

// ResetResult is what Reset did.
type ResetResult struct {
	Partitions int   `json:"partitions"`
	Skipped    int64 `json:"skipped" doc:"Committed events that no cursor had passed; their deliveries are lost"`
}

// Reset sets every cursor of consumer to the current snapshot, moves the events of the old snapshot history into the
// past, and stores the reset time, so client cursors from before it give resync_required (§17 cursor safety). Run it
// with the owner connection in one transaction, with no node running.
func Reset(ctx context.Context, consumer string) (ResetResult, error) {
	tx := drel.MustFromContext(ctx)
	n, err := Partitions(ctx)
	if err != nil {
		return ResetResult{}, err
	}
	out := ResetResult{Partitions: n}
	now, err := Now(ctx)
	if err != nil {
		return out, err
	}
	for p := 0; p < n; p++ {
		c, err := LoadCheckpoint(ctx, consumer, p)
		if err != nil {
			return out, err
		}
		if c.Xmax() <= now.Xmax() {
			cur := c.Cur
			if cur == "" {
				cur = c.Prev
			}
			var skipped int64
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM event_log `+pending, p, c.Prev, cur, c.After).Scan(&skipped); err != nil {
				return out, fmt.Errorf("count skipped events: %w", err)
			}
			out.Skipped += skipped
		}
		if err := SaveCheckpoint(ctx, consumer, p, now); err != nil {
			return out, err
		}
	}
	// Events of the old snapshot history (a restored backup, a moved cluster) carry transaction IDs of the old
	// cluster. An ID that the new snapshot does not show as committed would look pending until the new cluster
	// reaches it, and the dispatcher and the socket tailers would then send the event again. Those events are in the
	// past now: give them the frozen transaction ID, which every snapshot shows as committed.
	if _, err := tx.Exec(ctx, `UPDATE event_log SET xid = '2'::xid8 WHERE NOT pg_visible_in_snapshot(xid, $1::pg_snapshot)`,
		now.Prev); err != nil {
		return out, fmt.Errorf("move the old events into the past: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE dispatch_config SET reset_at = now()`); err != nil {
		return out, fmt.Errorf("store the reset time: %w", err)
	}
	return out, nil
}

// ResetAt returns the time of the last dispatch reset, or the zero time.
func ResetAt(ctx context.Context) (time.Time, error) {
	var at *time.Time
	if err := drel.MustFromContext(ctx).QueryRow(ctx, `SELECT reset_at FROM dispatch_config`).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("read the reset time: %w", err)
	}
	if at == nil {
		return time.Time{}, nil
	}
	return *at, nil
}
