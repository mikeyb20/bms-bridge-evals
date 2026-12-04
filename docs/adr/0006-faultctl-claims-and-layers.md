# ADR 0006: faultctl claims knobs and merges per-fault parts

- Status: Accepted (M-19; contracts/faultctl.openapi.yaml v0.1.1)
- Date: 2026-12-04

## Context

Each component has one fault setting: a sim has one `Faults` per device, the tap has one rule list, a faultbox route has one mode. Several faults can be active at once (an alarm storm on a device whose word order is swapped). Reverting one must not undo another, and two faults must not fight over the same setting.

## Options

1. Last write wins: each fault sets the whole setting.
2. Reject any second fault on a device.
3. Claims per knob, and keep each fault's part, sending the merge.

## Decision

Option 3. A fault claims named knobs ("word order of site-001/elevator-1", "link :1503", "tap replay site-001/ahu-1") before it changes anything; a held knob gives 400. Each fault's sim part and tap rules are stored under its instance id; every change sends the merge of what is left.

## Why (efficiency)

| | Last write wins | One fault per device | Claims + merge (chosen) |
| --- | --- | --- | --- |
| Revert leaves other faults intact | No | Yes | Yes |
| Combined faults possible | By accident | No | Yes, on different knobs |
| Conflict visible to caller | No (silent overwrite) | Yes, too broad | Yes, names the holder |
| Code | 0 | ~10 lines | ~80 lines |

## Consequences

- A revert that fails keeps the fault listed and its claims held, so the lab can't look clean when it isn't.
- Claims are in memory; a faultctl restart forgets them (fresh compose project per scenario).

## How we'd improve it

Read component state on start and adopt it, so a restart is safe.
