package router

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"llm-inference-gateway/src/contexts/llm_gateway/internal/breaker"
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
	"llm-inference-gateway/src/contexts/llm_gateway/ports/porttest"
)

type fakeBackend struct {
	ports.Backend
	name string
}

func (f fakeBackend) Name() string { return f.name }

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.Now().Add(d)
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

var errUnavailable = &ports.UpstreamError{Kind: ports.KindUnavailable, Status: 502, Err: errors.New("connection refused")}

type fixture struct {
	r   *Router
	br  *breaker.Breaker
	clk *fakeClock
}

func newFixture(pools map[string][]string) fixture {
	clk := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	br := breaker.New(breaker.BreakerConfig{Clock: clk, OpenFor: 10 * time.Second, MaxProbes: 1, FailThreshold: 5})
	p := map[string][]ports.Backend{}
	for model, names := range pools {
		for _, n := range names {
			p[model] = append(p[model], fakeBackend{name: n})
		}
	}
	rng := rand.New(rand.NewPCG(1, 2))
	r := New(Config{Pools: p, Breaker: br, Clock: clk, Rand: rng.IntN})
	return fixture{r: r, br: br, clk: clk}
}

func twoBackends() fixture { return newFixture(map[string][]string{"m": {"a", "b"}}) }

func (f fixture) pick(t *testing.T, exclude ...string) string {
	t.Helper()
	b, err := f.r.Pick(context.Background(), "m", exclude...)
	if err != nil {
		t.Fatalf("Pick(m, exclude=%v): %v", exclude, err)
	}
	return b.Name()
}

func (f fixture) openCircuit(name string) {
	for range 5 {
		f.br.Record(name, false)
	}
}

func TestContract(t *testing.T) {
	porttest.Router(t, newFixture(map[string][]string{"m1": {"a"}}).r)
}

func TestAC5_LatencyShiftsTraffic(t *testing.T) {
	f := twoBackends()
	slowA := false
	latency := func(name string) time.Duration {
		if name == "a" && slowA {
			return 550 * time.Millisecond
		}
		return 50 * time.Millisecond
	}

	run := func(d time.Duration) (toB, total int) {
		for elapsed := time.Duration(0); elapsed < d; elapsed += 5 * time.Millisecond {
			name := f.pick(t)
			if name == "b" {
				toB++
			}
			total++
			f.r.Report(name, ports.Outcome{Latency: latency(name)})
			f.clk.Advance(5 * time.Millisecond)
		}
		return toB, total
	}

	if toB, total := run(5 * time.Second); toB < total/4 || toB > total*3/4 {
		t.Fatalf("phase 1 (both 50 ms): b got %d/%d, want roughly half", toB, total)
	}

	slowA = true
	toB, total := run(30 * time.Second)
	if share := float64(toB) / float64(total); share < 0.80 {
		t.Fatalf("after A slowed by 500 ms: b got %.1f%% of %d requests in 30 s, want >= 80%%", share*100, total)
	}
}

func TestAC6_KilledBackendFailsOver(t *testing.T) {
	f := twoBackends()
	clientFailures, picksOfA := 0, 0

	for range 200 {
		name := f.pick(t)
		if name == "a" {
			picksOfA++
			f.r.Report("a", ports.Outcome{Err: errUnavailable, Latency: time.Millisecond})

			retry, err := f.r.Pick(context.Background(), "m", "a")
			if err != nil || retry.Name() != "b" {
				clientFailures++
				continue
			}
			name = "b"
		}
		f.r.Report(name, ports.Outcome{Latency: 50 * time.Millisecond})
		f.clk.Advance(5 * time.Millisecond)
	}

	if clientFailures != 0 {
		t.Fatalf("%d requests failed before streaming, want 0 (the retry must land on B)", clientFailures)
	}
	if picksOfA > 5 {
		t.Fatalf("A was picked %d times, want <= 5 (FailThreshold): the breaker must cut it off", picksOfA)
	}
	for range 100 {
		if got := f.pick(t); got != "b" {
			t.Fatalf("Pick = %q after A's circuit opened, want b", got)
		}
	}
}

func TestAC7_NoHealthyBackend(t *testing.T) {
	f := twoBackends()
	f.openCircuit("a")
	f.openCircuit("b")

	start := time.Now()
	_, err := f.r.Pick(context.Background(), "m")
	if !errors.Is(err, ports.ErrNoBackend) {
		t.Fatalf("Pick with every circuit open: err = %v, want ErrNoBackend", err)
	}
	if d := time.Since(start); d > 10*time.Millisecond {
		t.Fatalf("Pick took %v with every backend down, want an immediate answer", d)
	}
	if _, err := f.r.Pick(context.Background(), "no-such-model"); !errors.Is(err, ports.ErrNoBackend) {
		t.Fatalf("Pick for an unknown model: err = %v, want ErrNoBackend", err)
	}
}

