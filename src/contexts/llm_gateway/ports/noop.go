package ports

import (
	"context"
	"time"
)

// NoopLimiter admits everything. It is the default (features.limiter_impl =
// noop); it reports QuotaState.Known = false so no quota headers are sent.
type NoopLimiter struct{}

// CheckRequest always allows the request.
func (NoopLimiter) CheckRequest(context.Context, string) error { return nil }

// CheckRate always allows the request.
func (NoopLimiter) CheckRate(context.Context, string, PlanLimits) (RateDecision, error) {
	return RateDecision{Allowed: true}, nil
}

// Reserve returns a reservation that holds nothing.
func (NoopLimiter) Reserve(_ context.Context, req ReserveRequest) (Reservation, QuotaState, error) {
	return Reservation{ID: req.RequestID, Tokens: req.Tokens, Period: req.Now.UTC().Format("2006-01")}, QuotaState{}, nil
}

// Settle charges everything inside the quota.
func (NoopLimiter) Settle(_ context.Context, r Reservation, actualTokens int, end time.Time) (Settlement, error) {
	period := r.Period
	if period == "" {
		period = end.UTC().Format("2006-01")
	}
	return Settlement{Period: period, WithinTokens: actualTokens}, nil
}

// Release does nothing.
func (NoopLimiter) Release(context.Context, Reservation) error { return nil }

// NoopStartRecordStore records nothing and treats every key as new. It is the
// default until M3 (features.store.impl = noop).
type NoopStartRecordStore struct{}

// Claim always returns ClaimNew.
func (NoopStartRecordStore) Claim(context.Context, StartRecord) (ClaimResult, error) {
	return ClaimNew, nil
}

// MarkRejected does nothing.
func (NoopStartRecordStore) MarkRejected(context.Context, string, string) error { return nil }

// MarkFailedBeforeTokens does nothing.
func (NoopStartRecordStore) MarkFailedBeforeTokens(context.Context, string, string) error {
	return nil
}

// CompleteWithOutbox does nothing.
func (NoopStartRecordStore) CompleteWithOutbox(context.Context, string, UsageEvent) error {
	return nil
}

// NoopTokenCounter is used when usage.fallback is "off": it reports that it
// cannot count, so the caller leaves usage empty.
type NoopTokenCounter struct{}

// CountPrompt reports ErrNotImplemented.
func (NoopTokenCounter) CountPrompt(string, []ChatMessage) (int, error) {
	return 0, ErrNotImplemented
}

// CountText reports ErrNotImplemented.
func (NoopTokenCounter) CountText(string, string) (int, error) { return 0, ErrNotImplemented }
