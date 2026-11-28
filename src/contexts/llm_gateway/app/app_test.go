package app_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"llm-inference-gateway/cmd/mockbackend/mock"
	"llm-inference-gateway/src/contexts/llm_gateway/app"
	"llm-inference-gateway/src/contexts/llm_gateway/config"
)

const tenantKey = "sk-demo-123"

// syncBuf is a goroutine-safe log sink so tests can grep the log.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type env struct {
	api, ops string
	mock     *mock.Server
	log      *syncBuf
}

// start runs a mock backend and a gateway in front of it. extra is appended to
// the YAML (for example to change server timeouts).
func start(t *testing.T, mo mock.Options, extra string) *env {
	t.Helper()
	mo.RecordHeader = true
	m := mock.New(mo)
	ms := httptest.NewServer(m.Handler())
	t.Cleanup(ms.Close)

	yaml := fmt.Sprintf(`
server: {listen_addr: "127.0.0.1:0", ops_addr: "localhost:0"}
backends: [{name: mock-a, base_url: %q}]
models: [{name: qwen2.5-0.5b, backends: [mock-a]}]
tenants: [{id: demo, key_sha256: %q}]
usage: {fallback: "off"}
metrics: {enabled: true}
%s
`, ms.URL, config.HashKey(tenantKey), extra)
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
	return &env{api: "http://" + a.APIAddr(), ops: "http://" + a.OpsAddr(), mock: m, log: logs}
}

func (e *env) chat(t *testing.T, body string, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("POST", e.api+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tenantKey)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

const okBody = `{"model":"qwen2.5-0.5b","messages":[{"role":"user","content":"Xin chào 🌸"}]}`

func errorCode(t *testing.T, b []byte) (code, param string) {
	t.Helper()
	var e struct {
		Error struct{ Code, Param string }
	}
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("not an OpenAI error body: %s", b)
	}
	return e.Error.Code, e.Error.Param
}

