// Package usage meters each app per UTC day (§5 usage_daily, REQ-OPS-004): monthly active users, peak connections,
// messages and stored bytes. The worker jobs fill it from the tables of other features; requests never write it.
package usage

import (
	"context"
	"fmt"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/files"
	"github.com/alternayte/parley/internal/users"
)

// UsageDay is the usage of one app on one UTC day.
type UsageDay struct {
	AppID           string `json:"app_id" format:"uuid"`
	Day             string `json:"day" format:"date" doc:"The UTC day, YYYY-MM-DD"`
	MAUNew          int    `json:"mau_new" doc:"Users whose first activity of the month was on this day"`
	MAU             int    `json:"mau" doc:"Monthly active users from the first day of the month to this day"`
	PeakConnections int    `json:"peak_connections" doc:"The most open sockets at one time, sampled each minute"`
	Messages        int64  `json:"messages" doc:"Messages sent on this day, system messages and replies included"`
	StorageBytes    int64  `json:"storage_bytes" doc:"Size of the app's uploads at the end of the day (now, for today)"`
}

func utcDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// SamplePeak raises the peak connections of the app's day of now to the current socket count.
func SamplePeak(ctx context.Context, appID uuid.UUID, now time.Time) error {
	n, err := users.Connections(ctx, appID)
	if err != nil {
		return err
	}
	_, err = drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO usage_daily (app_id, day, peak_connections) VALUES ($1, $2, $3)
		ON CONFLICT (app_id, day) DO UPDATE SET peak_connections = GREATEST(usage_daily.peak_connections, EXCLUDED.peak_connections),
			updated_at = now()`, appID, utcDay(now), n)
	if err != nil {
		return fmt.Errorf("sample connections: %w", err)
	}
	return nil
}

// Rollup counts the new monthly active users and the messages of day, from their sources. It sets the stored bytes
// only while day is the current day (by now), so a closed day keeps its last value. It is safe to run again.
func Rollup(ctx context.Context, appID uuid.UUID, day, now time.Time) error {
	day = utcDay(day)
	mau, err := users.NewActive(ctx, appID, day)
	if err != nil {
		return err
	}
	msgs, err := events.CountDay(ctx, appID, events.MessageNew, day)
	if err != nil {
		return err
	}
	today := day.Equal(utcDay(now))
	var stored int64
	if today {
		if stored, err = files.StoredBytes(ctx, appID); err != nil {
			return err
		}
	}
	_, err = drel.MustFromContext(ctx).Exec(ctx, `INSERT INTO usage_daily (app_id, day, mau_new, messages, storage_bytes)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (app_id, day) DO UPDATE SET mau_new = EXCLUDED.mau_new, messages = EXCLUDED.messages,
			storage_bytes = CASE WHEN $6 THEN EXCLUDED.storage_bytes ELSE usage_daily.storage_bytes END, updated_at = now()`,
		appID, day, mau, msgs, stored, today)
	if err != nil {
		return fmt.Errorf("roll up usage: %w", err)
	}
	return nil
}

// List returns the usage of the app in the transaction of ctx from the day of from to the day of to, both included,
// oldest first. MAU sums mau_new from the first day of each month.
func List(ctx context.Context, appID uuid.UUID, from, to time.Time) ([]UsageDay, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx, `SELECT day, mau_new, mau, peak_connections, messages, storage_bytes FROM (
			SELECT day, mau_new, sum(mau_new) OVER (PARTITION BY date_trunc('month', day) ORDER BY day)::int AS mau,
				peak_connections, messages, storage_bytes
			FROM usage_daily WHERE app_id = $1 AND day >= date_trunc('month', $2::date) AND day <= $3) d
		WHERE day >= $2 ORDER BY day`, appID, utcDay(from), utcDay(to))
	if err != nil {
		return nil, fmt.Errorf("list usage: %w", err)
	}
	defer rows.Close()
	out := []UsageDay{}
	for rows.Next() {
		var d UsageDay
		var day time.Time
		if err := rows.Scan(&day, &d.MAUNew, &d.MAU, &d.PeakConnections, &d.Messages, &d.StorageBytes); err != nil {
			return nil, err
		}
		d.AppID, d.Day = appID.String(), day.Format(time.DateOnly)
		out = append(out, d)
	}
	return out, rows.Err()
}
