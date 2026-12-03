# The harness: running a scenario end to end

## 1. What it is

The harness is the program that decides pass or fail. For each scenario it starts a fresh copy of the whole system (sims, faultbox, webhook-tap, the bridge and the mock CMMS) with docker compose, checks the starting state, breaks something on purpose, and then checks what the bridge did about it, only through the same doors a customer would use: the bridge's `/status`, the CMMS's API, and the lab's own counters.

## 2. Where it sits

```mermaid
flowchart LR
  H[harness] -- docker compose up/down --> ST[(eval stack: project eval-scenario-seed)]
  H -- GET /status --> BR[bridge]
  H -- GET work-orders, events --> CM[cmms-mock]
  H -- POST /control/link, GET /stats --> FB[faultbox]
  H -- POST /control/set, GET /map --> SIM[sims]
  H -- GET /deliveries --> T[webhook-tap]
  H --> R[junit.xml + summary.json + evidence per run]
```

## 3. How it interacts

Every run follows design/13:

| Step | What happens | Fails as |
| --- | --- | --- |
| 1. Up | Compose project `eval-<scenario>-<seed>`, images pinned by the caller, every port on a random localhost port | `stack:` with the compose output |
| 2. Map agreement (AC-07) | Each sim's live `/map` diffed against the site file the bridge loaded | `AC-07:` with every field that disagrees |
| 3. Baseline | All devices `up`, 0 open work orders | `baseline:` |
| 4. Fault | Through faultbox (network), the sims (device) or webhook-tap (transport) | — |
| 5. Assert | "Eventually within" a budget computed from the config, then "holds for" windows where nothing extra may happen | The AC id, what was expected, and the last thing actually observed |
| 6. Revert + recovery | Same style | AC id |
| 7. Every run: no writes (AC-01) | faultbox saw only FC 01–04 on every route | `AC-01:` with the function codes seen |
| 8. Evidence | `/status`, work orders, events, CMMS stats, faultbox and sim counters, tap deliveries, compose logs saved; stack removed | — |

**Budgets, not sleeps.** A wait is `on_delay + 3 × poll + webhook budget` from the YAML in use. Comm loss adds `comm_loss_cycles × (poll + timeout)` before that. A unit test fails if the harness's timing constants drift from the eval YAML.

**Randomized targets.** `link-drop` picks the device (AHU or elevator) and the drop style (RST or silent blackhole) from the seed, so the bridge can't pass by special-casing one device. The seed is in every report, and re-running with it repeats the same choices.

**The bridge never knows.** The bridge container gets the agreed runtime env only (id, webhook URL, secret, token, settings file). A unit test fails if any eval/fault/seed variable appears in its environment.

## 4. Why we chose it

| Option | Isolation | Speed | Effort | Verdict |
| --- | --- | --- | --- | --- |
| **Go harness driving compose, one project per run** (chosen) | Full: fresh DB and counters per scenario | ~20–120 s per scenario | Moderate | Same tools a developer uses locally; failures replay by seed |
| Testcontainers-go | Same | Same | Adds a dependency and its Docker API client | Fine, but compose files double as the demo stack |
| One long-lived stack, reset between scenarios | Weak: leaked state between scenarios | Fastest | Needs reset hooks in builder code | Reset hooks would be test flags in the bridge, which the spec forbids |
| Bash + curl | Same as chosen | Same | Low at first | Assertions with timing and good error messages get unreadable fast |

## 5. Limits

- Runs scenarios one after another; a full v1 run is minutes, fine for PRs, slow for the nightly 5-seed hunt (parallel projects would fix it).
- Needs Docker and the bridge images; it can't run on a machine without them.

## 6. How we'd improve it

- Run independent scenarios in parallel compose projects.
- Pin every image by digest in the report, not only by tag.
- A small stub "bridge that does the right thing" and one that doesn't, to self-test the harness without the real bridge.

## 7. Try it

```sh
cd harness
go run ./cmd/harness run -list
BRIDGE_IMAGE=ghcr.io/mikeyb20/bms-bridge/bridge:main \
CMMS_IMAGE=ghcr.io/mikeyb20/bms-bridge/cmms-mock:main \
LAB_IMAGE=ghcr.io/mikeyb20/bms-bridge-evals:<tag> \
go run ./cmd/harness run -scenario link-drop -seed 7
```

## 8. Interview check

1. Why compute wait budgets from the config instead of sleeping a fixed time?
2. What does a "holds for" check catch that an "eventually" check can't?
3. Why randomize the target device, and how do you still replay a failure?
4. Why check map agreement before every scenario?
5. Why must the system under test have no idea it's being tested?
