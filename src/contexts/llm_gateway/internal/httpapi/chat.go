package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/apierror"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/idem"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/sse"
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// maxAttempts is one try plus one retry on another backend (T-07 decides which
// backend; the retry is allowed only before the first byte reached the client).
const maxAttempts = 2

// chat handles POST /v1/chat/completions (D6 steps 5 onwards).
func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	ri := info(r.Context())
	cfg := s.d.Cfg

	// Read the body (already capped by bodyLimit).
	body, err := io.ReadAll(r.Body)
	if err == nil {
		// Clear the read deadline: left set, it would make the server's
		// disconnect detection fire in the middle of a long stream.
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	}
	// On error the deadline stays as it is: net/http drains the unread body
	// before it sends the error response, and that drain must also be bounded
	// or a stalled client would hold the request open.
	if err != nil {
		switch {
		case isBodyTooLarge(err):
			apierror.Write(w, apierror.New(apierror.RequestTooLarge, "request body is too large"))
		case isTimeout(err):
			apierror.Write(w, apierror.Invalid("", "request body was not received in time"))
		default:
			apierror.Write(w, apierror.Invalid("", "could not read the request body"))
		}
		return
	}

	// Parse and validate (D6), then look the model up.
	req, aerr := parseChat(body, func(model string) int {
		if m, ok := cfg.ModelByName(model); ok {
			return m.DefaultMaxTokens
		}
		return 0
	})
	if aerr != nil {
		apierror.Write(w, aerr)
		return
	}
	ri.stream = req.Stream

	idemKey := r.Header.Get("Idempotency-Key")
	if _, present := r.Header["Idempotency-Key"]; present {
		if err := idem.ValidateKey(idemKey); err != nil {
			apierror.Write(w, apierror.Invalid("Idempotency-Key", err.Error()))
			return
		}
	}
	if _, ok := cfg.ModelByName(req.Model); !ok {
		apierror.Write(w, apierror.New(apierror.ModelNotFound, "the model "+req.Model+" does not exist"))
		return
	}

	// Hook points for M2 (limiter) and M3 (start record). Both are noop in M1.
	if err := s.d.Limiter.CheckRequest(r.Context(), ri.tenant); err != nil {
		apierror.Write(w, &apierror.Error{Code: apierror.RateLimitExceeded, Message: "rate limit exceeded", RetryAfter: time.Second})
		return
	}
	rec := ports.StartRecord{RequestID: ri.id, TenantID: ri.tenant, IdempotencyKey: idemKey, Model: req.Model}
	if idemKey != "" {
		if h, err := idem.BodyHash(body); err == nil {
			rec.BodyHash = h
		}
	}
	switch res, err := s.d.Store.Claim(r.Context(), rec); {
	case err != nil:
		apierror.Write(w, apierror.New(apierror.LedgerUnavailable, "request could not be recorded; retry shortly"))
		return
	case res == ports.ClaimReplayed:
		apierror.Write(w, apierror.New(apierror.IdempotencyReplayed, "this Idempotency-Key was already used by an identical request"))
		return
	case res == ports.ClaimInProgress:
		apierror.Write(w, apierror.New(apierror.IdempotencyInProgress, "a request with this Idempotency-Key is still running"))
		return
	case res == ports.ClaimReused:
		apierror.Write(w, apierror.New(apierror.IdempotencyKeyReuse, "this Idempotency-Key was used with a different request body"))
		return
	}

	// Backpressure: refuse at once instead of queueing (AC-8).
	release, ok := s.d.Admission.TryAcquire()
	if !ok {
		_ = s.d.Store.MarkRejected(r.Context(), ri.id, "overloaded")
		apierror.Write(w, apierror.New(apierror.Overloaded, "the gateway is overloaded; retry shortly"))
		return
	}
	defer release()

	if req.Stream {
		s.stream(w, r, ri, req)
	} else {
		s.nonStream(w, r, ri, req)
	}
}

// writeUpstreamError maps a backend failure to the client response.
func (s *Server) writeUpstreamError(w http.ResponseWriter, err error) {
	if ue, ok := ports.AsUpstream(err); ok && ue.Kind == ports.KindClient {
		apierror.WritePassthrough(w, ue.Status, ue.Body)
		return
	}
	apierror.Write(w, &apierror.Error{
		Code: apierror.UpstreamUnavailable, Message: "no backend is available for this model",
		RetryAfter: s.d.Cfg.Server.UpstreamRetryAfter,
	})
}

func (s *Server) nonStream(w http.ResponseWriter, r *http.Request, ri *reqInfo, req ports.ChatRequest) {
	var lastErr error
	var exclude []string
	for attempt := 0; attempt < maxAttempts; attempt++ {
		b, err := s.d.Router.Pick(r.Context(), req.Model, exclude...)
		if err != nil {
			if lastErr == nil {
				lastErr = err
			}
			break
		}
		start := time.Now()
		resp, err := b.Chat(r.Context(), req)
		s.d.Router.Report(b.Name(), ports.Outcome{Err: countable(err), Latency: time.Since(start)})
		if err == nil {
			s.writeChatResponse(w, ri, req, resp)
			return
		}
		lastErr = err
		if ue, ok := ports.AsUpstream(err); !ok || ue.Kind != ports.KindUnavailable {
			break
		}
		exclude = append(exclude, b.Name())
	}
	_ = s.d.Store.MarkFailedBeforeTokens(r.Context(), ri.id, "upstream")
	s.writeUpstreamError(w, lastErr)
}

