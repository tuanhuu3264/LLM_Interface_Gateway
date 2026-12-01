// Package app is the exported facade of the llm_gateway context. cmd/gateway
// lives outside src/contexts/llm_gateway and so cannot import its internal/
// packages (Go's internal rule); it calls this package instead.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"

	"llm-inference-gateway/src/contexts/llm_gateway/config"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/admission"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/breaker"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/httpapi"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/obs"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/platform"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/router"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/singlebackend"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/tokenize"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/upstream"
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// App is a wired gateway: API listener, ops listener, tracing.
type App struct {
	cfg    *config.Config
	log    *slog.Logger
	api    *http.Server
	ops    *http.Server
	apiLn  net.Listener
	opsLn  net.Listener
	tpStop func(context.Context) error
	ready  atomic.Bool
}

// New wires the gateway from a validated config. It does not listen yet.
func New(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*App, error) {
	tp, tpStop, err := obs.InitTracing(ctx, cfg.Otel)
	if err != nil {
		return nil, fmt.Errorf("tracing: %w", err)
	}
	metrics := obs.NewMetrics()

	router, err := buildRouter(cfg, tp, metrics.Registry)
	if err != nil {
		_ = tpStop(ctx)
		return nil, err
	}
	counter, err := buildCounter(cfg, logger)
	if err != nil {
		_ = tpStop(ctx)
		return nil, err
	}

	adm := admission.New(cfg.Admission.MaxInflight, 0)
	adm.OnInflight = func(n int) { metrics.Inflight.Set(float64(n)) }
	adm.OnReject = metrics.RejectedOverloaded.Inc

	srv, err := httpapi.New(httpapi.Deps{
		Cfg: cfg, Router: router, Admission: adm,
		Limiter: ports.NoopLimiter{}, Store: ports.NoopStartRecordStore{}, Counter: counter,
		IDs: platform.UUIDv7{}, Clock: platform.SystemClock{}, Metrics: metrics, Logger: logger,
	})
	if err != nil {
		_ = tpStop(ctx)
		return nil, err
	}

	a := &App{cfg: cfg, log: logger, tpStop: tpStop}
	a.api = &http.Server{
		Handler:           obs.WrapHandler(srv.APIHandler(), tp),
		ReadHeaderTimeout: cfg.Server.ReadHeaderTimeout,
		IdleTimeout:       cfg.Server.IdleTimeout,
		MaxHeaderBytes:    64 << 10,
		// No WriteTimeout on purpose: streams last minutes. The relay sets a
		// write deadline per write instead.
	}
	a.ops = &http.Server{
		Handler:           srv.OpsHandler(a.ready.Load),
		ReadHeaderTimeout: cfg.Server.ReadHeaderTimeout,
		IdleTimeout:       cfg.Server.IdleTimeout,
		MaxHeaderBytes:    16 << 10,
	}
	return a, nil
}

// buildRouter wires the router chosen by features.router_impl:
//   - owner: the T-07 router over every backend of each model, guarded by the
//     T-08 circuit breaker (breaker.enabled, default true). Their metrics are
//     registered on reg, the registry served at /metrics.
//   - single: the M1 placeholder (first backend only, no health tracking).
func buildRouter(cfg *config.Config, tp trace.TracerProvider, reg prometheus.Registerer) (ports.Router, error) {
	upstreamModel := map[string]string{}
	for _, m := range cfg.Models {
		upstreamModel[m.Name] = m.UpstreamName
	}
	backends := map[string]ports.Backend{}
	for _, b := range cfg.Backends {
		backends[b.Name] = upstream.New(upstream.Options{
			Name: b.Name, BaseURL: b.BaseURL, APIKey: os.Getenv(b.APIKeyEnv), // empty env name gives an empty key
			UpstreamModel:      upstreamModel,
			InjectIncludeUsage: true,
			DialTimeout:        cfg.Upstream.DialTimeout, MaxIdlePerHost: cfg.Upstream.MaxIdlePerHost,
			IdleConnTimeout: cfg.Upstream.IdleConnTimeout, ResponseTimeout: cfg.Upstream.ResponseTimeout,
			WrapTransport: func(rt http.RoundTripper) http.RoundTripper { return obs.WrapTransport(rt, tp) },
		})
	}
	if cfg.Features.Router == "owner" {
		clock := platform.SystemClock{}
		pools := map[string][]ports.Backend{}
		for _, m := range cfg.Models {
			for _, name := range m.Backends {
				pools[m.Name] = append(pools[m.Name], backends[name])
			}
		}
		rc := router.Config{Pools: pools, Clock: clock, Registerer: reg}
		// Assign only when enabled: a nil *breaker.Breaker stored in the
		// interface would not be nil and would panic instead of allowing all.
		if cfg.Breaker.IsEnabled() {
			rc.Breaker = breaker.New(breaker.BreakerConfig{
				Clock: clock, OpenFor: cfg.Breaker.OpenFor,
				MaxProbes: cfg.Breaker.MaxProbes, FailThreshold: cfg.Breaker.FailThreshold,
				Registerer: reg,
			})
		}
		return router.New(rc), nil
	}

	byModel := map[string]ports.Backend{}
	for _, m := range cfg.Models {
		// PLACEHOLDER: only the first backend of each model is used.
		byModel[m.Name] = backends[m.Backends[0]]
	}
	return singlebackend.New(byModel), nil
}

