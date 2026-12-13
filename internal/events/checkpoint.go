package events

import (
	"context"
	"errors"
	"fmt"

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
