# Simulators: scripted Modbus devices

## 1. What it is

A simulator ("sim") is a small program that pretends to be a piece of building equipment. To the bridge it looks exactly like a real air handler controller: it answers Modbus TCP requests on port 502 with register values. Instead of real sensors, its values come from a **timeline**, a short YAML script that says "supply air is 13 °C, then at 30 s the freeze stat trips".

The AHU sim (M-03) serves the six core AHU points: supply air temperature (`sat`), its setpoint (`sat_sp`), fan command and fan status, filter differential pressure, and the freeze stat.

The elevator sim (M-03, reshaped in M-19) is a **group gateway**: one Modbus endpoint (`elevator-gw`, reached at `faultbox:1503`) with two cars behind it. Car 1 is unit id 1, car 2 is unit id 2. That is how elevator monitoring usually arrives on site: one gateway box per group, not one IP per car. Each car's map says how the gateway tells you its controller link is healthy (`link_health`): car 1 has a status bit (`gw_ctrl_comm_ok`), car 2 has a heartbeat counter (`ctrl_heartbeat`) that ticks once a second and goes stale if the controller is gone.

## 2. Where it sits

```mermaid
flowchart LR
  TL[timeline.yaml<br/>engineering values] --> SIM[ahu-sim]
  MAP[map.yaml<br/>register map] --> SIM
  SIM -- Modbus TCP :502 --> FB[faultbox :1502] -- Modbus TCP --> BR[bridge]
  SIM -- HTTP /maps /map /timeline /stats --> H[harness / probe]
  FC[faultctl] -. PUT /control/faults .-> SIM
```

The elevator sim is the same program with two device maps; both units share one clock, so "car 1 and car 2 at t = 30 s" is one instant.

## 3. How it interacts

| Input | What the sim does | Output |
| --- | --- | --- |
| `map.yaml` (device-map contract form) | Indexes every point by table and address | `GET /map`: the same map as JSON, with `endpoint.address` set to where the bridge should connect (faultbox) |
| `timeline.yaml` | At time *t* works out each point's engineering value: initial values, then every event with `at ≤ t`, then seeded noise | `GET /timeline`: the values right now, the tick and seed |
| FC 01/02/03/04 read | Encodes the engineering value to raw: `raw = (value − offset) / scale`, flips `invert` bits, lays 32-bit values out in the map's byte/word order | Registers or bits |
| FC 05/06/15/16 write | Refuses with exception 01 (illegal function) and counts it | `GET /stats.writes_refused` |
| Request for a unit id the gateway doesn't have | Exception 0x0B (gateway target failed to respond), what a gateway says for an absent unit | `GET /stats` |
| `GET /maps` | Every device on this endpoint | The harness and faultctl use it to find devices |
| `PUT /control/faults?device=` | Plays device-layer faults over the timeline (below) | `GET /stats.<device>.faults` shows what is on |
| Unmapped address inside a block read | Returns 0, like most controllers with a sparse map | — |

**Engineering vs raw.** The timeline is written in what a technician would read on a screen (13.0 °C, "tripped"). The map says how that becomes wire data. `freeze_stat` is a normally closed contact: healthy = closed = raw 1; tripped = open = raw 0; so the map says `invert: true` and a trip is served as raw `false`. `filter_dp` is an `int16` with `scale: 0.1`, so 123.4 Pa goes on the wire as 1234. This split is what lets the decode-vector eval (AC-05) say exactly what the bridge should show for a given raw value.

**Determinism.** A point's value at time *t* is a pure function of (timeline, seed, *t*). Noise is a hash of (seed, point, tick), not a random number generator stepping forward, so it doesn't matter how often or in what order anything reads. Replaying a failure needs only the seed.

**Counters.** A timeline can declare `counters: {ctrl_heartbeat: {step: 1, wrap: 65536}}`: the value is `initial + step × tick`, modulo `wrap`. That is a heartbeat without writing one event per second.

**Device-layer faults (M-19).** These are what goes wrong *inside* the equipment, so they live in the sim; network faults live in faultbox. faultctl sets them; the bridge never can.

