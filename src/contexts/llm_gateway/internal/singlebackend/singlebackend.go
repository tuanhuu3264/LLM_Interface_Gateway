// Package singlebackend is the M1 PLACEHOLDER router: for each model it always
// returns the first configured backend. It does no health tracking, no retry
// and no balancing. It exists only so the gateway runs end to end until the
// owner writes the real router (T-07) and breaker (T-08); delete it then.
package singlebackend

import (
	"context"
	"sort"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// Router serves each model from its first backend.
type Router struct {
	byModel map[string]ports.Backend
}

var _ ports.Router = (*Router)(nil)

// New builds a router from a model-to-backend map.
func New(byModel map[string]ports.Backend) *Router { return &Router{byModel: byModel} }

// Pick returns the model's backend unless it is excluded.
func (r *Router) Pick(_ context.Context, model string, exclude ...string) (ports.Backend, error) {
	b, ok := r.byModel[model]
	if !ok {
		return nil, ports.ErrNoBackend
	}
	for _, name := range exclude {
		if name == b.Name() {
			return nil, ports.ErrNoBackend
		}
	}
	return b, nil
}

// Report ignores outcomes: the placeholder has no health model.
func (*Router) Report(string, ports.Outcome) {}

// Models lists every configured model (the placeholder cannot tell which are healthy).
func (r *Router) Models() []string {
	out := make([]string, 0, len(r.byModel))
	for m := range r.byModel {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}
