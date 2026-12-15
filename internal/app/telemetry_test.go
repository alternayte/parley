package app_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

func TestSCN_CORE_009_TelemetryOffByDefault(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	rcv := receiver.New()
	t.Cleanup(rcv.Close)

	// A fresh node with the default configuration runs its jobs and sends nothing.
	off := startNode(t, f.Env, "all", nil)
	adm := dashboardClient(t, off, "telemetry-admin@example.com", true)
	var view app.TelemetryView
	adm.must(http.StatusOK, "GET", "/v1/admin/telemetry", nil).Decode(t, &view)
	if view.Enabled || view.Endpoint != "" {
		t.Fatalf("telemetry of a fresh instance: %+v, want off", view)
	}
	checkProblem(t, adm.do("POST", "/v1/admin/telemetry/send", nil), http.StatusConflict, "telemetry_off")
	checkProblem(t, off.server(t, f.Acme).do("GET", "/v1/admin/telemetry", nil), http.StatusForbidden, "forbidden")

	ana := off.user(t, f.Acme, testkit.ID("ana"))
	ana.must(http.StatusOK, "GET", "/v1/channels", nil) // ana is active this month
	time.Sleep(2 * time.Second)                         // the off node had time for its jobs
	if n := len(rcv.Requests("/report")); n != 0 {
		t.Fatalf("%d telemetry requests while telemetry is off", n)
	}

	// With PARLEY_TELEMETRY set, a worker sends one report, and the report holds only the listed counts.
	on := startNodeConfig(t, f.Env, "all", func(c *app.Config) { c.Telemetry = rcv.URL() + "/report" }, func(s *app.Server) {
		s.TelemetryGuard.AllowPrivate = true // the receiver listens on loopback
	})
	got, ok := rcv.Wait("/report", 20*time.Second, func(r []receiver.Request) bool { return len(r) >= 1 })
	if !ok {
		t.Fatal("no telemetry report within 20 s")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got[0].Body, &fields); err != nil {
		t.Fatalf("report is not a JSON object: %v: %s", err, got[0].Body)
	}
	var keys []string
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"apps", "messages_day", "monthly_active_users", "nodes", "version"}; !slices.Equal(keys, want) {
		t.Fatalf("report fields %v, want only %v", keys, want)
	}
	var rep app.Telemetry
	if err := json.Unmarshal(got[0].Body, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Apps < 2 || rep.MonthlyActiveUsers < 1 || rep.Nodes < 1 || rep.Version == "" {
		t.Fatalf("report counts %+v", rep)
	}

	onAdm := dashboardClient(t, on, "telemetry-admin2@example.com", true)
	onAdm.must(http.StatusOK, "GET", "/v1/admin/telemetry", nil).Decode(t, &view)
	if !view.Enabled || view.Endpoint != rcv.URL()+"/report" || view.Report.Apps != rep.Apps {
		t.Fatalf("telemetry view %+v, report %+v", view, rep)
	}

	t.Run("send now reports the result", func(t *testing.T) {
		var res app.TelemetrySendResult
		onAdm.must(http.StatusOK, "POST", "/v1/admin/telemetry/send", nil).Decode(t, &res)
		if !res.OK || res.HTTPStatus != http.StatusOK || len(rcv.Requests("/report")) != 2 {
			t.Fatalf("send now: %+v, %d reports", res, len(rcv.Requests("/report")))
		}
		rcv.Fail("/report", http.StatusServiceUnavailable)
		onAdm.must(http.StatusOK, "POST", "/v1/admin/telemetry/send", nil).Decode(t, &res)
		if res.OK || res.HTTPStatus != http.StatusServiceUnavailable || res.NextAction == "" {
			t.Fatalf("send to a failing endpoint: %+v", res)
		}
	})
}
