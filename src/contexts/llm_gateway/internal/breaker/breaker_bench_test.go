package breaker

import (
	"strconv"
	"testing"
)

// Quality gate T-08: Allow < 1 µs on the hot path, without lock contention.
// Run: go test -bench . -benchmem ./src/contexts/llm_gateway/internal/breaker/

// BenchmarkAllowClosed: the common case, a healthy backend.
func BenchmarkAllowClosed(b *testing.B) {
	br, _ := newTestBreaker()
	br.Record("a", true)
	for b.Loop() {
		br.Allow("a")
	}
}

// BenchmarkAllowRecordClosed: one request = one Allow + one Record.
func BenchmarkAllowRecordClosed(b *testing.B) {
	br, _ := newTestBreaker()
	for b.Loop() {
		br.Allow("a")
		br.Record("a", true)
	}
}

// BenchmarkAllowParallel: every core calls Allow at once on a few backends; the
// single mutex is the contention point to watch.
func BenchmarkAllowParallel(b *testing.B) {
	br, _ := newTestBreaker()
	names := make([]string, 4)
	for i := range names {
		names[i] = "backend-" + strconv.Itoa(i)
		br.Record(names[i], true)
	}
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			br.Allow(names[i%len(names)])
			i++
		}
	})
}
