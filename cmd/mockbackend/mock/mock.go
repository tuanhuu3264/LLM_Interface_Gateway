// Package mock is a deterministic OpenAI-compatible backend with fault
// injection. It lives under cmd/mockbackend (not under src/) so both the
// mockbackend binary and the gateway's tests can use it; Go's internal rule
// would stop cmd/ from importing src/contexts/llm_gateway/internal.
package mock

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Mode selects the failure behaviour.
type Mode string

// Supported modes.
const (
	Healthy       Mode = "healthy"
	Refuse        Mode = "refuse"         // drop the connection without an HTTP answer
	Error500      Mode = "error500"       // 500 before the first byte
	DropAfterK    Mode = "drop_after_k"   // cut the stream after K tokens
	NoUsage       Mode = "no_usage"       // never report usage
	ContextTooBig Mode = "context_length" // 400 context_length_exceeded
	SilenceAtK    Mode = "silence_at_k"   // pause SilenceFor before token K
)

// Options are the tunable parameters. All zero values are replaced by defaults.
type Options struct {
	Models       []string
	TTFT         time.Duration // delay before the first chunk (default 50 ms)
	Tokens       int           // completion tokens per answer (default 20)
	TokenDelay   time.Duration // delay between tokens (default 0)
	K            int           // token index for DropAfterK and SilenceAtK
	SilenceFor   time.Duration // pause length for SilenceAtK (default 90 s)
	Mode         Mode
	RecordHeader bool // keep the headers of the last chat request (for tests)
}

// Stats counts what the mock saw.
type Stats struct {
	Requests  int64 `json:"requests"`
	Streams   int64 `json:"streams"`
	Cancelled int64 `json:"cancelled"` // streams whose client went away
}

// Server is the mock backend.
type Server struct {
	opt     Options
	mu      sync.RWMutex
	mode    Mode
	k       int
	headers http.Header

	requests, streams, cancelled atomic.Int64
}

// New creates a mock with defaults applied.
func New(o Options) *Server {
	if len(o.Models) == 0 {
		o.Models = []string{"qwen2.5-0.5b"}
	}
	if o.TTFT == 0 {
		o.TTFT = 50 * time.Millisecond
	}
	if o.Tokens == 0 {
		o.Tokens = 20
	}
	if o.SilenceFor == 0 {
		o.SilenceFor = 90 * time.Second
	}
	if o.Mode == "" {
		o.Mode = Healthy
	}
	return &Server{opt: o, mode: o.Mode, k: o.K}
}

// Handler serves the public API: /v1/chat/completions and /v1/models.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.chat)
	mux.HandleFunc("GET /v1/models", s.models)
	return mux
}

