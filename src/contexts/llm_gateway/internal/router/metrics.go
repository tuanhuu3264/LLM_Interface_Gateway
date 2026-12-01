package router

import "github.com/prometheus/client_golang/prometheus"

// metrics do router SỞ HỮU (cùng mẫu với breaker, ADR 0001). Tên theo kế hoạch
// T-07 và runbook; đơn vị là giây theo quy ước Prometheus.
type metrics struct {
	selected *prometheus.CounterVec // backend_selected_total{backend}: số lần chọn backend
	ewma     *prometheus.GaugeVec   // backend_latency_ewma{backend}: EWMA độ trễ (giây)
}

func newMetrics(reg prometheus.Registerer) *metrics {
	m := &metrics{
		selected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "backend_selected_total",
			Help: "Times the router picked each backend.",
		}, []string{"backend"}),
		ewma: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backend_latency_ewma",
			Help: "EWMA of successful request latency per backend, in seconds.",
		}, []string{"backend"}),
	}
	if reg != nil {
		reg.MustRegister(m.selected, m.ewma)
	}
	return m
}
