# ADR 0004: Sim values are a pure function of (timeline, seed, t)

- Status: Accepted (M-03; spec design/13 R16)
- Date: 2026-12-03

## Context

An eval that flakes gets ignored (D-32). Sims need noise so the bridge isn't tested only on constant values, but noise must replay exactly from a seed.

## Options

1. `math/rand` seeded once, stepped on every read.
2. Hash of (seed, point id, tick index) mapped to [0,1).
3. No noise.

## Decision

Option 2 (FNV-1a over seed, tick and point id). Values are constant within a tick (default 1 s). Events apply in time order regardless of file order.

## Why (efficiency)

| | Stepped RNG | Hash per tick | No noise |
| --- | --- | --- | --- |
| Same seed → same values | Only if reads happen in the same order and count | Always | Always |
| Cost per read | 1 RNG step | 1 hash per noisy point (~50 ns) | 0 |
| Catches "only works on round numbers" bugs | Yes | Yes | No |

## Consequences

- The probe and harness can read `/timeline` and know exactly what the bridge should show.
- A scenario's seed (printed in its output) replays it bit-for-bit.

## How we'd improve it

Expose `GET /timeline?at=<ms>` so the harness can ask for the expected value at any past time, e.g. to check the bridge's timestamps.
