# Eval separation: why the evals live in their own repo, and how we keep them honest

## 1. What it is

The bridge is tested by a second codebase that it cannot change. This repo holds the simulators that pretend to be an elevator controller and an air handler, the fault lab that breaks things on purpose, and the harness that checks what the bridge did about it. It only sees the bridge the way a customer would: through its network ports and APIs.

The first piece built here (M-01) is a **dependency guard**: a CI check that fails if any Go code in this repo imports bridge code. If the harness could call bridge functions directly, it could "test" a code path the real service never runs, and a passing eval would prove nothing.

## 2. Where it sits

```mermaid
flowchart LR
  subgraph evals["bms-bridge-evals (this repo)"]
    SIM[sims] --> FB[faultbox]
    WT[webhook-tap]
    FC[faultctl]
    H[harness]
    G{{CI guard:<br/>no bridge imports}}
  end
  subgraph bridge["bms-bridge (builder repo)"]
    B[bridge]
    C[cmms-mock]
  end
  FB -- Modbus TCP --> B
  B -- webhooks --> WT --> C
  H -. HTTP only .-> B
  H -. HTTP only .-> C
  H -. HTTP only .-> FC
  G -. checks .-> H
```

## 3. How it interacts

| In | Out | On failure |
| --- | --- | --- |
| Every Go module in this repo (`harness/`, `lab/`) | `go list -deps -test ./...` (every package the build and tests pull in) and `go list -m all` (every module in the graph) | Any path with a segment exactly `bms-bridge` fails CI and is printed. If `go list` itself errors, the guard fails too ("fail closed"), so a broken build never reads as "no bridge deps". |
| `scripts/testdata/guard-canary` (a tiny module that imports a fake `github.com/mikeyb20/bms-bridge/x` via a `replace`) | The guard must fail on it and name that path | If the guard passes the canary, the self-test fails CI. That catches the guard rotting into always-green (for example, someone loosening the pattern). |

Why the pattern is `(^|/)bms-bridge(/|$)` and not "contains `bms-bridge`": this repo's own module path is `github.com/mikeyb20/bms-bridge-evals/...`, which contains the text `bms-bridge`. Matching a whole path segment rejects the bridge and any fork of it, and accepts this repo.

Why `-test`: a test file can import packages that the normal build never sees. Without `-test`, a `_test.go` importing bridge internals would slip through.

Why also `go list -m all`: it catches a `require` of the bridge module in `go.mod` even before any code imports it.

## 4. Why we chose it

| Option | Catches | CPU / time | Build effort | Ops effort | Verdict |
| --- | --- | --- | --- | --- | --- |
| **Separate repo + `go list` guard + self-test** (chosen) | Direct imports, test-only imports, module requires, forks | ~1 s per module in CI | ~60 lines of shell | None | Strongest for the cost |
| Same repo, CODEOWNERS on `evals/` | Edits to evals (if reviews are enforced) | None | Low | Review discipline every PR | Builder can still read and import internals; one bad merge undoes it |
| Grep `.go` files for the import string | Literal imports only | Tiny | Trivial | None | Misses aliased paths, `go.mod` requires and transitive imports |
| `depguard` linter via golangci-lint | Direct imports | Seconds, plus tool install | Config file | Keep tool version current | Fine, but adds a tool and doesn't see the module graph |
| Go `internal/` visibility | Imports of `internal/` packages only | None | None | None | The bridge's public packages are still importable |

The separate repo (D-02) does the heavy lifting: the builder's token is read-only here, so it can't weaken an eval, a sim or a fault. The guard closes the opposite door: we can't white-box the bridge.

## 5. Limits

- It checks Go only. A future non-Go component here (for example a C BACnet sim in v2) needs its own check, or must stay out of the bridge's source entirely (it will: it talks BACnet/IP).
- It doesn't stop copying bridge code by hand into this repo. Review and the planted-bug check (M-24) cover that: copied logic would pass the same planted bugs the bridge has.
- It can't see runtime coupling, like reading a bridge container's files. The rule "public interfaces only" covers that, and the harness is reviewed against it.

## 6. How we'd improve it

- Run the guard as a Go test using `golang.org/x/tools/go/packages` for richer output, once a module needs that dependency anyway.
- Add a lint that the harness only uses HTTP clients pointed at the documented endpoints (M-09+).
- Pin the bridge image by digest in every scenario run (M-09), so "which bridge did we test" is never ambiguous.

## 7. Try it

```sh
scripts/guard-selftest.sh          # watch it reject the canary, then accept the harness
scripts/check-no-bridge-deps.sh harness
```

## 8. Interview check

1. Why is a passing test suite worthless if the tests can import the code under test's internals?
2. What does `go list -deps -test` show that `go list -deps` doesn't?
3. Why must a CI guard "fail closed" when its own tool errors?
4. How do you prove a guard can fail, and why bother?
5. What does separating the eval repo protect against that CODEOWNERS in one repo doesn't?
