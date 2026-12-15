package delivery

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/channels"
	"github.com/alternayte/parley/internal/db"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/ids"
	"github.com/alternayte/parley/internal/outbound"
	"github.com/alternayte/parley/internal/render"
	"github.com/alternayte/parley/internal/tracing"
)

// RetrySchedule is the wait before each retry of a failed customer call (§12.1). After the last one the delivery
// is dead.
var RetrySchedule = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour,
	12 * time.Hour, 24 * time.Hour}

// Delivery log states.
const (
	LogDelivered = "delivered"
	LogFailed    = "failed"
	LogDead      = "dead"
	LogSkipped   = "skipped"
)

// Pause rule of §12.1: more than 90 % of at least 50 attempts in the last hour fail.
const (
	pauseMinAttempts = 50
	pauseFailShare   = 0.9
)

// Deliverer serves POST /internal/deliver on the internal port: QueueBox calls it for every deliver.** row.
type Deliverer struct {
	DB    *db.DB
	Keys  *apps.Keyring
	Guard *outbound.Guard
	Token string // PARLEY_DELIVER_TOKEN; empty refuses every call
	Log   *slog.Logger
	// PerApp fixes the number of customer calls in flight per app on this node (tests). When it is 0, the instance
	// setting delivery.webhook_concurrency_per_app decides, read at most every 30 s.
	PerApp int
	// PublicURL is the address of the API that links in emails use (PARLEY_PUBLIC_URL).
	PublicURL string
	// Schedule replaces RetrySchedule (tests).
	Schedule []time.Duration
	// Wait is the delay of a follow-up row when the app is at its limit (default 2 s).
	Wait time.Duration
	// Timeout of a customer call (default 5 s).
	Timeout time.Duration
	// Results counts customer call results by kind and result (metrics); nil counts nothing.
	Results func(kind, result string)
	// Push holds the push provider endpoints and clients.
	Push PushEnv
	// Trace exports the spans of deliveries; nil records none.
	Trace *tracing.Provider

	mu       sync.Mutex
	inFlight map[uuid.UUID]int
	limit    int       // the instance setting, cached
	limitAt  time.Time // when limit was read
	client   *http.Client
	once     sync.Once
}

func (d *Deliverer) init() {
	d.once.Do(func() {
		d.inFlight = map[uuid.UUID]int{}
		if d.Wait <= 0 {
			d.Wait = 2 * time.Second
		}
		if d.Timeout <= 0 {
			d.Timeout = 5 * time.Second
		}
		if d.Schedule == nil {
			d.Schedule = RetrySchedule
		}
		if d.Log == nil {
			d.Log = slog.Default()
		}
		d.client = d.Guard.Client(d.Timeout, -1)
	})
}

// perApp returns the number of customer calls in flight that one app may have on this node.
func (d *Deliverer) perApp(ctx context.Context) int {
	if d.PerApp > 0 {
		return d.PerApp
	}
	d.mu.Lock()
	limit, fresh := d.limit, time.Since(d.limitAt) < 30*time.Second
	d.mu.Unlock()
	if fresh && limit > 0 {
		return limit
	}
	n := 4
	err := d.DB.InInstance(ctx, func(ctx context.Context) error {
		st, _, err := apps.LoadInstanceSettings(ctx)
		if st.Delivery.WebhookConcurrencyPerApp > 0 {
			n = st.Delivery.WebhookConcurrencyPerApp
		}
		return err
	}, drel.WithReadOnly())
	if err != nil {
		d.Log.WarnContext(ctx, "deliver: read webhook_concurrency_per_app", "error", err)
		if limit > 0 {
			return limit
		}
		return n
	}
	d.mu.Lock()
	d.limit, d.limitAt = n, time.Now()
	d.mu.Unlock()
	return n
}