func TestChatNonStreamAndModels(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond, Tokens: 3}, "")
	resp, b := e.chat(t, okBody, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"usage"`) {
		t.Fatalf("status %d body %s", resp.StatusCode, b)
	}
	req, _ := http.NewRequest("GET", e.api+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+tenantKey)
	r2, _ := http.DefaultClient.Do(req)
	mb, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	if !strings.Contains(string(mb), "qwen2.5-0.5b") {
		t.Fatalf("models = %s", mb)
	}
}

// AC-36: a wrong key is a 401 invalid_api_key and no key appears in the log.
func TestAC36_InvalidKeyAndNoKeyInLogs(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond}, "")
	req, _ := http.NewRequest("POST", e.api+"/v1/chat/completions", strings.NewReader(okBody))
	req.Header.Set("Authorization", "Bearer sk-wrong-key-999")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if code, _ := errorCode(t, b); resp.StatusCode != 401 || code != "invalid_api_key" {
		t.Fatalf("status %d body %s", resp.StatusCode, b)
	}
	e.chat(t, okBody, nil) // a valid request, so the log has entries for both
	for _, secret := range []string{"sk-wrong-key-999", tenantKey, "Xin chào"} {
		if strings.Contains(e.log.String(), secret) {
			t.Errorf("log contains %q", secret)
		}
	}
	if !strings.Contains(e.log.String(), `"request_id"`) {
		t.Error("access log has no request_id")
	}
	// Missing header entirely.
	r2, _ := http.Post(e.api+"/v1/chat/completions", "application/json", strings.NewReader(okBody))
	r2.Body.Close()
	if r2.StatusCode != 401 {
		t.Errorf("no header: status %d", r2.StatusCode)
	}
}

// AC-38: invalid body is 400 invalid_request naming the field, quickly.
func TestAC38_InvalidRequestNamesField(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond}, "")
	cases := map[string]struct{ body, param string }{
		"no messages": {`{"model":"qwen2.5-0.5b"}`, "messages"},
		"no model":    {`{"messages":[{"role":"user","content":"x"}]}`, "model"},
		"bad role":    {`{"model":"qwen2.5-0.5b","messages":[{"role":"bot","content":"x"}]}`, "messages[0].role"},
		"bad stream":  {`{"model":"qwen2.5-0.5b","messages":[{"role":"user","content":"x"}],"stream":"yes"}`, "stream"},
		"bad max":     {`{"model":"qwen2.5-0.5b","messages":[{"role":"user","content":"x"}],"max_tokens":-1}`, "max_tokens"},
		"not json":    {`{oops`, ""},
	}
	for name, c := range cases {
		start := time.Now()
		resp, b := e.chat(t, c.body, nil)
		code, param := errorCode(t, b)
		if resp.StatusCode != 400 || code != "invalid_request" || param != c.param {
			t.Errorf("%s: status %d code %q param %q (%s)", name, resp.StatusCode, code, param, b)
		}
		if d := time.Since(start); d > 50*time.Millisecond {
			t.Errorf("%s: took %v, want <= 50 ms", name, d)
		}
	}
}

func TestAC39_ModelNotFoundAndIdempotencyKeyFormat(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond}, "")
	resp, b := e.chat(t, strings.Replace(okBody, "qwen2.5-0.5b", "khong-ton-tai", 1), nil)
	if code, _ := errorCode(t, b); resp.StatusCode != 404 || code != "model_not_found" {
		t.Fatalf("status %d body %s", resp.StatusCode, b)
	}
	for _, bad := range []string{"has space", strings.Repeat("k", 256), "tiếng-việt"} {
		resp, b := e.chat(t, okBody, map[string]string{"Idempotency-Key": bad})
		code, param := errorCode(t, b)
		if resp.StatusCode != 400 || code != "invalid_request" || param != "Idempotency-Key" {
			t.Errorf("key %q: status %d body %s", bad, resp.StatusCode, b)
		}
	}
	if resp, _ := e.chat(t, okBody, map[string]string{"Idempotency-Key": "order-42-try1"}); resp.StatusCode != 200 {
		t.Errorf("valid key: status %d", resp.StatusCode)
	}
}

// Every response, success or error, carries x-request-id.
func TestEveryResponseHasRequestID(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond}, "")
	seen := map[string]bool{}
	check := func(name string, resp *http.Response) {
		id := resp.Header.Get("x-request-id")
		if id == "" {
			t.Errorf("%s: no x-request-id (status %d)", name, resp.StatusCode)
		}
		if seen[id] {
			t.Errorf("%s: duplicate request id", name)
		}
		seen[id] = true
	}
	r, _ := e.chat(t, okBody, nil)
	check("200", r)
	r, _ = e.chat(t, `{}`, nil)
	check("400", r)
	r, _ = e.chat(t, okBody, map[string]string{"Authorization": "Bearer nope"})
	check("401", r)
	r, _ = e.chat(t, okBody, map[string]string{"x-request-id": "client-chosen"})
	check("client id ignored", r)
	if r.Header.Get("x-request-id") == "client-chosen" {
		t.Error("a client-supplied request id must not be reused")
	}
	g, _ := http.Get(e.api + "/nope")
	g.Body.Close()
	check("404 unauthenticated", g)
}

// AC-41(a): a 2 MB body gets 413 within 100 ms and is not buffered.
func TestAC41a_OversizedBodyRejectedWithoutBuffering(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond}, "")
	big := bytes.Repeat([]byte("a"), 2<<20)
	prefix := []byte(`{"model":"qwen2.5-0.5b","messages":[{"role":"user","content":"`)
	body := append(append(prefix, big...), []byte(`"}]}`)...)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	req, _ := http.NewRequest("POST", e.api+"/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tenantKey)
	resp, err := http.DefaultClient.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	runtime.GC()
	runtime.ReadMemStats(&after)

	if code, _ := errorCode(t, b); resp.StatusCode != 413 || code != "request_too_large" {
		t.Fatalf("status %d body %s", resp.StatusCode, b)
	}
	if elapsed > 100*time.Millisecond {
		t.Errorf("413 took %v, want <= 100 ms", elapsed)
	}
	growth := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	if growth > 2<<20 {
		t.Errorf("heap grew by %d bytes, want < 2 MiB", growth)
	}
}

// S-6: /metrics is only on the ops listener.
func TestS6_OpsEndpointsAreOnTheirOwnListener(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond}, "")
	e.chat(t, okBody, nil)
	for _, p := range []string{"/metrics", "/healthz", "/readyz"} {
		resp, err := http.Get(e.api + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 && resp.StatusCode != 401 {
			t.Errorf("API listener serves %s with %d", p, resp.StatusCode)
		}
	}
	resp, _ := http.Get(e.ops + "/metrics")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "http_request_duration_seconds") {
		t.Fatalf("ops /metrics: %d", resp.StatusCode)
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		r, _ := http.Get(e.ops + p)
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Errorf("ops %s = %d", p, r.StatusCode)
		}
	}
	if resp, _ := http.Post(e.ops+"/v1/chat/completions", "application/json", strings.NewReader(okBody)); resp.StatusCode == 200 {
		t.Error("ops listener must not serve the API")
	}
}

// S-7: a body that trickles in is cut by the read deadline.
func TestS7_SlowBodyIsCutByReadDeadline(t *testing.T) {
	m := mock.New(mock.Options{TTFT: time.Millisecond})
	ms := httptest.NewServer(m.Handler())
	defer ms.Close()
	cfg, err := config.Parse([]byte(fmt.Sprintf(`
server: {listen_addr: "127.0.0.1:0", ops_addr: "localhost:0", read_body_timeout: 300ms}
backends: [{name: a, base_url: %q}]
models: [{name: qwen2.5-0.5b, backends: [a]}]
tenants: [{id: demo, key_sha256: %q}]
usage: {fallback: "off"}
`, ms.URL, config.HashKey(tenantKey))))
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
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = a.Shutdown(ctx)
	}()

	conn, err := net.Dial("tcp", a.APIAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Announce 1000 bytes, send 10, then stall.
	fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"model\":\"q", tenantKey)
	start := time.Now()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("no response to a stalled body: %v", err)
	}
	if !strings.Contains(line, "400") {
		t.Fatalf("status line = %q, want 400", line)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("stalled body held the request for %v", d)
	}
}

