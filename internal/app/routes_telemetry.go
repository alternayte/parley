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

	"github.com/alternayte/parley/internal/apps"
	"github.com/alternayte/parley/internal/events"
	"github.com/alternayte/parley/internal/users"
)

// Telemetry is the complete body of a telemetry report (REQ-CORE-009). A report holds these counts and nothing else:
// no app names, no IDs, no user data.
type Telemetry struct {
	Version            string `json:"version" doc:"The Parley version of the node that sends the report"`
	Nodes              int    `json:"nodes" doc:"Nodes with a heartbeat in the last 15 seconds"`
	Apps               int    `json:"apps" doc:"Apps that are not deleted"`
	MonthlyActiveUsers int    `json:"monthly_active_users" doc:"Active users of all apps in this UTC month"`
	MessagesDay        int64  `json:"messages_day" doc:"Messages sent in all apps on the last full UTC day"`
}

// TelemetryView is the telemetry state of the instance.
type TelemetryView struct {
	Enabled  bool      `json:"enabled" doc:"False until PARLEY_TELEMETRY is set to a URL"`
	Endpoint string    `json:"endpoint,omitempty" doc:"The URL that gets one report per day"`
	Report   Telemetry `json:"report" doc:"The report as it is now: the only data that leaves the instance"`
}

// TelemetrySendResult is the result of one report.
type TelemetrySendResult struct {
	OK         bool      `json:"ok"`
	HTTPStatus int       `json:"http_status,omitempty"`
	Error      string    `json:"error,omitempty" doc:"What went wrong, in one plain sentence"`
	NextAction string    `json:"next_action,omitempty" doc:"The one thing to do next"`
	Report     Telemetry `json:"report" doc:"The body that was sent"`
}

type telemetryOut struct{ Body TelemetryView }

type telemetrySendOut struct{ Body TelemetrySendResult }

func (s *Server) telemetryRoutes(api huma.API) {
	tags := []string{"Instance"}
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "getTelemetry", Method: http.MethodGet,
		Path: "/v1/admin/telemetry", Tags: tags,
		Summary: "Show whether telemetry is on, where it goes, and the complete report it sends"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*telemetryOut, error) {
			rep, err := s.TelemetryReport(ctx, time.Now())
			if err != nil {
				return nil, err
			}
			v := TelemetryView{Report: rep}
			if s.telemetryOn() {
				v.Enabled, v.Endpoint = true, s.Config.Telemetry
			}
			return &telemetryOut{Body: v}, nil
		})
	handle(s, api, needInstanceAdmin, huma.Operation{OperationID: "sendTelemetry", Method: http.MethodPost,
		Path: "/v1/admin/telemetry/send", Tags: tags, Summary: "Send the telemetry report now and return the result"},
		func(ctx context.Context, c *Caller, _ *struct{}) (*telemetrySendOut, error) {
			if !s.telemetryOn() {
				return nil, NewProblem("telemetry_off", "telemetry is off: PARLEY_TELEMETRY is not set to a URL", "")
			}
			res, err := s.SendTelemetry(ctx, time.Now())
			if err != nil {
				return nil, err
			}
			return &telemetrySendOut{Body: res}, nil
		})
}

func (s *Server) telemetryOn() bool { return s.Config.Telemetry != "" && s.Config.Telemetry != "off" }

// TelemetryReport counts the report at now.
func (s *Server) TelemetryReport(ctx context.Context, now time.Time) (Telemetry, error) {
	rep := Telemetry{Version: Version}
	var list []uuid.UUID
	if err := s.DB.InInstance(ctx, func(ctx context.Context) error {
		all, err := apps.List(ctx)
		for _, a := range all {
			list = append(list, a.ID())
		}
		if err != nil {
			return err
		}
		rep.Nodes, err = users.LiveNodes(ctx)
		return err
	}); err != nil {
		return rep, err
	}
	rep.Apps = len(list)
	day := now.UTC().AddDate(0, 0, -1)
	for _, id := range list {
		if err := s.DB.InApp(ctx, id, func(ctx context.Context) error {
			n, err := users.MonthActive(ctx, id, now)
			if err != nil {
				return err
			}
			m, err := events.CountDay(ctx, id, events.MessageNew, day)
			rep.MonthlyActiveUsers += n
			rep.MessagesDay += m
			return err
		}); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// SendTelemetry posts the report to PARLEY_TELEMETRY through the outbound guard. A refused or failed call is a
// result, not an error; an error means the counts could not be read.
func (s *Server) SendTelemetry(ctx context.Context, now time.Time) (TelemetrySendResult, error) {
	rep, err := s.TelemetryReport(ctx, now)
	if err != nil {
		return TelemetrySendResult{}, err
	}
	res := TelemetrySendResult{Report: rep}
	body, err := json.Marshal(rep)
	if err != nil {
		return res, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Config.Telemetry, bytes.NewReader(body))
	if err != nil {
		return res, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Parley/"+Version)
	out, err := s.TelemetryGuard.Client(10*time.Second, 0).Do(req)
	if err != nil {
		res.Error = fmt.Sprintf("the telemetry endpoint did not answer: %v", err)
		res.NextAction = "Check that PARLEY_TELEMETRY names a public URL that this node can reach."
		return res, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(out.Body, 64<<10))
	_ = out.Body.Close()
	res.HTTPStatus = out.StatusCode
	if out.StatusCode/100 != 2 {
		res.Error = fmt.Sprintf("the telemetry endpoint answered %d", out.StatusCode)
		res.NextAction = "Check the telemetry endpoint: it must answer 2xx to a JSON POST."
		return res, nil
	}
	res.OK = true
	return res, nil
}
