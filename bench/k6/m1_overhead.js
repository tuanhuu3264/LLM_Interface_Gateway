// M-1: gateway overhead at a constant arrival rate.
//
// Run it twice, straight at the mock backend and through the gateway, and
// compare the latency distributions. The overhead is the difference.
//
//   # straight at the mock (public API on :9001)
//   k6 run -e TARGET=http://127.0.0.1:9001 -e LABEL=direct bench/k6/m1_overhead.js
//   # through the gateway
//   k6 run -e TARGET=http://127.0.0.1:8080 -e API_KEY=sk-demo-123 -e LABEL=gateway bench/k6/m1_overhead.js
//
// Defaults are the M-1 definition: 1000 requests/s for 5 minutes. Use
// -e RATE=... -e DURATION=30s for a short trial. Set -e SUMMARY_OUT=<file> to
// write the raw end-of-test summary as JSON (the raw data behind a published
// number, BR-8). Record hardware and versions with bench/scripts/collect_env.py.
import http from 'k6/http';
import { check } from 'k6';

const TARGET = __ENV.TARGET || 'http://127.0.0.1:8080';
const API_KEY = __ENV.API_KEY || '';
const MODEL = __ENV.MODEL || 'qwen2.5-0.5b';
const RATE = parseInt(__ENV.RATE || '1000');
const DURATION = __ENV.DURATION || '5m';
// Virtual users keep one connection each. Latency x rate gives the number that
// must be open at once; the default leaves room. Opening too many at the same
// moment can overflow the listen backlog on Windows (connection refused).
const VUS = parseInt(__ENV.VUS || String(Math.max(100, Math.ceil(RATE / 10))));

export const options = {
  scenarios: {
    m1: {
      executor: 'constant-arrival-rate',
      rate: RATE,
      timeUnit: '1s',
      duration: DURATION,
      preAllocatedVUs: VUS,
      maxVUs: Math.max(VUS * 2, 2000),
    },
  },
  // No pass/fail thresholds on purpose: the run produces numbers, the owner
  // judges them against M-1 (p99 overhead <= 5 ms).
  summaryTrendStats: ['min', 'med', 'p(90)', 'p(95)', 'p(99)', 'p(99.9)', 'max', 'count'],
};

const body = JSON.stringify({
  model: MODEL,
  messages: [{ role: 'user', content: 'Xin chào' }],
  max_tokens: 8,
});

const params = {
  headers: Object.assign(
    { 'Content-Type': 'application/json' },
    API_KEY ? { Authorization: `Bearer ${API_KEY}` } : {},
  ),
};

export default function () {
  const res = http.post(`${TARGET}/v1/chat/completions`, body, params);
  check(res, { 'status 200': (r) => r.status === 200 });
}

export function handleSummary(data) {
  const out = { stdout: textLine(data) };
  if (__ENV.SUMMARY_OUT) {
    out[__ENV.SUMMARY_OUT] = JSON.stringify(
      { label: __ENV.LABEL || '', target: TARGET, rate: RATE, duration: DURATION, metrics: data.metrics },
      null,
      2,
    );
  }
  return out;
}

function textLine(data) {
  const d = data.metrics.http_req_duration.values;
  const n = data.metrics.http_reqs.values;
  const f = data.metrics.http_req_failed ? data.metrics.http_req_failed.values.rate : 0;
  return (
    `label=${__ENV.LABEL || '-'} requests=${n.count} rate=${n.rate.toFixed(1)}/s failed=${(f * 100).toFixed(2)}% ` +
    `med=${d.med.toFixed(2)}ms p95=${d['p(95)'].toFixed(2)}ms p99=${d['p(99)'].toFixed(2)}ms max=${d.max.toFixed(2)}ms\n`
  );
}
