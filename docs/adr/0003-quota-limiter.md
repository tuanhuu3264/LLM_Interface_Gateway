# ADR 0003: Rate and quota limiter in Redis Lua: token bucket, reserve then settle

- Status: proposed (draft written by AI at the owner's request; owner to review and accept)
- Date: 2026-12-13
- Author: Tuấn

## Context

Every tenant has a plan (`plans[]` in the gateway config) with two different
kinds of limit:

| | Rate limit | Quota |
|---|---|---|
| Question | Is the tenant sending too fast? | How many tokens are left this month? |
| Unit | requests per second, tokens per minute | tokens per calendar month (UTC) |
| Window | seconds, refills continuously | the whole month, resets on day 1 |
| Purpose | fairness between tenants on shared GPUs | billing by subscription |
| Plan fields | `limit_rps`, `burst`, `limit_tpm` | `quota_tokens`, `hard_cap_permille`, `period` |

Requirements that shape the design:

- **AC-10 / BR-11**: the real tokens used in a period never go above the hard
  cap `1.1 × T`, even with 20 requests from one tenant in parallel.
- **AC-9, AC-11**: per-tenant rate limits hold across all gateway replicas (3 in
  the `ha` profile), with a correct `Retry-After`.
- **AC-44**: tokens count in the period the request **ended** in.
- **AC-53**: an unused reservation is returned within 1 s of the request ending.
- **PC-6**: every usage event splits the tokens into `within` (inside the
  quota) and `overage` (above it) for billing.
- **M-1**: the limiter adds at most one Redis round trip per check; each script
  runs under 1 ms.

Plan decisions D18 (rate algorithm), D19 (quota model) and D20 (prompt
estimate), task T-16 (owner core). The port is `ports.Limiter` v2
(`src/contexts/llm_gateway/ports/limiter.go`, task T-15):
`CheckRate`, `Reserve`, `Settle`, `Release`.

## Decision

**All limiter state lives in Redis, keyed per tenant with the hash tag
`{t:<tenant>}`, and is changed only by three Lua scripts that each run
atomically: `rate.lua` (token bucket for requests per second), `reserve.lua`
(hold tokens before calling the model) and `settle.lua` (replace the hold by
the real tokens after the model is done).**

### Redis keys

| Key | Type | Fields | Expiry |
|---|---|---|---|
| `{t:<id>}:rl` | HASH | `rps_milli`, `rps_ts` | 2 × time to refill the bucket |
| `{t:<id>}:tpm` | HASH | `tpm_u`, `tpm_ts` | time to refill + 1 s |
| `{t:<id>}:q:<YYYY-MM>` | HASH | `used`, `reserved` | end of period + 35 days |
| `{t:<id>}:qr:<YYYY-MM>` | ZSET | member `<request_id>:<tokens>`, score = hold expiry (ms) | end of period + 35 days |

The hash tag puts every key of a tenant in the same slot, so one script can
read and write all of them atomically, also on Redis Cluster later.

### Rate limit: token bucket (D18)

The bucket holds at most `burst` requests and refills at `limit_rps` per
second. No background job refills it: each call adds
`(now − ts) × rate`, capped at the bucket size, then takes one request or
returns the milliseconds until one is back.

- **Integers only.** Lua numbers are doubles. Requests are stored in
  milli-requests (× 1000) and tokens per minute in units of 1/60000 token, so
  the refill per millisecond is always an integer and nothing drifts.
- **The gateway passes `now`.** The script never reads the clock, so tests use a
  fake clock. `now = max(now, ts)` stops a replica with a slightly late clock
  from draining the bucket.
- **Tokens per minute** use the same bucket, charged by `reserve.lua` with the
  reserved amount and refunded by `settle.lua`. A hold larger than the bucket
  waits for a full bucket and then drives it below zero; the debt is paid back
  by the refill.

### Quota: reserve, then settle (D19)

A request goes through two steps:

```
reserve.lua   reserved += estimate          (before the model is called)
   ... model streams tokens: 2 s to 15 min ...
settle.lua    reserved −= estimate, used += real tokens
```

`reserve.lua`:

1. Drops at most 64 expired holds (holds of requests whose gateway died before
   settling) and returns their tokens to `reserved`.
2. `used ≥ hard_cap` → refuse: `quota_hard_cap_exceeded`, retry next period.
3. `used + reserved + tokens > hard_cap` → refuse:
   `quota_reservation_exceeded` with `remaining = hard_cap − used − reserved`.
4. Charges the tokens-per-minute bucket.
5. Only then writes: `reserved += tokens`, adds the hold to the ZSET with its
   expiry (`now + stream.max_duration + 60 s`).

It returns `used` as it was **before** this request; the gateway sends it in
`x-quota-used-tokens` (owner answer Q7: the next request sees this one).

`settle.lua`:

1. `ZREM` the hold; only if it was still there (`ZREM` returns 1) subtract it
   from `reserved`. If the sweep in `reserve.lua` already removed it, nothing is
   returned twice.
2. Adds the real tokens to `used` of the period the request **ended** in
   (AC-44). The hold may sit in the previous month's keys.
3. Splits them: `within = max(0, min(actual, T − used_before))`,
   `overage = actual − within` (PC-6). The split compares with the quota `T`;
   the hard cap is only the point where `reserve.lua` refuses.
4. Refunds `held − actual` to the tokens-per-minute bucket.

A request that fails before any token settles with `actual = 0`.

### Why two steps and not one script

The real token count is only known after the model finishes, seconds to
minutes later. Redis runs one script at a time for every tenant, so a script
cannot wait for the model: it would stop all of Redis. The decision has to be
made **before** the call, and the charge can only be exact **after** it. The
same pattern as a hotel card hold: hold an amount at check-in, charge the real
bill at check-out, and the hold expires by itself if the guest never checks out.

With one step only, 20 parallel requests that each ask for 4 000 tokens when
10 000 are left:

| Approach | Result |
|---|---|
| Check before, no hold | all 20 pass, ~60 000 tokens used: 6 × over the cap (breaks AC-10) |
| Charge after only | same: nobody has been charged when the others check |
| Charge the estimate, no refund | 2 pass, but each pays 4 000 for ~3 000 real tokens |
| **Reserve + settle** | 2 pass, the 3rd is refused, each pays its real tokens |

Counting `reserved` together with `used` is what stops the parallel requests:
each running request already occupies its share of the cap.

### Prompt estimate for the hold (D20, owner answer Q5 = a)

The hold is `prompt tokens + max_tokens`. The prompt is estimated in Go before
calling `reserve.lua`, which only sees the final number:

- Far from the cap: hold the upper bound (content bytes + template overhead +
  `max_tokens`). A byte-level BPE never produces more tokens than bytes, so this
  is always enough; the surplus comes back at settle within 1 s (AC-53).
- Near the cap (the upper bound does not fit): count the prompt exactly with the
  pure-Go tokenizer (D3) and hold that.

This closes the hole found by the security scan (S-16): a cheap `bytes / 3`
estimate can be fooled by a prompt of about one byte per token and let a
tenant use up to about 3 × the hard cap in one burst. `max_tokens` above the
model's `max_output_tokens` is refused with 400 before any of this (S-15, Q4).

## Options considered

| Option | Pros | Cons |
| ------ | ---- | ---- |
| **A. Token bucket + reserve/settle in Redis Lua (chosen)** | Exact cap under parallel requests; exact billing; shared by all replicas; one round trip per step | Three scripts and a ZSET of holds to maintain; a crashed replica's holds block quota until they expire (≤ 16 min) |
| B. Counters in each gateway's memory | No Redis, fastest | Every replica allows the full limit, so 3 replicas allow 3 × the plan |
| C. Redis counters with separate GET/INCR commands from Go | Simple to read | Race between read and write: two replicas both see room and both pass |
| D. Charge after the request only (no hold) | One script | Parallel requests overshoot the cap (breaks AC-10) |
| E. Fixed window counter (`INCR` + `EXPIRE` per second) | Very simple | Allows 2 × the rate at a window edge; no smooth `Retry-After` |

## Consequences

- **Easier:** the cap holds under any concurrency and across replicas; billing
  gets `within`/`overage` from the same atomic step that updates `used`; tests
  control time through the `now` argument.
- **Harder:** three scripts whose `KEYS`/`ARGV` order must match the Go caller
  exactly (the header comment of each `.lua` file is the contract); a request
  spanning two months touches keys of both.
- **Deviation from D18:** the plan put both buckets in one HASH `{t:<id>}:rl`.
  `rate.lua` expires that key after about 4 s, which would also delete the
  tokens-per-minute bucket and let a tenant reset it by pausing 4 s. The
  tokens-per-minute bucket therefore has its own key `{t:<id>}:tpm`.
- **Crash of a replica:** its holds stay in `reserved` until they expire
  (stream max duration + 60 s, about 16 min). In that window the tenant sees
  less quota than it really has. Accepted (plan D19 trade-off).
- **Redis down:** handled by ADR 0004 (degraded mode, T-33): local buckets with
  `limit / N` and the remaining quota split across N replicas (owner answer
  Q6); tokens used meanwhile are not added back when Redis returns (owner
  answer Q8), the M3 reconciliation catches them.
- **Watch:** `SLOWLOG` must show no script over 1 ms at 1 000 req/s for one
  tenant (T-16 done-when); `reservation_estimate_ratio` above 1 means the
  estimate is too low; `limiter_redis_errors_total`.
- **Rollback:** `features.limiter_impl: noop` (under 2 minutes, config only).
