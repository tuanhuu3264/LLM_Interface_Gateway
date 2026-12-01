package ports

import (
	"context"
	"errors"
	"fmt"
)

// ChatMessage is one chat turn as sent by the client.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatRequest is a validated chat completion request. Body is the client's
// JSON object exactly as received, so parameters the gateway does not know
// (temperature, top_p, tools, ...) reach the backend untouched; the upstream
// adapter rewrites only the fields the gateway decides (model, stream,
// max_tokens, stream_options) in a single pass over these bytes.
type ChatRequest struct {
	Model     string
	Messages  []ChatMessage
	Stream    bool
	MaxTokens int
	// ClientWantsUsage is true when the client asked for stream_options.include_usage.
	// The gateway always asks the backend for usage, but only forwards the usage
	// chunk to clients that asked for it (PC-4).
	ClientWantsUsage bool
	// Body is the original request body (a JSON object). Read-only: it is
	// shared with the HTTP layer and may be sent to several backends on retry.
	Body []byte
}

// Usage is the token accounting of one request.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ChatResponse is a complete non-streaming backend answer.
type ChatResponse struct {
	Body []byte
	// Usage is nil when the backend did not report usage.
	Usage *Usage
}

// StreamEvent is one parsed server-sent event from the backend.
type StreamEvent struct {
	// Data is the payload after "data: ". Done is true for the [DONE] sentinel,
	// in which case Data is empty.
	Data []byte
	Done bool
}

// EventStream is a pull-based view of a backend stream. Next returns io.EOF
// after the last event. Close must unblock a pending Next and release the
// connection; it is safe to call more than once.
type EventStream interface {
	Next() (StreamEvent, error)
	Close() error
}

// Backend is one inference server (Ollama, vLLM, the mock, ...).
type Backend interface {
	Name() string
	// Chat performs a non-streaming completion.
	Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error)
	// Stream opens a streaming completion. It returns once the backend has
	// answered with a 2xx status; chunks are read through the EventStream.
	Stream(ctx context.Context, req ChatRequest) (EventStream, error)
}

// UpstreamKind classifies a backend failure so the router can decide whether
// retrying on another backend is safe.
type UpstreamKind int

const (
	// KindUnavailable is a refused connection, timeout or 5xx before the first
	// byte was sent to the client. Retryable on another backend (T-07).
	KindUnavailable UpstreamKind = iota + 1
	// KindClient is a 4xx answer from the backend. It is passed to the client
	// (sanitised) and is not counted against the backend's health.
	KindClient
	// KindMidStream is a failure after the stream already started.
	KindMidStream
)

// UpstreamError is the typed error returned by Backend implementations.
type UpstreamError struct {
	Kind   UpstreamKind
	Status int    // HTTP status when known
	Body   []byte // backend error body, only for KindClient
	Err    error
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("upstream error kind=%d status=%d: %v", e.Kind, e.Status, e.Err)
}

func (e *UpstreamError) Unwrap() error { return e.Err }

// AsUpstream extracts an *UpstreamError from err.
func AsUpstream(err error) (*UpstreamError, bool) {
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return ue, true
	}
	return nil, false
}
