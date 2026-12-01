# ADR 0001: Circuit breaker per backend

- Status: accepted (owner, 2026-12-01)
- Date: 2026-12-01
- Author: Tuấn

## Context

The gateway sends each chat request to one of several backends that serve the
same model (UC-2). When a backend dies, the router must stop sending it traffic
quickly and must not keep paying a connect timeout on every request:

- **AC-6**: at 200 req/s, after backend A is killed, 100% of new requests go to
  B within 3 s (M-2), and no request fails in the layer before the stream starts
  (it is retried on B).
- **AC-7**: when every backend of a model is down, the client gets 503
  `upstream_unavailable` within 1 s, without a hanging connection.

Task T-08 (decision D2/A, owner core) asks for a breaker per backend with
closed / open / half-open states, a failure classification, a
`circuit_state{backend}` metric, tests on a fake clock, and this ADR (plan
question Q1). The breaker only answers "may I send to this backend?" and "this
is how the request went"; choosing among allowed backends is the router's job
(T-07).

The port is `ports.Breaker`:

```go
Allow(backend string) bool
Record(backend string, success bool)
```

## Decision

**A local, in-memory breaker per gateway replica, opened by N consecutive
failures, with a fixed open time and a limited number of half-open probes. Its
metrics are defined and registered by package `breaker` on a registry that the
caller injects.**

### State machine

```
            N consecutive failures              OpenFor elapsed
  Closed ───────────────────────────▶ Open ─────────────────────▶ Half-open
    ▲                                  ▲                              │
    │        probe succeeds            │       probe fails            │
    └──────────────────────────────────┼──────────────────────────────┤
                                       └──────────────────────────────┘
```

- **Closed**: every request is allowed. A failure adds 1 to a counter; a success
  resets it to 0. When the counter reaches `FailThreshold`, the circuit opens.
- **Open**: `Allow` returns false until `OpenFor` has passed since it opened.
  Results that arrive late while open are counted in the metric but do not
  change the state.
- **Half-open**: entered lazily on the first `Allow` after `OpenFor`. At most
  `MaxProbes` requests are let through at once. The first probe result decides:
  success closes the circuit, failure re-opens it and restarts `OpenFor`.
- A backend never seen before is allowed (closed).

Time comes from `ports.Clock`, so every transition is tested with a fake clock
and no sleep.

### What counts as a failure

The router reports the result; the breaker does not inspect errors.

| Outcome before the first byte | `Record(..., success)` |
| --- | --- |
| Connection refused, DNS error, connect or header timeout | `false` |
| HTTP 5xx from the backend | `false` |
| HTTP 2xx | `true` |
| HTTP 4xx from the backend (bad request, auth, context too long) | `true`: the client's fault, the backend is healthy |
| Stream cut **after** the first byte | not reported to the breaker in M1: the request is already committed to this backend and cannot be retried (AC-6 counts it in a separate layer) |

### Parameters (proposed defaults)

| Parameter | Default | Why |
| --- | --- | --- |
| `FailThreshold` | 5 | At 200 req/s on 2 backends, 5 failures on a dead backend arrive in tens of milliseconds, far inside the 3 s of AC-6. 5 instead of 1 so a single dropped connection does not cut a healthy backend. |
| `OpenFor` | 10 s | Long enough not to hammer a restarting backend, short enough that a recovered backend gets traffic back within seconds. |
| `MaxProbes` | 1 | One request is risked to test a backend. More probes recover faster but lose more requests when it is still broken. |

These go into config with the switch `breaker.enabled` (see Consequences). The
unit tests use the same values.

### Metric ownership

The breaker defines its own metrics in `internal/breaker/metrics.go` and
registers them on a `prometheus.Registerer` passed in `BreakerConfig`:

| Metric | Type | Meaning |
| --- | --- | --- |
| `circuit_state{backend}` | gauge | 0 closed, 1 open, 2 half-open |
| `circuit_records_total{backend,result}` | counter | every reported result, `result` = success or failure |
| `circuit_opened_total{backend}` | counter | each transition to open, including a re-open after a failed probe |

Package `obs` only owns the registry and serves `/metrics`. In `app.go` the
breaker is built with `Registerer: metrics.Registry`. A nil registerer disables
registration (unit tests that do not care about metrics).

## Options considered

### 1. How the circuit trips

