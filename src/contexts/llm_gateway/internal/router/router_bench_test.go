package router

import (
	"context"
	"testing"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// Pick + Report run once per request on the hot path (AC-4 budget: <= 5 ms p99
// added by the whole gateway). Target: well under 1 µs each.
// Run: go test -bench . -benchmem ./src/contexts/llm_gateway/internal/router/

// BenchmarkPickReport: one request with the real breaker and 2 backends.
func BenchmarkPickReport(b *testing.B) {
	f := twoBackends()
	ctx := context.Background()
	out := ports.Outcome{Latency: 50 * time.Millisecond}
	for b.Loop() {
		be, err := f.r.Pick(ctx, "m")
		if err != nil {
			b.Fatal(err)
		}
		f.r.Report(be.Name(), out)
	}
}

// BenchmarkPickReportParallel: all cores at once; the router mutex (and the
// breaker mutex inside it) are the contention points.
func BenchmarkPickReportParallel(b *testing.B) {
	f := twoBackends()
	ctx := context.Background()
	out := ports.Outcome{Latency: 50 * time.Millisecond}
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			be, err := f.r.Pick(ctx, "m")
			if err != nil {
				b.Error(err)
				return
			}
			f.r.Report(be.Name(), out)
		}
	})
}
