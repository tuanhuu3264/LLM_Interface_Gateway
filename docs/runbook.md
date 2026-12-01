# Runbook (milestone M1)

How to look at a running gateway and follow one request. The ledger step is
added at M3.

## 1. Start the stack and open the dashboard

```
docker compose -f deploy/compose/compose.yaml --profile core up -d --wait
```

1. Open Grafana at http://127.0.0.1:3000 (bound to localhost only; the
   otel-lgtm image's default login is `admin` / `admin`, local use only).
2. Go to Dashboards, folder **LLM Gateway**, dashboard **LLM Gateway - M1**.
   It is provisioned from `deploy/compose/grafana/dashboards/gateway-m1.json`
   and refreshes every 10 s.
3. Send some traffic so the panels fill (see `README.md` for a curl example, or
   run `pytest tests/sdk`).

Prometheus inside the otel-lgtm container scrapes the gateway's ops listener at
`gateway:9090/metrics`. The same endpoint is published on
`http://127.0.0.1:9090/metrics` for a quick look with curl. The public API port
(8080) does not serve metrics.

If a panel is empty: check that the gateway is running
(`curl http://127.0.0.1:9090/readyz`) and that the `llm-gateway` target is up in
Grafana, Explore, Prometheus datasource, query `up{job="llm-gateway"}`.

## 2. The eight panels

| Panel | Metric | What it tells you |
|---|---|---|
| Request rate by route and status | `http_request_duration_seconds_count` | Requests per second per route (`chat`, `models`, `other`) and HTTP status. A new 4xx/5xx series shows up here first. |
| Request latency p50 / p99 | `http_request_duration_seconds_bucket` | Total time per request, split by `stream`. For `stream=true` it is the whole stream, so expect it to be long; do not read it as time to first byte. |
| Gateway overhead (time to first upstream event) | `upstream_ttft_seconds_bucket` | See section 3. |
| In-flight requests and admission rejections | `inflight`, `rejected_overloaded_total` | Current concurrent requests, and how many per second were refused with 503 `overloaded` because `admission.max_inflight` was reached. Rejections above zero mean the gateway is shedding load. |
| Upstream and server errors (5xx) | `http_request_duration_seconds_count{code=~"5.."}` | 5xx per second by route and code. 502 means the upstream failed, 503 overloaded or no backend, 504 timeout. |
| SSE stream outcomes | `http_request_duration_seconds_count{stream="true",code="200"}`, `stream_interrupted_total`, `keepalive_sent_total` | Streams that finished, streams cut after the first byte (the client sees an error event or a broken stream), and keep-alive comments sent while the upstream was quiet. |
| Circuit state by backend | `circuit_state{backend}` | One row per backend: green closed (traffic flows), red open (the backend is cut off), yellow half-open (one probe request is testing it). See section 2.1. |
| Circuit opens and failure rate by backend | `circuit_opened_total`, `circuit_records_total{result}` | Opens per second over 5 m (left axis) and the share of reported results that were failures (right axis). Opens that keep coming back mean a flapping backend or a threshold set too low. |

Metric labels are a small fixed set (`route`, `code`, `stream`, `backend`,
`result`). `backend` comes from config, so its values are bounded. Request ids and
tenant ids are never labels.

The circuit metrics are defined and registered by package `breaker` itself (see
[ADR 0001](adr/0001-circuit-breaker.md)). They appear on `/metrics` only once the
breaker is wired into the gateway with the shared registry (T-07). Until then the
two circuit panels show "No data". `backend_selected_total` and
`backend_latency_ewma` are registered but nothing updates them yet (router, T-07),
so the dashboard does not chart them.

### 2.1 Reading the circuit panels

- **A backend turns red.** It failed `FailThreshold` times in a row before the
  first byte (connection refused, timeout, 5xx). New requests go to the other
  backends. Check the backend itself (`docker compose ... logs mock-a`); the
  gateway is doing its job.
- **Red, then yellow, then green.** After `OpenFor` the breaker lets one probe
  request through. It succeeded, so the circuit closed. Nothing to do.
- **Red, yellow, red again, repeating.** The backend is still broken; each failed
  probe re-opens the circuit and restarts `OpenFor`. The opens panel climbs.
- **Every backend of a model is red.** Clients get 503 `upstream_unavailable`
  with `Retry-After` (AC-7). This is an outage of the backends, not of the gateway.
- **Opens keep happening while the failure ratio stays low.** The threshold is
  too sensitive for this backend; raise `FailThreshold` (see the ADR).

4xx answers from a backend are reported as success: they are the client's fault
and never open a circuit.

## 3. About "gateway overhead"

The gateway does not export an overhead metric. The panel plots
`upstream_ttft_seconds`, which is measured from the start of the request to the
first upstream event. It therefore contains the gateway's own work **and** the
backend's time to first token. It is an upper bound and a trend line, not the
overhead.

The real overhead figure (AC-43, M-1) must come from the k6 run in T-14:
`bench/k6/m1_overhead.js` at constant arrival rate, once straight at the mock
and once through the gateway. The overhead is the difference between the two
runs. Record it from `bench/results/<date>-<sha>/summary.md`, not from this
panel.

## 4. Trace one request by x-request-id

Every response carries an `x-request-id` header. The gateway generates it; an
id sent by the client is ignored. The same id is written in the access log as
`request_id` and set on the trace span as the attribute `request.id`.

**Step 1. Get the id.** From the client response header, for example:

```
curl -si http://127.0.0.1:8080/v1/models -H "Authorization: Bearer sk-demo-123" | grep -i x-request-id
```

**Step 2. Find the log line.** The gateway logs JSON to stdout:

```
docker compose -f deploy/compose/compose.yaml --profile core logs gateway | grep '<request-id>'
```

The line has `request_id`, `tenant_id`, `method`, `route`, `status`, `stream`
and `duration_ms`. It never has headers, prompts, message text or keys. (The
gateway writes logs to stdout only; they are not shipped to Loki in M1.)

**Step 3. Find the trace.** In Grafana open Explore, pick the **Tempo**
datasource, choose the TraceQL tab and run:

```
{ span.request.id = "<request-id>" }
```

Open the trace: the server span `gateway` is the parent, and the upstream call
is a client span below it. The mock backend receives the W3C `traceparent`
header, so its spans join the same trace.

Notes:
- Traces are sampled by `otel.sampler_ratio` (0.1 in
  `config/examples/gateway.compose.yaml`). A request that was not sampled has a
  log line but no trace. For a demo set the ratio to `1.0` and restart the
  gateway; `otel.enabled: false` turns tracing off.
- A `traceparent` sent by a client is not trusted as the parent; the gateway
  starts its own root trace and only links the client's span.

## 5. Quick failure checks

- Everything 503 with `overloaded`: look at the in-flight panel against
  `admission.max_inflight`.
- 502 or 504 bursts: look at the 5xx panel, then trace one affected request
  (section 4) to see which upstream call failed.
- Streams ending early: the SSE panel's "interrupted" series; the log line for
  the id shows `stream=true` and the duration at which it was cut.
