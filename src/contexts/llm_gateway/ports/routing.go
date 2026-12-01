package ports

import (
	"context"
	"errors"
	"time"
)

// ErrNoBackend means no healthy backend serves the requested model. The HTTP
// layer turns it into 503 upstream_unavailable (BR-17, PC-3).
var ErrNoBackend = errors.New("no healthy backend for model")

// ErrNotImplemented is returned by OWNER-CORE skeletons that the owner has not
// written yet.
var ErrNotImplemented = errors.New("not implemented: OWNER-CORE")

// Outcome is what the caller reports back to the router after using a backend.
type Outcome struct {
	// Err is nil on success. Only KindUnavailable errors should count against
	// the backend; KindClient errors are the caller's fault.
	Err error
	// Latency is time to first byte (stream) or to the full response.
	Latency time.Duration
}

// Router picks a backend for a model and learns from the outcome.
// OWNER-CORE: the real policy (latency/queue aware, one retry before the first
// byte) is written by the owner in T-07.
type Router interface {
	// Pick returns a backend for model, skipping the names in exclude (used for
	// the single retry). It returns ErrNoBackend when none is healthy.
	Pick(ctx context.Context, model string, exclude ...string) (Backend, error)
	// Report feeds the result of a request back into the routing score.
	Report(backend string, outcome Outcome)
	// Models lists the models that currently have at least one healthy backend
	// (backs GET /v1/models, AC-39). Added beyond the T-02 method list because
	// /v1/models needs it; approved by the owner on 2026-12-01. It must not
	// change breaker state (the owner router uses Breaker.Healthy, not Allow).
	Models() []string
}

// Breaker is a per-backend circuit breaker. OWNER-CORE (T-08).
type Breaker interface {
	// Allow reports whether a request may be sent to backend now.
	Allow(backend string) bool
	// Record reports the result of an attempt. Only failures that happen
	// before the first byte (refused, timeout, 5xx) are failures; a 4xx from
	// the backend is recorded as success.
	Record(backend string, success bool)
}

// Release frees an admission slot. It must be called exactly once.
type Release func()

// Admission bounds the number of requests in flight (T-09, AC-8).
type Admission interface {
	// TryAcquire never blocks. ok is false when the gateway is overloaded.
	TryAcquire() (release Release, ok bool)
}
