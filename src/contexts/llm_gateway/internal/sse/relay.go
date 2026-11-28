// Package sse relays a backend event stream to the client without batching:
// every event is written and flushed as soon as it arrives.
package sse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/apierror"
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// maxCollectedText caps the completion text kept for the token-count
// fallback, so a very long answer cannot grow memory without limit.
const maxCollectedText = 1 << 20

// Options control one relay.
type Options struct {
	KeepaliveInterval time.Duration
	WriteTimeout      time.Duration
	// ClientWantsUsage forwards the backend's usage chunk to the client (PC-4).
	// Usage is always captured for billing, whatever this says.
	ClientWantsUsage bool
	// CollectText keeps the generated text so the caller can count tokens when
	// the backend sent no usage.
	CollectText bool
	// OnFirstEvent is called when the first backend event arrives (TTFT metric).
	OnFirstEvent func()
	// OnKeepalive is called after each keep-alive comment (metrics).
	OnKeepalive func()
	// OnComplete runs once, before "[DONE]" is written. M3 writes the usage
	// event to the outbox here. If it returns an error the client receives a
	// ledger_unavailable error event and no "[DONE]".
	OnComplete func(Result) error
}

// Result tells the caller how the stream ended.
type Result struct {
	// Usage is what the backend reported; nil when it reported nothing.
	Usage *ports.Usage
	// Text is the generated text (only when CollectText was set), capped.
	Text string
	// Interrupted: the stream ended without [DONE] (backend died, timeout, ledger error).
	Interrupted bool
	// ClientGone: the client disconnected.
	ClientGone bool
	// BeforeFirstByte: the backend failed before anything was sent to the
	// client. Nothing was written, so the caller may retry or send a normal
	// HTTP error.
	BeforeFirstByte bool
	// Err is the cause when the stream did not finish normally.
	Err error
}

type item struct {
	ev  ports.StreamEvent
	err error
}

// chunk is the small part of an OpenAI chunk the relay looks at.
type chunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *ports.Usage `json:"usage"`
}

// Relay copies events from st to w. It owns st and closes it.
func Relay(ctx context.Context, w http.ResponseWriter, st ports.EventStream, o Options) Result {
	rc := http.NewResponseController(w)
	items := make(chan item)
	stop := make(chan struct{})
	readerDone := make(chan struct{})

	// A separate goroutine reads the backend so the select below can also
	// react to the keep-alive timer and to the client going away.
	go func() {
		defer close(readerDone)
		for {
			ev, err := st.Next()
			select {
			case items <- item{ev, err}:
			case <-stop:
				return
			}
			if err != nil || ev.Done {
				return
			}
		}
	}()
	defer func() {
		close(stop)
		_ = st.Close() // cancels the upstream request: this is how a client disconnect reaches the backend
		<-readerDone
	}()

	// Wait for the first event before writing any header: while nothing has been
	// sent, an error can still become a normal HTTP error or a retry.
	var first item
	select {
	case first = <-items:
	case <-ctx.Done():
		return Result{BeforeFirstByte: true, Err: ctx.Err()}
	}
	if first.err != nil {
		return Result{BeforeFirstByte: true, Err: first.err}
	}
	if o.OnFirstEvent != nil {
		o.OnFirstEvent()
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no") // ask reverse proxies not to buffer
	w.WriteHeader(http.StatusOK)

	var res Result
	var text bytes.Buffer
	var buf []byte
	write := func(parts ...string) error {
		buf = buf[:0]
		for _, p := range parts {
			buf = append(buf, p...)
		}
		// A fresh deadline per write: a client that stops reading cannot hold
		// the goroutine for longer than WriteTimeout.
		_ = rc.SetWriteDeadline(time.Now().Add(o.WriteTimeout))
		if _, err := w.Write(buf); err != nil {
			return err
		}
		return rc.Flush()
	}
	fail := func(err error) Result {
		res.ClientGone = true
		res.Interrupted = true
		res.Err = err
		finish(&o, res)
		return res
	}
	if err := rc.Flush(); err != nil {
		return fail(err)
	}

	timer := time.NewTimer(o.KeepaliveInterval)
	defer timer.Stop()

	cur := first
	for {
		if cur.err != nil {
			// Backend failed after the first byte: exactly one error event, then close.
			res.Interrupted = true
			res.Err = cur.err
			finish(&o, res) // bill what was generated
			_ = write("data: ", string(apierror.StreamEventData(apierror.StreamInterrupted, "upstream failed")), "\n\n")
			return res
		}
		if cur.ev.Done {
			if o.OnComplete != nil {
				if err := o.OnComplete(res); err != nil {
					res.Interrupted = true
					res.Err = err
					_ = write("data: ", string(apierror.StreamEventData(apierror.LedgerUnavailable, "usage not recorded")), "\n\n")
					return res
				}
			}
			if err := write("data: [DONE]\n\n"); err != nil {
				res.ClientGone = true
				res.Err = err
			}
			return res
		}

		forward := true
		data := cur.ev.Data
		// Parse only when needed: usage chunks carry a non-null "usage" object,
		// and text is collected only for the token-count fallback.
		hasUsage := mayCarryUsage(data)
		if hasUsage || o.CollectText {
			var c chunk
			if json.Unmarshal(data, &c) == nil {
				if c.Usage != nil {
					res.Usage = c.Usage
					// PC-4: the usage chunk is for clients that asked for it.
					if len(c.Choices) == 0 && !o.ClientWantsUsage {
						forward = false
					}
				}
				if o.CollectText {
					for _, ch := range c.Choices {
						if text.Len() < maxCollectedText {
							text.WriteString(ch.Delta.Content)
						}
					}
				}
			}
		}
		if forward {
			if err := write("data: ", string(data), "\n\n"); err != nil {
				res.Text = text.String()
				return fail(err)
			}
		}
		res.Text = text.String()

		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(o.KeepaliveInterval)

		// Wait for the next event, sending a keep-alive comment on silence.
		for {
			select {
			case cur = <-items:
			case <-timer.C:
				if err := write(": ping\n\n"); err != nil {
					return fail(err)
				}
				if o.OnKeepalive != nil {
					o.OnKeepalive()
				}
				timer.Reset(o.KeepaliveInterval)
				continue
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					// Maximum stream duration reached: tell the client, then close.
					res.Interrupted = true
					res.Err = ctx.Err()
					finish(&o, res)
					_ = write("data: ", string(apierror.StreamEventData(apierror.StreamInterrupted, "stream time limit reached")), "\n\n")
					return res
				}
				return fail(ctx.Err())
			}
			break
		}
	}
}

// mayCarryUsage is a cheap pre-check: a chunk can only hold usage if it names
// the field with something other than null (backends differ on whitespace).
func mayCarryUsage(data []byte) bool {
	return bytes.Contains(data, []byte(`"usage"`)) &&
		!bytes.Contains(data, []byte(`"usage":null`)) &&
		!bytes.Contains(data, []byte(`"usage": null`))
}

// finish reports an interrupted stream to OnComplete. Its error is ignored:
// the stream is already broken and the client gets the stream_interrupted event.
func finish(o *Options, res Result) {
	if o.OnComplete != nil {
		_ = o.OnComplete(res)
	}
}
