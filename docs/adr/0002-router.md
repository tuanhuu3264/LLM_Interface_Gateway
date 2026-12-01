# ADR 0002: Router: backend selection, retry before first byte, fast 503

- Status: accepted (owner, 2026-12-01)
- Date: 2026-12-01
- Author: Tuấn

## Context

Each public model is served by several backends (UC-2). For every request the
gateway must pick one, and:

- **AC-5**: when backend A becomes 500 ms slower, at least 80% of new requests
  go to B within 30 s.
- **AC-6**: when A is killed at 200 req/s, 100% of new requests reach B within
  3 s and no request fails before streaming starts (it is retried on B).
- **AC-7**: when every backend of a model is down, the client gets 503
  `upstream_unavailable` with `Retry-After` within 1 s.
- **AC-39**: `/v1/models` lists only models with at least one healthy backend.
- **AC-4 / M-1**: the whole gateway adds at most 5 ms p99, so the router must
  stay in the sub-microsecond range and never call the network.

Task T-07 (owner core) writes the policy behind `ports.Router`:

```go
Pick(ctx, model string, exclude ...string) (Backend, error)
Report(backend string, outcome Outcome)
Models() []string
```

Health (dead or alive) is the circuit breaker's job (ADR 0001). The router
decides *which of the live backends is fastest right now*.

## Decision

**Power of two choices (P2C) over a score of `EWMA latency × (requests in
flight + 1)`, asking the breaker only about the backend it returns. The single
retry before the first byte stays in the HTTP layer, which passes the failed
backend in `exclude`.**

### How `Pick` works

1. Candidates = the model's backends minus `exclude`.
2. P2C: draw two different candidates at random and keep the one with the
   lower score.
3. Ask `breaker.Allow` about **that backend only**. If it says no (circuit
   open), drop it and repeat from 2 with the rest.
4. No candidate left → `ports.ErrNoBackend` at once. The HTTP layer answers 503
   `upstream_unavailable` with `Retry-After` (AC-7).

### Score

```
score = (ewma + 1 ms) × (inflight + 1)
```

It estimates how long a new request would wait on that backend: the time per
request multiplied by the queue in front of it. A fast but busy backend can
lose to a slower idle one, which is what we want. The 1 ms floor keeps the
queue term working before any latency is known.

- `ewma` is an exponentially weighted moving average of **successful**
  requests only: `ewma = 0.3 × new + 0.7 × ewma` (the first sample is taken as
  is).
- `inflight` goes up in `Pick` and down in `Report`. The HTTP layer calls
  `Report` exactly once per `Pick`.
- Latency is the time to the first byte for a stream, and the full response
  time otherwise. The length of a stream depends on how many tokens were asked
  for, not on how loaded the backend is.

### Re-measuring a backend that stopped getting traffic

With two backends, P2C always compares both, so a backend that was slow once
would never be picked again and its EWMA would never update. When a backend has
had no new sample for `StaleAfter` (10 s), its latency counts as 0 for one
`Pick`. That `Pick` also resets its timestamp, so **exactly one** request
re-measures it, not every request that arrives before the answer comes back.

### `Models`

`Models` uses `Breaker.Healthy`, a read-only check that is false only while a
circuit is open and `OpenFor` has not passed. It never calls `Allow`, because
`Allow` may use up the half-open probe.

### Parameters

| Parameter | Value | Why |
| --- | --- | --- |
| `Alpha` | 0.3 | Moves most of the way to a new latency in about 5 to 10 samples. At 200 req/s that is well under a second, far inside the 30 s of AC-5, without jumping on one slow request. |
| `StaleAfter` | 10 s | Costs one request every 10 s on a slow backend (about 0.05% of traffic at 200 req/s) and notices recovery within 10 s. Same order as the breaker's `OpenFor`. |
| Retry | at most 1, before the first byte only | Already in `chat.go` (`maxAttempts`). After the first byte the response is committed to that backend. |

`Alpha` and `StaleAfter` are constructor options with defaults and are not in
the YAML config yet.

## Options considered

### 1. Selection policy

