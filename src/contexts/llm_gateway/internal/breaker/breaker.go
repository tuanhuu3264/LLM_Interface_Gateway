// Package breaker is the per-backend circuit breaker. OWNER CORE (T-08): the
// owner writes the state machine; this file is only the skeleton.
package breaker

import (
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
	"sync"
	"time"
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
}

type BreakerConfig struct {
	Clock         ports.Clock
	OpenFor       time.Duration
	MaxProbes     int
	FailThreshold int
}

var _ ports.Breaker = (*Breaker)(nil)

func New(config BreakerConfig) *Breaker {
	return &Breaker{
		backendStates: make(map[string]backendState),
		clock:         config.Clock,
		openFor:       config.OpenFor,
		maxProbes:     config.MaxProbes,
		failThreshold: config.FailThreshold,
		mu:            sync.Mutex{},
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
	b.mu.Lock()
	defer b.mu.Unlock()

	s, ok := b.backendStates[backend]
	if !ok {
		s = backendState{state: StateClosed}
	}

	switch s.state {
	case StateClosed:
		if success {
			s.failures = 0
			break
		}
		s.failures++
		if s.failures >= b.failThreshold {
			b.open(&s)
		}

	case StateHalfOpen:
		if s.probing > 0 {
			s.probing--
		}
		if success {
			s.state = StateClosed
			s.failures = 0
			s.probing = 0
		} else {
			b.open(&s)
		}

	case StateOpen:
	}

	b.backendStates[backend] = s
}

func (b *Breaker) open(s *backendState) {
	s.state = StateOpen
	s.openedAt = b.clock.Now()
	s.failures = 0
	s.probing = 0
}
