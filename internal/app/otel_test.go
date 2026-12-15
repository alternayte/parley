package app_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alternayte/parley/internal/app"
	"github.com/alternayte/parley/internal/fakes/otlp"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/testkit"
)

// lockedBuffer is a log sink that the node writes from many goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// lines returns the log lines as JSON objects; it fails the test on a line that is not JSON.
func (b *lockedBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(b.buf.Bytes()))
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("log line is not JSON: %v: %s", err, sc.Text())
		}
		out = append(out, m)
	}
	return out
}

func TestSCN_OPS_007_OpenTelemetry(t *testing.T) {
	t.Parallel()
	f := testkit.NewFixture(t)
	col := otlp.New()
	t.Cleanup(col.Close)
	logs := &lockedBuffer{}
	testkit.Secret("deliver token", testDeliverToken)
	n := startNodeLog(t, f.Env, "all", func(c *app.Config) { c.OTLPEndpoint = col.URL() }, func(s *app.Server) {
		s.Deliverer.Token = testDeliverToken
		s.Deliverer.Guard.AllowPrivate = true // the receiver listens on loopback
	}, testkit.LoggerTo(logs))
	if n.S.Trace == nil {
		t.Fatal("PARLEY_OTLP_ENDPOINT is set, but the node exports nothing")
	}
	_, port := testkit.ListenAll(t, n.S.Deliverer)
	testkit.StartQueueBox(t, f.DBT, testkit.HostURL(port), testDeliverToken, nil)
	rcv := receiver.New()
	t.Cleanup(rcv.Close)

	srv := n.server(t, f.Acme)
	srv.must(http.StatusOK, "POST", "/v1/channels", map[string]any{"type": "messaging", "id": "otel", "members": members("ana", "ben")})
	createHook(t, srv, rcv.URL()+"/hook", map[string]any{"events": []string{"message.new"}})
	ana := n.user(t, f.Acme, testkit.ID("ana"))
	ana.header.Set("X-Request-Id", "scn-ops-007-send")
	res := ana.must(http.StatusOK, "POST", "/v1/channels/messaging/otel/messages", map[string]any{"text": "traced hello"})
	if got := res.Header.Get("X-Request-Id"); got != "scn-ops-007-send" {
		t.Fatalf("X-Request-Id answer %q, want the request ID of the caller", got)
	}
	if _, ok := rcv.Wait("/hook", 20*time.Second, func(r []receiver.Request) bool { return len(r) >= 1 }); !ok {
		t.Fatal("no webhook call within 20 s")
	}
	if tp := rcv.Requests("/hook")[0].Header.Get("traceparent"); tp != "" {
		t.Fatalf("the customer webhook call carries traceparent %q: trace IDs stay inside the instance", tp)
	}

	// The deliver span ends after the answer to QueueBox; wait until the spans of the send are all exported.
	var send, dispatch, deliver otlp.Span
	var trace []otlp.Span
	deadline := time.Now().Add(15 * time.Second)
	for {
		if err := n.S.Trace.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		spans := col.Spans()
		for _, s := range spans {
			if s.Name == "POST /v1/channels/{type}/{id}/messages" && s.Kind == 2 { // server
				send = s
			}
		}
		trace = trace[:0]
		dispatch, deliver = otlp.Span{}, otlp.Span{}
		for _, s := range spans {
			if send.TraceID == "" || s.TraceID != send.TraceID {
				continue
			}
			trace = append(trace, s)
			switch s.Name {
			case "dispatch message.new":
				dispatch = s
			case "deliver deliver.webhook":
				deliver = s
			}
		}
		if deliver.SpanID != "" || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if send.SpanID == "" {
		t.Fatalf("no server span of the send; spans: %v", names(col.Spans()))
	}
	ids := map[string]bool{}
	db := 0
	for _, s := range trace {
		ids[s.SpanID] = true
		if s.Scope == "parley/db" {
			db++
		}
	}
	if db == 0 {
		t.Fatalf("the trace of the send has no database span: %v", names(trace))
	}
	if dispatch.SpanID == "" || !ids[dispatch.Parent] {
		t.Fatalf("the dispatcher span is not in the trace of the send: %v", names(trace))
	}
	if deliver.SpanID == "" || deliver.Parent != dispatch.SpanID {
		t.Fatalf("the deliver span does not continue the outbox row of the dispatcher (want parent %s): %+v; trace %v",
			dispatch.SpanID, deliver, names(trace))
	}

	t.Run("logs are JSON with correlation IDs", func(t *testing.T) {
		var request, delivered bool
		for _, l := range logs.lines(t) {
			switch l["msg"] {
			case "request":
				if l["request_id"] == "scn-ops-007-send" {
					request = l["trace_id"] == send.TraceID && l["span_id"] != nil
				}
			case "delivered":
				if l["topic"] == "deliver.webhook" && l["trace_id"] == send.TraceID {
					delivered = true
				}
			}
		}
		if !request || !delivered {
			t.Fatalf("log lines with the request and trace IDs of the send: request %v, delivered %v", request, delivered)
		}
	})

	t.Run("metrics go to the collector", func(t *testing.T) {
		if err := n.S.Trace.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !col.Metric("parley_events_sent_total") && !col.Metric("parley_send_latency_seconds") {
			t.Fatal("the node exported no Parley metric")
		}
	})

	t.Run("export is off without an endpoint", func(t *testing.T) {
		quiet := startNode(t, f.Env, "api", nil)
		if quiet.S.Trace != nil {
			t.Fatal("a node without PARLEY_OTLP_ENDPOINT exports telemetry")
		}
	})
}

func names(spans []otlp.Span) string {
	var out []string
	for _, s := range spans {
		out = append(out, s.Name)
	}
	return strings.Join(out, ", ")
}
