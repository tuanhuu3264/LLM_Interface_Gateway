# LLM Inference Gateway

An OpenAI-compatible gateway for LLM inference backends, written in Go
(`net/http` from the standard library, no web framework). It relays
Server-Sent Events chunk by chunk, routes between backends, applies
backpressure and exposes OpenTelemetry traces and Prometheus metrics.

Status: milestone M1 (gateway core). Everything in the measurement table below
is **not measured yet**. No number in this repository is a claim until it has a
raw data file, the hardware, and the tool versions next to it (BR-8).

## Quick start (local, mock backends)

Requirements: Docker Desktop, Go 1.26.

```sh
docker compose -f deploy/compose/compose.yaml --profile core up -d --wait
curl -s http://127.0.0.1:8080/v1/models -H "Authorization: Bearer sk-demo-123"
```

The demo key `sk-demo-123` exists only in `config/examples/gateway.yaml`,
which stores its sha256 hash, not the key. It is a local demo value.

Ports (all bound to 127.0.0.1):

| Port | What                                      |
| ---- | ----------------------------------------- |
| 8080 | public API: `/v1/chat/completions`, `/v1/models` |
| 9090 | ops listener: `/metrics`, `/healthz`, `/readyz` (never expose publicly) |
| 3000 | Grafana (otel-lgtm)                        |

Real Ollama on CPU: `docker compose -f deploy/compose/compose.yaml --profile ollama up -d --wait`.

## Layout

```
cmd/gateway, cmd/mockbackend       binaries
src/contexts/llm_gateway/          gateway bounded context (ports/ public, internal/ private)
src/contexts/billing/              billing bounded context (M3, skeleton only)
databases/migrations/              SQL migrations per schema (M3)
deploy/compose/                    local stack
bench/                             k6 scripts, chunk latency tool, raw results
tests/                             integration (Go) and SDK (pytest) tests
docs/adr/                          architecture decision records
```

## Measurements

Definitions follow the approved plan. Until a row has data, it says "not measured yet".

| ID   | Measure (short)                                         | Result            | Hardware / versions | Raw data |
| ---- | ------------------------------------------------------- | ----------------- | ------------------- | -------- |
| M-1  | Gateway p99 added latency at 1000 req/s                 | not measured yet  |                     |          |
| M-2  | Failover: new requests reach a healthy backend          | not measured yet  |                     |          |
| M-3  | Billing consistency (three-way reconciliation)          | not measured yet  |                     |          |
| M-4  | Semantic cache accuracy                                 | not measured yet  |                     |          |
| M-5  | Benchmark harness agreement with AIPerf                 | not measured yet  |                     |          |
| M-6  | Nightly regression detection                            | not measured yet  |                     |          |
| M-7  | CPU profile under fixed load                            | not measured yet  |                     |          |
| M-8  | Rate limiting under HA (3 gateway replicas)             | not measured yet  |                     |          |
| M-9  | Autoscaling on queue depth                              | not measured yet  |                     |          |
| M-10 | Quickstart on a clean machine (incl. macOS)             | not measured yet  |                     |          |
| M-11 | AWS spend within budget                                 | not measured yet  |                     |          |

The short names above are paraphrases written by the scaffolding step. The
owner should replace them with the exact wording from the approved plan.

## Benchmark method (M1)

The mock backend is deterministic (fixed time-to-first-token, fixed token
interval). It is faster and steadier than a real model, so overhead numbers
measured against it say how much the gateway adds, not how fast a model is.
Measurements on Docker Desktop for Windows must say so in their summary, and
k6 and the gateway share the same machine's CPU.

How to run, once the stack is up (M-1 is 1000 req/s for 5 minutes, three runs,
median; run it straight at the mock, then through the gateway, and compare):

```sh
# straight at a mock backend (public API on 9001; with compose, publish it or run the binary)
k6 run -e TARGET=http://127.0.0.1:9001 -e LABEL=direct  -e SUMMARY_OUT=bench/tmp/direct.json bench/k6/m1_overhead.js
# through the gateway
k6 run -e TARGET=http://127.0.0.1:8080 -e API_KEY=sk-demo-123 -e LABEL=gateway -e SUMMARY_OUT=bench/tmp/gateway.json bench/k6/m1_overhead.js
# chunk delivery delay (AC-43): client receive time minus the backend's x_tb stamp
go run ./bench/cmd/chunklat -url http://127.0.0.1:8080 -key sk-demo-123 -streams 1000 -concurrency 200 -out bench/tmp/chunklat.json
```

Use `-e RATE=... -e DURATION=30s` for a short trial. Results go to
`bench/results/<YYYY-MM-DD>-<sha>/{raw.json,env.json,summary.md}`; record the
machine and versions with `python bench/scripts/collect_env.py <dir>`.
`bench/results/` is empty: no measurement has been published yet.

## Tests

```sh
go build ./... && go vet ./... && golangci-lint run
go test -race ./...                      # race detector needs cgo (Linux, or a C compiler on Windows)
go test -tags integration ./tests/...    # gateway + mock in one process, includes the AC-43 measurement
GATEWAY_URL=http://127.0.0.1:8080 GATEWAY_API_KEY=sk-demo-123 MOCK_ADMIN_URL=http://127.0.0.1:9101 pytest tests/sdk
```

The tokenizer golden test downloads `tokenizer.json` from a pinned Hugging Face
revision, checks its sha256 and caches it in the user cache directory (never in
the repository). It skips with a message when offline.

## Token counting fallback

When a backend sends no `usage`, the gateway can count tokens itself with a
pure-Go Qwen2.5 BPE tokenizer (`usage.fallback: tokenizer` and
`usage.tokenizer_path`). Against the Hugging Face tokenizer on 107 Vietnamese
prompts (diacritics, emoji) the counts matched exactly (see the test log).
Text is normalised to NFC first (as the tokenizer does), so decomposed and
precomposed Vietnamese count the same. The default is `off`.

## Security notes

- The tenant API key never reaches a backend: the upstream request is built from
  an allowlist of headers and carries only the backend's own credential.
- `/metrics`, `/healthz` and `/readyz` are on a separate listener (`server.ops_addr`).
- A traceparent sent by a client is not trusted as the trace parent.
- Request bodies have a size cap and a read deadline.

## Owner-written parts

The router (T-07) and the circuit breaker (T-08) are written by the owner.
Select them with `features.router_impl: owner` (the compose stack does): the
router spreads requests over every backend of a model (power of two choices on
EWMA latency × requests in flight), retries once on another backend before the
first byte, and skips backends whose circuit is open. `breaker.enabled: false`
turns the breaker off; `features.router_impl: single` falls back to the M1
single-backend placeholder. See [ADR 0001](docs/adr/0001-circuit-breaker.md).