func TestAC39_ModelsListOnlyHealthy(t *testing.T) {
	f := newFixture(map[string][]string{"m1": {"a"}, "m2": {"b"}, "m3": {"a", "b"}})
	if got, want := f.r.Models(), []string{"m1", "m2", "m3"}; !slices.Equal(got, want) {
		t.Fatalf("Models() = %v, want %v", got, want)
	}
	f.openCircuit("a")
	if got, want := f.r.Models(), []string{"m2", "m3"}; !slices.Equal(got, want) {
		t.Fatalf("Models() with a open = %v, want %v (m3 still has b)", got, want)
	}
	f.clk.Advance(10 * time.Second)
	if got, want := f.r.Models(), []string{"m1", "m2", "m3"}; !slices.Equal(got, want) {
		t.Fatalf("Models() after OpenFor = %v, want %v", got, want)
	}
}

func TestModelsDoesNotUseUpTheProbe(t *testing.T) {
	f := newFixture(map[string][]string{"m": {"a"}})
	f.openCircuit("a")
	f.clk.Advance(10 * time.Second)
	for range 10 {
		f.r.Models()
	}
	if got := f.pick(t); got != "a" {
		t.Fatalf("Pick = %q, want a (the half-open probe must still be available)", got)
	}
}

func TestPickAllowsOnlyTheReturnedBackend(t *testing.T) {
	f := twoBackends()
	f.openCircuit("a")
	f.openCircuit("b")
	f.clk.Advance(10 * time.Second)

	first := f.pick(t)
	other := "a"
	if first == "a" {
		other = "b"
	}
	if got := f.pick(t, first); got != other {
		t.Fatalf("retry Pick = %q, want %q: Pick must not use up the probe of a backend it did not return", got, other)
	}
}

func TestFailuresDoNotTeachLatency(t *testing.T) {
	f := twoBackends()
	f.r.Report("a", ports.Outcome{Latency: 100 * time.Millisecond})
	for range 3 {
		f.r.Report("a", ports.Outcome{Err: errUnavailable, Latency: time.Millisecond})
	}
	if got := f.r.stats["a"].ewma; got != 100*time.Millisecond {
		t.Fatalf("ewma(a) = %v after fast failures, want 100ms (failures must not change it)", got)
	}
}

func TestEWMA(t *testing.T) {
	f := twoBackends()
	f.r.Report("a", ports.Outcome{Latency: 100 * time.Millisecond})
	f.r.Report("a", ports.Outcome{Latency: 200 * time.Millisecond})
	if got := f.r.stats["a"].ewma; got != 130*time.Millisecond {
		t.Fatalf("ewma(a) = %v, want 130ms (0.3 × new + 0.7 × old)", got)
	}
}

func TestStaleBackendIsRemeasured(t *testing.T) {
	f := twoBackends()
	latency := map[string]time.Duration{"a": 550 * time.Millisecond, "b": 50 * time.Millisecond}
	f.r.Report("a", ports.Outcome{Latency: latency["a"]})
	f.r.Report("b", ports.Outcome{Latency: latency["b"]})

	picksOfA := 0
	for elapsed := time.Duration(0); elapsed < 35*time.Second; elapsed += 5 * time.Millisecond {
		name := f.pick(t)
		if name == "a" {
			picksOfA++
		}
		f.r.Report(name, ports.Outcome{Latency: latency[name]})
		f.clk.Advance(5 * time.Millisecond)
	}
	// 35 s / 10 s ≈ 3 lần đo lại.
	if picksOfA < 1 || picksOfA > 6 {
		t.Fatalf("A was picked %d times in 35 s, want a few re-measurements (about one per 10 s)", picksOfA)
	}
}

// TestBreakerDisabled: Breaker nil = cho qua hết (rollback breaker.enabled=false).
func TestBreakerDisabled(t *testing.T) {
	clk := &fakeClock{now: time.Unix(0, 0)}
	r := New(Config{Pools: map[string][]ports.Backend{"m": {fakeBackend{name: "a"}}}, Clock: clk})
	for range 100 {
		r.Report("a", ports.Outcome{Err: errUnavailable})
	}
	if b, err := r.Pick(context.Background(), "m"); err != nil || b.Name() != "a" {
		t.Fatalf("Pick with no breaker = %v, %v; want a", b, err)
	}
	if got := r.Models(); !slices.Equal(got, []string{"m"}) {
		t.Fatalf("Models() with no breaker = %v, want [m]", got)
	}
}

