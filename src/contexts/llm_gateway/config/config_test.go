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

const sha1 = "581d86c3c49e76bb1a5ff68efc6d0725b4ee06b5bf3b246560a4411f37c62dcc"
const sha2 = "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"

const planYAML = `
plans:
  - {name: free, quota_tokens: 1000, limit_rps: 5, burst: 10, limit_tpm: 500}
`

func TestLimiterDefaults(t *testing.T) {
	c, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	l := c.Limiter
	if l.Quota != "off" || l.PromptBytesPerToken != 3 || l.Redis.CallTimeout.Milliseconds() != 150 ||
		l.Redis.DialTimeout.Milliseconds() != 200 || l.Degraded.Mode != "local" ||
		l.Degraded.ProbeInterval.Seconds() != 1 || l.Degraded.RecoverAfter != 3 ||
		l.Discovery.Refresh.Seconds() != 5 || l.Discovery.StaticReplicas != 1 {
		t.Fatalf("bad limiter defaults: %+v", l)
	}
	if c.Features.Limiter != "noop" || c.ConfigReload.Enabled {
		t.Fatalf("limiter_impl = %q, reload = %v; want noop and off", c.Features.Limiter, c.ConfigReload.Enabled)
	}
}

func TestPlansAndTenantFields(t *testing.T) {
	y := strings.Replace(valid, `{id: t, key_sha256: "`+sha1+`"}`,
		`{id: t, plan: free, valid_until: 2027-01-31T00:00:00Z, keys: [{key_sha256: "`+sha2+`", name: ci}]}`, 1) + planYAML +
		"\nconfig_reload: {enabled: true}\n"
	c, err := Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	p := c.Plans[0]
	if p.HardCapPermille != 1100 || p.Period != "month" {
		t.Fatalf("plan defaults: %+v", p)
	}
	tn := c.Tenants[0]
	if tn.Plan != "free" || tn.ValidUntil.Year() != 2027 || len(tn.AllKeyHashes()) != 1 || !c.ConfigReload.Enabled {
		t.Fatalf("tenant fields: %+v", tn)
	}
}

func TestLegacyAndNewKeysTogether(t *testing.T) {
	y := strings.Replace(valid, `{id: t, key_sha256: "`+sha1+`"}`,
		`{id: t, key_sha256: "`+sha1+`", keys: [{key_sha256: "`+sha2+`"}]}`, 1)
	c, err := Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(c.Tenants[0].AllKeyHashes()); got != 2 {
		t.Fatalf("AllKeyHashes = %d, want 2", got)
	}
}

func TestMaxOutputTokens(t *testing.T) {
	y := strings.Replace(valid, "{name: m, backends: [a]}", "{name: m, backends: [a], max_output_tokens: 512}", 1)
	c, err := Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	if m := c.Models[0]; m.MaxOutputTokens != 512 || m.DefaultMaxTokens != 512 {
		t.Fatalf("model = %+v, want default_max_tokens clamped to 512", m)
	}
	y = strings.Replace(valid, "{name: m, backends: [a]}", "{name: m, backends: [a], max_output_tokens: 100, default_max_tokens: 200}", 1)
	if _, err := Parse([]byte(y)); err == nil {
		t.Fatal("default_max_tokens above max_output_tokens: expected an error")
	}
}

func TestLimiterValidateErrors(t *testing.T) {
	redisOK := "\nfeatures: {limiter_impl: redis}\nlimiter: {redis: {master_name: m, sentinel_addrs: ['s:26379']}}\n"
	if _, err := Parse([]byte(valid + redisOK)); err != nil {
		t.Fatalf("valid redis config rejected: %v", err)
	}
	dupKey := strings.Replace(valid, `tenants:`, "tenants:\n  - {id: u, key_sha256: \""+sha1+"\"}", 1)
	cases := map[string]string{
		"redis without master":     valid + "\nfeatures: {limiter_impl: redis}\nlimiter: {redis: {sentinel_addrs: ['s:1']}}\n",
		"redis without sentinels":  valid + "\nfeatures: {limiter_impl: redis}\nlimiter: {redis: {master_name: m}}\n",
		"unknown limiter impl":     valid + "\nfeatures: {limiter_impl: etcd}\n",
		"bad quota switch":         valid + "\nlimiter: {quota: maybe}\n",
		"bad degraded mode":        valid + "\nlimiter: {degraded: {mode: panic}}\n",
		"negative pool":            valid + "\nlimiter: {redis: {pool_size: -1}}\n",
		"unknown plan":             strings.Replace(valid, "{id: t,", "{id: t, plan: gold,", 1),
		"plan with zero quota":     valid + "\nplans:\n  - {name: p, quota_tokens: 0, limit_rps: 1, burst: 1, limit_tpm: 1}\n",
		"plan cap below 100%":      valid + "\nplans:\n  - {name: p, quota_tokens: 1, limit_rps: 1, burst: 1, limit_tpm: 1, hard_cap_permille: 900}\n",
		"duplicate plan":           valid + planYAML + "  - {name: free, quota_tokens: 1, limit_rps: 1, burst: 1, limit_tpm: 1}\n",
		"tenant without key":       strings.Replace(valid, `, key_sha256: "`+sha1+`"`, "", 1),
		"bad hash in keys":         strings.Replace(valid, `key_sha256: "`+sha1+`"`, `keys: [{key_sha256: zz}]`, 1),
		"duplicate key, 2 tenants": dupKey,
		"unknown tenant field":     strings.Replace(valid, "{id: t,", "{id: t, tier: 1,", 1),
	}
	for name, y := range cases {
		if _, err := Parse([]byte(y)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