// S-5: the backend never sees the tenant's key, Idempotency-Key or cookies.
func TestS5_BackendNeverReceivesTenantKey(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond, Tokens: 2}, "")
	hdr := map[string]string{"Idempotency-Key": "order-42", "Cookie": "session=abc", "X-Forwarded-For": "1.2.3.4",
		"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}
	for _, stream := range []string{"false", "true"} {
		body := strings.Replace(okBody, `"messages"`, `"stream":`+stream+`,"messages"`, 1)
		if resp, b := e.chat(t, body, hdr); resp.StatusCode != 200 {
			t.Fatalf("stream=%s: %d %s", stream, resp.StatusCode, b)
		}
		h := e.mock.LastHeaders()
		for name, vals := range h {
			for _, v := range vals {
				if strings.Contains(v, tenantKey) || v == "order-42" || strings.Contains(v, "session=abc") {
					t.Errorf("stream=%s: backend received %s: %q", stream, name, v)
				}
			}
		}
		if h.Get("Authorization") != "" {
			t.Errorf("stream=%s: no backend key configured, yet Authorization = %q", stream, h.Get("Authorization"))
		}
		for _, banned := range []string{"Idempotency-Key", "Cookie", "X-Forwarded-For"} {
			if h.Get(banned) != "" {
				t.Errorf("stream=%s: %s forwarded", stream, banned)
			}
		}
	}
}

func streamEvents(t *testing.T, e *env, body string) (events []string, resp *http.Response) {
	t.Helper()
	req, _ := http.NewRequest("POST", e.api+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tenantKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if l := sc.Text(); strings.HasPrefix(l, "data: ") {
			events = append(events, strings.TrimPrefix(l, "data: "))
		}
	}
	return events, resp
}

func TestStream_UsageOnlyForClientsThatAsk(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond, Tokens: 3}, "")
	plain := strings.Replace(okBody, `"messages"`, `"stream":true,"messages"`, 1)
	ev, resp := streamEvents(t, e, plain)
	if resp.Header.Get("x-request-id") == "" || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("headers: %v", resp.Header)
	}
	for _, x := range ev {
		if strings.Contains(x, `"usage":{`) {
			t.Fatalf("usage forwarded to a client that did not ask: %s", x)
		}
	}
	if ev[len(ev)-1] != "[DONE]" {
		t.Fatalf("last event = %s", ev[len(ev)-1])
	}
	withUsage := strings.Replace(okBody, `"messages"`, `"stream":true,"stream_options":{"include_usage":true},"messages"`, 1)
	ev, _ = streamEvents(t, e, withUsage)
	found := false
	for _, x := range ev {
		found = found || strings.Contains(x, `"usage":{`)
	}
	if !found {
		t.Fatal("client asked for usage but did not get it")
	}
}

