// Package config loads and validates the gateway YAML configuration.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the whole gateway configuration.
type Config struct {
	Server    Server    `yaml:"server"`
	Backends  []Backend `yaml:"backends"`
	Models    []Model   `yaml:"models"`
	Tenants   []Tenant  `yaml:"tenants"`
	Admission Admission `yaml:"admission"`
	Stream    Stream    `yaml:"stream"`
	Upstream  Upstream  `yaml:"upstream"`
	Breaker   Breaker   `yaml:"breaker"`
	Usage     Usage     `yaml:"usage"`
	Otel      Otel      `yaml:"otel"`
	Metrics   Metrics   `yaml:"metrics"`
	Features  Features  `yaml:"features"`
}

// Server holds listener and HTTP timeouts. The API and the operational
// endpoints (/metrics, /healthz, /readyz) use separate listeners (S-6).
type Server struct {
	ListenAddr        string        `yaml:"listen_addr"`
	OpsAddr           string        `yaml:"ops_addr"`
	MaxBodyBytes      int64         `yaml:"max_body_bytes"`
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"`
	ReadBodyTimeout   time.Duration `yaml:"read_body_timeout"` // deadline for the request body (S-7)
	IdleTimeout       time.Duration `yaml:"idle_timeout"`
	DrainTimeout      time.Duration `yaml:"drain_timeout"`
	// UpstreamRetryAfter is the Retry-After of 503 upstream_unavailable (PC-3).
	UpstreamRetryAfter time.Duration `yaml:"upstream_retry_after"`
}

// Backend is one inference server.
type Backend struct {
	Name    string `yaml:"name"`
	BaseURL string `yaml:"base_url"`
	// APIKeyEnv names the environment variable holding the credential the
	// gateway uses towards this backend. It is never the tenant's key.
	APIKeyEnv string `yaml:"api_key_env"`
}

// Model maps a public model name to backends.
type Model struct {
	Name             string   `yaml:"name"`
	Backends         []string `yaml:"backends"`
	UpstreamName     string   `yaml:"upstream_name"` // name sent to the backend; defaults to Name
	DefaultMaxTokens int      `yaml:"default_max_tokens"`
}

// Tenant is a statically configured tenant. Keys are stored as sha256 hex.
type Tenant struct {
	ID        string `yaml:"id"`
	KeySHA256 string `yaml:"key_sha256"`
}

// Admission configures backpressure.
type Admission struct {
	MaxInflight int `yaml:"max_inflight"`
}

// Stream configures SSE relaying.
type Stream struct {
	KeepaliveInterval time.Duration `yaml:"keepalive_interval"`
	MaxDuration       time.Duration `yaml:"max_duration"`
	WriteTimeout      time.Duration `yaml:"write_timeout"`
}

// Upstream configures the backend adapter.
type Upstream struct {
	InjectIncludeUsage bool          `yaml:"inject_include_usage"`
	DialTimeout        time.Duration `yaml:"dial_timeout"`
	MaxIdlePerHost     int           `yaml:"max_idle_per_host"`
	IdleConnTimeout    time.Duration `yaml:"idle_conn_timeout"`
	ResponseTimeout    time.Duration `yaml:"response_timeout"` // time to first byte
}

// Breaker configures the per-backend circuit breaker used by the owner router
// (features.router_impl = owner). See docs/adr/0001-circuit-breaker.md.
type Breaker struct {
	// Enabled is the switch of T-08 (default true). false makes the router treat
	// every backend as allowed (rollback). A pointer so "not set" means true.
	Enabled       *bool         `yaml:"enabled"`
	FailThreshold int           `yaml:"fail_threshold"` // consecutive failures that open the circuit
	OpenFor       time.Duration `yaml:"open_for"`       // time open before a probe is allowed
	MaxProbes     int           `yaml:"max_probes"`     // concurrent probes while half-open
}

// IsEnabled reports the breaker switch; unset means enabled.
func (b Breaker) IsEnabled() bool { return b.Enabled == nil || *b.Enabled }

// Usage configures the token fallback.
type Usage struct {
	Fallback      string `yaml:"fallback"`       // tokenizer | sidecar | off
	TokenizerPath string `yaml:"tokenizer_path"` // tokenizer.json, only for "tokenizer"
}

// Otel configures tracing.
type Otel struct {
	Enabled      bool    `yaml:"enabled"`
	Endpoint     string  `yaml:"endpoint"`
	Insecure     bool    `yaml:"insecure"`
	SamplerRatio float64 `yaml:"sampler_ratio"`
}

// Metrics configures Prometheus metrics.
type Metrics struct {
	Enabled bool `yaml:"enabled"`
}

// Features selects implementations of ports. Modules not built yet stay noop.
type Features struct {
	Limiter string `yaml:"limiter_impl"` // noop
	Store   string `yaml:"store_impl"`   // noop
	Router  string `yaml:"router_impl"`  // single (M1 placeholder) | owner
}

// Load reads, defaults and validates a YAML file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- path is the operator's own config flag
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return Parse(raw)
}

