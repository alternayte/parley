// Package otlp is a test OpenTelemetry collector: it takes OTLP/HTTP protobuf exports and keeps the spans and the
// metric names.
package otlp

import (
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"

	collmetric "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	colltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

// Span is one received span.
type Span struct {
	TraceID string
	SpanID  string
	Parent  string
	Name    string
	Scope   string
	Kind    int32
	Attrs   map[string]string
}

// Collector records what nodes export.
type Collector struct {
	srv     *httptest.Server
	mu      sync.Mutex
	spans   []Span
	metrics map[string]bool
}

// New starts a collector.
func New() *Collector {
	c := &Collector{metrics: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/traces", c.traces)
	mux.HandleFunc("POST /v1/metrics", c.metricsIn)
	c.srv = httptest.NewServer(mux)
	return c
}

// URL is the base URL to put in PARLEY_OTLP_ENDPOINT.
func (c *Collector) URL() string { return c.srv.URL }

// Close stops the collector.
func (c *Collector) Close() { c.srv.Close() }

// body reads an export. Parley's exporters send it without compression.
func body(r *http.Request) ([]byte, error) { return io.ReadAll(r.Body) }

func (c *Collector) traces(w http.ResponseWriter, r *http.Request) {
	raw, err := body(r)
	var req colltrace.ExportTraceServiceRequest
	if err == nil {
		err = proto.Unmarshal(raw, &req)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	for _, rs := range req.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			for _, s := range ss.Spans {
				attrs := map[string]string{}
				for _, a := range s.Attributes {
					attrs[a.Key] = anyString(a.Value.GetStringValue(), a.Value.GetIntValue())
				}
				c.spans = append(c.spans, Span{TraceID: hex.EncodeToString(s.TraceId), SpanID: hex.EncodeToString(s.SpanId),
					Parent: hex.EncodeToString(s.ParentSpanId), Name: s.Name, Scope: ss.Scope.GetName(), Kind: int32(s.Kind),
					Attrs: attrs})
			}
		}
	}
	c.mu.Unlock()
	answer(w, &colltrace.ExportTraceServiceResponse{})
}

func anyString(s string, n int64) string {
	if s != "" || n == 0 {
		return s
	}
	return strconv.FormatInt(n, 10)
}

func (c *Collector) metricsIn(w http.ResponseWriter, r *http.Request) {
	raw, err := body(r)
	var req collmetric.ExportMetricsServiceRequest
	if err == nil {
		err = proto.Unmarshal(raw, &req)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	for _, rm := range req.ResourceMetrics {
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				c.metrics[m.Name] = true
			}
		}
	}
	c.mu.Unlock()
	answer(w, &collmetric.ExportMetricsServiceResponse{})
}

func answer(w http.ResponseWriter, m proto.Message) {
	raw, err := proto.Marshal(m)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(raw)
}

// Spans returns a copy of the received spans.
func (c *Collector) Spans() []Span {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Span(nil), c.spans...)
}

// Metric reports whether a metric with the name arrived.
func (c *Collector) Metric(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.metrics[name]
}
