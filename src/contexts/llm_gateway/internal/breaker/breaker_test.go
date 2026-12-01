package breaker

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"llm-inference-gateway/src/contexts/llm_gateway/ports/porttest"
)

const ownerCore = "OWNER-CORE (T-08): remove this Skip when the breaker is written"

// fakeClock là đồng hồ giả: test tự đẩy thời gian bằng Advance thay vì sleep.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}

func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// newTestBreaker dựng breaker với tham số nhỏ, dễ kiểm: 5 lỗi liên tiếp mở mạch,
// mở 10 s, 1 request thử khi half-open.
func newTestBreaker() (*Breaker, *fakeClock) {
	clk := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return New(BreakerConfig{
		Clock:         clk,
		OpenFor:       10 * time.Second,
		MaxProbes:     1,
		FailThreshold: 5,
	}), clk
}

// TestContract runs the shared Breaker contract (unseen backend is allowed;
// 1000 failures close it off).
func TestContract(t *testing.T) {
	b, _ := newTestBreaker()
	porttest.Breaker(t, b)
}

// TestAC6_FailureOpensCircuit encodes AC-6 (breaker part): a backend killed at
// 200 req/s is cut off, so new requests go to the other backend within 3 s with
// no failure in the not-yet-streaming layer.
func TestAC6_FailureOpensCircuit(t *testing.T) {

	// 1. chuẩn bị breaker mới, ngưỡng 5 lỗi liên tiếp
	b, _ := newTestBreaker()

	// 2. Hành động: backend "a" bị lỗi 5 lần liên tiếp, backend "b" vẫn ổn.
	for i := 0; i < 5; i++ {
		b.Record("a", false)
	}

	// 3. Kỳ vọng: backend "a" bị cắt mạch, backend "b" vẫn được phép.
	if b.Allow("a") {
		t.Fatal("expected backend 'a' to be disallowed after 5 failures")
	}

	if !b.Allow("b") {
		t.Fatal("expected backend 'b' to be allowed after backend 'a' failures")
	}
	// TODO(owner): with a fake clock, record N consecutive pre-first-byte
	// failures for "a", expect Allow("a") == false while Allow("b") == true.
}

// TestAC7_AllOpenMeansNoBackend encodes AC-7 (breaker part): when every backend
// is open the router has nothing to pick and the gateway answers 503
// upstream_unavailable within 1 s.
func TestAC7_AllOpenMeansNoBackend(t *testing.T) {
	// TODO(owner): open both "a" and "b"; expect Allow false for both.

	// 1. chuẩn bị breaker mới, ngưỡng 5 lỗi liên tiếp
	b, _ := newTestBreaker()

	// 2. Hành động: backend "a" bị lỗi 5 lần liên tiếp, backend "b" cũng vậy.
	for i := 0; i < 5; i++ {
		b.Record("a", false)
		b.Record("b", false)
	}

	// 3. Kỳ vọng: cả hai backend đều bị cắt mạch.
	if b.Allow("a") || b.Allow("b") {
		t.Fatal("expected both backends to be disallowed after failures")
	}
}