| Option | Pros | Cons |
| --- | --- | --- |
| Round robin / random | Trivial; spreads load evenly. | Blind to latency: a backend 10× slower still gets its full share (fails AC-5). |
| Always the lowest score | Best choice per request when the data is fresh. | Herd effect: scores lag behind (inflight and EWMA update after the fact), and with several gateway replicas everyone rushes the same backend at once, then the next one. |
| **P2C on the score (chosen)** | Near-optimal load balance (Mitzenmacher 1996: the maximum load drops from about log n / log log n to log log n); random pairs break the herd; the worst backend never wins a pair; O(1). Used by Envoy, NGINX, Linkerd, Finagle. | With only 2 backends it is the same as "lowest score". The difference shows with 3+ backends or several replicas. |

### 2. Latency signal

| Option | Pros | Cons |
| --- | --- | --- |
| **EWMA of successes (chosen)** | One number per backend, O(1) update, no allocation. | Reacts to the mean, not the tail. |
| Peak-EWMA (Finagle) | Jumps up at once on a slow request and decays over time, so it reacts faster to spikes. | More state (time decay) and harder to test. Can be added later behind the same score. |
| Sliding-window p99 | Matches the SLO directly. | A buffer per backend, sorting or a sketch on the hot path. |

Failed requests never update the EWMA: a refused connection fails in about
1 ms and would make a dead backend look like the fastest one. Failures are the
breaker's input.

### 3. Where the retry lives

| Option | Pros | Cons |
| --- | --- | --- |
| **HTTP layer, `exclude` in `Pick` (chosen)** | Only the HTTP layer knows whether a byte has reached the client, which decides whether a retry is allowed. The router stays a pure decision function. | The retry loop is in two places (stream and non-stream). |
| Inside the router | One place for policy. | The router would have to call the backend and know about streaming, which breaks "never call the network while holding a lock". |

## Consequences

**Easier**

- AC-5, AC-6 (router part), AC-7 and AC-39 are covered by unit tests on a fake
  clock (`internal/router/router_test.go`) and end to end through HTTP with two
  mock backends (`app/router_test.go`).
- Each trap below has a test. Every test was checked to fail when the trap is
  put back:

| Trap | Test |
| --- | --- |
| `Allow` called on a backend that is not returned (leaks a half-open probe) | `TestPickAllowsOnlyTheReturnedBackend` |
| `Models` calling `Allow` | `TestModelsDoesNotUseUpTheProbe` |
| Failures updating the EWMA | `TestFailuresDoNotTeachLatency` |
| EWMA set only once (never follows a change) | `TestAC5_LatencyShiftsTraffic` (fast phase first), `TestEWMA` |
| Additive score (queue not weighted by latency) | `TestQueueLengthMultipliesLatency` |
| Stale backend flooded instead of re-measured once | `TestStaleBackendGetsOneRequestNotAHerd` |

**Cost on the hot path** (`go test -bench`, i7-14650HX, Windows, laptop; the
numbers vary a lot between runs):

| Benchmark | Result |
| --- | --- |
| `Pick` + `Report` with the breaker, 1 goroutine | about 0.4–1.9 µs |
| Same, 24 goroutines in parallel | about 2.4 µs per call (about 400 000 calls/s overall) |
| `breaker.Allow`, closed | about 30–120 ns (quality gate < 1 µs) |

That is far below the 5 ms budget and far above 1000 req/s. About a third of
the time is in `prometheus.WithLabelValues` (hashing the label on every call).
If it ever matters, cache the per-backend child metrics in `New`.

**To watch**

- One mutex guards every backend's stats; `Pick` holds it while it calls
  `breaker.Allow`. The lock order is always router → breaker, and the breaker
  never calls the router, so there is no deadlock. Under heavy contention this
  mutex is the first thing to shard.
- Each gateway replica has its own scores (like the breaker, ADR 0001). P2C is
  what keeps several replicas from moving together.
- `backend_selected_total` and `backend_latency_ewma` are owned by package
  `router` and registered on the shared registry.

**Rollback**

`features.router_impl: single` puts back the M1 placeholder (first backend
only). `breaker.enabled: false` keeps the router but treats every backend as
allowed.
