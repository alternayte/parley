package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/audit"
	"github.com/alternayte/parley/internal/delivery"
)

// WebhookView is a webhook as the API shows it. The secret appears only in the answer of a create.
type WebhookView struct {
	ID                  string     `json:"id"`
	URL                 string     `json:"url"`
	Events              []string   `json:"events" doc:"Event types or patterns such as message.*; empty means every event"`
	Disclosure          string     `json:"disclosure" enum:"full,handles" doc:"handles renders every person at most as an alias"`
	Status              string     `json:"status" enum:"active,paused,disabled" doc:"paused: Parley stopped after too many failures. Set active to resume."`
	SecretLast4         string     `json:"secret_last4"`
	Secret              string     `json:"secret,omitempty" doc:"Only in the answer of a create. Store it: Parley shows it once."`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	PausedAt            *time.Time `json:"paused_at,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
}

func webhookView(w *delivery.Webhook) WebhookView {
	return WebhookView{ID: w.ID().String(), URL: w.URL, Events: w.Events, Disclosure: w.Disclosure, Status: w.Status,
		SecretLast4: w.SecretLast4, ConsecutiveFailures: w.ConsecutiveFailures, PausedAt: w.PausedAt, CreatedAt: w.CreatedAt()}
}

// WebhookSettings holds the fields of a webhook create or change.
type WebhookSettings struct {
	URL        *string  `json:"url,omitempty" doc:"An http or https URL. Required for a create."`
	Events     []string `json:"events,omitempty" doc:"Event types or patterns such as message.*; empty or left out means every event"`
	Disclosure *string  `json:"disclosure,omitempty" enum:"full,handles"`
	Status     *string  `json:"status,omitempty" enum:"active,paused,disabled"`
}

func (b WebhookSettings) input() delivery.WebhookInput {
	return delivery.WebhookInput{URL: b.URL, Events: b.Events, Disclosure: b.Disclosure, Status: b.Status}
}

// WebhookPath names one webhook.
type WebhookPath struct {
	WebhookID string `path:"webhook_id" format:"uuid"`
}

func (p WebhookPath) id() uuid.UUID {
	id, _ := uuid.Parse(p.WebhookID)
	return id
}

type webhookIn struct {
	WebhookPath
	Body WebhookSettings
}

type webhookOut struct{ Body WebhookView }

// WebhookList holds the webhooks of an app.
type WebhookList struct {
	Webhooks []WebhookView `json:"webhooks"`
}

type webhookListOut struct{ Body WebhookList }

type webhookTestOut struct{ Body delivery.TestResult }

type deliveriesIn struct {
	WebhookPath
	Status string `query:"status" enum:"delivered,failed,dead,skipped," doc:"Only attempts with this result"`
	Before int64  `query:"before" doc:"An ID cursor: attempts older than this ID"`
	Limit  int    `query:"limit" minimum:"0" maximum:"200" doc:"At most 200; default 50"`
}

// DeliveryLog holds attempts of the last 14 days, newest first.
type DeliveryLog struct {
	Deliveries []delivery.LogEntry `json:"deliveries"`
}

type deliveriesOut struct{ Body DeliveryLog }

type resendIn struct {
	WebhookPath
	DeliveryID string `path:"delivery_id" format:"uuid"`
}

// DeadDeliveries counts the deliveries that QueueBox could not hand to Parley (§12.1).
type DeadDeliveries struct {
	Dead int64 `json:"dead" doc:"Dead deliver rows in the QueueBox outbox. More than 0 needs an operator: see the deliver endpoint logs, then replay."`
}

type deadOut struct{ Body DeadDeliveries }

// ReplayBody selects dead or sent deliver rows for a QueueBox replay.
type ReplayBody struct {
	CreatedAfter *time.Time `json:"created_after,omitempty" doc:"Only rows created after this time"`
	IDs          []string   `json:"ids,omitempty" doc:"Only these outbox row IDs"`
}

// ReplayResult is the answer of QueueBox.
type ReplayResult struct {
	Moved int `json:"moved"`
}

type replayIn struct{ Body ReplayBody }

type replayOut struct{ Body ReplayResult }

func (s *Server) webhookRoutes(api huma.API) {
	tags := []string{"Webhooks"}
	handle(s, api, needServer, huma.Operation{OperationID: "createWebhook", Method: http.MethodPost, Path: "/v1/webhooks",
		Tags: tags, DefaultStatus: http.StatusCreated, Summary: "Add a webhook; the answer shows its secret once"},
		func(ctx context.Context, c *Caller, in *struct{ Body WebhookSettings }) (*webhookOut, error) {
			var out *webhookOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				w, secret, err := delivery.CreateWebhook(ctx, s.Keys, c.App.ID(), in.Body.input(), c.Actor())
				if err != nil {
					return err
				}
				v := webhookView(w)
				v.Secret = secret
				out = &webhookOut{Body: v}
				return nil
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "listWebhooks", Method: http.MethodGet, Path: "/v1/webhooks",
		Tags: tags, Summary: "List the webhooks of the app"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*webhookListOut, error) {
			out := &webhookListOut{Body: WebhookList{Webhooks: []WebhookView{}}}
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				list, err := delivery.ListWebhooks(ctx, c.App.ID())
				for _, w := range list {
					out.Body.Webhooks = append(out.Body.Webhooks, webhookView(w))
				}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "getWebhook", Method: http.MethodGet, Path: "/v1/webhooks/{webhook_id}",
		Tags: tags, Summary: "Read a webhook"},
		func(ctx context.Context, c *Caller, in *WebhookPath) (*webhookOut, error) {
			var out *webhookOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				w, err := delivery.GetWebhook(ctx, c.App.ID(), in.id())
				if err == nil {
					out = &webhookOut{Body: webhookView(w)}
				}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "updateWebhook", Method: http.MethodPatch, Path: "/v1/webhooks/{webhook_id}",
		Tags: tags, Summary: "Change a webhook; status active resumes a paused webhook"},
		func(ctx context.Context, c *Caller, in *webhookIn) (*webhookOut, error) {
			var out *webhookOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				w, err := delivery.UpdateWebhook(ctx, c.App.ID(), in.id(), in.Body.input(), c.Actor())
				if err == nil {
					out = &webhookOut{Body: webhookView(w)}
				}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "deleteWebhook", Method: http.MethodDelete, Path: "/v1/webhooks/{webhook_id}",
		Tags: tags, DefaultStatus: http.StatusNoContent, Summary: "Delete a webhook; its pending deliveries deliver nothing"},
		func(ctx context.Context, c *Caller, in *WebhookPath) (*struct{}, error) {
			return &struct{}{}, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				return delivery.DeleteWebhook(ctx, c.App.ID(), in.id(), c.Actor())
			})
		})
	handle(s, api, needServer, huma.Operation{OperationID: "testWebhook", Method: http.MethodPost, Path: "/v1/webhooks/{webhook_id}/test",
		Tags: tags, Summary: "Send a signed webhook.test event now and report the result"},
		func(ctx context.Context, c *Caller, in *WebhookPath) (*webhookTestOut, error) {
			res, err := s.Deliverer.Test(ctx, c.App.ID(), in.id())
			if err != nil {
				return nil, err
			}
			return &webhookTestOut{Body: res}, nil
		})
	handle(s, api, needServer, huma.Operation{OperationID: "listWebhookDeliveries", Method: http.MethodGet,
		Path: "/v1/webhooks/{webhook_id}/deliveries", Tags: tags, Summary: "List the delivery attempts of a webhook in the last 14 days"},
		func(ctx context.Context, c *Caller, in *deliveriesIn) (*deliveriesOut, error) {
			var out *deliveriesOut
			err := s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if _, err := delivery.GetWebhook(ctx, c.App.ID(), in.id()); err != nil {
					return err
				}
				list, err := delivery.ListLog(ctx, c.App.ID(), "webhook:"+in.id().String(), in.Status, in.Before, in.Limit)
				out = &deliveriesOut{Body: DeliveryLog{Deliveries: list}}
				return err
			})
			return out, err
		})
	handle(s, api, needServer, huma.Operation{OperationID: "resendWebhookDelivery", Method: http.MethodPost,
		Path: "/v1/webhooks/{webhook_id}/deliveries/{delivery_id}/resend", Tags: tags, DefaultStatus: http.StatusAccepted,
		Summary: "Deliver an event of the deliveries log again"},
		func(ctx context.Context, c *Caller, in *resendIn) (*struct{}, error) {
			id, err := uuid.Parse(in.DeliveryID)
			if err != nil {
				return nil, delivery.ErrDeliveryNotFound
			}
			return &struct{}{}, s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				if err := delivery.Resend(ctx, c.App.ID(), in.id(), id); err != nil {
					return err
				}
				return audit.App(ctx, c.App.ID(), c.Actor(), "webhook.resend", "webhook:"+in.id().String(),
					map[string]any{"delivery_id": id.String()})
			})
		})
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "getDeadDeliveries", Method: http.MethodGet,
		Path: "/v1/admin/deliveries/dead", Tags: tags, Summary: "Count the deliveries that QueueBox gave up on"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*deadOut, error) {
			var n int64
			err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				var err error
				n, err = delivery.DeadRows(ctx)
				return err
			})
			return &deadOut{Body: DeadDeliveries{Dead: n}}, err
		})
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "replayDeliveries", Method: http.MethodPost,
		Path: "/v1/admin/deliveries/replay", Tags: tags,
		Summary: "Ask QueueBox to deliver dead or sent deliver rows to Parley again (an operator action)"},
		func(ctx context.Context, c *Caller, in *replayIn) (*replayOut, error) {
			n, err := s.replay(ctx, in.Body)
			if err != nil {
				return nil, err
			}
			err = s.DB.InInstance(ctx, func(ctx context.Context) error {
				return audit.Write(ctx, audit.Entry{Actor: c.Actor(), Action: "deliveries.replay", Target: "queuebox",
					Details: map[string]any{"moved": n}})
			})
			return &replayOut{Body: ReplayResult{Moved: n}}, err
		})
}

// replay calls QueueBox POST /admin/replay for rows of the parley-deliver destination.
func (s *Server) replay(ctx context.Context, b ReplayBody) (int, error) {
	if s.Config.QueueBoxURL == "" || s.Config.QueueBoxAdminToken == "" {
		return 0, NewProblem("unavailable", "PARLEY_QUEUEBOX_URL and PARLEY_QUEUEBOX_ADMIN_TOKEN are not set", "")
	}
	req := map[string]any{"destination": "parley-deliver"}
	if b.CreatedAfter != nil {
		req["createdAfter"] = b.CreatedAfter.UTC().Format(time.RFC3339)
	}
	if len(b.IDs) > 0 {
		req["ids"] = b.IDs
	}
	body, _ := json.Marshal(req)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Config.QueueBoxURL+"/admin/replay", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	r.Header.Set("Authorization", "Bearer "+s.Config.QueueBoxAdminToken)
	r.Header.Set("Content-Type", "application/json")
	res, err := internalClient(10 * time.Second).Do(r)
	if err != nil {
		return 0, NewProblem("unavailable", "QueueBox is not reachable: "+err.Error(), "")
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		return 0, NewProblem("unavailable", fmt.Sprintf("QueueBox answered %d: %s", res.StatusCode, raw), "")
	}
	var out ReplayResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return 0, fmt.Errorf("read the QueueBox answer: %w", err)
	}
	return out.Moved, nil
}