// TestHalfOpenRecovery covers the recovery path: after the open duration a
// limited number of probes is allowed, and success closes the circuit.
func TestHalfOpenRecovery(t *testing.T) {

	// 1. chuẩn bị breaker mới, ngưỡng 5 lỗi liên tiếp
	b, clk := newTestBreaker()

	// 2. Hành động: backend "a" bị lỗi 5 lần liên tiếp.
	for i := 0; i < 5; i++ {
		b.Record("a", false)
	}
	// 3. Kỳ vọng: backend "a" bị cắt mạch.
	if b.Allow("a") {
		t.Fatal("expected backend 'a' to be disallowed after 5 failures")
	}

	// 4. Ranh giới: chưa hết OpenFor (10 s) thì vẫn bị chặn.
	clk.Advance(9 * time.Second)
	if b.Allow("a") {
		t.Fatal(`Allow("a") = true 9s after opening, want false (OpenFor is 10s)`)
	}

	// 5. Hết thời gian mở: chuyển half-open, được đúng 1 request thử (MaxProbes = 1).
	clk.Advance(1 * time.Second)
	if !b.Allow("a") {
		t.Fatal("expected backend 'a' to be allowed for probing after open duration")
	}
	if b.Allow("a") {
		t.Fatal("expected backend 'a' to be disallowed for further probing after max probes")
	}

	// 6. Hồi phục: request thử thành công → đóng mạch → gửi lại bình thường.
	b.Record("a", true)
	if !b.Allow("a") {
		t.Fatal(`Allow("a") = false after a successful probe, want true (circuit closed)`)
	}
	if !b.Allow("a") {
		t.Fatal(`Allow("a") = false on the second call after closing, want true (no probe limit when closed)`)
	}
}

// TestHalfOpenProbeFailureReopens: request thử thất bại thì mở lại mạch và tính
// lại thời gian mở từ lúc đó.
func TestHalfOpenProbeFailureReopens(t *testing.T) {
	b, clk := newTestBreaker()
	for i := 0; i < 5; i++ {
		b.Record("a", false)
	}
	clk.Advance(10 * time.Second)
	if !b.Allow("a") {
		t.Fatal(`Allow("a") = false after OpenFor, want true (probe)`)
	}

	b.Record("a", false) // request thử lỗi

	if b.Allow("a") {
		t.Fatal(`Allow("a") = true right after a failed probe, want false (re-opened)`)
	}
	clk.Advance(9 * time.Second)
	if b.Allow("a") {
		t.Fatal(`Allow("a") = true 9s after re-opening, want false (OpenFor restarts)`)
	}
	clk.Advance(1 * time.Second)
	if !b.Allow("a") {
		t.Fatal(`Allow("a") = false 10s after re-opening, want true (next probe)`)
	}
}

// TestCircuitStateMetric: circuit_state{backend} theo đúng từng chuyển trạng thái
// (0 closed, 1 open, 2 half-open), đăng ký vào registry được truyền vào.
func TestCircuitStateMetric(t *testing.T) {
	reg := prometheus.NewRegistry()
	clk := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	b := New(BreakerConfig{
		Clock: clk, OpenFor: 10 * time.Second, MaxProbes: 1, FailThreshold: 5,
		Registerer: reg,
	})
	state := func() float64 { return metricValue(t, reg, "circuit_state", map[string]string{"backend": "a"}) }

	b.Record("a", true)
	if got := state(); got != 0 {
		t.Fatalf("circuit_state{a} = %v after first success, want 0 (closed)", got)
	}
	for range 5 {
		b.Record("a", false)
	}
	if got := state(); got != 1 {
		t.Fatalf("circuit_state{a} = %v after 5 failures, want 1 (open)", got)
	}
	clk.Advance(10 * time.Second)
	b.Allow("a") // hết OpenFor → half-open
	if got := state(); got != 2 {
		t.Fatalf("circuit_state{a} = %v after OpenFor, want 2 (half-open)", got)
	}
	b.Record("a", true) // request thử thành công
	if got := state(); got != 0 {
		t.Fatalf("circuit_state{a} = %v after a successful probe, want 0 (closed)", got)
	}
}

