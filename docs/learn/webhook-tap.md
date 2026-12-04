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

## 4. Why we chose it

| Option | Independent of builder code | Can inject delivery faults | Effort | Verdict |
| --- | --- | --- | --- | --- |
| **Recording reverse proxy in Go** (chosen) | Yes | Yes (M-19: delay, drop, replay) | ~200 lines on `httputil.ReverseProxy` | Fits the one-binary lab |
| Trust cmms-mock's receipts table | No | No | 0 | Builder's own numbers |
| mitmproxy | Yes | Yes (scripts) | Python image, CA juggling | Heavier, second language |
| tcpdump + parse | Yes | No | Medium | Can't inject; HTTPS would hide bodies |

## 5. Limits

- Plain HTTP between bridge and tap in evals. A real site uses HTTPS; the tap would need to terminate TLS with a test CA to see bodies.
- The log lives in memory (100,000 deliveries by default); a scenario is far below that, and drops are counted, never silent.

## 6. How we'd improve it

- M-19: delay one delivery while letting later ones pass (ordering eval), drop N, replay a delivery (dedup eval).
- Validate every body against `contracts/webhook-event.schema.json` as it passes and count violations.
- Verify the HMAC with the shared secret, so a bad signature is caught on the wire, not only by the CMMS.

## 7. Try it

```sh
evalkit webhook-tap -upstream http://cmms-mock:8080
curl localhost:8080/deliveries
curl localhost:8080/stats
```

## 8. Interview check

1. Why can't you prove deduplication using only the receiver's own counters?
2. What is an idempotency key, and why must it stay the same across retries?
3. Why should the timestamp be inside the signed material?
4. What should a delivery log record so a failure can be replayed?
