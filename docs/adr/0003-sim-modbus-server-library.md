# ADR 0003: Sims use github.com/simonvetter/modbus as their Modbus TCP server

- Status: Accepted (M-03)
- Date: 2026-12-03

## Context

The sims must speak real Modbus TCP. The bridge team is writing its own read-only client (bridge ADR 0002). If the sims used the same code or the same reading of the spec, a shared misunderstanding (address offset, byte order, exception handling) would pass every eval.

## Options

1. Hand-written server in this repo.
2. `github.com/simonvetter/modbus` v1.6.4 (MIT): client and server, TCP/RTU/TLS, handler interface with unit id per request.
3. `github.com/goburrow/modbus`: client only.
4. A non-Go simulator (e.g. a Python pymodbus server).

## Decision

Option 2, pinned at v1.6.4. The sim implements its `RequestHandler`: reads encode timeline values, writes are refused and counted, wrong unit ids get exception 0x0B.

## Why (efficiency)

| | Own server | simonvetter | pymodbus |
| --- | --- | --- | --- |
| Independent of the bridge's client | Partly (same team, same spec reading) | Yes | Yes |
| Build effort | ~300 lines + tests | ~0 | Second language, second image |
| Image size / startup | Small | Small (static Go) | +50 MB Python runtime |
| Fits one `evalkit` binary | Yes | Yes | No |

## Consequences

- The library also includes write and RTU code; the sim never calls a write. That's fine here: the read-only rule binds the bridge, and faultbox counts writes independently.
- The library validates request quantities itself; a later "oversized request" eval must check behaviour at faultbox, not in the sim.
- Upgrades are deliberate (pinned in `go.sum`).

## How we'd improve it

Add a second, differently-implemented peer (pymodbus in a nightly job) to cross-check the bridge against two independent servers.
