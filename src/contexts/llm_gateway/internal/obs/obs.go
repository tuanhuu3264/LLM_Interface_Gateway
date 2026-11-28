// Package obs wires observability: Prometheus metrics, OpenTelemetry traces and
// the structured logger. Nothing here is a package-level variable; the
// registry and providers are owned by the caller.
//
// Privacy rule: no prompt text, message content or API key is ever put into a
// log line, a span attribute or a metric label. Metric labels have a small,
// fixed set of values (no request id, no tenant id).
package obs

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"llm-inference-gateway/src/contexts/llm_gateway/config"
)

// Metrics holds every collector of the gateway.
type Metrics struct {
	Registry *prometheus.Registry

	RequestDuration    *prometheus.HistogramVec // route, code, stream
	UpstreamTTFT       prometheus.Histogram
	Inflight           prometheus.Gauge
	RejectedOverloaded prometheus.Counter
	StreamInterrupted  prometheus.Counter
	KeepaliveSent      prometheus.Counter

	// Defined here for the owner-written router and breaker (T-07, T-08);
	// nothing in M1 updates them.
	CircuitState    *prometheus.GaugeVec // backend
	BackendSelected *prometheus.CounterVec
	BackendEWMA     *prometheus.GaugeVec
}

// NewMetrics creates a metrics set on a fresh registry.
func NewMetrics() *Metrics {
	m := &Metrics{
		Registry: prometheus.NewRegistry(),
		RequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "http_request_duration_seconds", Help: "API request duration.",
			Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120},
		}, []string{"route", "code", "stream"}),
		UpstreamTTFT: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "upstream_ttft_seconds", Help: "Time from request start to the first upstream event.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
		}),
		Inflight:           prometheus.NewGauge(prometheus.GaugeOpts{Name: "inflight", Help: "Requests in flight."}),
		RejectedOverloaded: prometheus.NewCounter(prometheus.CounterOpts{Name: "rejected_overloaded_total", Help: "Requests rejected with 503 overloaded."}),
		StreamInterrupted:  prometheus.NewCounter(prometheus.CounterOpts{Name: "stream_interrupted_total", Help: "Streams cut after the first byte."}),
		KeepaliveSent:      prometheus.NewCounter(prometheus.CounterOpts{Name: "keepalive_sent_total", Help: "SSE keep-alive comments sent."}),
		CircuitState:       prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "circuit_state", Help: "0 closed, 1 open, 2 half-open."}, []string{"backend"}),
		BackendSelected:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "backend_selected_total", Help: "Backend picks."}, []string{"backend"}),
		BackendEWMA:        prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "backend_latency_ewma", Help: "EWMA latency in seconds."}, []string{"backend"}),
	}
	m.Registry.MustRegister(m.RequestDuration, m.UpstreamTTFT, m.Inflight, m.RejectedOverloaded,
		m.StreamInterrupted, m.KeepaliveSent, m.CircuitState, m.BackendSelected, m.BackendEWMA)
	return m
}

// Handler serves the metrics in Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}

// NewLogger returns a JSON logger.
func NewLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, nil))
}

// InitTracing builds a tracer provider. With otel.enabled=false it returns a
// no-op provider, so the code path is the same and costs almost nothing.
func InitTracing(ctx context.Context, c config.Otel) (trace.TracerProvider, func(context.Context) error, error) {
	if !c.Enabled {
		return noop.NewTracerProvider(), func(context.Context) error { return nil }, nil
	}
	opts := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(c.Endpoint)}
	if c.Insecure {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}
	exp, err := otlptracegrpc.New(ctx, opts...)
	if err != nil {
		return nil, nil, err
	}
	tp := sdktrace.NewTracerProvider(
		// Root spans are sampled by ratio. Because the public endpoint option
		// ignores a client's parent (see WrapHandler), a client cannot force
		// 100% sampling with a traceparent header.
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(c.SamplerRatio))),
		sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(2*time.Second)),
	)
	return tp, tp.Shutdown, nil
}

// WrapHandler traces every request on the API listener.
//
// WithPublicEndpointFn (security S-7): the API port is reachable by tenants, so
// a traceparent header they send is not trusted as the parent. The server
// starts a new root trace and only links the client's span. This keeps the
// sampler ratio in the operator's hands (and keeps the M-1 measurement honest).
func WrapHandler(h http.Handler, tp trace.TracerProvider) http.Handler {
	return otelhttp.NewHandler(h, "gateway",
		otelhttp.WithTracerProvider(tp),
		otelhttp.WithPropagators(propagation.TraceContext{}),
		otelhttp.WithPublicEndpointFn(func(*http.Request) bool { return true }),
	)
}

// WrapTransport adds a client span and W3C trace-context headers to upstream
// calls, so the backend's trace joins the gateway's.
func WrapTransport(rt http.RoundTripper, tp trace.TracerProvider) http.RoundTripper {
	return otelhttp.NewTransport(rt,
		otelhttp.WithTracerProvider(tp),
		otelhttp.WithPropagators(propagation.TraceContext{}),
	)
}

// TagRequestID records the x-request-id on the current span as request.id, so a
// request id found in a log line leads to its trace.
func TagRequestID(ctx context.Context, id string) {
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("request.id", id))
}
