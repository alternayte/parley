package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/usage"
)

// usageMaxDays is the longest range that one usage request returns.
const usageMaxDays = 400

type usageIn struct {
	From string `query:"from" format:"date" doc:"The first UTC day, YYYY-MM-DD. Default: the first day of the current month."`
	To   string `query:"to" format:"date" doc:"The last UTC day, YYYY-MM-DD. Default: today."`
}

// span reads the range, with its defaults.
func (in *usageIn) span() (time.Time, time.Time, error) {
	now := time.Now().UTC()
	from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	to := now
	var err error
	if in.From != "" {
		if from, err = time.Parse(time.DateOnly, in.From); err != nil {
			return from, to, NewProblem("validation_failed", "from must be a day such as 2026-12-01", "from")
		}
	}
	if in.To != "" {
		if to, err = time.Parse(time.DateOnly, in.To); err != nil {
			return from, to, NewProblem("validation_failed", "to must be a day such as 2026-12-31", "to")
		}
	}
	if to.Before(from) {
		return from, to, NewProblem("validation_failed", "to is before from", "to")
	}
	if to.Sub(from) > usageMaxDays*24*time.Hour {
		return from, to, NewProblem("validation_failed", "the range is longer than 400 days", "from")
	}
	return from, to, nil
}

// UsageList is the usage of an app per UTC day.
type UsageList struct {
	Days []usage.UsageDay `json:"days"`
}

type usageOut struct{ Body UsageList }

type adminUsageIn struct {
	usageIn
	AppID string `query:"app_id" format:"uuid" doc:"Only this app"`
}

type adminUsageOut struct {
	ContentType  string `header:"Content-Type"`
	CacheControl string `header:"Cache-Control"`
	Body         []byte
}

func (s *Server) usageRoutes(api huma.API) {
	tags := []string{"Usage"}
	handle(s, api, needAuditor, huma.Operation{OperationID: "getUsage", Method: http.MethodGet, Path: "/v1/usage", Tags: tags,
		Summary: "Read the usage of the app per day",
		Description: "Monthly active users, peak connections, messages and stored bytes per UTC day (REQ-OPS-004). A user is " +
			"active in a month when a user token of theirs authenticates in it. The worker updates today every 10 minutes."},
		func(ctx context.Context, c *Caller, in *usageIn) (*usageOut, error) {
			from, to, err := in.span()
			if err != nil {
				return nil, err
			}
			out := &usageOut{}
			err = s.DB.InApp(ctx, c.App.ID(), func(ctx context.Context) error {
				out.Body.Days, err = usage.List(ctx, c.App.ID(), from, to)
				return err
			})
			return out, err
		})

	schema := api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[usage.UsageDay](), true, "")
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "getInstanceUsage", Method: http.MethodGet, Path: "/v1/admin/usage",
		Tags: tags, Summary: "Read the usage of every app as NDJSON",
		Description: "One JSON line per app and UTC day, ordered by app and day, for metering and billing (REQ-OPS-004). Each " +
			"line has the fields of a usage day.",
		Responses: map[string]*huma.Response{"200": {Description: "One usage day per line",
			Content: map[string]*huma.MediaType{"application/x-ndjson": {Schema: schema}}}}},
		func(ctx context.Context, c *Caller, in *adminUsageIn) (*adminUsageOut, error) {
			from, to, err := in.span()
			if err != nil {
				return nil, err
			}
			var list []uuid.UUID
			if in.AppID != "" {
				id, err := uuid.Parse(in.AppID)
				if err != nil {
					return nil, NewProblem("validation_failed", "app_id must be a UUID", "app_id")
				}
				list = []uuid.UUID{id}
			} else if err := s.DB.InInstance(ctx, func(ctx context.Context) error {
				all, err := apps.List(ctx)
				for _, a := range all {
					list = append(list, a.ID())
				}
				return err
			}); err != nil {
				return nil, err
			}
			var b bytes.Buffer
			enc := json.NewEncoder(&b)
			for _, id := range list {
				var days []usage.UsageDay
				if err := s.DB.InApp(ctx, id, func(ctx context.Context) error {
					days, err = usage.List(ctx, id, from, to)
					return err
				}); err != nil {
					return nil, err
				}
				for _, d := range days {
					if err := enc.Encode(d); err != nil {
						return nil, err
					}
				}
			}
			return &adminUsageOut{ContentType: "application/x-ndjson", CacheControl: "no-store", Body: b.Bytes()}, nil
		})
}