| Option | Pros | Cons |
| --- | --- | --- |
| **A. N consecutive failures (chosen for M1)** | Simplest state; O(1) memory and work per call; trips within milliseconds on a dead backend, which is the AC-6 case; trivial to test on a fake clock. | Blind to a backend that fails, say, 30% of requests with successes in between: the counter keeps resetting. |
| B. Failure rate over a rolling window, with a minimum request count | Catches partial failure (a sick, not dead, backend); the minimum count avoids tripping on 1 failure out of 2 requests at low traffic. This is what T-08's scope names. | Needs buckets per backend (ring of time slots); more code and tests; at low traffic it may wait for the minimum count before tripping. |
| C. Latency-based (slow calls count as failures) | Also handles slow backends. | Overlaps with the router's EWMA (AC-5, T-07), which already moves traffic away from a slow backend. |

The plan (T-08 scope) names option B. M1 ships option A because the acceptance
criteria in M1 (AC-6, AC-7) are about dead backends, where A is faster and
simpler. **This deviation from the plan was accepted by the owner on
2026-12-01 for M1.** Move to option B when the dashboard shows a backend with a
high failure ratio whose circuit stays closed (partial failure), or at the
latest when a re-plan touches the breaker. The upgrade path to B keeps the port and the
metrics unchanged: replace the `failures` counter with a time-bucketed window
and trip on `failures / total >= ratio && total >= minRequests`.

### 2. Where the state lives

| Option | Pros | Cons |
| --- | --- | --- |
| **A. Local, in memory, per replica (chosen)** | No network call on the hot path (`Allow` is a mutex and a map lookup); keeps working when Redis is down, which is exactly when backends tend to be in trouble too; no extra failure mode. | With R replicas, each replica pays its own `FailThreshold` failures before it opens: at most R × N failed attempts in total, and they are retried before the first byte, so the client does not see them. Replicas may briefly disagree. |
| B. Shared in Redis | One view for the whole fleet; a backend is cut after N failures fleet-wide. | A Redis round trip on every request (adds latency against the M-1 budget of ≤ 5 ms p99); Redis becomes a dependency of routing; needs its own fallback when Redis is down, which ends up being option A anyway. |
| C. Local, plus gossip of open events | Faster convergence than A. | Extra protocol to build and test for a few failed requests saved. Not worth it at this scale. |

A breaker protects the caller from wasting time on a broken callee. Each replica
learning that on its own costs a few retried requests and nothing else, so local
state is enough. Redis stays where shared state is required: the rate limiter
(M2).

### 3. Where the metric lives

| Option | Pros | Cons |
| --- | --- | --- |
| A. Central in `obs`, breaker updates `obs.Metrics.CircuitState` | One file lists every metric. | `obs` must know about every component; the 0/1/2 encoding lives far from the state machine; the breaker depends on `obs`. |
| **B. In `breaker`, registry injected (chosen)** | Name, help text and value encoding sit next to the code that produces them; tests use their own registry; no package-level `promauto` state. | Metric names are spread across packages; a name collision shows up only at registration (`MustRegister` panics at startup, which is caught by any test that builds the app). |

## Consequences

**Easier**

- A dead backend is cut off within milliseconds and new requests go to the
  others (AC-6). With every backend open the router has nothing to pick and
  answers 503 at once (AC-7).
- The dashboard shows each backend's state over time and how often it opens
  (runbook, section 2.1).

**Harder / to watch**

- A backend failing part of its requests is not tripped by consecutive
  failures (option 1A). Watch the failure ratio panel; if it stays high while
  the circuit stays closed, move to the rolling window.
- A hung probe: if a probe request never reports back, half-open keeps
  `probing` at `MaxProbes` and the backend gets no traffic until a result
  arrives. The router must always call `Record` (success, failure or timeout)
  for every allowed request, bounded by the upstream timeout.
- Flapping (open, close, open): a threshold too low or an `OpenFor` too short.
  Seen as a rising `circuit_opened_total`.

**State of the plan's `done_when` for T-08** (2026-12-01)

- Done: wired into the router (T-07, ADR 0002); AC-6 and AC-7 pass end to end
  through HTTP with two mock backends (`app/router_test.go`).
- Done: `Allow` benchmark about 30–120 ns, about 330 ns with 24 goroutines
  (quality gate < 1 µs).
- Done: config keys `breaker.enabled`, `breaker.fail_threshold`,
  `breaker.open_for`, `breaker.max_probes`.
- Open: `go test -race` runs only in CI (no C compiler on the dev machine).

**Rollback**

Set `breaker.enabled=false` (≤ 2 minutes): the router treats every backend as
allowed, which is the M1 behaviour before the breaker. Moving from option A to a
rolling window, or to shared state, keeps the `ports.Breaker` interface, so the
router does not change.
