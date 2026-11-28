// Command chunklat measures chunk delivery delay (client receive - backend
// timestamp) through a gateway or straight against a mock backend.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"llm-inference-gateway/bench/chunklat"
)

func main() {
	var cfg chunklat.Config
	flag.StringVar(&cfg.URL, "url", "http://127.0.0.1:8080", "base URL of the gateway (or of the mock backend)")
	flag.StringVar(&cfg.APIKey, "key", os.Getenv("GATEWAY_API_KEY"), "API key (default: $GATEWAY_API_KEY)")
	flag.StringVar(&cfg.Model, "model", "qwen2.5-0.5b", "model name")
	flag.IntVar(&cfg.Streams, "streams", 1000, "total streams")
	flag.IntVar(&cfg.Concurrency, "concurrency", 200, "concurrent streams")
	out := flag.String("out", "", "write the raw samples to this JSON file")
	flag.Parse()

	res, err := chunklat.Run(context.Background(), cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "chunklat:", err)
		os.Exit(1)
	}
	fmt.Printf("streams=%d failed=%d chunks=%d\n", res.Streams, res.Failed, len(res.LatenciesNs))
	for _, p := range []float64{50, 90, 99, 99.9} {
		fmt.Printf("p%v = %v\n", p, chunklat.Percentile(res.LatenciesNs, p).Round(10*time.Microsecond))
	}
	if *out != "" {
		b, _ := json.Marshal(res)
		if err := os.WriteFile(*out, b, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "chunklat:", err)
			os.Exit(1)
		}
	}
}
