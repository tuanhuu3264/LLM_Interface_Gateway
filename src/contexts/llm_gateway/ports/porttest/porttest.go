// Package porttest holds contract tests that every implementation of a port
// must pass. The owner's router and breaker (T-07, T-08) run these against
// their code; M2/M3 do the same for the Redis limiter and Postgres store.
package porttest

import (
	"context"
	"errors"
	"testing"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// Limiter checks the minimum behaviour of a ports.Limiter.
func Limiter(t *testing.T, l ports.Limiter) {
	t.Helper()
	ctx := context.Background()
	if err := l.CheckRequest(ctx, "tenant-a"); err != nil {
		t.Fatalf("CheckRequest for a fresh tenant: %v", err)
	}
	r, err := l.Reserve(ctx, "tenant-a", 100)
	if err != nil {
		t.Fatalf("Reserve 100 tokens for a fresh tenant: %v", err)
	}
	if err := l.Refund(ctx, r, 100); err != nil {
		t.Fatalf("Refund: %v", err)
	}
}

// StartRecordStore checks the minimum behaviour of a ports.StartRecordStore.
func StartRecordStore(t *testing.T, s ports.StartRecordStore) {
	t.Helper()
	ctx := context.Background()
	rec := ports.StartRecord{RequestID: "r1", TenantID: "tenant-a", Model: "m"}
	res, err := s.Claim(ctx, rec)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if res != ports.ClaimNew {
		t.Fatalf("first Claim = %v, want ClaimNew", res)
	}
	if err := s.CompleteWithOutbox(ctx, "r1", ports.UsageEvent{Version: 1, RequestID: "r1"}); err != nil {
		t.Fatalf("CompleteWithOutbox: %v", err)
	}
}

// Breaker checks the minimum behaviour of a ports.Breaker: a backend never
// seen before is allowed, and a long run of failures opens the circuit.
func Breaker(t *testing.T, b ports.Breaker) {
	t.Helper()
	if !b.Allow("backend-a") {
		t.Fatal("Allow for an unseen backend = false, want true")
	}
	for i := 0; i < 1000; i++ {
		b.Record("backend-a", false)
	}
	if b.Allow("backend-a") {
		t.Fatal("Allow after 1000 consecutive failures = true, want false")
	}
	if !b.Allow("backend-b") {
		t.Fatal("failures of backend-a must not affect backend-b")
	}
}

// Router checks the minimum behaviour of a ports.Router. The router passed in
// must have a pool with exactly one backend serving model "m1".
func Router(t *testing.T, r ports.Router) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.Pick(ctx, "no-such-model"); !errors.Is(err, ports.ErrNoBackend) {
		t.Fatalf("Pick for an unknown model: err = %v, want ErrNoBackend", err)
	}
	b, err := r.Pick(ctx, "m1")
	if err != nil {
		t.Fatalf("Pick for a served model: %v", err)
	}
	if b == nil || b.Name() == "" {
		t.Fatal("Pick returned an unnamed backend")
	}
	found := false
	for _, m := range r.Models() {
		if m == "m1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Models() = %v, want it to list m1", r.Models())
	}
	if _, err := r.Pick(ctx, "m1", b.Name()); !errors.Is(err, ports.ErrNoBackend) {
		t.Fatalf("Pick with the only backend excluded: err = %v, want ErrNoBackend", err)
	}
}
