// Package breaker is the per-backend circuit breaker. OWNER CORE (T-08): the
// owner writes the state machine; this file is only the skeleton.
package breaker

import "llm-inference-gateway/src/contexts/llm_gateway/ports"

// Breaker implements ports.Breaker.
//
// TODO(owner): closed/open/half-open, a rolling window with an error rate and a
// minimum request count, an open duration and a number of half-open probes.
// Count refused/timeout/5xx before the first byte as failures; do not count a
// client 4xx. Expose the circuit_state{backend} metric (obs.Metrics.CircuitState).
// Use a clock (ports.Clock) so tests can run with a fake clock, and keep Allow
// under 1 microsecond on the hot path.
type Breaker struct{}

var _ ports.Breaker = (*Breaker)(nil)

// New returns the skeleton breaker.
func New() *Breaker { return &Breaker{} }

// Allow is a skeleton that lets everything through.
//
// TODO(owner): replace with the real state check.
func (*Breaker) Allow(string) bool { return true }

// Record is a skeleton that ignores results.
//
// TODO(owner): feed the rolling window.
func (*Breaker) Record(string, bool) {}
