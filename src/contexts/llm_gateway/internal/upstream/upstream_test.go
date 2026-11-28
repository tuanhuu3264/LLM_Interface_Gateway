package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/goleak"

	"llm-inference-gateway/cmd/mockbackend/mock"
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

func newBackend(t *testing.T, m *mock.Server, apiKey string) *Backend {
	t.Helper()
	srv := httptest.NewServer(m.Handler())
	t.Cleanup(srv.Close)
	b := New(Options{
		Name: "mock", BaseURL: srv.URL, APIKey: apiKey, InjectIncludeUsage: true,
		UpstreamModel: map[string]string{"public": "internal-name"},
		DialTimeout:   time.Second, MaxIdlePerHost: 8, IdleConnTimeout: time.Second, ResponseTimeout: 5 * time.Second,
	})
	t.Cleanup(func() { b.client.CloseIdleConnections() })
	return b
}

func req(stream bool) ports.ChatRequest {
	raw := map[string]json.RawMessage{
		"model":       json.RawMessage(`"public"`),
		"messages":    json.RawMessage(`[{"role":"user","content":"hi"}]`),
		"temperature": json.RawMessage(`0.2`),
	}
	return ports.ChatRequest{Model: "public", Stream: stream, Raw: raw}
}

// TestBackendNeverReceivesTenantCredentials is the S-5 test: the mock records
// the headers it receives, and the tenant's key must not be among them.
func TestBackendNeverReceivesTenantCredentials(t *testing.T) {
	m := mock.New(mock.Options{TTFT: time.Millisecond, Tokens: 2, RecordHeader: true})
	b := newBackend(t, m, "backend-own-key")
	if _, err := b.Chat(context.Background(), req(false)); err != nil {
		t.Fatal(err)
	}
	h := m.LastHeaders()
	for name, vals := range h {
		for _, v := range vals {
			if v == "Bearer tenant-secret-key" || v == "order-42" || v == "session=abc" {
				t.Errorf("header %s leaked a client value: %q", name, v)
			}
		}
	}
	if got := h.Get("Authorization"); got != "Bearer backend-own-key" {
		t.Errorf("Authorization = %q, want the backend's own key", got)
	}
	for _, banned := range []string{"Idempotency-Key", "Cookie", "X-Forwarded-For", "X-Request-Id"} {
		if h.Get(banned) != "" {
			t.Errorf("header %s must not be forwarded", banned)
		}
	}
}

func TestRewritesModelAndInjectsIncludeUsage(t *testing.T) {
	var got map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	b := New(Options{Name: "x", BaseURL: srv.URL, InjectIncludeUsage: true, UpstreamModel: map[string]string{"public": "internal-name"},
		DialTimeout: time.Second, MaxIdlePerHost: 2, IdleConnTimeout: time.Second, ResponseTimeout: time.Second})
	defer b.client.CloseIdleConnections()
	st, err := b.Stream(context.Background(), req(true))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if string(got["model"]) != `"internal-name"` {
		t.Errorf("model = %s", got["model"])
	}
	if string(got["stream_options"]) != `{"include_usage":true}` {
		t.Errorf("stream_options = %s", got["stream_options"])
	}
	if string(got["temperature"]) != `0.2` {
		t.Errorf("pass-through parameter lost: %s", got["temperature"])
	}
}

func TestStreamEvents(t *testing.T) {
	b := newBackend(t, mock.New(mock.Options{TTFT: time.Millisecond, Tokens: 3}), "")
	st, err := b.Stream(context.Background(), req(true))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	n := 0
	for {
		ev, err := st.Next()
		if err != nil {
			t.Fatal(err)
		}
		if ev.Done {
			break
		}
		n++
	}
	if n != 5 { // 3 tokens + final + usage
		t.Fatalf("events = %d, want 5", n)
	}
}

func TestErrorClassification(t *testing.T) {
	m := mock.New(mock.Options{TTFT: time.Millisecond, Tokens: 3})
	b := newBackend(t, m, "")
	cases := map[mock.Mode]ports.UpstreamKind{
		mock.Error500:      ports.KindUnavailable,
		mock.Refuse:        ports.KindUnavailable,
		mock.ContextTooBig: ports.KindClient,
	}
	for mode, kind := range cases {
		m.SetMode(mode, 0)
		_, err := b.Stream(context.Background(), req(true))
		ue, ok := ports.AsUpstream(err)
		if !ok || ue.Kind != kind {
			t.Errorf("%s: err = %v, want kind %d", mode, err, kind)
		}
	}
	m.SetMode(mock.ContextTooBig, 0)
	_, err := b.Chat(context.Background(), req(false))
	if ue, _ := ports.AsUpstream(err); ue == nil || ue.Status != 400 || len(ue.Body) == 0 {
		t.Errorf("4xx must carry status and body: %v", err)
	}
}

func TestMidStreamCutIsReported(t *testing.T) {
	m := mock.New(mock.Options{TTFT: time.Millisecond, Tokens: 10, Mode: mock.DropAfterK, K: 2})
	b := newBackend(t, m, "")
	st, err := b.Stream(context.Background(), req(true))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var last error
	for i := 0; i < 10 && last == nil; i++ {
		_, last = st.Next()
	}
	ue, ok := ports.AsUpstream(last)
	if !ok || ue.Kind != ports.KindMidStream {
		t.Fatalf("err = %v", last)
	}
}

func TestCancelReachesBackend(t *testing.T) {
	m := mock.New(mock.Options{TTFT: time.Millisecond, Tokens: 1000, TokenDelay: 5 * time.Millisecond})
	b := newBackend(t, m, "")
	ctx, cancel := context.WithCancel(context.Background())
	st, err := b.Stream(ctx, req(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Next(); err != nil {
		t.Fatal(err)
	}
	cancel()
	st.Close()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if m.Stats().Cancelled == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("mock did not see the disconnect within 1 s (AC-3): %+v", m.Stats())
}

func TestNonStreamUsageParsed(t *testing.T) {
	b := newBackend(t, mock.New(mock.Options{TTFT: time.Millisecond, Tokens: 4}), "")
	resp, err := b.Chat(context.Background(), req(false))
	if err != nil || resp.Usage == nil || resp.Usage.CompletionTokens != 4 {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	var ue *ports.UpstreamError
	if errors.As(err, &ue) {
		t.Fatal("unexpected upstream error")
	}
}
