# webhook-tap: an independent count of what the bridge sent

## 1. What it is

webhook-tap is an HTTP proxy between the bridge and the CMMS. The bridge sends its alarm webhooks and heartbeats to the tap; the tap forwards each one unchanged to the CMMS and writes down what it saw: path, idempotency key, timestamp header, whether it was signed, the body, the CMMS's answer and how long it took.

## 2. Where it sits

```mermaid
flowchart LR
  BR[bridge] -- POST /api/v1/alarm-events --> T[webhook-tap :8090] --> C[cmms-mock :8080]
  T -- GET /deliveries, /stats :8080 --> H[harness]
```

## 3. How it interacts

| In | Out | On failure |
| --- | --- | --- |
| Any request on the proxy port | Forwarded byte-for-byte to the CMMS | CMMS down: the bridge gets 502 and the delivery is logged with the error, so "retried and dead-lettered" is visible |
| Body over 1 MiB | Refused with 413, logged | A runaway sender shows up instead of being silently cut |
| `GET /deliveries?after=N&path=/api/v1/alarm-events` | Deliveries in order, numbered from 1 | — |
| `GET /stats` | Totals by path and by CMMS status | — |

**Why it exists.** The CMMS says how many work orders it opened, but the CMMS is builder code. A CMMS that "deduplicates" by dropping requests would look perfect from its own stats. The tap's count is what really crossed the wire, so an eval can check both halves: the bridge sent N deliveries for this alarm, and the CMMS turned them into exactly one work order.

**Delivery faults (M-19).** `PUT /control/rules` installs rules, checked in order against each request; the first match with uses left acts:

| Action | What happens | Real-world cause | What it tests |
| --- | --- | --- | --- |
| `replay` | Forward, then send `count` identical copies (same key, same signature), then answer the bridge | Retry loop, a second integration posting the same alarm | CMMS dedup by idempotency key |
| `delay` | Hold for `delay`, then forward even if the bridge has given up | Slow network, overloaded CMMS | Out-of-order arrival; bridge retry while the original is still in flight |
| `drop` | Answer with `status` (default 503), forward nothing | CMMS outage | Bridge retry, backoff, dead letter |

A rule can match on path prefix and top-level body fields (`{"site": "site-001", "device": "ahu-1"}`) and can expire after `times` uses. Copies are logged `injected: true` with `replay_of`, so "what the bridge sent" stays countable apart from "what the tap added". Replays finish before the bridge gets its answer, so a test never races the copies.

**Clock lens (D-40).** `PUT /control/clock {"offset": "10m"}` makes the CMMS look 10 minutes ahead of the bridge without touching either clock. On the way in it moves `X-Timestamp` back by the offset and re-signs with the shared secret (hex HMAC-SHA256 over `X-Timestamp + "." + body`); on the way out it moves a top-level `server_time` forward. Both ends see the same skew, so the bridge's own clock-skew handling (D-39: 401 `timestamp_out_of_window`, then the clock_skew work order) can be tested in CI where container clocks can't be moved. See [ADR 0007](../adr/0007-tap-clock-lens.md).

## 4. Why we chose it

| Option | Independent of builder code | Can inject delivery faults | Effort | Verdict |
| --- | --- | --- | --- | --- |
| **Recording reverse proxy in Go** (chosen) | Yes | Yes (delay, drop, replay, clock lens) | ~200 lines on `httputil.ReverseProxy` | Fits the one-binary lab |
| Trust cmms-mock's receipts table | No | No | 0 | Builder's own numbers |
| mitmproxy | Yes | Yes (scripts) | Python image, CA juggling | Heavier, second language |
| tcpdump + parse | Yes | No | Medium | Can't inject; HTTPS would hide bodies |

## 5. Limits

- Plain HTTP between bridge and tap in evals. A real site uses HTTPS; the tap would need to terminate TLS with a test CA to see bodies.
- The clock lens needs the shared webhook secret (`-secret` or `TAP_WEBHOOK_SECRET`). That is fine in a lab and must never be how a production proxy works.
- Rules match top-level JSON fields only.
- The log lives in memory (100,000 deliveries by default); a scenario is far below that, and drops are counted, never silent.

## 6. How we'd improve it

- Validate every body against `contracts/webhook-event.schema.json` as it passes and count violations.
- Verify the HMAC with the shared secret, so a bad signature is caught on the wire, not only by the CMMS.

## 7. Try it

```sh
evalkit webhook-tap -upstream http://cmms-mock:8080
curl localhost:8080/deliveries
curl localhost:8080/stats
# replay every alarm for ahu-1 five times:
curl -X PUT localhost:8080/control/rules -d '[{"id":"r1","action":"replay","path":"/api/v1/alarm-events","count":5,"match":{"device":"ahu-1"}}]'
# CMMS clock 10 minutes ahead:
curl -X PUT localhost:8080/control/clock -d '{"offset":"10m"}'
```

## 8. Interview check

1. Why can't you prove deduplication using only the receiver's own counters?
2. What is an idempotency key, and why must it stay the same across retries?
3. Why should the timestamp be inside the signed material?
4. What should a delivery log record so a failure can be replayed?
5. Why must a delayed request still be forwarded after the sender has given up on it?
6. How can you test clock skew between two containers that share the host's clock?
