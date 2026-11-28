package router

import "testing"

const ownerCore = "OWNER-CORE (T-07): remove this Skip when the router is written"

// TestAC5_LatencyShiftsTraffic encodes AC-5: when backend A becomes 500 ms
// slower, at least 80% of new requests go to B within 30 s.
func TestAC5_LatencyShiftsTraffic(t *testing.T) {
	t.Skip(ownerCore)
	// TODO(owner): two mock backends (cmd/mockbackend/mock), A with +500 ms
	// TTFT; send requests for 30 s with a fake clock; expect >= 80% on B.
}

// TestAC6_KilledBackendFailsOver encodes AC-6 (router part): kill A while
// sending 200 req/s; 100% of new requests reach B within 3 s and none fails in
// the layer where streaming has not started.
func TestAC6_KilledBackendFailsOver(t *testing.T) {
	t.Skip(ownerCore)
	// TODO(owner): mock mode "refuse" on A; check that Pick avoids A within 3 s
	// and that the single retry covers requests already in flight.
}

// TestAC7_NoHealthyBackend encodes AC-7: with every backend down, Pick returns
// ports.ErrNoBackend immediately so the gateway answers 503 upstream_unavailable
// (with Retry-After, PC-3) in 1 s or less.
func TestAC7_NoHealthyBackend(t *testing.T) {
	t.Skip(ownerCore)
}

// TestAC39_ModelsListOnlyHealthy encodes AC-39 (/v1/models part): Models()
// lists only models with at least one healthy backend.
func TestAC39_ModelsListOnlyHealthy(t *testing.T) {
	t.Skip(ownerCore)
}

// TestNoRetryAfterFirstByte: once a byte reached the client the request must
// not be retried on another backend.
func TestNoRetryAfterFirstByte(t *testing.T) {
	t.Skip(ownerCore)
}
