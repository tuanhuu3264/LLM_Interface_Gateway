package config

import (
	"path/filepath"
	"strings"
	"testing"
)

const valid = `
backends:
  - {name: a, base_url: "http://x"}
models:
  - {name: m, backends: [a]}
tenants:
  - {id: t, key_sha256: "581d86c3c49e76bb1a5ff68efc6d0725b4ee06b5bf3b246560a4411f37c62dcc"}
`

func TestDefaults(t *testing.T) {
	c, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.MaxBodyBytes != 1<<20 || c.Server.ListenAddr == c.Server.OpsAddr {
		t.Fatalf("bad defaults: %+v", c.Server)
	}
	if c.Server.ReadHeaderTimeout.Seconds() != 5 || c.Stream.KeepaliveInterval.Seconds() != 15 {
		t.Fatalf("bad timeouts: %+v %+v", c.Server, c.Stream)
	}
	if HashKey("sk-demo-123") != c.Tenants[0].KeySHA256 {
		t.Fatal("HashKey does not match the example hash")
	}
	b := c.Breaker
	if !b.IsEnabled() || b.FailThreshold != 5 || b.OpenFor.Seconds() != 10 || b.MaxProbes != 1 {
		t.Fatalf("bad breaker defaults (want enabled, 5, 10s, 1): %+v enabled=%v", b, b.IsEnabled())
	}
	if c.Features.Router != "single" {
		t.Fatalf("features.router_impl default = %q, want single", c.Features.Router)
	}
}

func TestBreakerCanBeDisabled(t *testing.T) {
	c, err := Parse([]byte(valid + "\nbreaker: {enabled: false}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Breaker.IsEnabled() {
		t.Fatal("breaker.enabled=false was not honoured")
	}
}

func TestValidateErrors(t *testing.T) {
	cases := map[string]string{
		"unknown backend":  strings.Replace(valid, "backends: [a]", "backends: [zzz]", 1),
		"bad hash":         strings.Replace(valid, "581d86", "xyz", 1),
		"same listener":    valid + "\nserver: {listen_addr: ':1', ops_addr: ':1'}\n",
		"limiter not noop": valid + "\nfeatures: {limiter_impl: redis}\n",
		"unknown field":    valid + "\nbogus: 1\n",
		"unknown router":   valid + "\nfeatures: {router_impl: magic}\n",
		"bad breaker":      valid + "\nbreaker: {fail_threshold: -1}\n",
	}
	for name, y := range cases {
		if _, err := Parse([]byte(y)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestExampleConfigsLoad(t *testing.T) {
	files, err := filepath.Glob("../../../../config/examples/*.yaml")
	if err != nil || len(files) < 3 {
		t.Fatalf("example configs not found: %v %v", files, err)
	}
	for _, f := range files {
		if _, err := Load(f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}
