// Package router chooses a backend per request. OWNER CORE (T-07): the owner
// writes the policy; this file is only the skeleton.
//
// Until the owner finishes it, the gateway is wired to the single-backend
// placeholder in package singlebackend (config features.router_impl = single).
package router

import (
	"context"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// Router implements ports.Router.
//
// TODO(owner): pool of backends per model; score = EWMA latency plus requests in
// flight (power-of-two-choices is a good start); consult ports.Breaker before
// choosing; at most one retry on another backend and only before the first byte
// reached the client; return ports.ErrNoBackend when nothing is healthy so the
// HTTP layer answers 503 upstream_unavailable within 1 s. Never hold a lock
// while calling the network. Expose backend_selected_total and
// backend_latency_ewma (see obs.Metrics).
type Router struct{}

var _ ports.Router = (*Router)(nil)

// New returns the skeleton router.
func New() *Router { return &Router{} }

// Pick is a skeleton.
//
// TODO(owner): implement the selection policy.
func (*Router) Pick(context.Context, string, ...string) (ports.Backend, error) {
	return nil, ports.ErrNotImplemented
}

// Report is a skeleton.
//
// TODO(owner): update the EWMA and tell the breaker.
func (*Router) Report(string, ports.Outcome) {}

// Models is a skeleton.
//
// TODO(owner): list only the models that have at least one healthy backend.
func (*Router) Models() []string { return nil }
