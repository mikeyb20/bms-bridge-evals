# bms-bridge-evals: rules for agents working here

- This repo is eval-owned. The bridge repo (mikeyb20/bms-bridge) is read-only from here: never push to it, never open PRs on it. Bridge bugs found by an eval become issues in bms-bridge.
- Never import bridge code. `scripts/guard-all.sh` must pass; `scripts/guard-selftest.sh` must keep proving the guard can fail.
- Test only through public interfaces: compose, faultctl, `/status`, `/metrics`, the CMMS API, webhook-tap.
- `contracts/` changes need Michael's approval and a decision-log entry in the spec. Never edit a contract to make an eval pass.
- The planted-bug catalogue (`mutants/`, M-24) is never described to the builder.
- Flakes are bugs here: no quarantine, no retries, no sleeps tuned by hand. Wait times come from the YAML in use (on_delay + 3 x poll + webhook budget).
- Every component gets a `docs/learn/` page (what it is, where it sits, how it interacts, why chosen with an efficiency column, limits, how we'd improve, try it, interview check). Every real choice gets an ADR in `docs/adr/`.
- Go, stdlib first. Each Go module is listed in the CI `go` matrix.
