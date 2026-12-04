# ADR 0005: One sim process serves a whole gateway

- Status: Accepted (M-19; spec design/15 S2, S3)
- Date: 2026-12-04

## Context

On real sites elevator monitoring arrives through one gateway per group: one IP, one Modbus endpoint, one unit id per car. The faults that matter happen at that shape: the gateway goes down and takes every car with it, or one car's controller dies while the gateway keeps answering (exception 0x0B for that unit). v0 ran one device per sim process.

## Options

1. One process per device, faultbox fans one port out to several sims by unit id.
2. One process per endpoint, several device maps sharing one Modbus server and one clock.
3. Leave one device per endpoint and skip group faults.

## Decision

Option 2. `sim.NewGateway(sims...)` routes requests by unit id, answers 0x0B for a unit it doesn't have or one that is silent, and serves `/maps` for every device. All units share one clock.

## Why (efficiency)

| | Per-device process + routing proxy | Gateway process (chosen) | Skip |
| --- | --- | --- | --- |
| Matches site shape | Partly (proxy has to fake 0x0B) | Yes | No |
| faultbox stays a dumb wire | No (needs unit routing) | Yes | Yes |
| Shared clock across cars | Needs syncing | Free | — |
| Extra code | Proxy routing + sync | ~150 lines | 0 |
| Containers per group | One per car | One | One |

## Consequences

- Sim HTTP APIs take `?device=` and `/stats` is keyed by device.
- Link drop expects a WO for the endpoint (`elevator-gw/_link`), and every device behind it reported down.
- The builder's demo site files need an `elevator-2` entry and the `link_health` blocks when they pin an evals tag with this change.

## How we'd improve it

Per-unit latency, so a slow controller behind a fast gateway can be modelled.
