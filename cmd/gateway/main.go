// Command gateway is the LLM inference gateway.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/app"
	"llm-inference-gateway/src/contexts/llm_gateway/config"
)

func main() {
	cfgPath := flag.String("config", os.Getenv("GATEWAY_CONFIG"), "path to the gateway YAML config (default: $GATEWAY_CONFIG)")
	hashKey := flag.String("hash-key", "", "print the sha256 of an API key for the tenants section, then exit")
	health := flag.String("healthcheck", "", "GET this URL and exit 0 on a 2xx answer (used by the container healthcheck: the image has no shell or curl)")
	flag.Parse()

	if *health != "" {
		os.Exit(healthcheck(*health))
	}
	if *hashKey != "" {
		fmt.Println(config.HashKey(*hashKey))
		return
	}
	if *cfgPath == "" {
		fmt.Fprintln(os.Stderr, "no config: pass -config or set GATEWAY_CONFIG")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, *cfgPath, app.NewLogger(os.Stdout)); err != nil {
		fmt.Fprintln(os.Stderr, "gateway:", err)
		os.Exit(1)
	}
}

func healthcheck(url string) int {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(url) // #nosec G107 -- URL comes from the container's own healthcheck definition
	if err != nil {
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return 1
	}
	return 0
}
