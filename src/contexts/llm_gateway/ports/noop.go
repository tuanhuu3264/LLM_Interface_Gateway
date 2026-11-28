package ports

import "context"

// NoopLimiter admits everything. It is the default until M2 (config key
// features.limiter.impl = noop).
type NoopLimiter struct{}

// CheckRequest always allows the request.
func (NoopLimiter) CheckRequest(context.Context, string) error { return nil }

// Reserve returns an empty reservation.
func (NoopLimiter) Reserve(_ context.Context, _ string, tokens int) (Reservation, error) {
	return Reservation{Tokens: tokens}, nil
}

// Refund does nothing.
func (NoopLimiter) Refund(context.Context, Reservation, int) error { return nil }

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
