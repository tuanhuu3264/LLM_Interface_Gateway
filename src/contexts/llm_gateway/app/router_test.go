package app_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"llm-inference-gateway/cmd/mockbackend/mock"
	"llm-inference-gateway/src/contexts/llm_gateway/app"
	"llm-inference-gateway/src/contexts/llm_gateway/config"
)

// pair is a gateway with features.router_impl = owner in front of two mocks.
type pair struct {
	*env
	a, b *mock.Server
}

func startPair(t *testing.T, oa, ob mock.Options, extra string) *pair {
	t.Helper()
	ma, mb := mock.New(oa), mock.New(ob)
	sa, sb := httptest.NewServer(ma.Handler()), httptest.NewServer(mb.Handler())
	t.Cleanup(sa.Close)
	t.Cleanup(sb.Close)

	yaml := fmt.Sprintf(`
server: {listen_addr: "127.0.0.1:0", ops_addr: "localhost:0"}
backends: [{name: mock-a, base_url: %q}, {name: mock-b, base_url: %q}]
models: [{name: qwen2.5-0.5b, backends: [mock-a, mock-b]}]
tenants: [{id: demo, key_sha256: %q}]
usage: {fallback: "off"}
metrics: {enabled: true}
features: {router_impl: owner}
%s
`, sa.URL, sb.URL, config.HashKey(tenantKey), extra)
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuf{}
	a, err := app.New(context.Background(), cfg, app.NewLogger(logs))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = a.Shutdown(ctx)
	})
	return &pair{env: &env{api: "http://" + a.APIAddr(), ops: "http://" + a.OpsAddr(), mock: ma, log: logs}, a: ma, b: mb}
}

func (e *env) get(t *testing.T, url string) string {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+tenantKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

var streamBody = strings.Replace(okBody, `"messages"`, `"stream":true,"messages"`, 1)

// AC-6 (gateway, router + breaker): backend A dies; every request, stream or
// not, still succeeds on B (retry before the first byte), and A's circuit opens
// so it stops being tried.
func TestOwnerRouter_AC6_KilledBackendFailsOver(t *testing.T) {
	// A is clearly faster, so the router prefers it after the warm-up and keeps
	// picking it once it dies (failures do not change its EWMA) until the
	// breaker opens. With equal mocks, B could win the warm-up by chance; A
	// would then never be tried again and its circuit would never open.
	p := startPair(t, mock.Options{TTFT: time.Millisecond, Tokens: 3}, mock.Options{TTFT: 20 * time.Millisecond, Tokens: 3}, "")
	for range 10 {
		if resp, b := p.chat(t, okBody, nil); resp.StatusCode != 200 {
			t.Fatalf("warm-up: %d %s", resp.StatusCode, b)
		}
	}

	p.a.SetMode(mock.Refuse, 0)
	for i := range 40 {
		if i%2 == 0 {
			if resp, b := p.chat(t, okBody, nil); resp.StatusCode != 200 {
				t.Fatalf("request %d after A died: %d %s (want 200 via the retry on B)", i, resp.StatusCode, b)
			}
			continue
		}
		ev, resp := streamEvents(t, p.env, streamBody)
		if resp.StatusCode != 200 || len(ev) == 0 || ev[len(ev)-1] != "[DONE]" {
			t.Fatalf("stream %d after A died: status %d events %v", i, resp.StatusCode, ev)
		}
	}

	triesOnA := p.a.Stats().Requests
	for range 20 {
		p.chat(t, okBody, nil)
	}
	if extra := p.a.Stats().Requests - triesOnA; extra != 0 {
		t.Errorf("A received %d more requests after its circuit opened, want 0", extra)
	}
	metrics := p.get(t, p.ops+"/metrics")
	if !strings.Contains(metrics, `circuit_state{backend="mock-a"} 1`) {
		t.Errorf("/metrics does not show mock-a open (circuit_state 1):\n%s", grepLines(metrics, "circuit_"))
	}
	if !strings.Contains(metrics, `backend_selected_total{backend="mock-b"}`) {
		t.Errorf("/metrics has no backend_selected_total for mock-b")
	}
}

// AC-7 (gateway): every backend down → 503 upstream_unavailable with
// Retry-After within 1 s, and /v1/models no longer lists the model (AC-39).
func TestOwnerRouter_AC7_AllDown(t *testing.T) {
	p := startPair(t, mock.Options{TTFT: time.Millisecond, Mode: mock.Refuse}, mock.Options{TTFT: time.Millisecond, Mode: mock.Refuse}, "")
	for range 10 { // open both circuits (5 consecutive failures each)
		p.chat(t, okBody, nil)
	}
	for _, body := range []string{okBody, streamBody} {
		start := time.Now()
		resp, b := p.chat(t, body, nil)
		if code, _ := errorCode(t, b); resp.StatusCode != 503 || code != "upstream_unavailable" {
			t.Fatalf("%d %s, want 503 upstream_unavailable", resp.StatusCode, b)
		}
		if resp.Header.Get("Retry-After") != "2" {
			t.Errorf("Retry-After = %q, want 2 (PC-3)", resp.Header.Get("Retry-After"))
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("503 took %v, want <= 1 s", d)
		}
	}
	if models := p.get(t, p.api+"/v1/models"); strings.Contains(models, "qwen2.5-0.5b") {
		t.Errorf("/v1/models still lists the model with every backend open: %s", models)
	}
}

// AC-6 (stream part): once a byte reached the client the request is NOT
// retried on another backend; the client gets one stream_interrupted event.
func TestAC6_RetryBeforeFirstByteOnly(t *testing.T) {
	p := startPair(t,
		mock.Options{TTFT: time.Millisecond, Tokens: 10, Mode: mock.DropAfterK, K: 3},
		mock.Options{TTFT: time.Millisecond, Tokens: 3}, "")
	interrupted := 0
	for range 20 {
		before := p.b.Stats().Requests
		ev, _ := streamEvents(t, p.env, streamBody)
		if !strings.Contains(strings.Join(ev, "\n"), "stream_interrupted") {
			continue
		}
		interrupted++
		if after := p.b.Stats().Requests; after != before {
			t.Fatalf("a stream cut after its first byte was retried on B (B requests %d → %d)", before, after)
		}
	}
	if interrupted == 0 {
		t.Fatal("no stream went to A in 20 tries; the test did not exercise the mid-stream path")
	}
}

// breaker.enabled=false is the rollback: the router keeps trying a dead backend
// (each request still succeeds through the retry on B).
func TestOwnerRouter_BreakerDisabled(t *testing.T) {
	p := startPair(t, mock.Options{TTFT: time.Millisecond, Mode: mock.Refuse}, mock.Options{TTFT: time.Millisecond, Tokens: 2},
		"breaker: {enabled: false}\n")
	for range 20 {
		if resp, b := p.chat(t, okBody, nil); resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, b)
		}
	}
	if strings.Contains(p.get(t, p.ops+"/metrics"), "circuit_state") {
		t.Error("circuit_state is exported although breaker.enabled=false")
	}
}

func grepLines(s, sub string) string {
	var out []string
	for l := range strings.SplitSeq(s, "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