func (d *Deliverer) take(ctx context.Context, app uuid.UUID) bool {
	limit := d.perApp(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.inFlight[app] >= limit {
		return false
	}
	d.inFlight[app]++
	return true
}

func (d *Deliverer) release(app uuid.UUID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inFlight[app]--
}

// ServeHTTP checks the deliver token and runs one delivery. Every handled delivery answers 2xx, also when the
// customer failed: Parley schedules its own retries (§12.1). A non-2xx answer makes QueueBox retry the row.
func (d *Deliverer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.init()
	if r.Method != http.MethodPost || r.URL.Path != "/internal/deliver" {
		http.NotFound(w, r)
		return
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if d.Token == "" || !ok || subtle.ConstantTimeCompare([]byte(got), []byte(d.Token)) != 1 {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"about:blank","title":"Unauthorized","status":401,"code":"unauthenticated","detail":"the deliver token is missing or wrong"}`))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	rowID, _ := uuid.Parse(r.Header.Get("X-Message-Id"))
	topic := r.Header.Get("X-Topic")
	// The row carries the traceparent of the event that made it, so the delivery joins the trace of the send.
	ctx, span := d.Trace.Tracer("parley/delivery").Start(tracing.WithHeaders(r.Context(), r.Header), "deliver "+topic,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attribute.String("messaging.system", "queuebox"), attribute.String("messaging.message.id", rowID.String())))
	defer span.End()
	switch topic {
	case TopicWebhook:
		var j WebhookJob
		if err := json.Unmarshal(body, &j); err != nil || j.AppID == uuid.Nil {
			d.Log.ErrorContext(ctx, "deliver: bad webhook payload", "row", rowID)
			w.WriteHeader(http.StatusNoContent) // a retry cannot fix it
			return
		}
		err = d.webhook(ctx, rowID, j)
	case TopicEmail:
		var j EmailJob
		if err := json.Unmarshal(body, &j); err != nil || j.AppID == uuid.Nil || j.UserID == "" {
			d.Log.ErrorContext(ctx, "deliver: bad email payload", "row", rowID)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		err = d.email(ctx, rowID, j)
	case TopicPush:
		var j PushJob
		if err := json.Unmarshal(body, &j); err != nil || j.AppID == uuid.Nil || j.UserID == "" {
			d.Log.ErrorContext(ctx, "deliver: bad push payload", "row", rowID)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		err = d.push(ctx, rowID, j)
	default:
		d.Log.ErrorContext(ctx, "deliver: unknown topic", "topic", topic, "row", rowID)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		// Parley's own failure (database): QueueBox retries the row.
		d.Log.ErrorContext(ctx, "deliver failed", "row", rowID, "error", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		http.Error(w, "delivery failed", http.StatusServiceUnavailable)
		return
	}
	d.Log.DebugContext(ctx, "delivered", "topic", topic, "row", rowID)
	w.WriteHeader(http.StatusNoContent)
}

// WebhookPayload is the JSON body of a webhook call: the event as the webhook's disclosure renders it, with the event
// ID so that a receiver can order and deduplicate (§12.1).
type WebhookPayload struct {
	EventID   int64  `json:"event_id"`
	WebhookID string `json:"webhook_id"`
	render.Event
}

func (WebhookPayload) parleyPayload() {}

// webhook runs one attempt of a webhook delivery.
func (d *Deliverer) webhook(ctx context.Context, rowID uuid.UUID, j WebhookJob) error {
	var hook *Webhook
	var secret []byte
	var body []byte
	skip := ""
	err := d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
		var err error
		hook, err = GetWebhook(ctx, j.AppID, j.WebhookID)
		if errors.Is(err, ErrNotFound) {
			skip = "the webhook no longer exists"
			return nil
		}
		if err != nil {
			return err
		}
		if hook.Status != StatusActive {
			skip = "the webhook is " + hook.Status
			return nil
		}
		row, err := events.Get(ctx, j.EventLogID)
		if errors.Is(err, events.ErrNotFound) {
			skip = "the event is older than the event log keeps"
			return nil
		}
		if err != nil {
			return err
		}
		handles := hook.Disclosure == DisclosureHandles
		if !handles && row.CID != "" {
			if handles, err = serverViewHandles(ctx, j.AppID, row.CID); err != nil {
				return err
			}
		}
		if handles && !forHandles(row) {
			skip = "a handles webhook receives no user or delegate events"
			return nil
		}
		e, ok, err := render.Backend(ctx, d.Keys, row, handles)
		if err != nil {
			return err
		}
		if !ok {
			skip = "the event shows nothing at the webhook's disclosure"
			return nil
		}
		body, err = json.Marshal(WebhookPayload{EventID: row.ID, WebhookID: hook.ID().String(), Event: e})
		if err != nil {
			return err
		}
		secret, err = Secret(ctx, d.Keys, hook)
		return err
	}, drel.WithReadOnly())
	if err != nil {
		return err
	}
	if skip != "" {
		return d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
			return writeLog(ctx, logRow{outbox: rowID, delivery: j.DeliveryID, target: "webhook:" + j.WebhookID.String(),
				event: j.EventLogID, status: LogSkipped, err: skip, attempt: j.Attempt})
		})
	}
	if !d.take(ctx, j.AppID) {
		// Fairness (§12.1): the app has its limit of calls in flight on this node; wait without a QueueBox attempt.
		return d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
			_, err := insertOutbox(ctx, uuid.NewSHA1(rowID, []byte("wait")), TopicWebhook, "", j, time.Now().Add(d.Wait))
			return err
		})
	}
	status, callErr := d.post(ctx, hook.URL, secret, hook.ID(), j, body)
	d.release(j.AppID)
	return d.DB.InApp(ctx, j.AppID, func(ctx context.Context) error {
		return d.record(ctx, rowID, j, status, callErr)
	})
}

// serverViewHandles reports whether the policy of a channel sends webhooks handles (§9.1 server_view).
func serverViewHandles(ctx context.Context, appID uuid.UUID, cid string) (bool, error) {
	ch, err := channels.Get(ctx, appID, ids.CID(cid))
	if errors.Is(err, channels.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	def, err := ch.Policy()
	if err != nil || def == nil {
		return false, err
	}
	return def.ServerView == DisclosureHandles, nil
}

// post signs and sends one webhook call. It returns the HTTP status, and an error for a failed call.
func (d *Deliverer) post(ctx context.Context, url string, secret []byte, hookID uuid.UUID, j WebhookJob, body []byte) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, d.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	ts := time.Now().Unix()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Parley-Webhooks/1")
	req.Header.Set("X-Parley-Signature", Sign(secret, ts, body))
	req.Header.Set("X-Parley-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Parley-Webhook-Id", hookID.String())
	req.Header.Set("X-Parley-Delivery-Id", j.DeliveryID.String())
	req.Header.Set("X-Parley-Attempt", strconv.Itoa(j.Attempt))
	res, err := d.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return res.StatusCode, fmt.Errorf("the receiver answered %d", res.StatusCode)
	}
	return res.StatusCode, nil
}

// record writes the result of an attempt, schedules the retry of a failed one, and pauses a webhook that fails
// too often (§12.1).
func (d *Deliverer) record(ctx context.Context, rowID uuid.UUID, j WebhookJob, status int, callErr error) error {
	l := logRow{outbox: rowID, delivery: j.DeliveryID, target: "webhook:" + j.WebhookID.String(), event: j.EventLogID,
		status: LogDelivered, http: status, attempt: j.Attempt}
	tx := drel.MustFromContext(ctx)
	if callErr == nil {
		if d.Results != nil {
			d.Results("webhook", "delivered")
		}
		if _, err := tx.Exec(ctx, `UPDATE webhooks SET consecutive_failures = 0 WHERE app_id = $1 AND id = $2 AND consecutive_failures <> 0`,
			j.AppID, j.WebhookID); err != nil {
			return err
		}
		return writeLog(ctx, l)
	}
	l.err = outbound.Describe(callErr)
	l.status = LogFailed
	if j.Attempt < len(d.Schedule) {
		next := j
		next.Attempt++
		if _, err := QueueWebhook(ctx, next, time.Now().Add(d.Schedule[j.Attempt])); err != nil {
			return err
		}
	} else {
		l.status = LogDead
	}
	if d.Results != nil {
		d.Results("webhook", l.status)
	}
	if err := writeLog(ctx, l); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE webhooks SET consecutive_failures = consecutive_failures + 1 WHERE app_id = $1 AND id = $2`,
		j.AppID, j.WebhookID); err != nil {
		return err
	}
	return pauseIfFailing(ctx, j.AppID, j.WebhookID)
}

// pauseIfFailing pauses a webhook when more than 90 % of at least 50 attempts in the last hour failed (§12.1).
func pauseIfFailing(ctx context.Context, appID, hookID uuid.UUID) error {
	tx := drel.MustFromContext(ctx)
	var total, failed int
	if err := tx.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE status IN ('failed', 'dead')) FROM deliveries_log
		WHERE app_id = $1 AND target = $2 AND at > now() - interval '1 hour' AND status <> 'skipped'`,
		appID, "webhook:"+hookID.String()).Scan(&total, &failed); err != nil {
		return fmt.Errorf("count attempts: %w", err)
	}
	if total < pauseMinAttempts || float64(failed) <= pauseFailShare*float64(total) {
		return nil
	}
	n, err := tx.Exec(ctx, `UPDATE webhooks SET status = 'paused', paused_at = now(), updated_at = now()
		WHERE app_id = $1 AND id = $2 AND status = 'active'`, appID, hookID)
	if err != nil || n == 0 {
		return err
	}
	return audit.App(ctx, appID, "system", "webhook.paused", "webhook:"+hookID.String(),
		map[string]any{"attempts": total, "failed": failed})
}

// TestResult is the answer of a webhook test call (§12.1 test event, principle 5).
type TestResult struct {
	OK         bool   `json:"ok"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Error      string `json:"error,omitempty" doc:"What went wrong, in one plain sentence"`
	NextAction string `json:"next_action,omitempty" doc:"The one thing to do next"`
}

