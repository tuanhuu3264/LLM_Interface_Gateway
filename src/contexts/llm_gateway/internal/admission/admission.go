// Package admission bounds the number of requests in flight so the gateway
// rejects quickly instead of queueing without limit (AC-8).
package admission

import (
	"sync"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// Controller is a non-blocking semaphore with an optional per-backend limit.
type Controller struct {
	global chan struct{}

	mu         sync.Mutex
	perBackend map[string]int
	backendMax int

	// OnReject is called for each rejected request (metric rejected_overloaded_total).
	OnReject func()
	// OnInflight is called with the new in-flight count (metric inflight).
	OnInflight func(n int)
}

var _ ports.Admission = (*Controller)(nil)

// New creates a controller allowing maxInflight concurrent requests overall and,
// when backendMax > 0, at most backendMax per backend.
func New(maxInflight, backendMax int) *Controller {
	return &Controller{
		global:     make(chan struct{}, maxInflight),
		perBackend: map[string]int{},
		backendMax: backendMax,
	}
}

// TryAcquire never blocks and starts no goroutine. When the gateway is full it
// returns ok=false and the caller answers 503 overloaded.
func (c *Controller) TryAcquire() (ports.Release, bool) {
	select {
	case c.global <- struct{}{}:
		if c.OnInflight != nil {
			c.OnInflight(len(c.global))
		}
		var once sync.Once
		return func() {
			once.Do(func() {
				<-c.global
				if c.OnInflight != nil {
					c.OnInflight(len(c.global))
				}
			})
		}, true
	default:
		if c.OnReject != nil {
			c.OnReject()
		}
		return nil, false
	}
}

// TryAcquireBackend takes a slot on one backend's queue limit. It is a no-op
// success when no per-backend limit is configured.
func (c *Controller) TryAcquireBackend(name string) (ports.Release, bool) {
	if c.backendMax <= 0 {
		return func() {}, true
	}
	c.mu.Lock()
	if c.perBackend[name] >= c.backendMax {
		c.mu.Unlock()
		if c.OnReject != nil {
			c.OnReject()
		}
		return nil, false
	}
	c.perBackend[name]++
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			c.perBackend[name]--
			c.mu.Unlock()
		})
	}, true
}

// Inflight returns the current number of admitted requests.
func (c *Controller) Inflight() int { return len(c.global) }
