//go:build integration

// Package integration runs the gateway and the mock backend together.
//
//	go test -tags integration ./tests/...
//
// By default the whole stack runs inside the test process. Set GATEWAY_URL
// (and GATEWAY_API_KEY) to run the same checks against the compose stack:
//
//	GATEWAY_URL=http://127.0.0.1:8080 GATEWAY_API_KEY=sk-demo-123 go test -tags integration ./tests/...
package integration

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"llm-inference-gateway/bench/chunklat"
	"llm-inference-gateway/cmd/mockbackend/mock"
	"llm-inference-gateway/src/contexts/llm_gateway/app"
	"llm-inference-gateway/src/contexts/llm_gateway/config"
)

const demoKey = "sk-demo-123"

// stack returns the gateway URL and API key to test against.
func stack(t *testing.T, mo mock.Options) (url, key string) {
	t.Helper()
	if u := os.Getenv("GATEWAY_URL"); u != "" {
		return strings.TrimRight(u, "/"), os.Getenv("GATEWAY_API_KEY")
	}
	ms := httptest.NewServer(mock.New(mo).Handler())
	t.Cleanup(ms.Close)
	cfg, err := config.Parse([]byte(fmt.Sprintf(`
server: {listen_addr: "127.0.0.1:0", ops_addr: "localhost:0"}
backends: [{name: mock-a, base_url: %q}]
models: [{name: qwen2.5-0.5b, backends: [mock-a]}]
tenants: [{id: demo, key_sha256: %q}]
usage: {fallback: "off"}
`, ms.URL, config.HashKey(demoKey))))
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(context.Background(), cfg, app.NewLogger(io.Discard))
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
	return "http://" + a.APIAddr(), demoKey
}

func TestChatThroughGateway(t *testing.T) {
	url, key := stack(t, mock.Options{TTFT: time.Millisecond, Tokens: 4})
	req, _ := http.NewRequest("POST", url+"/v1/chat/completions",
		strings.NewReader(`{"model":"qwen2.5-0.5b","messages":[{"role":"user","content":"Xin chào"}]}`))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("x-request-id") == "" || !strings.Contains(string(b), "usage") {
		t.Fatalf("status %d headers %v body %s", resp.StatusCode, resp.Header, b)
	}
}

// AC-43: at 200 concurrent streams (1000 in total) the delay between the
// backend stamping a chunk and the client receiving it must stay at or below
// 5 ms at p99. CHUNKLAT_P99_MS overrides the limit; the measured value is
// always logged. When it runs in-process with the mock on a busy machine the
// result mixes in scheduler noise: record the number, do not tune the limit.
func TestAC43_ChunkDelayP99(t *testing.T) {
	if testing.Short() {
		t.Skip("-short")
	}
	url, key := stack(t, mock.Options{TTFT: 50 * time.Millisecond, Tokens: 20, TokenDelay: 5 * time.Millisecond})
	res, err := chunklat.Run(context.Background(), chunklat.Config{
		URL: url, APIKey: key, Model: "qwen2.5-0.5b", Streams: 1000, Concurrency: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	p50 := chunklat.Percentile(res.LatenciesNs, 50)
	p99 := chunklat.Percentile(res.LatenciesNs, 99)
	t.Logf("AC-43 measured: streams=%d failed=%d chunks=%d p50=%v p99=%v (same machine, in-process stack)",
		res.Streams, res.Failed, len(res.LatenciesNs), p50, p99)
	if res.Failed != 0 {
		t.Fatalf("%d streams failed", res.Failed)
	}
	limit := 5 * time.Millisecond
	if v := os.Getenv("CHUNKLAT_P99_MS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = time.Duration(n) * time.Millisecond
		}
	}
	if p99 > limit {
		t.Fatalf("p99 = %v, want <= %v", p99, limit)
	}
}
