package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

// LogKeep is how long the deliveries log keeps a row (§5).
const LogKeep = 14 * 24 * time.Hour

type logRow struct {
	outbox   uuid.UUID
	delivery uuid.UUID
	target   string
	event    int64
	status   string
	http     int
	err      string
	attempt  int
}

func writeLog(ctx context.Context, l logRow) error {
	var outbox *uuid.UUID
	if l.outbox != uuid.Nil {
		outbox = &l.outbox
	}
	var event *int64
	if l.event != 0 {
		event = &l.event
	}
	var status *int
	if l.http != 0 {
		status = &l.http
	}
	kind, _, _ := strings.Cut(l.target, ":")
	_, err := drel.MustFromContext(ctx).Exec(ctx, `
		INSERT INTO deliveries_log (app_id, outbox_id, delivery_id, kind, target, event_log_id, status, http_status, error, attempt)
		VALUES (nullif(current_setting('parley.app_id', true), '')::uuid, $1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		outbox, l.delivery, kind, l.target, event, l.status, status, l.err, l.attempt)
	if err != nil {
		return fmt.Errorf("write deliveries log: %w", err)
	}
	return nil
}

// LogEntry is one attempt in the deliveries log.
type LogEntry struct {
	ID         int64     `json:"id"`
	DeliveryID string    `json:"delivery_id" doc:"Stable across the retries of one delivery"`
	EventID    int64     `json:"event_id,omitempty"`
	Status     string    `json:"status" enum:"delivered,failed,dead,skipped"`
	HTTPStatus int       `json:"http_status,omitempty"`
	Error      string    `json:"error,omitempty"`
	Attempt    int       `json:"attempt"`
	At         time.Time `json:"at"`
}

// ListLog returns the attempts of one target (for example webhook:<id>) of the last 14 days, newest first.
// before is an ID cursor; 0 starts at the newest.
func ListLog(ctx context.Context, appID uuid.UUID, target string, status string, before int64, limit int) ([]LogEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := drel.MustFromContext(ctx).Query(ctx, `
		SELECT id, delivery_id, coalesce(event_log_id, 0), status, coalesce(http_status, 0), error, attempt, at
		FROM deliveries_log
		WHERE app_id = $1 AND target = $2 AND at > now() - make_interval(secs => $3) AND ($4 = '' OR status = $4) AND ($5 = 0 OR id < $5)
		ORDER BY id DESC LIMIT $6`, appID, target, LogKeep.Seconds(), status, before, limit)
	if err != nil {
		return nil, fmt.Errorf("list deliveries: %w", err)
	}
	defer rows.Close()
	out := []LogEntry{}
	for rows.Next() {
		var e LogEntry
		var id uuid.UUID
		if err := rows.Scan(&e.ID, &id, &e.EventID, &e.Status, &e.HTTPStatus, &e.Error, &e.Attempt, &e.At); err != nil {
			return nil, fmt.Errorf("list deliveries: %w", err)
		}
		e.DeliveryID = id.String()
		out = append(out, e)
	}
	return out, rows.Err()
}

// ErrDeliveryNotFound means the delivery is not in the app's log for that webhook.
var ErrDeliveryNotFound = errors.New("delivery not found")

// Resend writes a delivery of the webhook again as a new chain, after a check that the delivery belongs to the
// webhook of this app (§12.1).
func Resend(ctx context.Context, appID, hookID, deliveryID uuid.UUID) error {
	if _, err := GetWebhook(ctx, appID, hookID); err != nil {
		return err
	}
	var event int64
	err := drel.MustFromContext(ctx).QueryRow(ctx, `
		SELECT coalesce(max(event_log_id), 0) FROM deliveries_log WHERE app_id = $1 AND target = $2 AND delivery_id = $3`,
		appID, "webhook:"+hookID.String(), deliveryID).Scan(&event)
	if err != nil {
		return fmt.Errorf("find delivery: %w", err)
	}
	if event == 0 {
		return ErrDeliveryNotFound
	}
	j := WebhookJob{AppID: appID, WebhookID: hookID, EventLogID: event, DeliveryID: deliveryID, Chain: "resend:" + uuid.NewString()}
	_, err = QueueWebhook(ctx, j, time.Now())
	return err
}

// PurgeLog deletes deliveries log rows older than 14 days of the app of the transaction, at most 1,000 rows.
func PurgeLog(ctx context.Context) (int64, error) {
	n, err := drel.MustFromContext(ctx).Exec(ctx, `
		DELETE FROM deliveries_log WHERE (app_id, id) IN (
			SELECT app_id, id FROM deliveries_log WHERE at < now() - make_interval(secs => $1) LIMIT 1000)`, LogKeep.Seconds())
	if err != nil {
		return 0, fmt.Errorf("purge deliveries log: %w", err)
	}
	return n, nil
}

// DeadRows counts dead deliver.** rows in the QueueBox outbox (§12.1).
func DeadRows(ctx context.Context) (int64, error) {
	var n int64
	err := drel.MustFromContext(ctx).QueryRow(ctx,
		`SELECT count(*) FROM queuebox.outbox WHERE state = 'dead' AND topic LIKE 'deliver.%'`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count dead deliveries: %w", err)
	}
	return n, nil
}