// Parse decodes YAML bytes, applies defaults and validates.
func Parse(raw []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	s := &c.Server
	setStr(&s.ListenAddr, "127.0.0.1:8080")
	setStr(&s.OpsAddr, "127.0.0.1:9090")
	if s.MaxBodyBytes == 0 {
		s.MaxBodyBytes = 1 << 20
	}
	setDur(&s.ReadHeaderTimeout, 5*time.Second)
	setDur(&s.ReadBodyTimeout, 10*time.Second)
	setDur(&s.IdleTimeout, 120*time.Second)
	setDur(&s.DrainTimeout, 30*time.Second)
	setDur(&s.UpstreamRetryAfter, 2*time.Second)
	if c.Admission.MaxInflight == 0 {
		c.Admission.MaxInflight = 4096
	}
	setDur(&c.Stream.KeepaliveInterval, 15*time.Second)
	setDur(&c.Stream.MaxDuration, 15*time.Minute)
	setDur(&c.Stream.WriteTimeout, 30*time.Second)
	setDur(&c.Upstream.DialTimeout, time.Second)
	setDur(&c.Upstream.IdleConnTimeout, 90*time.Second)
	setDur(&c.Upstream.ResponseTimeout, 60*time.Second)
	if c.Upstream.MaxIdlePerHost == 0 {
		c.Upstream.MaxIdlePerHost = 512
	}
	if c.Breaker.FailThreshold == 0 {
		c.Breaker.FailThreshold = 5
	}
	setDur(&c.Breaker.OpenFor, 10*time.Second)
	if c.Breaker.MaxProbes == 0 {
		c.Breaker.MaxProbes = 1
	}
	setStr(&c.Usage.Fallback, "tokenizer")
	setStr(&c.Features.Limiter, "noop")
	setStr(&c.Features.Store, "noop")
	setStr(&c.Features.Router, "single")
	for i := range c.Models {
		m := &c.Models[i]
		setStr(&m.UpstreamName, m.Name)
		if m.DefaultMaxTokens == 0 {
			m.DefaultMaxTokens = 1024
		}
	}
}

func setStr(p *string, v string) {
	if *p == "" {
		*p = v
	}
}

func setDur(p *time.Duration, v time.Duration) {
	if *p == 0 {
		*p = v
	}
}

// Validate checks cross references and value ranges.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if c.Server.ListenAddr == c.Server.OpsAddr {
		add("server.listen_addr and server.ops_addr must differ (ops endpoints need their own listener)")
	}
	if c.Server.MaxBodyBytes < 0 {
		add("server.max_body_bytes must be positive")
	}
	if len(c.Backends) == 0 {
		add("at least one backend is required")
	}
	backends := map[string]bool{}
	for i, b := range c.Backends {
		if b.Name == "" || b.BaseURL == "" {
			add("backends[%d]: name and base_url are required", i)
		}
		if backends[b.Name] {
			add("backends[%d]: duplicate name %q", i, b.Name)
		}
		backends[b.Name] = true
	}
	if len(c.Models) == 0 {
		add("at least one model is required")
	}
	for i, m := range c.Models {
		if m.Name == "" || len(m.Backends) == 0 {
			add("models[%d]: name and backends are required", i)
		}
		for _, bn := range m.Backends {
			if !backends[bn] {
				add("models[%d]: unknown backend %q", i, bn)
			}
		}
	}
	for i, t := range c.Tenants {
		if t.ID == "" {
			add("tenants[%d]: id is required", i)
		}
		if raw, err := hex.DecodeString(t.KeySHA256); err != nil || len(raw) != sha256.Size {
			add("tenants[%d]: key_sha256 must be 64 hex characters (the sha256 of the API key)", i)
		}
	}
	if c.Admission.MaxInflight < 0 {
		add("admission.max_inflight must be positive")
	}
	switch c.Usage.Fallback {
	case "tokenizer", "sidecar", "off":
	default:
		add("usage.fallback must be tokenizer, sidecar or off")
	}
	if c.Otel.SamplerRatio < 0 || c.Otel.SamplerRatio > 1 {
		add("otel.sampler_ratio must be within [0,1]")
	}
	if c.Breaker.FailThreshold < 1 || c.Breaker.MaxProbes < 1 || c.Breaker.OpenFor <= 0 {
		add("breaker.fail_threshold and breaker.max_probes must be >= 1 and breaker.open_for > 0")
	}
	switch c.Features.Router {
	case "single", "owner":
	default:
		add("features.router_impl must be single (M1 placeholder) or owner (T-07 router with the breaker)")
	}
	if c.Features.Limiter != "noop" {
		add("features.limiter_impl %q is not available in M1 (only noop)", c.Features.Limiter)
	}
	if c.Features.Store != "noop" {
		add("features.store_impl %q is not available in M1 (only noop)", c.Features.Store)
	}
	return errors.Join(errs...)
}

// ModelByName finds a configured model.
func (c *Config) ModelByName(name string) (Model, bool) {
	for _, m := range c.Models {
		if m.Name == name {
			return m, true
		}
	}
	return Model{}, false
}

// HashKey returns the hex sha256 of an API key, the form stored in config.
func HashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
