package mock

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func post(t *testing.T, url, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(url+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

const streamBody = `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hello there"}]}`

func readSSE(t *testing.T, r io.Reader) (data []string) {
	t.Helper()
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data: ") {
			data = append(data, strings.TrimPrefix(line, "data: "))
		}
	}
	return data
}

func TestHealthyStream(t *testing.T) {
	s := httptest.NewServer(New(Options{TTFT: time.Millisecond, Tokens: 5}).Handler())
	defer s.Close()
	resp := post(t, s.URL, streamBody)
	defer resp.Body.Close()
	ev := readSSE(t, resp.Body)
	// 5 tokens + final chunk + usage chunk + [DONE]
	if len(ev) != 8 || ev[len(ev)-1] != "[DONE]" {
		t.Fatalf("events = %d: %v", len(ev), ev)
	}
	if !strings.Contains(ev[0], `"x_tb":`) {
		t.Fatalf("chunk has no x_tb: %s", ev[0])
	}
	var u struct {
		Usage struct {
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(ev[6]), &u); err != nil || u.Usage.CompletionTokens != 5 {
		t.Fatalf("usage chunk = %s (%v)", ev[6], err)
	}
}

func TestStreamWithoutIncludeUsageHasNoUsageChunk(t *testing.T) {
	s := httptest.NewServer(New(Options{TTFT: time.Millisecond, Tokens: 3}).Handler())
	defer s.Close()
	resp := post(t, s.URL, `{"model":"m","stream":true,"messages":[]}`)
	defer resp.Body.Close()
	for _, e := range readSSE(t, resp.Body) {
		if strings.Contains(e, `"usage"`) {
			t.Fatalf("unexpected usage: %s", e)
		}
	}
}

func TestNonStreamAndNoUsageMode(t *testing.T) {
	m := New(Options{TTFT: time.Millisecond, Tokens: 4})
	s := httptest.NewServer(m.Handler())
	defer s.Close()
	for mode, wantUsage := range map[Mode]bool{Healthy: true, NoUsage: false} {
		m.SetMode(mode, 0)
		resp := post(t, s.URL, `{"model":"m","messages":[{"role":"user","content":"a b c"}]}`)
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if _, has := out["usage"]; has != wantUsage {
			t.Errorf("mode %s: usage present = %v, want %v", mode, has, wantUsage)
		}
	}
}

func TestFailureModes(t *testing.T) {
	m := New(Options{TTFT: time.Millisecond, Tokens: 10})
	s := httptest.NewServer(m.Handler())
	defer s.Close()

	m.SetMode(Error500, 0)
	if resp := post(t, s.URL, streamBody); resp.StatusCode != 500 {
		t.Errorf("error500: status %d", resp.StatusCode)
	}
	m.SetMode(ContextTooBig, 0)
	resp := post(t, s.URL, streamBody)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 400 || !strings.Contains(string(b), "context_length_exceeded") {
		t.Errorf("context_length: %d %s", resp.StatusCode, b)
	}
	m.SetMode(Refuse, 0)
	if _, err := http.Post(s.URL+"/v1/chat/completions", "application/json", strings.NewReader(streamBody)); err == nil {
		t.Error("refuse: expected a transport error")
	}
	m.SetMode(DropAfterK, 3)
	resp = post(t, s.URL, streamBody)
	ev := readSSE(t, resp.Body)
	resp.Body.Close()
	if len(ev) != 3 {
		t.Errorf("drop_after_k: got %d events, want 3", len(ev))
	}
}

func TestSilenceAtK(t *testing.T) {
	s := httptest.NewServer(New(Options{TTFT: time.Millisecond, Tokens: 3, Mode: SilenceAtK, K: 1, SilenceFor: 300 * time.Millisecond}).Handler())
	defer s.Close()
	start := time.Now()
	resp := post(t, s.URL, streamBody)
	defer resp.Body.Close()
	readSSE(t, resp.Body)
	if time.Since(start) < 300*time.Millisecond {
		t.Fatal("silence did not happen")
	}
}

func TestCancelledIsCounted(t *testing.T) {
	m := New(Options{TTFT: time.Millisecond, Tokens: 1000, TokenDelay: 5 * time.Millisecond})
	s := httptest.NewServer(m.Handler())
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", s.URL+"/v1/chat/completions", strings.NewReader(streamBody))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	bufio.NewReader(resp.Body).ReadString('\n')
	cancel()
	resp.Body.Close()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if m.Stats().Cancelled == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("cancelled = %d, want 1", m.Stats().Cancelled)
}

func TestAdminModeAndStats(t *testing.T) {
	m := New(Options{TTFT: time.Millisecond, Tokens: 2})
	api, adm := httptest.NewServer(m.Handler()), httptest.NewServer(m.AdminHandler())
	defer api.Close()
	defer adm.Close()
	if r, err := http.Post(adm.URL+"/admin/mode", "application/json", strings.NewReader(`{"mode":"error500"}`)); err != nil || r.StatusCode != 200 {
		t.Fatalf("set mode: %v", err)
	}
	post(t, api.URL, streamBody).Body.Close()
	r, _ := http.Get(adm.URL + "/admin/stats")
	var st Stats
	_ = json.NewDecoder(r.Body).Decode(&st)
	if st.Requests != 1 {
		t.Fatalf("stats = %+v", st)
	}
}
