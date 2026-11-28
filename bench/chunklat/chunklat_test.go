package chunklat

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"llm-inference-gateway/cmd/mockbackend/mock"
)

func TestPercentile(t *testing.T) {
	s := []int64{5, 1, 4, 2, 3, 10, 9, 8, 7, 6}
	if got := Percentile(s, 50); got != 5 {
		t.Errorf("p50 = %v", got)
	}
	if got := Percentile(s, 99); got != 10 {
		t.Errorf("p99 = %v", got)
	}
	if got := Percentile(nil, 99); got != 0 {
		t.Errorf("empty = %v", got)
	}
}

func TestRunAgainstMock(t *testing.T) {
	srv := httptest.NewServer(mock.New(mock.Options{TTFT: time.Millisecond, Tokens: 5}).Handler())
	defer srv.Close()
	res, err := Run(context.Background(), Config{URL: srv.URL, Model: "m", Streams: 10, Concurrency: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 0 || len(res.LatenciesNs) != 10*6 { // 5 tokens + final chunk per stream
		t.Fatalf("failed=%d samples=%d", res.Failed, len(res.LatenciesNs))
	}
	if _, err := Run(context.Background(), Config{}); err == nil {
		t.Error("zero config must fail")
	}
}
