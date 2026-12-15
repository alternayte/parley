package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/tracing"
)

// Outbox topics (D-06).
const (
	TopicWebhook = "deliver.webhook"
)

// MaxAttempts is the QueueBox attempt ceiling of every Parley row (§12.1). QueueBox retries cover failures of the
// deliver endpoint itself; Parley schedules the retries of a failed customer call as follow-up rows.
const MaxAttempts = 1000

// namespace of the derived delivery and row IDs (UUIDv5).
var namespace = uuid.MustParse("6f1c8a52-3d4e-4b7a-9c21-5e0d8f7a1b30")

// DeliveryID derives the delivery ID of one event for one target: stable across retries (§12.1, D-24).
func DeliveryID(target string, eventLogID int64) uuid.UUID {
	return uuid.NewSHA1(namespace, []byte(target+":"+strconv.FormatInt(eventLogID, 10)))
}

// rowID derives the outbox row ID of one attempt of a delivery. chain separates a manual resend from the first
// chain, so the retries of each chain have their own IDs.
func rowID(deliveryID uuid.UUID, chain string, attempt int) uuid.UUID {
	return uuid.NewSHA1(deliveryID, []byte(chain+":"+strconv.Itoa(attempt)))
}

// WebhookJob is the payload of a deliver.webhook row. It holds references only (D-06).
type WebhookJob struct {
	AppID      uuid.UUID `json:"app_id"`
	WebhookID  uuid.UUID `json:"webhook_id"`
	EventLogID int64     `json:"event_log_id"`
	Attempt    int       `json:"attempt"`
	DeliveryID uuid.UUID `json:"delivery_id"`
	Chain      string    `json:"chain,omitempty"`
}

// insertOutbox writes one QueueBox outbox row in the transaction of ctx. A row with an existing ID is not written
// again, so a repeated attempt starts no second chain (§12.1).
func insertOutbox(ctx context.Context, id uuid.UUID, topic string, key string, payload any, at time.Time) (bool, error) {
	return insertOutboxHeaders(ctx, id, topic, key, payload, nil, at)
}

func insertOutboxHeaders(ctx context.Context, id uuid.UUID, topic string, key string, payload any, headers map[string]string, at time.Time) (bool, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, fmt.Errorf("encode outbox payload: %w", err)
	}
	if headers == nil {
		headers = map[string]string{}
	}
	// QueueBox sends the row headers as HTTP headers, so the delivery continues the trace of ctx.
	if tp := tracing.Parent(ctx); tp != "" {
		headers["traceparent"] = tp
	}
	hdr, err := json.Marshal(headers)
	if err != nil {
		return false, fmt.Errorf("encode outbox headers: %w", err)
	}
	n, err := drel.MustFromContext(ctx).Exec(ctx, `
		INSERT INTO queuebox.outbox (id, topic, key, payload, headers, scheduled_at, max_attempts)
		VALUES ($1, $2, nullif($3, ''), $4, $7, $5, $6)
		ON CONFLICT (id) DO NOTHING`, id, topic, key, raw, at, MaxAttempts, hdr)
	if err != nil {
		return false, fmt.Errorf("write outbox row %s: %w", topic, err)
	}
	return n == 1, nil
}

// QueueWebhook writes the row of one attempt of a webhook delivery.
func QueueWebhook(ctx context.Context, j WebhookJob, at time.Time) (bool, error) {
	return insertOutbox(ctx, rowID(j.DeliveryID, j.Chain, j.Attempt), TopicWebhook, "", j, at)
}

// target is one active webhook as the dispatcher sees it.
type target struct {
	id         uuid.UUID
	events     []string
	disclosure string
}

// activeWebhooks loads the active webhooks of the app of the transaction.
func activeWebhooks(ctx context.Context, appID uuid.UUID) ([]target, error) {
	rows, err := drel.MustFromContext(ctx).Query(ctx,
		`SELECT id, events, disclosure FROM webhooks WHERE app_id = $1 AND status = 'active'`, appID)
	if err != nil {
		return nil, fmt.Errorf("load webhooks: %w", err)
	}
	defer rows.Close()
	var out []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.id, &t.events, &t.disclosure); err != nil {
			return nil, fmt.Errorf("load webhooks: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// forWebhooks reports whether a handles webhook may receive an event kind: never user events (§8.4) or delegate
// events (§13.4).
func forHandles(r events.Row) bool {
	switch r.Kind {
	case events.NotificationPushRequested, events.NotificationEmailRequested:
		return false
	}
	return r.CID != ""
}

// queueWebhooks writes one row per matching active webhook of the event's app and returns the number of rows.
func queueWebhooks(ctx context.Context, cache map[uuid.UUID][]target, r events.Row) (int, error) {
	list, ok := cache[r.AppID]
	if !ok {
		var err error
		if list, err = activeWebhooks(ctx, r.AppID); err != nil {
			return 0, err
		}
		cache[r.AppID] = list
	}
	n := 0
	for _, t := range list {
		if !Matches(t.events, r.Kind) || (t.disclosure == DisclosureHandles && !forHandles(r)) {
			continue
		}
		j := WebhookJob{AppID: r.AppID, WebhookID: t.id, EventLogID: r.ID, DeliveryID: DeliveryID("webhook:"+t.id.String(), r.ID)}
		if _, err := QueueWebhook(ctx, j, time.Now()); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// BridgePayload is the body of a bridge row: the event rendered at full (§12.3). Bridge rows leave Parley as
// payloads by design (D-03) and expire through QueueBox retention.
type BridgePayload struct {
	EventID int64  `json:"event_id"`
	AppID   string `json:"app_id"`
	render.Event
}

func (BridgePayload) parleyPayload() {}

// queueBridge writes the bridge row of an event that matches the instance's bridge patterns (§12.3).
func queueBridge(ctx context.Context, keys *apps.Keyring, patterns []string, r events.Row) (int, error) {
	if len(patterns) == 0 || !events.MatchAny(patterns, r.Kind) {
		return 0, nil
	}
	e, ok, err := render.Backend(ctx, keys, r, false)
	if err != nil || !ok {
		return 0, err
	}
	key := "bridge:" + r.AppID.String() + ":" + r.CID
	if r.CID == "" {
		key = "bridge:" + r.AppID.String() + ":user:" + r.UserID
	}
	headers := map[string]string{"x-parley-app": r.AppID.String(), "x-parley-event": string(r.Kind)}
	_, err = insertOutboxHeaders(ctx, DeliveryID("bridge", r.ID), "bridge."+string(r.Kind), key,
		BridgePayload{EventID: r.ID, AppID: r.AppID.String(), Event: e}, headers, time.Now())
	if err != nil {
		return 0, err
	}
	return 1, nil
}