func buildCounter(cfg *config.Config, logger *slog.Logger) (ports.TokenCounter, error) {
	switch cfg.Usage.Fallback {
	case "tokenizer":
		if cfg.Usage.TokenizerPath == "" {
			logger.Warn("usage.fallback is tokenizer but usage.tokenizer_path is empty: token counting is off")
			return ports.NoopTokenCounter{}, nil
		}
		t, err := tokenize.LoadFile(cfg.Usage.TokenizerPath)
		if err != nil {
			return nil, fmt.Errorf("load tokenizer: %w", err)
		}
		return tokenize.Counter{T: t}, nil
	case "sidecar":
		logger.Warn("usage.fallback sidecar is not implemented in M1: token counting is off")
	}
	return ports.NoopTokenCounter{}, nil
}

// Start opens both listeners and serves in the background.
func (a *App) Start() error {
	var err error
	if a.apiLn, err = net.Listen("tcp", a.cfg.Server.ListenAddr); err != nil {
		return fmt.Errorf("listen api: %w", err)
	}
	if a.opsLn, err = net.Listen("tcp", a.cfg.Server.OpsAddr); err != nil {
		_ = a.apiLn.Close()
		return fmt.Errorf("listen ops: %w", err)
	}
	serve := func(s *http.Server, ln net.Listener, name string) {
		if err := s.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log.Error("server stopped", "listener", name, "err", err)
		}
	}
	go serve(a.api, a.apiLn, "api")
	go serve(a.ops, a.opsLn, "ops")
	a.ready.Store(true)
	a.log.Info("gateway started", "api", a.apiLn.Addr().String(), "ops", a.opsLn.Addr().String())
	return nil
}

// APIAddr is the address the API listener is bound to.
func (a *App) APIAddr() string { return a.apiLn.Addr().String() }

// OpsAddr is the address the ops listener is bound to.
func (a *App) OpsAddr() string { return a.opsLn.Addr().String() }

// Shutdown stops accepting, lets running requests finish until ctx ends, then
// closes whatever is left.
func (a *App) Shutdown(ctx context.Context) error {
	a.ready.Store(false) // /readyz turns 503 so a load balancer stops sending traffic
	err := a.api.Shutdown(ctx)
	if err != nil {
		_ = a.api.Close()
	}
	_ = a.ops.Shutdown(ctx)
	if terr := a.tpStop(ctx); terr != nil && err == nil {
		err = terr
	}
	return err
}

// Run loads the config, serves until ctx is cancelled, then drains.
func Run(ctx context.Context, configPath string, logger *slog.Logger) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	a, err := New(ctx, cfg, logger)
	if err != nil {
		return err
	}
	if err := a.Start(); err != nil {
		return err
	}
	<-ctx.Done()
	logger.Info("shutting down", "drain", cfg.Server.DrainTimeout.String())
	drain, cancel := context.WithTimeout(context.Background(), cfg.Server.DrainTimeout)
	defer cancel()
	return a.Shutdown(drain)
}

// NewLogger returns the gateway's JSON logger.
func NewLogger(w io.Writer) *slog.Logger { return obs.NewLogger(w) }
