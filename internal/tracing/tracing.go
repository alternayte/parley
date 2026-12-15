// Package tracing holds the opt-in OpenTelemetry export (REQ-OPS-007) and the correlation IDs of log lines.
//
// Export is off until PARLEY_OTLP_ENDPOINT is set. A nil *Provider is valid and does nothing, so callers do not
// check whether tracing is on.
package tracing

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alternayte/drel"
	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	promBridge "go.opentelemetry.io/contrib/bridges/prometheus"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Options configure Start.
type Options struct {
	Endpoint string // base URL of an OTLP/HTTP collector, such as http://collector:4318
	Version  string
	Node     string              // the node ID, as service.instance.id
	Gatherer prometheus.Gatherer // the node's metrics; nil exports no metrics
	Interval time.Duration       // metric export interval; 0 means 60 s
}

// Provider exports the spans and the metrics of one node.
type Provider struct {
	tp *sdktrace.TracerProvider
	mp *sdkmetric.MeterProvider
}

// Start returns nil when o.Endpoint is empty: telemetry export is off by default (C-11).
func Start(ctx context.Context, o Options) (*Provider, error) {
	if o.Endpoint == "" {
		return nil, nil
	}
	base := strings.TrimRight(o.Endpoint, "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return nil, fmt.Errorf("PARLEY_OTLP_ENDPOINT must start with http:// or https://, not %q", o.Endpoint)
	}
	res := resource.NewWithAttributes(semconv.SchemaURL,
		semconv.ServiceName("parley"), semconv.ServiceVersion(o.Version), semconv.ServiceInstanceID(o.Node))
	te, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(base+"/v1/traces"))
	if err != nil {
		return nil, fmt.Errorf("OTLP trace exporter: %w", err)
	}
	p := &Provider{tp: sdktrace.NewTracerProvider(sdktrace.WithBatcher(te), sdktrace.WithResource(res))}
	if o.Gatherer != nil {
		me, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(base+"/v1/metrics"))
		if err != nil {
			_ = p.tp.Shutdown(ctx)
			return nil, fmt.Errorf("OTLP metric exporter: %w", err)
		}
		interval := o.Interval
		if interval == 0 {
			interval = time.Minute
		}
		reader := sdkmetric.NewPeriodicReader(me, sdkmetric.WithInterval(interval),
			sdkmetric.WithProducer(promBridge.NewMetricProducer(promBridge.WithGatherer(o.Gatherer))))
		p.mp = sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithResource(res))
	}
	return p, nil
}

// Tracer returns the named tracer, or a tracer that records nothing when p is nil.
func (p *Provider) Tracer(name string) trace.Tracer {
	if p == nil {
		return noop.NewTracerProvider().Tracer(name)
	}
	return p.tp.Tracer(name)
}

// Flush exports the spans and the metrics that wait in the buffers.
func (p *Provider) Flush(ctx context.Context) error {
	if p == nil {
		return nil
	}
	err := p.tp.ForceFlush(ctx)
	if p.mp != nil {
		err = errors.Join(err, p.mp.ForceFlush(ctx))
	}
	return err
}

// Shutdown flushes and stops the exporters.
func (p *Provider) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}
	err := p.tp.Shutdown(ctx)
	if p.mp != nil {
		err = errors.Join(err, p.mp.Shutdown(ctx))
	}
	return err
}

// Handler starts a server span for each request and continues a trace that the caller sends in traceparent.
// It returns h unchanged when p is nil.
func (p *Provider) Handler(h http.Handler, operation string) http.Handler {
	if p == nil {
		return h
	}
	return otelhttp.NewHandler(h, operation, otelhttp.WithTracerProvider(p.tp),
		otelhttp.WithPropagators(propagation.TraceContext{}),
		otelhttp.WithMeterProvider(meterProvider(p)),
		otelhttp.WithFilter(traced),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string { return r.Method + " " + routePattern(r) }))
}

// traced leaves out probes, metrics scrapes and WebSocket connections, which last as long as the client stays.
func traced(r *http.Request) bool {
	switch r.URL.Path {
	case "/healthz", "/readyz", "/metrics", "/v1/connect":
		return false
	}
	return true
}

// meterProvider gives otelhttp the node's meter provider, or one without a reader when metrics are off.
func meterProvider(p *Provider) *sdkmetric.MeterProvider {
	if p.mp != nil {
		return p.mp
	}
	return sdkmetric.NewMeterProvider()
}

// routePattern is the path with IDs replaced, so that span names stay few. Before routing, only the path is
// known; the first two segments name the resource.
func routePattern(r *http.Request) string {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3)
	if len(parts) > 2 {
		parts = parts[:2]
	}
	return "/" + strings.Join(parts, "/")
}

// Drel returns the tracer that drel uses for one span per query.
func (p *Provider) Drel() drel.Tracer {
	if p == nil {
		return nil
	}
	return drelTracer{p.tp.Tracer("parley/db")}
}

type drelTracer struct{ t trace.Tracer }

// Start makes a span only inside a trace: queries of background loops (the tailer, the dispatcher poll) start
// no trace of their own.
func (d drelTracer) Start(ctx context.Context, name string) (context.Context, drel.Span) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ctx, drelSpan{trace.SpanFromContext(ctx)}
	}
	ctx, span := d.t.Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("db.system.name", "postgresql")))
	return ctx, drelSpan{span}
}

type drelSpan struct{ s trace.Span }

func (d drelSpan) End() { d.s.End() }

func (d drelSpan) RecordError(err error) {
	if err != nil {
		d.s.RecordError(err)
		d.s.SetStatus(codes.Error, err.Error())
	}
}

// Parent returns the W3C traceparent of the span in ctx, or "" when ctx has no valid span.
func Parent(ctx context.Context) string {
	c := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, c)
	return c["traceparent"]
}

// WithParent returns ctx with the remote span of a W3C traceparent, so that new spans join that trace.
func WithParent(ctx context.Context, traceparent string) context.Context {
	if traceparent == "" {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": traceparent})
}

// WithHeaders is WithParent with the traceparent header of h.
func WithHeaders(ctx context.Context, h http.Header) context.Context {
	return propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(h))
}

// NameRoute renames the server span of a request to the method and the chi route pattern once routing is done.
func NameRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		span := trace.SpanFromContext(r.Context())
		if !span.IsRecording() {
			return
		}
		if rc := chi.RouteContext(r.Context()); rc != nil {
			if p := rc.RoutePattern(); p != "" {
				span.SetName(r.Method + " " + p)
				span.SetAttributes(semconv.HTTPRoute(p))
			}
		}
	})
}
