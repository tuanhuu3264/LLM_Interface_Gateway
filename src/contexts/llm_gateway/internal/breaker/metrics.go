package breaker

import "github.com/prometheus/client_golang/prometheus"

type metrics struct {
	state   *prometheus.GaugeVec   // circuit_state{backend}: trạng thái HIỆN TẠI (0/1/2)
	records *prometheus.CounterVec // circuit_records_total{backend,result}: mọi kết quả được báo về
	opened  *prometheus.CounterVec // circuit_opened_total{backend}: số lần chuyển sang Open
}

func newMetrics(reg prometheus.Registerer) *metrics {
	m := &metrics{
		state: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "circuit_state",
			Help: "Circuit breaker state per backend: 0 closed, 1 open, 2 half-open.",
		}, []string{"backend"}),
		records: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "circuit_records_total",
			Help: "Results reported to the circuit breaker per backend (result: success, failure).",
		}, []string{"backend", "result"}),
		opened: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "circuit_opened_total",
			Help: "Times the circuit breaker opened per backend.",
		}, []string{"backend"}),
	}
	if reg != nil {
		reg.MustRegister(m.state, m.records, m.opened)
	}
	return m
}

func (m *metrics) setState(backend string, s State) {
	m.state.WithLabelValues(backend).Set(stateValue(s))
}

// record đếm một kết quả được báo về, kể cả khi mạch đang Open (kết quả muộn).
func (m *metrics) record(backend string, success bool) {
	result := "failure"
	if success {
		result = "success"
	}
	m.records.WithLabelValues(backend, result).Inc()
}

func stateValue(s State) float64 {
	switch s {
	case StateOpen:
		return 1
	case StateHalfOpen:
		return 2
	default: // StateClosed
		return 0
	}
}