| Fault | What the sim does | Real-world cause |
| --- | --- | --- |
| `word_order` | Serves 32-bit values in another word order; `/map` still shows the old one | Gateway swapped or firmware updated, the integrator's map is now wrong |
| `chatter` | One bool point flips every period | Worn contact, loose wire on a dry contact |
| `downstream: link_health_bit` | Values freeze; the link_health bit reads false | Gateway is up, the controller behind it is gone (serial cable, controller rebooting) |
| `downstream: counter_frozen` | Values freeze, heartbeat stops ticking | Same, on a gateway that only offers a heartbeat |
| `silent` | This unit stops answering; the gateway returns 0x0B for it, the other car keeps answering | One car's controller dead, group gateway fine |

**One instant per request.** All values in one Modbus request are taken at the same instant, so a 32-bit float is never "torn" (high word from before an event, low word from after).

## 4. Why we chose it

| Option | Realism | CPU / network | Build effort | Determinism | Verdict |
| --- | --- | --- | --- | --- | --- |
| **Scripted timeline + independent Modbus server library** (chosen) | Real Modbus TCP on the wire | Negligible | ~400 lines | Exact (pure function of seed, *t*) | Proves wire behaviour with replayable runs |
| Full physics model (thermal mass, fan curves) | Higher | More | Weeks | Hard (numerical drift) | Overkill: we test the bridge, not HVAC physics |
| Real PLC or soft-PLC | Highest | — | Hardware or licence | Poor | That's the B0/B1 bench (M4), not CI |
| Mock the bridge's Modbus client in Go tests | None on the wire | Lowest | Low | Exact | Would need bridge code (breaks AC-48) and skips the network |

Coherence (no "running with doors open") comes from [scenario-lint](scenario-lint.md), not a state machine: the sim refuses to start on an impossible timeline, which gives the same guarantee for far less code (spec D-24, [ADR 0008](../adr/0008-lint-not-state-machine.md)).

One process serves the whole gateway rather than one process per car: see [ADR 0005](../adr/0005-gateway-sim.md).

The Modbus server is `github.com/simonvetter/modbus` (MIT), not hand-written, so the sim and the bridge's own client are independent implementations of the protocol. See [ADR 0003](../adr/0003-sim-modbus-server-library.md).

## 5. Limits

- No physics: if a timeline says the fan stops, `sat` doesn't drift unless the timeline says so.
- A gateway has one fixed set of units; a unit can go silent but not be added at run time.
- Faults freeze or flip values; they don't model a slow controller (high latency per unit). faultbox covers latency for the whole endpoint.
- Unmapped addresses read 0. Some real devices throw exception 02 instead; a strict-gap fault will cover that later.
- 32-bit types only up to `float32`/`uint32`; `float64` isn't in the device-map contract.

## 6. How we'd improve it

- Add ramps (`ramp: {point: sat, to: 18, over: 5m}`) so deviation rules can be exercised without many events.
- Serve diagnostic-tier bits (`bit:` in the map) for v1.x.
- A tiny state machine for the elevator only if the diagnostic tier needs interlocks the lint can't express.

## 7. Try it

```sh
docker run --rm -p 8080:8080 -p 502:502 ghcr.io/mikeyb20/bms-bridge-evals:<tag> ahu-sim
curl localhost:8080/map
curl localhost:8080/timeline
curl localhost:8080/maps
# freeze car 2 (its heartbeat stops):
curl -X PUT 'localhost:8080/control/faults?device=elevator-2' -d '{"downstream":"counter_frozen"}'
# read through faultbox with the reference decoder:
evalkit probe -sim http://localhost:8080 -modbus localhost:1502
```

## 8. Interview check

1. Why keep the script in engineering units and the encoding in the map?
2. What goes wrong if a 32-bit value's two registers are read at different instants?
3. Why hash (seed, point, tick) instead of stepping a random generator?
4. Why use a different Modbus implementation in the sim than in the bridge?
5. What does an NC freeze stat read when the wire breaks, and why is that the safe failure?
6. A gateway answers but every value is frozen. How would you tell that apart from a quiet building?
7. Why put "one car is dead" in the sim but "the gateway is unplugged" in faultbox?
