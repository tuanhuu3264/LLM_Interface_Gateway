package sse

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

// fakeStream is an EventStream fed by the test.
type fakeStream struct {
	ch     chan item
	closed chan struct{}
	once   sync.Once
}

func newFake() *fakeStream { return &fakeStream{ch: make(chan item, 16), closed: make(chan struct{})} }

func (f *fakeStream) push(data string) { f.ch <- item{ev: ports.StreamEvent{Data: []byte(data)}} }
func (f *fakeStream) done()            { f.ch <- item{ev: ports.StreamEvent{Done: true}} }
func (f *fakeStream) fail(k ports.UpstreamKind) {
	f.ch <- item{err: &ports.UpstreamError{Kind: k, Err: errors.New("boom")}}
}

func (f *fakeStream) Next() (ports.StreamEvent, error) {
	select {
	case it := <-f.ch:
		return it.ev, it.err
	case <-f.closed:
		return ports.StreamEvent{}, errors.New("closed")
	}
}

func (f *fakeStream) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

var opts = Options{KeepaliveInterval: time.Hour, WriteTimeout: time.Second}

const (
	tok1  = `{"choices":[{"delta":{"content":"Xin "}}],"usage":null}`
	tok2  = `{"choices":[{"delta":{"content":"chào"}}],"usage":null}`
	usage = `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
)

func TestForwardsAndStripsUsageChunk(t *testing.T) {
	for _, want := range []bool{false, true} {
		f := newFake()
		f.push(tok1)
		f.push(tok2)
		f.push(usage)
		f.done()
		rec := httptest.NewRecorder()
		o := opts
		o.ClientWantsUsage = want
		o.CollectText = true
		var order []string
		o.OnComplete = func(Result) error { order = append(order, "complete"); return nil }
		res := Relay(context.Background(), rec, f, o)

		body := rec.Body.String()
		if got := strings.Contains(body, `"usage":{`); got != want {
			t.Errorf("clientWantsUsage=%v: usage forwarded = %v", want, got)
		}
		if !strings.HasSuffix(body, "data: [DONE]\n\n") {
			t.Errorf("no [DONE]: %q", body)
		}
		if res.Usage == nil || res.Usage.TotalTokens != 5 {
			t.Errorf("usage not captured: %+v", res.Usage)
		}
		if res.Text != "Xin chào" {
			t.Errorf("text = %q", res.Text)
		}
		if len(order) != 1 || res.Interrupted {
			t.Errorf("order=%v interrupted=%v", order, res.Interrupted)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
			t.Errorf("content-type = %q", got)
		}
	}
}

func TestMidStreamFailureSendsOneErrorEventAndNoDone(t *testing.T) {
	f := newFake()
	f.push(tok1)
	f.fail(ports.KindMidStream)
	rec := httptest.NewRecorder()
	called := false
	o := opts
	o.OnComplete = func(r Result) error { called = r.Interrupted; return nil }
	res := Relay(context.Background(), rec, f, o)
	body := rec.Body.String()
	if n := strings.Count(body, "stream_interrupted"); n != 1 {
		t.Errorf("error events = %d, want 1: %q", n, body)
	}
	if strings.Contains(body, "[DONE]") {
		t.Error("[DONE] must not follow an error")
	}
	if !res.Interrupted || !called {
		t.Errorf("interrupted=%v onComplete interrupted=%v", res.Interrupted, called)
	}
}

func TestFailureBeforeFirstByteWritesNothing(t *testing.T) {
	f := newFake()
	f.fail(ports.KindUnavailable)
	rec := httptest.NewRecorder()
	res := Relay(context.Background(), rec, f, opts)
	if !res.BeforeFirstByte || rec.Body.Len() != 0 || rec.Flushed {
		t.Fatalf("before-first-byte=%v body=%q flushed=%v", res.BeforeFirstByte, rec.Body.String(), rec.Flushed)
	}
}

func TestKeepaliveDuringSilence(t *testing.T) {
	f := newFake()
	f.push(tok1)
	rec := httptest.NewRecorder()
	o := opts
	o.KeepaliveInterval = 20 * time.Millisecond
	pings := 0
	o.OnKeepalive = func() { pings++ }
	go func() {
		time.Sleep(150 * time.Millisecond)
		f.done()
	}()
	Relay(context.Background(), rec, f, o)
	if pings < 3 || !strings.Contains(rec.Body.String(), ": ping\n\n") {
		t.Fatalf("pings = %d, body %q", pings, rec.Body.String())
	}
	if !strings.HasSuffix(rec.Body.String(), "data: [DONE]\n\n") {
		t.Fatal("stream must still end with [DONE]")
	}
}

func TestClientGoneClosesUpstream(t *testing.T) {
	f := newFake()
	f.push(tok1)
	rec := httptest.NewRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	res := Relay(ctx, rec, f, opts)
	if !res.ClientGone {
		t.Fatalf("result = %+v", res)
	}
	select {
	case <-f.closed:
	case <-time.After(time.Second):
		t.Fatal("upstream stream was not closed within 1 s")
	}
}

func TestOnCompleteErrorBecomesLedgerError(t *testing.T) {
	f := newFake()
	f.push(tok1)
	f.done()
	rec := httptest.NewRecorder()
	o := opts
	o.OnComplete = func(Result) error { return errors.New("db down") }
	res := Relay(context.Background(), rec, f, o)
	body := rec.Body.String()
	if !strings.Contains(body, "ledger_unavailable") || strings.Contains(body, "[DONE]") || !res.Interrupted {
		t.Fatalf("body %q interrupted=%v", body, res.Interrupted)
	}
}

func TestMaxDurationSendsErrorEvent(t *testing.T) {
	f := newFake()
	f.push(tok1)
	rec := httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	res := Relay(ctx, rec, f, opts)
	if !res.Interrupted || !strings.Contains(rec.Body.String(), "stream_interrupted") {
		t.Fatalf("body %q res %+v", rec.Body.String(), res)
	}
}
