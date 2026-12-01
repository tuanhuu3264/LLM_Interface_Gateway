// Command mockbackend runs a deterministic OpenAI-compatible backend with
// fault injection, used by the gateway tests and benchmarks.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"llm-inference-gateway/cmd/mockbackend/mock"
)

func main() {
	var (
		listen  = flag.String("listen", "127.0.0.1:9001", "public API address")
		admin   = flag.String("admin-listen", "127.0.0.1:9101", "admin address; keep it on loopback or an internal network")
		models  = flag.String("models", "qwen2.5-0.5b", "comma separated model names")
		ttft    = flag.Duration("ttft", 50*time.Millisecond, "time to first token")
		tokens  = flag.Int("tokens", 20, "completion tokens per answer")
		delay   = flag.Duration("token-delay", 0, "delay between tokens")
		mode    = flag.String("mode", "healthy", "healthy|refuse|error500|drop_after_k|no_usage|context_length|silence_at_k")
		k       = flag.Int("k", 5, "token index for drop_after_k and silence_at_k")
		silence = flag.Duration("silence", 90*time.Second, "pause length for silence_at_k")
		health  = flag.String("healthcheck", "", "GET this URL and exit 0 on a 2xx answer (container healthcheck; the image has no curl)")
	)
	flag.Parse()

	if *health != "" {
		c := &http.Client{Timeout: 3 * time.Second}
		resp, err := c.Get(*health) // #nosec G107 -- URL comes from the container's own healthcheck definition
		if err != nil || resp.StatusCode/100 != 2 {
			os.Exit(1)
		}
		_ = resp.Body.Close()
		return
	}

	srv := mock.New(mock.Options{
		Models: strings.Split(*models, ","), TTFT: *ttft, Tokens: *tokens, TokenDelay: *delay,
		Mode: mock.Mode(*mode), K: *k, SilenceFor: *silence,
	})
	api := &http.Server{Addr: *listen, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	adm := &http.Server{Addr: *admin, Handler: srv.AdminHandler(), ReadHeaderTimeout: 5 * time.Second}

	for _, s := range []*http.Server{api, adm} {
		go func() {
			if err := s.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				slog.Error("listen failed", "addr", s.Addr, "err", err)
				os.Exit(1)
			}
		}()
	}
	slog.Info("mock backend up", "api", *listen, "admin", *admin, "mode", *mode)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = api.Shutdown(shutdown)
	_ = adm.Shutdown(shutdown)
}