// AC-6 (stream part): a backend that dies mid-stream yields exactly one error
// event and no [DONE].
func TestAC6_MidStreamFailure(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond, Tokens: 10, Mode: mock.DropAfterK, K: 3}, "")
	ev, _ := streamEvents(t, e, strings.Replace(okBody, `"messages"`, `"stream":true,"messages"`, 1))
	errs := 0
	for _, x := range ev {
		if strings.Contains(x, "stream_interrupted") {
			errs++
		}
		if x == "[DONE]" {
			t.Fatal("[DONE] after an error")
		}
	}
	if errs != 1 {
		t.Fatalf("error events = %d, want 1 (events: %v)", errs, ev)
	}
}

// AC-3: when the client goes away the backend sees the disconnect within 1 s.
func TestAC3_ClientDisconnectCancelsUpstream(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond, Tokens: 1000, TokenDelay: 5 * time.Millisecond}, "")
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", e.api+"/v1/chat/completions",
		strings.NewReader(strings.Replace(okBody, `"messages"`, `"stream":true,"messages"`, 1)))
	req.Header.Set("Authorization", "Bearer "+tenantKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	closedAt := time.Now()
	cancel()
	resp.Body.Close()
	for time.Since(closedAt) < time.Second {
		if e.mock.Stats().Cancelled == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("backend still streaming 1 s after the client left: %+v", e.mock.Stats())
}

// AC-42 (gateway part, shortened): a long silence from the backend is bridged
// by keep-alive comments and the stream still ends with [DONE].
func TestAC42_KeepaliveDuringSilence(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond, Tokens: 3, Mode: mock.SilenceAtK, K: 1, SilenceFor: 600 * time.Millisecond},
		"stream: {keepalive_interval: 100ms}\n")
	req, _ := http.NewRequest("POST", e.api+"/v1/chat/completions",
		strings.NewReader(strings.Replace(okBody, `"messages"`, `"stream":true,"messages"`, 1)))
	req.Header.Set("Authorization", "Bearer "+tenantKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if n := strings.Count(string(b), ": ping"); n < 3 {
		t.Fatalf("keep-alives = %d, want >= 3 during a 600 ms silence at 100 ms", n)
	}
	if !strings.HasSuffix(strings.TrimSpace(string(b)), "data: [DONE]") {
		t.Fatalf("stream did not end with [DONE]: %q", b)
	}
}

func TestBackendDown_503UpstreamUnavailableWithRetryAfter(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond, Mode: mock.Refuse}, "")
	for _, stream := range []bool{false, true} {
		body := okBody
		if stream {
			body = strings.Replace(okBody, `"messages"`, `"stream":true,"messages"`, 1)
		}
		start := time.Now()
		resp, b := e.chat(t, body, nil)
		if code, _ := errorCode(t, b); resp.StatusCode != 503 || code != "upstream_unavailable" {
			t.Fatalf("stream=%v: %d %s", stream, resp.StatusCode, b)
		}
		if resp.Header.Get("Retry-After") != "2" {
			t.Errorf("Retry-After = %q, want 2 (PC-3)", resp.Header.Get("Retry-After"))
		}
		if time.Since(start) > time.Second {
			t.Errorf("503 took %v, want <= 1 s", time.Since(start))
		}
	}
}

func TestBackend4xxIsPassedThrough(t *testing.T) {
	e := start(t, mock.Options{TTFT: time.Millisecond, Mode: mock.ContextTooBig}, "")
	resp, b := e.chat(t, okBody, nil)
	if code, _ := errorCode(t, b); resp.StatusCode != 400 || code != "context_length_exceeded" {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

// AC-8: when full, the gateway answers 503 overloaded with Retry-After: 1 at once.
func TestAC8_Overloaded(t *testing.T) {
	e := start(t, mock.Options{TTFT: 500 * time.Millisecond, Tokens: 1}, "admission: {max_inflight: 1}\n")
	done := make(chan struct{})
	go func() {
		e.chat(t, okBody, nil)
		close(done)
	}()
	time.Sleep(100 * time.Millisecond) // let the first request take the slot
	start := time.Now()
	resp, b := e.chat(t, okBody, nil)
	if code, _ := errorCode(t, b); resp.StatusCode != 503 || code != "overloaded" || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("%d %s retry-after=%q", resp.StatusCode, b, resp.Header.Get("Retry-After"))
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("rejection took %v", d)
	}
	<-done
}
