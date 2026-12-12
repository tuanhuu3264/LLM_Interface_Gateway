package ports

import (
	"context"
	"fmt"
	"time"
)

const DefaultHardCapPermille = 1100

type PlanLimits struct {
	QuotaTokens     int    
	HardCapPermille int    // hard cap in permille of QuotaTokens (1100 = 110%)
	LimitRPS        int    // sustained requests per second
	Burst           int    // token-bucket burst size for LimitRPS
	LimitTPM        int    // tokens per minute; 0 means no limit
	Period          string // quota period, "month"
}

// RateDecision is the answer of Limiter.CheckRate.
type RateDecision struct {
	Allowed    bool
	RetryAfter time.Duration // how long to wait when Allowed is false
}

type ReserveRequest struct {
	TenantID  string
	RequestID string
	Plan      PlanLimits
	Tokens    int      
	Now       time.Time 
}

type Reservation struct {
	ID        string
	Tokens    int
	Period    string 
	ExpiresAt time.Time
}

// QuotaState is the tenant's quota position after a reservation. When Known is
// false (noop limiter, degraded mode) the numbers are meaningless and the
// caller must not emit quota headers.
type QuotaState struct {
	Used    int
	Limit   int
	Overage int
	Known   bool
}

// Settlement splits the settled tokens into the part inside the quota and the
// part above it (PC-6).
type Settlement struct {
	Period        string
	WithinTokens  int
	OverageTokens int
}

// Limiter is the rate and quota gate (decisions D18, D19, D20, D23). M1 ships
// the noop; M2 brings the Redis implementation in internal/limiter.
type Limiter interface {
	// CheckRequest is the M1 per-request gate that internal/httpapi still calls.
	//
	// Deprecated: replaced by CheckRate; the method goes away when chat.go
	// moves to the v2 calls (T-29).
	CheckRequest(ctx context.Context, tenantID string) error
	// CheckRate applies the requests-per-second limit of the plan.
	CheckRate(ctx context.Context, tenantID string, plan PlanLimits) (RateDecision, error)
	// Reserve holds tokens before the backend is called. It fails with
	// *QuotaReservationError or *QuotaHardCapError when the hold does not fit.
	Reserve(ctx context.Context, req ReserveRequest) (Reservation, QuotaState, error)
	// Settle replaces the hold by the tokens really used and ends at end.
	Settle(ctx context.Context, r Reservation, actualTokens int, end time.Time) (Settlement, error)
	// Release gives a hold back without charging anything.
	Release(ctx context.Context, r Reservation) error
}

// RateLimitedError says the request was over the rate limit.
type RateLimitedError struct {
	RetryAfter time.Duration
}

// Error implements error.
func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("rate limited, retry after %s", e.RetryAfter)
}

// QuotaReservationError says the reservation does not fit in what is left of
// the quota, although the hard cap is not reached yet.
type QuotaReservationError struct {
	Remaining int // tokens still available below the hard cap
}

// Error implements error.
func (e *QuotaReservationError) Error() string {
	return fmt.Sprintf("quota reservation does not fit, %d tokens remaining", e.Remaining)
}

// QuotaHardCapError says the tenant reached the hard cap (BR-15).
type QuotaHardCapError struct {
	RetryAfter time.Duration // time until the next period starts
}

// Error implements error.
func (e *QuotaHardCapError) Error() string {
	return fmt.Sprintf("quota hard cap reached, retry after %s", e.RetryAfter)
}
