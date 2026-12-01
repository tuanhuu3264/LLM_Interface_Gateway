// Package breaker is the per-backend circuit breaker (T-08, owner core):
// closed / open / half-open on consecutive failures. See
// docs/adr/0001-circuit-breaker.md.
package breaker

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// Breaker implements ports.Breaker.

type State string

const (
	StateClosed   State = "closed"
	StateOpen     State = "open"
	StateHalfOpen State = "half-open"
)

type backendState struct {
	state    State
	failures int
	openedAt time.Time
	probing  int
}

type Breaker struct {
	mu            sync.Mutex
	backendStates map[string]backendState
	clock         ports.Clock
	openFor       time.Duration
	maxProbes     int
	failThreshold int
	m             *metrics
}

type BreakerConfig struct {
	Clock         ports.Clock
	OpenFor       time.Duration
	MaxProbes     int
	FailThreshold int

	// observer for prometheus metrics; nil disables metrics.
	Registerer prometheus.Registerer
}

var _ ports.Breaker = (*Breaker)(nil)

func New(config BreakerConfig) *Breaker {
	return &Breaker{
		backendStates: make(map[string]backendState),
		clock:         config.Clock,
		openFor:       config.OpenFor,
		maxProbes:     config.MaxProbes,
		failThreshold: config.FailThreshold,
		m:             newMetrics(config.Registerer),
	}
}

func (b *Breaker) Allow(backend string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	s, ok := b.backendStates[backend]
	if !ok {
		return true
	}

	switch s.state {
	case StateClosed:
		return true
	case StateOpen:
		if b.clock.Now().Sub(s.openedAt) < b.openFor {
			return false
		}
		s.state = StateHalfOpen
		s.probing = 0
		b.backendStates[backend] = s
		b.m.setState(backend, StateHalfOpen) // Open → Half-open (theo đồng hồ)
		fallthrough
	case StateHalfOpen:
		if s.probing >= b.maxProbes {
			return false
		}
		s.probing++
		b.backendStates[backend] = s
		return true
	}

	return false
}

func (b *Breaker) Record(backend string, success bool) {
	b.m.record(backend, success)

	b.mu.Lock()
	defer b.mu.Unlock()

	s, ok := b.backendStates[backend]
	if !ok {
		s = backendState{state: StateClosed}
		b.m.setState(backend, StateClosed)
	}

	switch s.state {
	case StateClosed:
		if success {
			s.failures = 0
			break
		}
		s.failures++
		if s.failures >= b.failThreshold {
			b.open(backend, &s)
		}

	case StateHalfOpen:
		if s.probing > 0 {
			s.probing--
		}
		if success {
			s.state = StateClosed
			s.failures = 0
			s.probing = 0
			b.m.setState(backend, StateClosed)
		} else {
			b.open(backend, &s)
		}

	case StateOpen:
	}

	b.backendStates[backend] = s
}

func (b *Breaker) open(backend string, s *backendState) {
	s.state = StateOpen
	s.openedAt = b.clock.Now()
	s.failures = 0
	s.probing = 0
	b.m.setState(backend, StateOpen)
	b.m.opened.WithLabelValues(backend).Inc() // mỗi lần mở (kể cả mở lại từ half-open)
}

func (b *Breaker) Healthy(backend string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	s, ok := b.backendStates[backend]
	if !ok || s.state != StateOpen {
		return true
	}

	return b.clock.Now().Sub(s.openedAt) >= b.openFor
}
