# scenario-lint: no eval runs on an impossible building

## 1. What it is

scenario-lint reads a timeline and its device map and rejects any stretch where the device does something no real one can: an elevator running with its doors open, doors open between floors, a fan proven running long after its command dropped. The sims run it at start and refuse an impossible timeline, and `evalkit lint` runs it on its own before a scenario is written into a test.

## 2. Where it sits

```mermaid
flowchart LR
  TL[timeline.yaml] --> L[scenario-lint]
  MAP[map.yaml] --> L
  L -- clean --> SIM[sim starts]
  L -- impossible --> X[sim exits with the rule and the time]
  L -. evalkit lint .-> CI[CI step]
```

## 3. How it interacts

The linter works out the state at every moment a value changes (`ChangeTimes`), turns values into labels from the map (`door_state` 2 → `open`), and checks each rule. A rule runs only when the map has every point it names, so the AHU rules never fire on an elevator.

| Rule | Family | Impossible because | Grace |
| --- | --- | --- | --- |
| `running-doors-not-closed` | elevator | The door locks are in the safety chain; open doors stop the car | 0 |
| `doors-open-outside-door-zone` | elevator | Doors only unlock inside the door zone at a landing | 0 |
| `running-without-direction` | elevator | A running car is going up or down | 0 |
| `phase-1-without-recall-landing` | elevator | Phase I recall always goes to the main or alternate landing | 0 |
| `fire-hat-outside-fire-service` | elevator | The flashing fire hat is a fire service indication | 0 |
| `fan-proven-with-command-off` | ahu | With no hand/auto point in the map, a fan only runs when commanded | 10 s (spin-down) |

A problem reads like `elevator-1: running-doors-not-closed at 10s until the end: running=true, door_state=open (...)`.

The tests seed three impossible timelines (`lab/internal/lint/testdata/impossible/`). Each names the rule it breaks in its header, and must be rejected for that rule and nothing else. Every built-in timeline must lint clean, and every rule has one good and one bad case, so a rule that never fires or always fires is caught.

## 4. Why we chose it

| Option | Catches impossible states | Code | Lets a test script any order of events | Verdict |
| --- | --- | --- | --- | --- |
| **Lint scripted timelines** (chosen) | Yes, for the listed rules | ~200 lines | Yes | Same guarantee as a state machine for the cases we test, at a fraction of the code (spec D-24) |
| Elevator state machine in the sim | Yes, by construction | ~1,500 lines plus tests | No: events come from the model | Weeks, and every new scenario fights the model |
| Trust the scenario author | No | 0 | Yes | One typo makes a pass or fail mean nothing |

See [ADR 0008](../adr/0008-lint-not-state-machine.md).

## 5. Limits

- It only knows the rules listed. A new impossibility needs a new rule (and a good and a bad case).
- Rules look at one device. "Two cars at the same landing with the same door" isn't checked, and doesn't need to be in v1.
- It checks the script, not faults. A fault that freezes values mid-run (downstream link lost) can produce an odd-looking state on purpose; that is the point of the fault.

## 6. How we'd improve it

- Rules for timing: a car can't move from floor 1 to floor 5 in one second.
- AHU rules once the map has hand/auto and damper points (freeze stat tripped with the fan still running in auto).
- A rule file in YAML so a field tech could add a rule without Go.

## 7. Try it

```sh
evalkit lint                                    # every built-in timeline
evalkit lint -timeline elevator-1=my-scenario.yaml
evalkit lint -map my-map.yaml -timeline my-dev=my-scenario.yaml
```

## 8. Interview check

1. Why is a door lock part of the elevator safety chain?
2. What is the door zone, and why can doors only open inside it?
3. Why does a fan rule need a grace period when a door rule doesn't?
4. Why lint a script rather than model the machine, and when would you switch?
