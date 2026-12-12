package ports

import (
	"context"
	"time"
)

type UsageEvent struct {
	Version          int       `json:"version"` // always 1
	TenantID         string    `json:"tenant_id"`
	IdempotencyKey   string    `json:"idempotency_key,omitempty"`
	KeySource        string    `json:"key_source,omitempty"` // "client" or "generated"
	RequestID        string    `json:"request_id"`
	Kind             string    `json:"kind"` // "chat", "cache_hit", "adjustment", ...
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	WithinTokens     int       `json:"within_tokens"`  // part inside the quota (PC-6)
	OverageTokens    int       `json:"overage_tokens"` // part above the quota (PC-6)
	Interrupted      bool      `json:"interrupted"`    // stream cut mid-way
	Period           string    `json:"period"`         // e.g. "2026-11"
	CacheRatio       float64   `json:"cache_ratio"`    // M4
	SavedTokens      int       `json:"saved_tokens"`   // M4
	Operator         string    `json:"operator,omitempty"`
	Reason           string    `json:"reason,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// ClaimResult tells the caller what to do with an idempotency key.
type ClaimResult int

const (
	// ClaimNew means this request owns the key and must run.
	ClaimNew ClaimResult = iota
	// ClaimReplayed means an identical request already finished (409 idempotency_replayed).
	ClaimReplayed
	// ClaimInProgress means another request holds the key (409 idempotency_in_progress).
	ClaimInProgress
	// ClaimReused means the key was used with a different body (422 idempotency_key_reuse).
	ClaimReused
)

// StartRecord is the "bản ghi bắt đầu" written before the backend is called (PC-5).
type StartRecord struct {
	RequestID      string
	TenantID       string
	IdempotencyKey string
	BodyHash       [32]byte
	Model          string
}

// StartRecordStore persists the request lifecycle (decision D6/A). M1 ships a
// noop; M3 brings the Postgres implementation.
type StartRecordStore interface {
	Claim(ctx context.Context, rec StartRecord) (ClaimResult, error)
	MarkRejected(ctx context.Context, requestID, reason string) error
	MarkFailedBeforeTokens(ctx context.Context, requestID, reason string) error
	// CompleteWithOutbox finishes the request and writes the usage event into the
	// outbox in one transaction. It runs before [DONE] is sent to the client.
	CompleteWithOutbox(ctx context.Context, requestID string, ev UsageEvent) error
}