// TestCircuitCounters: circuit_records_total đếm mọi kết quả (kể cả lúc Open),
// circuit_opened_total đếm mỗi lần mở, kể cả mở lại sau probe lỗi.
// Gauge circuit_state không bị Inc() làm lệch khỏi 0/1/2.
func TestCircuitCounters(t *testing.T) {
	reg := prometheus.NewRegistry()
	clk := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	b := New(BreakerConfig{
		Clock: clk, OpenFor: 10 * time.Second, MaxProbes: 1, FailThreshold: 5,
		Registerer: reg,
	})
	val := func(name string, labels map[string]string) float64 { return metricValue(t, reg, name, labels) }

	b.Record("a", true) // 1 success
	for range 5 {
		b.Record("a", false) // 5 failure → mở lần 1
	}
	b.Record("a", false) // kết quả muộn khi đang Open: vẫn đếm, không mở thêm

	clk.Advance(10 * time.Second)
	b.Allow("a")         // half-open, probe
	b.Record("a", false) // probe lỗi → mở lần 2

	if got := val("circuit_records_total", map[string]string{"backend": "a", "result": "success"}); got != 1 {
		t.Errorf(`circuit_records_total{a,success} = %v, want 1`, got)
	}
	if got := val("circuit_records_total", map[string]string{"backend": "a", "result": "failure"}); got != 7 {
		t.Errorf(`circuit_records_total{a,failure} = %v, want 7 (5 + 1 late + 1 probe)`, got)
	}
	if got := val("circuit_opened_total", map[string]string{"backend": "a"}); got != 2 {
		t.Errorf(`circuit_opened_total{a} = %v, want 2 (threshold + failed probe)`, got)
	}
	if got := val("circuit_state", map[string]string{"backend": "a"}); got != 1 {
		t.Errorf(`circuit_state{a} = %v, want 1 (open); the gauge must never be incremented`, got)
	}
}

// metricValue đọc một gauge hoặc counter từ chính registry được truyền vào
// breaker (cái mà obs phục vụ ở /metrics), nên cũng kiểm luôn việc đăng ký.
// labels phải khớp đủ. Dùng reg.Gather() thay vì prometheus/testutil để không
// kéo thêm phụ thuộc.
func metricValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, mf := range families {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			matched := 0
			for _, l := range m.GetLabel() {
				if want, ok := labels[l.GetName()]; ok && want == l.GetValue() {
					matched++
				}
			}
			if matched != len(labels) {
				continue
			}
			if c := m.GetCounter(); c != nil {
				return c.GetValue()
			}
			return m.GetGauge().GetValue()
		}
	}
	t.Fatalf("%s%v not found in registry", name, labels)
	return 0
}

// TestNilRegistererIsAllowed: breaker dùng được khi không truyền registry
// (unit test không quan tâm metric), không panic.
func TestNilRegistererIsAllowed(t *testing.T) {
	b, _ := newTestBreaker() // Registerer = nil
	for range 5 {
		b.Record("a", false)
	}
	if b.Allow("a") {
		t.Fatal(`Allow("a") = true after 5 failures with nil Registerer, want false`)
	}
}

// TestClientErrorsAreNotFailures: a 4xx from the backend must not open the circuit.
//
// Quy ước: người gọi (router) báo 4xx của backend bằng Record(..., true), vì đó là
// lỗi phía client chứ không phải backend hỏng. Chỉ lỗi trước byte đầu (refused,
// timeout, 5xx) mới là Record(..., false).
func TestClientErrorsAreNotFailures(t *testing.T) {
	b, _ := newTestBreaker()

	// a) Nhiều 4xx (ghi là success=true) không bao giờ mở mạch.
	for i := 0; i < 100; i++ {
		b.Record("a", true)
	}
	if !b.Allow("a") {
		t.Fatal(`Allow("a") = false after 100 client errors (success=true), want true`)
	}

	// b) Lỗi thật xen kẽ thành công không cộng dồn: mỗi vòng 4 lỗi (dưới ngưỡng 5)
	//    rồi 1 thành công xoá chuỗi lỗi liên tiếp.
	for round := 0; round < 3; round++ {
		for i := 0; i < 4; i++ {
			b.Record("a", false)
		}
		b.Record("a", true)
	}
	if !b.Allow("a") {
		t.Fatal(`Allow("a") = false after rounds of 4 failures + 1 success, want true (failures must be consecutive)`)
	}
}
