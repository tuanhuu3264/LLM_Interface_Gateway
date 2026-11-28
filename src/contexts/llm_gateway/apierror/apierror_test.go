package apierror

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTable(t *testing.T) {
	cases := []struct {
		code      Code
		status    int
		typ       string
		retryAfte string // expected Retry-After header ("" = absent)
		withRetry time.Duration
	}{
		{InvalidAPIKey, 401, "invalid_request_error", "", 0},
		{SubscriptionExpired, 403, "permission_error", "", 0},
		{InvalidRequest, 400, "invalid_request_error", "", 0},
		{ModelNotFound, 404, "invalid_request_error", "", 0},
		{RequestTooLarge, 413, "invalid_request_error", "", 0},
		{RateLimitExceeded, 429, "rate_limit_error", "7", 7 * time.Second},
		{QuotaReservationExceeded, 429, "rate_limit_error", "", 5 * time.Second},
		{QuotaHardCapExceeded, 429, "rate_limit_error", "60", time.Minute},
		{IdempotencyReplayed, 409, "invalid_request_error", "", 0},
		{IdempotencyInProgress, 409, "invalid_request_error", "", 0},
		{IdempotencyKeyReuse, 422, "invalid_request_error", "", 0},
		{Overloaded, 503, "server_error", "1", 0},
		{LedgerUnavailable, 503, "server_error", "1", 0},
		{UpstreamUnavailable, 503, "server_error", "2", 2 * time.Second},
		{Internal, 500, "server_error", "", 0},
	}
	for _, c := range cases {
		t.Run(string(c.code), func(t *testing.T) {
			rec := httptest.NewRecorder()
			Write(rec, &Error{Code: c.code, Message: "m", RetryAfter: c.withRetry})
			if rec.Code != c.status {
				t.Errorf("status = %d, want %d", rec.Code, c.status)
			}
			if got := rec.Header().Get("Retry-After"); got != c.retryAfte {
				t.Errorf("Retry-After = %q, want %q", got, c.retryAfte)
			}
			var b struct {
				Error struct{ Type, Code, Message string }
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
				t.Fatal(err)
			}
			if b.Error.Type != c.typ || b.Error.Code != string(c.code) {
				t.Errorf("body = %+v", b.Error)
			}
		})
	}
}

func TestInvalidNamesField(t *testing.T) {
	rec := httptest.NewRecorder()
	Write(rec, Invalid("messages", "messages is required"))
	if !strings.Contains(rec.Body.String(), `"param":"messages"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestPassthroughKeepsOnlyShortFields(t *testing.T) {
	long := strings.Repeat("x", 2000)
	in := `{"error":{"message":"` + long + `","type":"invalid_request_error","code":"context_length_exceeded","stack":"secret"}}`
	rec := httptest.NewRecorder()
	WritePassthrough(rec, 400, []byte(in))
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatal("passthrough leaked an extra field")
	}
	if rec.Body.Len() > 700 {
		t.Fatalf("message not truncated: %d bytes", rec.Body.Len())
	}
	if !strings.Contains(rec.Body.String(), "context_length_exceeded") {
		t.Fatal("code lost")
	}
}
