# Architecture Decision Records

ADRs are written by the owner (Tuấn). AI may draft the skeleton, but the
decision text and the status are the owner's. Use [0000-template.md](0000-template.md).

Every OWNER-CORE task ends with an ADR (plan question Q1).

| ADR  | Title                         | Status          | Related task |
| ---- | ----------------------------- | --------------- | ------------ |
| TODO(owner) | D2: net/http stdlib with a hand-written SSE relay (fallback: net/http + httputil.ReverseProxy) | not written | T-05 |
| [0003](0003-quota-limiter.md) | Rate and quota limiter in Redis Lua: token bucket, reserve then settle | proposed | T-16 |
| [0002](0002-router.md) | Router: P2C on EWMA × in-flight, retry before first byte, fast 503 | accepted | T-07 |
| [0001](0001-circuit-breaker.md) | Circuit breaker per backend: consecutive failures, local state, metrics owned by the breaker | accepted | T-08 |
| TODO(owner) | D14: CI gate with pinned actions and Trivy exceptions with expiry | not written | T-13 |
