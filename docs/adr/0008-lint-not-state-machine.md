# ADR 0008: Lint timelines instead of modelling the elevator

- Status: Accepted (M-19; spec D-24, design/13)
- Date: 2026-12-04

## Context

v1 sims play scripted timelines. A script can say an elevator runs with its doors open. An eval run on that judges the bridge on a situation that can't happen, so its result means nothing.

## Options

1. An elevator state machine in the sim that only produces legal states.
2. A linter over the script, run by the sim at start and by `evalkit lint`.
3. Reviewer discipline.

## Decision

Option 2. Six rules in v1 (five elevator, one AHU with a 10 s spin-down grace). The sim exits on a failing timeline.

## Why (efficiency)

| | State machine | Lint (chosen) | Review only |
| --- | --- | --- | --- |
| Guarantee for the tested states | Full | Same, for the listed rules | None |
| Code | ~1,500 lines | ~200 lines | 0 |
| A scenario can script any legal sequence | Hard (must drive the model) | Yes | Yes |
| Failure message | Model went somewhere odd | Rule, device, time, values | — |

## Consequences

- New impossibilities need a new rule with a good and a bad test case.
- Faults (frozen values) are applied after lint and may show odd states on purpose.

## How we'd improve it

Timing rules (floor-to-floor time), and switch to a model only if the diagnostic tier (board I/O) needs interlocks the rules can't express.
