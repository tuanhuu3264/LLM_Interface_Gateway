// Package chunklat measures how long a streamed chunk takes to reach the
// client after the backend stamped it (AC-43).
//
// The mock backend puts the unix-nano time it generated each chunk into the
// field "x_tb". The client subtracts that from its own receive time. This is
// only meaningful when the backend and the client run on the same machine, so
// they share one clock; results must record that.
package chunklat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Config describes one run.
type Config struct {
	URL         string // gateway or backend base URL, no trailing slash
	APIKey      string
	Model       string
	Streams     int // total streams to open
	Concurrency int // streams open at the same time
}

// Result holds the raw samples of a run.
type Result struct {
	// LatenciesNs is (client receive time - x_tb) in nanoseconds, one per chunk.
	LatenciesNs []int64 `json:"latencies_ns"`
	Streams     int     `json:"streams"`
	Failed      int     `json:"failed_streams"`
}

type chunk struct {
	XTB int64 `json:"x_tb"`
}

// Run opens cfg.Streams streams, cfg.Concurrency at a time.
func Run(ctx context.Context, cfg Config) (Result, error) {
	if cfg.Concurrency <= 0 || cfg.Streams <= 0 {
		return Result{}, fmt.Errorf("streams and concurrency must be positive")
	}
	body := fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"measure"}]}`, cfg.Model)
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: cfg.Concurrency, MaxConnsPerHost: cfg.Concurrency}}
	defer client.CloseIdleConnections()

	var mu sync.Mutex
	res := Result{Streams: cfg.Streams}
	jobs := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < cfg.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				samples, err := oneStream(ctx, client, cfg, body)
				mu.Lock()
				res.LatenciesNs = append(res.LatenciesNs, samples...)
				if err != nil {
					res.Failed++
				}
				mu.Unlock()
			}
		}()
	}
	for i := 0; i < cfg.Streams; i++ {
		jobs <- struct{}{}
	}
	close(jobs)
	wg.Wait()
	return res, nil
}

func oneStream(ctx context.Context, c *http.Client, cfg Config, body string) ([]int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var out []int64
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		recv := time.Now().UnixNano() // stamp as soon as the line is available
		data, ok := bytes.CutPrefix(sc.Bytes(), []byte("data: "))
		if !ok || string(data) == "[DONE]" {
			continue
		}
		var ch chunk
		if json.Unmarshal(data, &ch) == nil && ch.XTB != 0 {
			out = append(out, recv-ch.XTB)
		}
	}
	return out, sc.Err()
}

// Percentile returns the p-th percentile (0..100, nearest rank) of samples.
func Percentile(samples []int64, p float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	s := append([]int64(nil), samples...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	rank := int(float64(len(s))*p/100+0.999999) - 1
	rank = max(0, min(len(s)-1, rank))
	return time.Duration(s[rank])
}
