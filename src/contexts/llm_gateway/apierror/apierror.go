// Package apierror holds the BR-17 error table and writes OpenAI-style error
// bodies: {"error":{"message","type","code"}}.
package apierror

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

// Code is the machine readable error.code of a response.
type Code string

// Error codes of BR-17, reviewed and approved by the owner on 2026-12-01.
//
// Beyond the BR-17 text, the owner also approved:
//   - overloaded and ledger_unavailable carry a fixed Retry-After of 1 s;
//     upstream_unavailable takes it from server.upstream_retry_after (PC-3).
//   - three extra codes: context_length_exceeded (400, a backend 400 passed
//     through), internal_error (500, safety net) and stream_interrupted (sent
//     as an SSE event mid-stream; the 502 in the table is nominal).
//   - error.type values in OpenAI style; SDKs pick the exception class from
//     the HTTP status, not from type.
//
// Still to come (M2/M3): remaining_tokens in the quota_reservation_exceeded
// body and the x-quota-* headers on successful responses.
const (
	InvalidAPIKey            Code = "invalid_api_key"
	SubscriptionExpired      Code = "subscription_expired"
	InvalidRequest           Code = "invalid_request"
	ModelNotFound            Code = "model_not_found"
	RequestTooLarge          Code = "request_too_large"
	ContextLengthExceeded    Code = "context_length_exceeded"
	RateLimitExceeded        Code = "rate_limit_exceeded"
	QuotaReservationExceeded Code = "quota_reservation_exceeded"
	QuotaHardCapExceeded     Code = "quota_hard_cap_exceeded"
	IdempotencyReplayed      Code = "idempotency_replayed"
	IdempotencyInProgress    Code = "idempotency_in_progress"
	IdempotencyKeyReuse      Code = "idempotency_key_reuse"
	Overloaded               Code = "overloaded"
	LedgerUnavailable        Code = "ledger_unavailable"
	UpstreamUnavailable      Code = "upstream_unavailable"
	StreamInterrupted        Code = "stream_interrupted"
	Internal                 Code = "internal_error"
)

// RetryPolicy says whether a response carries Retry-After.
type RetryPolicy int

const (
	// RetryNever means the response has no Retry-After header.
	RetryNever RetryPolicy = iota
	// RetryFixed means Retry-After is the fixed value in Spec.RetrySeconds.
	RetryFixed
	// RetryConfigured means Retry-After comes from configuration (PC-3).
	RetryConfigured
	// RetryCaller means the caller computes it (for example seconds to the next period).
	RetryCaller
)

// Spec is one row of the BR-17 table.
type Spec struct {
	Status       int
	Type         string
	Retry        RetryPolicy
	RetrySeconds int // only for RetryFixed
}

// Table is the BR-17 table: error code to HTTP status, error.type and
// Retry-After policy.
var Table = map[Code]Spec{
	InvalidAPIKey:            {Status: 401, Type: "invalid_request_error"},
	SubscriptionExpired:      {Status: 403, Type: "permission_error"},
	InvalidRequest:           {Status: 400, Type: "invalid_request_error"},
	ModelNotFound:            {Status: 404, Type: "invalid_request_error"},
	RequestTooLarge:          {Status: 413, Type: "invalid_request_error"},
	ContextLengthExceeded:    {Status: 400, Type: "invalid_request_error"},
	RateLimitExceeded:        {Status: 429, Type: "rate_limit_error", Retry: RetryCaller},
	QuotaReservationExceeded: {Status: 429, Type: "rate_limit_error"},
	QuotaHardCapExceeded:     {Status: 429, Type: "rate_limit_error", Retry: RetryCaller},
	IdempotencyReplayed:      {Status: 409, Type: "invalid_request_error"},
	IdempotencyInProgress:    {Status: 409, Type: "invalid_request_error"},
	IdempotencyKeyReuse:      {Status: 422, Type: "invalid_request_error"},
	Overloaded:               {Status: 503, Type: "server_error", Retry: RetryFixed, RetrySeconds: 1},
	LedgerUnavailable:        {Status: 503, Type: "server_error", Retry: RetryFixed, RetrySeconds: 1},
	UpstreamUnavailable:      {Status: 503, Type: "server_error", Retry: RetryConfigured},
	StreamInterrupted:        {Status: 502, Type: "server_error"},
	Internal:                 {Status: 500, Type: "server_error"},
}

// Error is a typed API error.
type Error struct {
	Code    Code
	Message string
	// Param names the offending request field for invalid_request.
	Param string
	// RetryAfter overrides the table for RetryConfigured and RetryCaller codes.
	RetryAfter time.Duration
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// New builds an Error.
func New(code Code, message string) *Error { return &Error{Code: code, Message: message} }

// Invalid builds a 400 invalid_request naming the bad field.
func Invalid(param, message string) *Error {
	return &Error{Code: InvalidRequest, Message: message, Param: param}
}

type body struct {
	Error detail `json:"error"`
}

type detail struct {
	Message string  `json:"message"`
	Type    string  `json:"type"`
	Code    string  `json:"code"`
	Param   *string `json:"param,omitempty"`
}

// StreamEventData returns the JSON payload of an SSE error event (mid-stream
// failure); the same shape as an HTTP error body.
func StreamEventData(code Code, message string) []byte {
	spec, ok := Table[code]
	if !ok {
		spec = Table[Internal]
	}
	b, _ := json.Marshal(body{Error: detail{Message: message, Type: spec.Type, Code: string(code)}})
	return b
}

// RetryAfterSeconds returns the Retry-After value for e, or 0 for none.
func RetryAfterSeconds(e *Error) int {
	spec, ok := Table[e.Code]
	if !ok {
		return 0
	}
	switch spec.Retry {
	case RetryFixed:
		return spec.RetrySeconds
	case RetryConfigured, RetryCaller:
		if e.RetryAfter > 0 {
			return int((e.RetryAfter + time.Second - 1) / time.Second)
		}
	}
	return 0
}

// Write sends e as an HTTP response. The caller sets x-request-id beforehand.
func Write(w http.ResponseWriter, e *Error) {
	spec, ok := Table[e.Code]
	if !ok {
		spec = Table[Internal]
		e = &Error{Code: Internal, Message: e.Message}
	}
	d := detail{Message: e.Message, Type: spec.Type, Code: string(e.Code)}
	if e.Param != "" {
		p := e.Param
		d.Param = &p
	}
	if secs := RetryAfterSeconds(e); secs > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(spec.Status)
	_ = json.NewEncoder(w).Encode(body{Error: d})
}

// maxPassthroughMessage bounds how much of a backend error message is relayed.
const maxPassthroughMessage = 512

// WritePassthrough relays a backend 4xx answer in OpenAI format but keeps only
// type, code and a short message, so nothing else from the backend (stack
// traces, internal hostnames, echoed credentials) reaches the tenant (S-5).
func WritePassthrough(w http.ResponseWriter, status int, upstreamBody []byte) {
	var in body
	d := detail{Message: "backend rejected the request", Type: "invalid_request_error", Code: "backend_error"}
	if json.Unmarshal(upstreamBody, &in) == nil && in.Error.Message != "" {
		d = in.Error
		d.Param = nil
	}
	if len(d.Message) > maxPassthroughMessage {
		d.Message = d.Message[:maxPassthroughMessage]
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body{Error: d})
}
