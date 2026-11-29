package breaker

import (
	"testing"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/ports/porttest"
)

const ownerCore = "OWNER-CORE (T-08): remove this Skip when the breaker is written"

// fakeClock là đồng hồ giả: test tự đẩy thời gian bằng Advance thay vì sleep.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}

func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// newTestBreaker dựng breaker với tham số nhỏ, dễ kiểm: 5 lỗi liên tiếp mở mạch,
// mở 10 s, 1 request thử khi half-open.
func newTestBreaker() (*Breaker, *fakeClock) {
	clk := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return New(BreakerConfig{
		Clock:         clk,
		OpenFor:       10 * time.Second,
		MaxProbes:     1,
		FailThreshold: 5,
	}), clk
}

// TestContract runs the shared Breaker contract (unseen backend is allowed;
// 1000 failures close it off).
func TestContract(t *testing.T) {
	b, _ := newTestBreaker()
	porttest.Breaker(t, b)
}

// TestAC6_FailureOpensCircuit encodes AC-6 (breaker part): a backend killed at
// 200 req/s is cut off, so new requests go to the other backend within 3 s with
// no failure in the not-yet-streaming layer.
func TestAC6_FailureOpensCircuit(t *testing.T) {
	t.Skip(ownerCore)
	// TODO(owner): with a fake clock, record N consecutive pre-first-byte
	// failures for "a", expect Allow("a") == false while Allow("b") == true.
}

// TestAC7_AllOpenMeansNoBackend encodes AC-7 (breaker part): when every backend
// is open the router has nothing to pick and the gateway answers 503
// upstream_unavailable within 1 s.
func TestAC7_AllOpenMeansNoBackend(t *testing.T) {
	t.Skip(ownerCore)
	// TODO(owner): open both "a" and "b"; expect Allow false for both.
}

// TestHalfOpenRecovery covers the recovery path: after the open duration a
// limited number of probes is allowed, and success closes the circuit.
func TestHalfOpenRecovery(t *testing.T) {
	t.Skip(ownerCore)
	// TODO(owner): advance the fake clock past the open duration, expect probes.
}

// TestClientErrorsAreNotFailures: a 4xx from the backend must not open the circuit.
func TestClientErrorsAreNotFailures(t *testing.T) {
	t.Skip(ownerCore)
	// TODO(owner): Record(success=true) for 4xx outcomes; circuit stays closed.
}