// Test sends a signed webhook.test event to a webhook now, records it in the deliveries log and returns the result.
func (d *Deliverer) Test(ctx context.Context, appID, hookID uuid.UUID) (TestResult, error) {
	d.init()
	var hook *Webhook
	var secret []byte
	err := d.DB.InApp(ctx, appID, func(ctx context.Context) error {
		var err error
		if hook, err = GetWebhook(ctx, appID, hookID); err != nil {
			return err
		}
		secret, err = Secret(ctx, d.Keys, hook)
		return err
	}, drel.WithReadOnly())
	if err != nil {
		return TestResult{}, err
	}
	j := WebhookJob{AppID: appID, WebhookID: hookID, DeliveryID: uuid.New()}
	body, err := json.Marshal(WebhookPayload{WebhookID: hookID.String(),
		Event: render.Event{Type: string(events.WebhookTest), CreatedAt: time.Now().UTC()}})
	if err != nil {
		return TestResult{}, err
	}
	status, callErr := d.post(ctx, hook.URL, secret, hookID, j, body)
	res := TestResult{OK: callErr == nil, HTTPStatus: status}
	l := logRow{delivery: j.DeliveryID, target: "webhook:" + hookID.String(), status: LogDelivered, http: status}
	if callErr != nil {
		res.Error, res.NextAction = outbound.Describe(callErr), nextAction(callErr, status)
		l.status, l.err = LogFailed, res.Error
	}
	err = d.DB.InApp(ctx, appID, func(ctx context.Context) error { return writeLog(ctx, l) })
	return res, err
}

// nextAction is the one next step for a failed call.
func nextAction(err error, status int) string {
	desc := outbound.Describe(err)
	switch {
	case errors.Is(err, outbound.ErrRefused):
		return "Use a public address, or set PARLEY_ALLOW_PRIVATE_NETWORKS=true for a receiver on a private network."
	case strings.HasPrefix(desc, "TLS failed"):
		return "Give the receiver a certificate that a public CA signed, or add its CA with PARLEY_EXTRA_CA_FILE."
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "Check that the receiver accepts the request and checks X-Parley-Signature with this webhook's secret."
	case status >= 300:
		return "Make the receiver answer with a 2xx status within 5 seconds."
	}
	return "Check that the URL is right and that the receiver runs and is reachable from Parley."
}
