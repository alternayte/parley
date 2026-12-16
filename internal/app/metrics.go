package app

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/alternayte/parley/internal/disclosure"
)

// Metrics are the Prometheus families of §17.
type Metrics struct {
	reg             *prometheus.Registry
	Connections     prometheus.GaugeFunc
	EventsSent      prometheus.Counter
	SendLatency     prometheus.Histogram
	FanoutLag       prometheus.Gauge
	ResolverTime    prometheus.Histogram
	OutboxRows      *prometheus.CounterVec
	DeliverResults  *prometheus.CounterVec
	HookLatency     prometheus.Histogram
	HookFailures    prometheus.Counter
	ScrubResults    *prometheus.CounterVec
	JobRuns         *prometheus.CounterVec
	DeadDeliveries  prometheus.Gauge
	requests        *prometheus.HistogramVec
	connectionCount func() float64
}

// resolverTime is one histogram for the process: the resolver is a pure function with one observer, so every node in
// a process (tests start several) reports the same series.
var resolverTime = func() prometheus.Histogram {
	h := prometheus.NewHistogram(prometheus.HistogramOpts{Name: "parley_resolver_seconds", Help: "Time to resolve one view.",
		Buckets: []float64{1e-6, 5e-6, 1e-5, 5e-5, .0001, .0005, .001, .002, .005, .01}})
	disclosure.Observe(func(d time.Duration) { h.Observe(d.Seconds()) })
	return h
}()

// NewMetrics registers every family.
func NewMetrics() *Metrics {
	m := &Metrics{reg: prometheus.NewRegistry()}
	m.Connections = prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "parley_connections", Help: "Open sockets on this node."},
		func() float64 {
			if m.connectionCount == nil {
				return 0
			}
			return m.connectionCount()
		})
	m.EventsSent = prometheus.NewCounter(prometheus.CounterOpts{Name: "parley_events_sent_total", Help: "Events written to sockets."})
	m.SendLatency = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "parley_send_latency_seconds", Help: "Time of the send path.",
		Buckets: prometheus.DefBuckets})
	m.FanoutLag = prometheus.NewGauge(prometheus.GaugeOpts{Name: "parley_fanout_lag_seconds", Help: "Age of the newest event the tailer delivered."})
	m.ResolverTime = resolverTime
	m.OutboxRows = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "parley_outbox_rows_total", Help: "Outbox rows written."}, []string{"topic"})
	m.DeliverResults = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "parley_deliver_results_total", Help: "Deliver results."}, []string{"kind", "result"})
	m.HookLatency = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "parley_hook_latency_seconds", Help: "Before-send hook latency."})
	m.HookFailures = prometheus.NewCounter(prometheus.CounterOpts{Name: "parley_hook_failures_total", Help: "Before-send hook failures."})
	m.ScrubResults = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "parley_scrub_results_total", Help: "Scrub results."}, []string{"kind", "result"})
	m.JobRuns = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "parley_job_runs_total", Help: "Job runs."}, []string{"job", "result"})
	m.requests = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "parley_http_request_seconds", Help: "HTTP requests."},
		[]string{"method", "route", "status"})
	m.DeadDeliveries = prometheus.NewGauge(prometheus.GaugeOpts{Name: "parley_dead_deliveries",
		Help: "Dead deliver rows in the QueueBox outbox (§12.1)."})
	// go_* and process_*: heap, goroutines and RSS, so an operator (and the sockets load check) sees where a node's
	// memory goes.
	m.reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m.reg.MustRegister(m.Connections, m.EventsSent, m.SendLatency, m.FanoutLag, m.ResolverTime, m.OutboxRows,
		m.DeliverResults, m.HookLatency, m.HookFailures, m.ScrubResults, m.JobRuns, m.DeadDeliveries, m.requests)
	for _, k := range []string{"webhook", "push", "email"} {
		m.DeliverResults.WithLabelValues(k, "ok")
		m.ScrubResults.WithLabelValues(k, "ok")
	}
	m.OutboxRows.WithLabelValues("deliver.webhook")
	m.JobRuns.WithLabelValues("partitions", "ok")
	return m
}

// hookCall records one before-send hook call.
func (m *Metrics) hookCall(d time.Duration, failed bool) {
	m.HookLatency.Observe(d.Seconds())
	if failed {
		m.HookFailures.Inc()
	}
}

// deliverResult counts one result of the deliver endpoint.
func (m *Metrics) deliverResult(kind, result string) {
	m.DeliverResults.WithLabelValues(kind, result).Inc()
}

// Handler serves /metrics.
func (m *Metrics) Handler() http.Handler { return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{}) }

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }

// Unwrap lets the WebSocket upgrade reach the hijacker.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// middleware observes each request in the metrics and writes one debug log line with its correlation IDs.
func (m *Metrics) middleware(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w, status: 200}
			next.ServeHTTP(sw, r)
			route := chi.RouteContext(r.Context()).RoutePattern()
			if route == "" {
				route = "other"
			}
			took := time.Since(start)
			m.requests.WithLabelValues(r.Method, route, strconv.Itoa(sw.status)).Observe(took.Seconds())
			log.DebugContext(r.Context(), "request", "method", r.Method, "route", route, "status", sw.status,
				"ms", took.Milliseconds())
		})
	}
}
