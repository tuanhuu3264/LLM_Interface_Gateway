package obs

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const clientTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

func newProvider(ratio float64) (*sdktrace.TracerProvider, *tracetest.SpanRecorder) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))),
		sdktrace.WithSpanProcessor(rec),
	)
	return tp, rec
}

func TestSpanCarriesRequestID(t *testing.T) {
	tp, rec := newProvider(1)
	h := WrapHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		TagRequestID(r.Context(), "req-123")
		w.Header().Set("x-request-id", "req-123")
	}), tp)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/x", nil))

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	found := false
	for _, a := range spans[0].Attributes() {
		if a.Key == attribute.Key("request.id") && a.Value.AsString() == rr.Header().Get("x-request-id") {
			found = true
		}
	}
	if !found {
		t.Fatalf("span has no request.id equal to x-request-id: %v", spans[0].Attributes())
	}
}

// A client must not be able to force sampling or choose the trace id (S-7).
func TestClientTraceparentIsNotTrusted(t *testing.T) {
	tp, rec := newProvider(0) // operator says: sample nothing
	h := WrapHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), tp)
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("traceparent", clientTraceparent)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if n := len(rec.Ended()); n != 0 {
		t.Fatalf("client traceparent forced %d sampled span(s) despite ratio 0", n)
	}
}

func TestClientTraceparentBecomesALinkNotAParent(t *testing.T) {
	tp, rec := newProvider(1)
	h := WrapHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), tp)
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("traceparent", clientTraceparent)
	h.ServeHTTP(httptest.NewRecorder(), req)
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	s := spans[0]
	if s.Parent().IsValid() {
		t.Error("the client's span must not be the parent")
	}
	if s.SpanContext().TraceID().String() == "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Error("the client chose our trace id")
	}
	if len(s.Links()) != 1 {
		t.Errorf("links = %d, want 1", len(s.Links()))
	}
}

func TestMetricsLabelsAreBounded(t *testing.T) {
	m := NewMetrics()
	m.RequestDuration.WithLabelValues("chat", "200", "true").Observe(0.01)
	rr := httptest.NewRecorder()
	m.Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	body := rr.Body.String()
	// circuit_state is owned and tested by package breaker.
	for _, want := range []string{"http_request_duration_seconds", "upstream_ttft_seconds", "inflight", "stream_interrupted_total", "keepalive_sent_total"} {
		if !strings.Contains(body, want) {
			t.Errorf("metric %s missing", want)
		}
	}
	if strings.Contains(body, "request_id") {
		t.Error("request id must not be a label")
	}
}
