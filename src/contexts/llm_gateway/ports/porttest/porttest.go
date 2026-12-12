// Package porttest holds contract tests that every implementation of a port
// must pass. The owner's router and breaker (T-07, T-08) run these against
// their code; M2/M3 do the same for the Redis limiter and Postgres store.
package porttest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// Limiter checks the minimum behaviour of a ports.Limiter (v2): a fresh tenant
// is admitted, a reservation can be settled without losing or inventing
// tokens, and a reservation can be released.
func Limiter(t *testing.T, l ports.Limiter) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	plan := ports.PlanLimits{
		QuotaTokens: 1_000_000, HardCapPermille: ports.DefaultHardCapPermille,
		LimitRPS: 100, Burst: 100, LimitTPM: 1_000_000, Period: "month",
	}
	if err := l.CheckRequest(ctx, "tenant-a"); err != nil {
		t.Fatalf("CheckRequest for a fresh tenant: %v", err)
	}
	d, err := l.CheckRate(ctx, "tenant-a", plan)
	if err != nil || !d.Allowed {
		t.Fatalf("CheckRate for a fresh tenant: decision %+v, err %v", d, err)
	}
	req := ports.ReserveRequest{TenantID: "tenant-a", RequestID: "req-1", Plan: plan, Tokens: 100, Now: now}
	r, _, err := l.Reserve(ctx, req)
	if err != nil {
		t.Fatalf("Reserve 100 tokens for a fresh tenant: %v", err)
	}
	if r.Tokens != 100 {
		t.Fatalf("Reservation.Tokens = %d, want 100", r.Tokens)
	}
	s, err := l.Settle(ctx, r, 60, now.Add(time.Second))
	if err != nil {
		t.Fatalf("Settle: %v", err)
	}
	if s.WithinTokens+s.OverageTokens != 60 {
		t.Fatalf("Settle split %d+%d, want a total of 60", s.WithinTokens, s.OverageTokens)
	}
	if s.Period == "" {
		t.Fatal("Settle returned an empty period")
	}
	req.RequestID = "req-2"
	r2, _, err := l.Reserve(ctx, req)
	if err != nil {
		t.Fatalf("second Reserve: %v", err)
	}
	if err := l.Release(ctx, r2); err != nil {
		t.Fatalf("Release: %v", err)
	}
}

// ScriptedLimiter is a ports.Limiter whose answers are set by the test. It has
// no algorithm, so httpapi tests can force any limiter outcome. Build it with
// NewScriptedLimiter and change the exported fields before use.
type ScriptedLimiter struct {
	Rate        ports.RateDecision // answer of CheckRate and CheckRequest
	RateErr     error
	Quota       ports.QuotaState // returned by Reserve
	ReserveErr  error
	Settlement  *ports.Settlement // nil: everything inside the quota
	SettleErr   error
	ReleaseErr  error
	mu          sync.Mutex
	rateCalls   int
	reserveCall []ports.ReserveRequest
	settled     []int
	released    int
}

// NewScriptedLimiter returns a limiter that admits every request.
func NewScriptedLimiter() *ScriptedLimiter {
	return &ScriptedLimiter{Rate: ports.RateDecision{Allowed: true}}
}

func (s *ScriptedLimiter) rate() error {
	s.mu.Lock()
	s.rateCalls++
	s.mu.Unlock()
	if s.RateErr != nil {
		return s.RateErr
	}
	if !s.Rate.Allowed {
		return &ports.RateLimitedError{RetryAfter: s.Rate.RetryAfter}
	}
	return nil
}

// CheckRequest answers like CheckRate, as an error.
func (s *ScriptedLimiter) CheckRequest(context.Context, string) error { return s.rate() }

// CheckRate returns the scripted decision.
func (s *ScriptedLimiter) CheckRate(context.Context, string, ports.PlanLimits) (ports.RateDecision, error) {
	s.mu.Lock()
	s.rateCalls++
	s.mu.Unlock()
	return s.Rate, s.RateErr
}

// Reserve records the request and returns the scripted state or error.
func (s *ScriptedLimiter) Reserve(_ context.Context, req ports.ReserveRequest) (ports.Reservation, ports.QuotaState, error) {
	s.mu.Lock()
	s.reserveCall = append(s.reserveCall, req)
	s.mu.Unlock()
	if s.ReserveErr != nil {
		return ports.Reservation{}, s.Quota, s.ReserveErr
	}
	return ports.Reservation{ID: req.RequestID, Tokens: req.Tokens, Period: req.Now.UTC().Format("2006-01")}, s.Quota, nil
}

// Settle records the actual tokens and returns the scripted settlement.
func (s *ScriptedLimiter) Settle(_ context.Context, r ports.Reservation, actual int, end time.Time) (ports.Settlement, error) {
	s.mu.Lock()
	s.settled = append(s.settled, actual)
	s.mu.Unlock()
	if s.SettleErr != nil {
		return ports.Settlement{}, s.SettleErr
	}
	if s.Settlement != nil {
		return *s.Settlement, nil
	}
	period := r.Period
	if period == "" {
		period = end.UTC().Format("2006-01")
	}
	return ports.Settlement{Period: period, WithinTokens: actual}, nil
}

// Release counts the call and returns the scripted error.
func (s *ScriptedLimiter) Release(context.Context, ports.Reservation) error {
	s.mu.Lock()
	s.released++
	s.mu.Unlock()
	return s.ReleaseErr
}

// RateCalls is the number of CheckRate and CheckRequest calls so far.
func (s *ScriptedLimiter) RateCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rateCalls
}

// Reserved returns a copy of every ReserveRequest seen so far.
func (s *ScriptedLimiter) Reserved() []ports.ReserveRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ports.ReserveRequest(nil), s.reserveCall...)
}

// Settled returns the actual token counts passed to Settle so far.
func (s *ScriptedLimiter) Settled() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.settled...)
}

// Released is the number of Release calls so far.
func (s *ScriptedLimiter) Released() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.released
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
	for range 1000 {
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
