// Package router chooses a backend per request. OWNER CORE (T-07): the owner
// writes the policy; this file is only the skeleton.
//
// Until the owner finishes it, the gateway is wired to the single-backend
// placeholder in package singlebackend (config features.router_impl = single).
package router

import (
	"context"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"

	"github.com/prometheus/client_golang/prometheus"
)

type Breaker interface {
	ports.Breaker
	Healthy(backend string) bool
}

type Config struct {
	Pools      map[string][]ports.Backend
	Breaker    Breaker
	Clock      ports.Clock
	Alpha      float64
	StaleAfter time.Duration
	Rand       func(n int) int
	Registerer prometheus.Registerer
}

type backendStats struct {
	ewma      time.Duration
	updatedAt time.Time
	inflight  int
}

type Router struct {
	mu         sync.Mutex
	pools      map[string][]ports.Backend
	stats      map[string]*backendStats
	breaker    Breaker
	clock      ports.Clock
	alpha      float64
	staleAfter time.Duration
	rand       func(n int) int
	m          *metrics
}

var _ ports.Router = (*Router)(nil)

func New(cfg Config) *Router {
	r := &Router{
		pools:      cfg.Pools,
		stats:      make(map[string]*backendStats),
		breaker:    cfg.Breaker,
		clock:      cfg.Clock,
		alpha:      cfg.Alpha,
		staleAfter: cfg.StaleAfter,
		rand:       cfg.Rand,
		m:          newMetrics(cfg.Registerer),
	}

	if r.breaker == nil {
		r.breaker = allowAll{}
	}

	if r.alpha <= 0 || r.alpha > 1 { // alpha = 1 hợp lệ: chỉ dùng mẫu mới nhất
		r.alpha = 0.3
	}

	if r.staleAfter <= 0 {
		r.staleAfter = 10 * time.Second
	}

	if r.rand == nil {
		r.rand = rand.IntN
	}

	for _, pool := range cfg.Pools {
		for _, b := range pool {
			r.stats[b.Name()] = &backendStats{}
		}
	}

	return r
}

type allowAll struct{}

func (allowAll) Allow(backend string) bool           { return true }
func (allowAll) Record(backend string, success bool) {}
func (allowAll) Healthy(backend string) bool         { return true }

func (r *Router) Pick(_ context.Context, model string, exclude ...string) (ports.Backend, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	cands := make([]ports.Backend, 0, len(r.pools[model]))

	for _, b := range r.pools[model] {
		if !slices.Contains(exclude, b.Name()) {
			cands = append(cands, b)
		}
	}

	now := r.clock.Now()
	for len(cands) > 0 {
		i := r.choose(cands, now)
		b := cands[i]

		if r.breaker.Allow(b.Name()) {
			st := r.stats[b.Name()]
			st.inflight++
			if now.Sub(st.updatedAt) > r.staleAfter {
				st.updatedAt = now
			}
			r.m.selected.WithLabelValues(b.Name()).Inc()
			return b, nil
		}

		cands = slices.Delete(cands, i, i+1)
	}

	return nil, ports.ErrNoBackend
}

func (r *Router) choose(cands []ports.Backend, now time.Time) int {

	if len(cands) == 1 {
		return 0
	}

	i := r.rand(len(cands))
	j := r.rand(len(cands) - 1)

	if j >= i {
		j++
	}

	if r.score(cands[j].Name(), now) < r.score(cands[i].Name(), now) {
		return j
	}

	return i
}

func (r *Router) score(name string, now time.Time) float64 {
	st := r.stats[name]
	lat := st.ewma

	if now.Sub(st.updatedAt) > r.staleAfter {
		lat = 0
	}

	const floor = 0.001
	return (lat.Seconds() + floor) * float64(st.inflight+1)
}

func (r *Router) Report(backend string, o ports.Outcome) {
	r.mu.Lock()

	if st, ok := r.stats[backend]; ok {
		if st.inflight > 0 {
			st.inflight--
		}

		if o.Err == nil {
			if st.ewma == 0 {
				st.ewma = o.Latency // mẫu đầu tiên: lấy luôn
			} else {
				st.ewma = time.Duration(r.alpha*float64(o.Latency) + (1-r.alpha)*float64(st.ewma))
			}

			st.updatedAt = r.clock.Now()
			r.m.ewma.WithLabelValues(backend).Set(st.ewma.Seconds())
		}
	}

	r.mu.Unlock()

	r.breaker.Record(backend, o.Err == nil)
}

func (r *Router) Models() []string {
	out := make([]string, 0, len(r.pools))
	for model, pool := range r.pools {
		for _, b := range pool {
			if r.breaker.Healthy(b.Name()) {
				out = append(out, model)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}
