# ADR 0007: Clock skew is injected by the tap, not by moving clocks

- Status: Accepted (M-19; spec D-39, D-40)
- Date: 2026-12-04

## Context

The CMMS contract (D-39) rejects a webhook whose `X-Timestamp` is more than 5 minutes from its own clock (401 `timestamp_out_of_window` with `server_time`) and opens a clock_skew work order. The eval needs the bridge and CMMS to disagree about the time. Containers share the host kernel's clock, and CI runners can't change it.

## Options

1. libfaketime in one container (LD_PRELOAD).
2. A clock-offset setting in the bridge or CMMS.
3. The tap rewrites time on the wire: `X-Timestamp` back by the offset (re-signed with the shared secret), `server_time` forward by the offset.

## Decision

Option 3 (D-40). `PUT /control/clock {"offset": "10m"}`.

## Why (efficiency)

| | libfaketime | Setting in builder code | Tap lens (chosen) |
| --- | --- | --- | --- |
| Works on distroless static Go | No (Go doesn't use libc time) | Yes | Yes |
| Needs builder cooperation | No | Yes, and a test-only knob in production code | No |
| Both ends see the same skew | Only the faked side | Depends | Yes |
| Code | — | Small, in the wrong repo | ~60 lines |

## Consequences

- The tap needs the webhook secret to re-sign. Lab only.
- The original timestamp is logged (`x_timestamp_sent`) so evidence shows both values.

## How we'd improve it

Drift (offset that grows over time) for a slow-clock scenario, not just a fixed step.
