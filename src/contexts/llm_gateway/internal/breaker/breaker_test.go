package breaker

import (
	"testing"

	"llm-inference-gateway/src/contexts/llm_gateway/ports/porttest"
)

const ownerCore = "OWNER-CORE (T-08): remove this Skip when the breaker is written"

// TestContract runs the shared Breaker contract. It is skipped because the
// skeleton Allow never opens the circuit.
func TestContract(t *testing.T) {
	t.Skip(ownerCore)
	porttest.Breaker(t, New())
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