// AdminHandler serves /admin/stats, /admin/mode and /admin/last_headers. Bind
// it to a loopback or internal-network address only.
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/stats", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(s.Stats())
	})
	mux.HandleFunc("POST /admin/mode", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Mode Mode `json:"mode"`
			K    int  `json:"k"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		s.SetMode(in.Mode, in.K)
	})
	mux.HandleFunc("GET /admin/last_headers", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		_ = json.NewEncoder(w).Encode(s.headers)
	})
	return mux
}

// Stats returns the counters.
func (s *Server) Stats() Stats {
	return Stats{Requests: s.requests.Load(), Streams: s.streams.Load(), Cancelled: s.cancelled.Load()}
}

// SetMode switches the failure mode at run time.
func (s *Server) SetMode(m Mode, k int) {
	s.mu.Lock()
	s.mode, s.k = m, k
	s.mu.Unlock()
}

// LastHeaders returns the headers of the last chat request (needs RecordHeader).
func (s *Server) LastHeaders() http.Header {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.headers.Clone()
}

func (s *Server) models(w http.ResponseWriter, _ *http.Request) {
	type m struct {
		ID     string `json:"id"`
		Object string `json:"object"`
	}
	out := struct {
		Object string `json:"object"`
		Data   []m    `json:"data"`
	}{Object: "list"}
	for _, id := range s.opt.Models {
		out.Data = append(out.Data, m{ID: id, Object: "model"})
	}
	_ = json.NewEncoder(w).Encode(out)
}

type chatIn struct {
	Model         string `json:"model"`
	Stream        bool   `json:"stream"`
	MaxTokens     int    `json:"max_tokens"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	Messages []struct {
		Content any `json:"content"`
	} `json:"messages"`
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	s.mu.Lock()
	mode, k := s.mode, s.k
	if s.opt.RecordHeader {
		s.headers = r.Header.Clone()
	}
	s.mu.Unlock()

	var in chatIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil {
		writeErr(w, 400, "invalid_request_error", "invalid_request", "bad JSON")
		return
	}

	switch mode {
	case Refuse:
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
		return
	case Error500:
		writeErr(w, 500, "server_error", "internal_error", "injected failure")
		return
	case ContextTooBig:
		writeErr(w, 400, "invalid_request_error", "context_length_exceeded", "prompt is too long")
		return
	}

	promptTokens := 0
	for _, m := range in.Messages {
		if s, ok := m.Content.(string); ok {
			promptTokens += len(strings.Fields(s))
		}
	}
	n := s.opt.Tokens
	if in.MaxTokens > 0 && in.MaxTokens < n {
		n = in.MaxTokens
	}
	usage := map[string]int{"prompt_tokens": promptTokens, "completion_tokens": n, "total_tokens": promptTokens + n}
	wantUsage := mode != NoUsage

	if !in.Stream {
		if !sleepCtx(r, s.opt.TTFT+time.Duration(n)*s.opt.TokenDelay) {
			return
		}
		var sb strings.Builder
		for i := 0; i < n; i++ {
			sb.WriteString(tokenText(i))
		}
		resp := map[string]any{
			"id": "chatcmpl-mock", "object": "chat.completion", "model": in.Model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
				"message": map[string]string{"role": "assistant", "content": sb.String()}}},
		}
		if wantUsage {
			resp["usage"] = usage
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	s.streams.Add(1)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	bw := bufio.NewWriter(w)
	emit := func(payload string) bool {
		if _, err := bw.WriteString("data: " + payload + "\n\n"); err != nil {
			return false
		}
		if bw.Flush() != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	if !sleepCtx(r, s.opt.TTFT) {
		s.cancelled.Add(1)
		return
	}
	includeUsage := in.StreamOptions != nil && in.StreamOptions.IncludeUsage
	for i := 0; i < n; i++ {
		if mode == DropAfterK && i == k {
			if hj, ok := w.(http.Hijacker); ok {
				// Flushed chunks are already on the wire; closing the raw
				// connection ends the stream without the terminating chunk.
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
			return
		}
		if mode == SilenceAtK && i == k {
			if !sleepCtx(r, s.opt.SilenceFor) {
				s.cancelled.Add(1)
				return
			}
		}
		chunk := fmt.Sprintf(`{"id":"chatcmpl-mock","object":"chat.completion.chunk","model":%q,"x_tb":%d,`+
			`"choices":[{"index":0,"delta":{"content":%q},"finish_reason":null}]%s}`,
			in.Model, time.Now().UnixNano(), tokenText(i), usageNull(includeUsage))
		if !emit(chunk) {
			s.cancelled.Add(1)
			return
		}
		if s.opt.TokenDelay > 0 && !sleepCtx(r, s.opt.TokenDelay) {
			s.cancelled.Add(1)
			return
		}
	}
	final := fmt.Sprintf(`{"id":"chatcmpl-mock","object":"chat.completion.chunk","model":%q,"x_tb":%d,`+
		`"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]%s}`, in.Model, time.Now().UnixNano(), usageNull(includeUsage))
	if !emit(final) {
		s.cancelled.Add(1)
		return
	}
	if includeUsage && wantUsage {
		u, _ := json.Marshal(usage)
		if !emit(fmt.Sprintf(`{"id":"chatcmpl-mock","object":"chat.completion.chunk","model":%q,"x_tb":%d,"choices":[],"usage":%s}`,
			in.Model, time.Now().UnixNano(), u)) {
			s.cancelled.Add(1)
			return
		}
	}
	emit("[DONE]")
}

func usageNull(include bool) string {
	if include {
		return `,"usage":null`
	}
	return ""
}

// tokenText is deterministic: the same index always yields the same text.
func tokenText(i int) string { return fmt.Sprintf("tok%d ", i) }

// sleepCtx waits for d or until the client goes away. It reports false when
// the client is gone.
func sleepCtx(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return r.Context().Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.Context().Done():
		return false
	}
}

func writeErr(w http.ResponseWriter, status int, typ, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg, "type": typ, "code": code}})
}
