// Package upstream is the HTTP adapter that talks to one inference backend.
//
// Security rule (S-5): the upstream request is built from scratch. Nothing is
// copied from the client's request headers, so the tenant's Authorization key,
// Idempotency-Key and cookies can never reach a backend. The only credential
// sent is the backend's own key from configuration.
package upstream

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// maxEventBytes bounds one SSE line so a misbehaving backend cannot make the
// gateway buffer without limit.
const maxEventBytes = 1 << 20

// maxBodyBytes bounds a non-stream answer.
const maxBodyBytes = 16 << 20

// Options configure a Backend.
type Options struct {
	Name    string
	BaseURL string
	// APIKey is the gateway's credential for this backend (may be empty).
	APIKey string
	// UpstreamModel maps the public model name to the backend's name.
	UpstreamModel map[string]string
	// InjectIncludeUsage asks the backend for usage in streams (decision D3).
	InjectIncludeUsage bool
	DialTimeout        time.Duration
	MaxIdlePerHost     int
	IdleConnTimeout    time.Duration
	ResponseTimeout    time.Duration
	// WrapTransport lets the caller add tracing; nil keeps the plain transport.
	WrapTransport func(http.RoundTripper) http.RoundTripper
}

// Backend implements ports.Backend over HTTP/1.1.
type Backend struct {
	opt    Options
	client *http.Client
}

var _ ports.Backend = (*Backend)(nil)

// New builds a backend adapter.
func New(o Options) *Backend {
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: o.DialTimeout}).DialContext,
		MaxIdleConnsPerHost:   o.MaxIdlePerHost,
		MaxIdleConns:          o.MaxIdlePerHost * 4,
		IdleConnTimeout:       o.IdleConnTimeout,
		ResponseHeaderTimeout: o.ResponseTimeout,
		// An empty non-nil map turns HTTP/2 off: the backends speak HTTP/1.1
		// and one connection per stream keeps head-of-line blocking away.
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
		ForceAttemptHTTP2: false,
	}
	var rt http.RoundTripper = tr
	if o.WrapTransport != nil {
		rt = o.WrapTransport(rt)
	}
	return &Backend{opt: o, client: &http.Client{Transport: rt}}
}

// Name returns the configured backend name.
func (b *Backend) Name() string { return b.opt.Name }

// buildRequest creates the upstream request from an allowlist of headers.
func (b *Backend) buildRequest(ctx context.Context, req ports.ChatRequest) (*http.Request, error) {
	model := req.Model
	if m, ok := b.opt.UpstreamModel[req.Model]; ok && m != "" {
		model = m
	}
	modelJSON, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	// The fields the gateway decides; everything else in the client's body is
	// copied byte for byte (see rewriteTopLevel).
	set := []member{
		{"model", modelJSON},
		{"stream", []byte(strconv.FormatBool(req.Stream))},
	}
	if req.MaxTokens > 0 {
		// The value the gateway validated or defaulted (and, from M2, reserves
		// quota for), so the backend never generates more than that.
		set = append(set, member{"max_tokens", strconv.AppendInt(nil, int64(req.MaxTokens), 10)})
	}
	if req.Stream && b.opt.InjectIncludeUsage {
		// The gateway always wants the usage chunk (billing must not depend on
		// what the client asked); it strips it again for clients that did not ask.
		set = append(set, member{"stream_options", []byte(`{"include_usage":true}`)})
	}
	src := req.Body
	if len(src) == 0 {
		src = []byte("{}")
	}
	body, err := rewriteTopLevel(src, set)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(b.opt.BaseURL, "/")+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// Allowlist: exactly these headers and no others.
	r.Header.Set("Content-Type", "application/json")
	if req.Stream {
		r.Header.Set("Accept", "text/event-stream")
	} else {
		r.Header.Set("Accept", "application/json")
	}
	if b.opt.APIKey != "" {
		r.Header.Set("Authorization", "Bearer "+b.opt.APIKey)
	}
	// traceparent/tracestate are added by the tracing transport (see obs).
	return r, nil
}

// classify turns a transport failure or bad status into a typed error.
func classify(resp *http.Response, err error) error {
	if err != nil {
		return &ports.UpstreamError{Kind: ports.KindUnavailable, Err: err}
	}
	if resp.StatusCode >= 500 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return &ports.UpstreamError{Kind: ports.KindUnavailable, Status: resp.StatusCode,
			Err: fmt.Errorf("backend answered %d", resp.StatusCode)}
	}
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return &ports.UpstreamError{Kind: ports.KindClient, Status: resp.StatusCode, Body: body,
			Err: fmt.Errorf("backend rejected the request with %d", resp.StatusCode)}
	}
	return nil
}

// Chat performs a non-streaming completion.
func (b *Backend) Chat(ctx context.Context, req ports.ChatRequest) (*ports.ChatResponse, error) {
	r, err := b.buildRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	resp, err := b.client.Do(r)
	if cerr := classify(resp, err); cerr != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, cerr
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, &ports.UpstreamError{Kind: ports.KindUnavailable, Err: err}
	}
	var parsed struct {
		Usage *ports.Usage `json:"usage"`
	}
	_ = json.Unmarshal(body, &parsed)
	return &ports.ChatResponse{Body: body, Usage: parsed.Usage}, nil
}

// Stream opens a streaming completion.
func (b *Backend) Stream(ctx context.Context, req ports.ChatRequest) (ports.EventStream, error) {
	// A cancel func lets Close stop a Next that is blocked on the network.
	ctx, cancel := context.WithCancel(ctx)
	r, err := b.buildRequest(ctx, req)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := b.client.Do(r)
	if cerr := classify(resp, err); cerr != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		cancel()
		return nil, cerr
	}
	sc := bufio.NewReaderSize(resp.Body, 16<<10)
	return &stream{body: resp.Body, r: sc, cancel: cancel}, nil
}

type stream struct {
	body   io.ReadCloser
	r      *bufio.Reader
	cancel context.CancelFunc
}

// Next reads the next "data:" event. Comment lines, blank lines and fields
// other than data are skipped. Only single-line data events are supported,
// which is what OpenAI-compatible servers send.
func (s *stream) Next() (ports.StreamEvent, error) {
	for {
		line, err := readLine(s.r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				// The backend closed without [DONE]: the stream was cut.
				return ports.StreamEvent{}, &ports.UpstreamError{Kind: ports.KindMidStream, Err: io.ErrUnexpectedEOF}
			}
			return ports.StreamEvent{}, &ports.UpstreamError{Kind: ports.KindMidStream, Err: err}
		}
		data, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue
		}
		data = bytes.TrimPrefix(data, []byte(" "))
		if string(data) == "[DONE]" {
			return ports.StreamEvent{Done: true}, nil
		}
		return ports.StreamEvent{Data: data}, nil
	}
}

// readLine reads one line without the line terminator, refusing lines longer
// than maxEventBytes.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, chunk...)
		if len(line) > maxEventBytes {
			return nil, errors.New("SSE line too long")
		}
		if !isPrefix {
			return line, nil
		}
	}
}

// Close cancels the upstream request and releases the connection.
func (s *stream) Close() error {
	s.cancel()
	return s.body.Close()
}
