package ports_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
	"llm-inference-gateway/src/contexts/llm_gateway/ports/porttest"
)

func TestNoopLimiterContract(t *testing.T) {
	porttest.Limiter(t, ports.NoopLimiter{})
}

func TestNoopStoreContract(t *testing.T) {
	porttest.StartRecordStore(t, ports.NoopStartRecordStore{})
}

func TestNoopLimiterReportsUnknownQuota(t *testing.T) {
	_, q, err := ports.NoopLimiter{}.Reserve(context.Background(), ports.ReserveRequest{RequestID: "r", Tokens: 5})
	if err != nil || q.Known {
		t.Fatalf("noop Reserve: quota %+v, err %v; want Known=false", q, err)
	}
}

func TestScriptedLimiterContract(t *testing.T) {
	porttest.Limiter(t, porttest.NewScriptedLimiter())
}

func TestScriptedLimiterScriptsErrors(t *testing.T) {
	l := porttest.NewScriptedLimiter()
	l.Rate = ports.RateDecision{Allowed: false, RetryAfter: 2 * time.Second}
	var rl *ports.RateLimitedError
	if err := l.CheckRequest(context.Background(), "t"); !errors.As(err, &rl) || rl.RetryAfter != 2*time.Second {
		t.Fatalf("CheckRequest err = %v, want *RateLimitedError with 2s", err)
	}
	l.ReserveErr = fmt.Errorf("reserve: %w", &ports.QuotaReservationError{Remaining: 7})
	_, _, err := l.Reserve(context.Background(), ports.ReserveRequest{Tokens: 9})
	var qr *ports.QuotaReservationError
	if !errors.As(err, &qr) || qr.Remaining != 7 {
		t.Fatalf("Reserve err = %v, want wrapped *QuotaReservationError{7}", err)
	}
	l.ReserveErr = &ports.QuotaHardCapError{RetryAfter: time.Hour}
	_, _, err = l.Reserve(context.Background(), ports.ReserveRequest{})
	var hc *ports.QuotaHardCapError
	if !errors.As(err, &hc) || hc.RetryAfter != time.Hour {
		t.Fatalf("Reserve err = %v, want *QuotaHardCapError", err)
	}
	if got := len(l.Reserved()); got != 2 {
		t.Fatalf("Reserved() = %d calls, want 2", got)
	}
}