// TestConcurrentPickReport: nhiều goroutine Pick/Report cùng lúc; xong thì không
// còn request nào bị tính là đang xử lý. Chạy với -race để bắt data race.
func TestConcurrentPickReport(t *testing.T) {
	f := twoBackends()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 500 {
				b, err := f.r.Pick(context.Background(), "m")
				if err != nil {
					t.Error(err)
					return
				}
				f.r.Report(b.Name(), ports.Outcome{Latency: 10 * time.Millisecond})
			}
		}()
	}
	wg.Wait()
	for name, st := range f.r.stats {
		if st.inflight != 0 {
			t.Errorf("inflight(%s) = %d after every Pick was reported, want 0", name, st.inflight)
		}
	}
}

// TestMetrics: backend_selected_total đếm mỗi lần Pick; backend_latency_ewma
// tính bằng giây.
func TestMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	clk := &fakeClock{now: time.Unix(0, 0)}
	r := New(Config{Pools: map[string][]ports.Backend{"m": {fakeBackend{name: "a"}}}, Clock: clk, Registerer: reg})
	for range 3 {
		b, _ := r.Pick(context.Background(), "m")
		r.Report(b.Name(), ports.Outcome{Latency: 200 * time.Millisecond})
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, mf := range families {
		for _, m := range mf.GetMetric() {
			if c := m.GetCounter(); c != nil {
				got[mf.GetName()] = c.GetValue()
			} else {
				got[mf.GetName()] = m.GetGauge().GetValue()
			}
		}
	}
	if got["backend_selected_total"] != 3 {
		t.Errorf("backend_selected_total{a} = %v, want 3", got["backend_selected_total"])
	}
	if got["backend_latency_ewma"] != 0.2 {
		t.Errorf("backend_latency_ewma{a} = %v, want 0.2 (seconds)", got["backend_latency_ewma"])
	}
}

// "Không retry sau byte đầu" là hành vi của tầng HTTP (chat.go), không phải của
// router: nó được kiểm ở app_test.go (TestAC6_MidStreamFailure và
// TestAC6_RetryBeforeFirstByteOnly).

// TestQueueLengthMultipliesLatency: score = độ trễ × (đang chờ + 1). A nhanh hơn
// (50 ms) nhưng đang có 10 request chờ; B chậm hơn (100 ms) nhưng rảnh. Chờ ở A
// ≈ 550 ms, ở B ≈ 100 ms → phải chọn B. Nếu score là phép cộng
// (50 ms + 10 × 1 ms) thì A trông rẻ hơn và bị dồn tiếp.
func TestQueueLengthMultipliesLatency(t *testing.T) {
	f := twoBackends()
	now := f.clk.Now()
	*f.r.stats["a"] = backendStats{ewma: 50 * time.Millisecond, updatedAt: now, inflight: 10}
	*f.r.stats["b"] = backendStats{ewma: 100 * time.Millisecond, updatedAt: now}
	if got := f.pick(t); got != "b" {
		t.Fatalf("Pick = %q, want b (a: 50 ms × 11 queued ≈ 550 ms; b: 100 ms × 1)", got)
	}
}

// TestStaleBackendGetsOneRequestNotAHerd: khi A hết hạn số đo, chỉ ĐÚNG MỘT
// request được gửi sang đo lại. 20 request tới cùng lúc (chưa cái nào Report);
// nếu Pick không đặt lại updatedAt thì A trông như 0 ms và hút gần hết.
func TestStaleBackendGetsOneRequestNotAHerd(t *testing.T) {
	f := twoBackends()
	f.r.Report("a", ports.Outcome{Latency: 550 * time.Millisecond})
	f.r.Report("b", ports.Outcome{Latency: 50 * time.Millisecond})
	f.clk.Advance(11 * time.Second)                                // cả hai quá StaleAfter
	f.r.Report("b", ports.Outcome{Latency: 50 * time.Millisecond}) // b có số đo mới

	picksOfA := 0
	for range 20 {
		if f.pick(t) == "a" {
			picksOfA++
		}
	}
	if picksOfA != 1 {
		t.Fatalf("A got %d of 20 concurrent requests after going stale, want exactly 1 re-measurement", picksOfA)
	}
}