// countable returns err only when it should count against the backend's health
// (a 4xx the client caused does not).
func countable(err error) error {
	if ue, ok := ports.AsUpstream(err); ok && ue.Kind == ports.KindClient {
		return nil
	}
	return err
}

func (s *Server) writeChatResponse(w http.ResponseWriter, ri *reqInfo, req ports.ChatRequest, resp *ports.ChatResponse) {
	usage, known := s.finalUsage(req, resp.Usage, completionTextOf(resp.Body))
	out := resp.Body
	if resp.Usage == nil && known {
		// The backend sent no usage: add the gateway's own count to the body.
		var m map[string]json.RawMessage
		if json.Unmarshal(resp.Body, &m) == nil {
			m["usage"], _ = json.Marshal(usage)
			if b, err := json.Marshal(m); err == nil {
				out = b
			}
		}
	}
	if err := s.d.Store.CompleteWithOutbox(context.Background(), ri.id, s.usageEvent(ri, usage, false)); err != nil {
		apierror.Write(w, apierror.New(apierror.LedgerUnavailable, "usage could not be recorded; retry shortly"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request, ri *reqInfo, req ports.ChatRequest) {
	cfg := s.d.Cfg
	ctx, cancel := context.WithTimeout(r.Context(), cfg.Stream.MaxDuration)
	defer cancel()

	var lastErr error
	var exclude []string
	for attempt := 0; attempt < maxAttempts; attempt++ {
		b, err := s.d.Router.Pick(ctx, req.Model, exclude...)
		if err != nil {
			if lastErr == nil {
				lastErr = err
			}
			break
		}
		start := time.Now()
		st, err := b.Stream(ctx, req)
		if err != nil {
			s.d.Router.Report(b.Name(), ports.Outcome{Err: countable(err), Latency: time.Since(start)})
			lastErr = err
			if ue, ok := ports.AsUpstream(err); !ok || ue.Kind != ports.KindUnavailable {
				break
			}
			exclude = append(exclude, b.Name())
			continue
		}

		res := sse.Relay(ctx, w, st, sse.Options{
			KeepaliveInterval: cfg.Stream.KeepaliveInterval,
			WriteTimeout:      cfg.Stream.WriteTimeout,
			ClientWantsUsage:  req.ClientWantsUsage,
			CollectText:       true,
			OnFirstEvent:      func() { s.d.Metrics.UpstreamTTFT.Observe(time.Since(start).Seconds()) },
			OnKeepalive:       s.d.Metrics.KeepaliveSent.Inc,
			// The usage event is recorded before [DONE] is sent (M3 writes the
			// outbox here). Interrupted streams are billed for what was generated.
			OnComplete: func(res sse.Result) error {
				usage, _ := s.finalUsage(req, res.Usage, res.Text)
				return s.d.Store.CompleteWithOutbox(context.Background(), ri.id, s.usageEvent(ri, usage, res.Interrupted || res.ClientGone))
			},
		})
		if res.BeforeFirstByte {
			// Nothing reached the client yet, so a retry or a plain HTTP error is still possible.
			s.d.Router.Report(b.Name(), ports.Outcome{Err: countable(res.Err), Latency: time.Since(start)})
			lastErr = res.Err
			if ue, ok := ports.AsUpstream(res.Err); ok && ue.Kind != ports.KindUnavailable && ue.Kind != ports.KindMidStream {
				break
			}
			if ctx.Err() != nil {
				break
			}
			exclude = append(exclude, b.Name())
			continue
		}
		s.d.Router.Report(b.Name(), ports.Outcome{Latency: time.Since(start)})
		if res.Interrupted && !res.ClientGone {
			s.d.Metrics.StreamInterrupted.Inc()
		}
		return
	}
	_ = s.d.Store.MarkFailedBeforeTokens(r.Context(), ri.id, "upstream")
	s.writeUpstreamError(w, lastErr)
}

// finalUsage returns the backend's usage when it sent one, else the gateway's
// own count (AC-41b). known is false when neither is available.
func (s *Server) finalUsage(req ports.ChatRequest, reported *ports.Usage, completion string) (ports.Usage, bool) {
	if reported != nil {
		return *reported, true
	}
	p, err1 := s.d.Counter.CountPrompt(req.Model, req.Messages)
	c, err2 := s.d.Counter.CountText(req.Model, completion)
	if err1 != nil || err2 != nil {
		return ports.Usage{}, false
	}
	return ports.Usage{PromptTokens: p, CompletionTokens: c, TotalTokens: p + c}, true
}

func (s *Server) usageEvent(ri *reqInfo, u ports.Usage, interrupted bool) ports.UsageEvent {
	now := s.d.Clock.Now().UTC()
	return ports.UsageEvent{
		Version: 1, TenantID: ri.tenant, RequestID: ri.id, Kind: "chat",
		PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens,
		WithinTokens: u.TotalTokens, Interrupted: interrupted,
		Period: now.Format("2006-01"), CreatedAt: now,
	}
}

// completionTextOf pulls the answer text out of a non-stream body for counting.
func completionTextOf(body []byte) string {
	var v struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &v) != nil || len(v.Choices) == 0 {
		return ""
	}
	return v.Choices[0].Message.Content
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
