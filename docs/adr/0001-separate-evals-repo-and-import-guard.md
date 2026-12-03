# ADR 0001: Separate evals repo, guarded against bridge imports

- Status: Accepted (spec D-01, D-02, D-03; implemented M-01)
- Date: 2026-12-03

## Context

bms-bridge is a portfolio piece whose credibility rests on proving it handles field faults correctly. The bridge and its evals are written by different agents. If the evals sit where the builder can edit them, or if the evals call bridge internals, a green check stops meaning "the service works".

## Options

1. One repo, evals under `evals/` with CODEOWNERS.
2. Separate public repo, builder has read-only access; evals test through public interfaces only.
3. Separate repo with hidden (private) evals.

## Decision

Option 2. The evals repo is public and read-only to the builder (D-01). Every Go module here is checked in CI with `go list -deps -test ./...` and `go list -m all`; any path segment exactly `bms-bridge` fails the build (AC-48). A canary module that imports a fake bridge package proves on every run that the guard can fail.

## Why (efficiency)

| | Option 1 | Option 2 | Option 3 |
| --- | --- | --- | --- |
| Builder can weaken evals | Yes, if a review slips | No (token is read-only) | No |
| Evals can white-box the bridge | Yes | No (guard) | No (guard) |
| Builder can see what's tested | Yes | Yes | No |
| CI cost | 0 | ~2 s guard | ~2 s guard |
| Cross-repo setup | None | Pinned tag + required check | Same, plus secrets for a private checkout |

Hidden evals (3) would stop the builder tuning to tests, but the spec prefers the builder knowing the target; the planted-bug catalogue (M-24) is the one hidden part.

## Consequences

- The bridge pins an evals release tag; new evals reach the bridge only when Michael tags a release.
- Contracts live here, so the builder can't move the goalposts by editing them.
- Any new Go module must be guarded; `scripts/guard-all.sh` finds every `go.mod`, so a new module can't be missed.

## How we'd improve it

Bind the required check to this workflow's GitHub App (Q-09) so a fake status can't satisfy it; add a lint that the harness only calls documented endpoints.
