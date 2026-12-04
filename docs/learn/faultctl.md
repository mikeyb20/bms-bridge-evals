# faultctl: one API to break the lab on purpose

## 1. What it is

faultctl is the lab's fault switchboard. You tell it *what* should go wrong ("drop ahu-1's link for 90 s", "swap elevator-1's word order") and it works out *where* to make that happen: faultbox for network faults, the sim for device faults, webhook-tap for delivery faults. It keeps a list of what is on, and undoes each fault cleanly, by hand or when its duration runs out.

Its API is a contract (`contracts/faultctl.openapi.yaml` v0.1.1), because the evals, the demo script and the fault-lab panel all drive it. The bridge never calls it and has no idea it exists.

## 2. Where it sits

```mermaid
flowchart LR
  H[harness / demo / panel] -- POST /faults, DELETE /faults/id --> FC[faultctl :8080]
  FC -- POST /control/link --> FB[faultbox]
  FC -- GET /maps, PUT /control/faults --> SIM[ahu-sim, elevator-sim]
  FC -- PUT /control/rules --> T[webhook-tap]
  BR[bridge] -. never .-> FC
```

## 3. How it interacts

| Fault | Layer | What faultctl does | Params (defaults) |
| --- | --- | --- | --- |
| `link_drop` | network | faultbox route of the device's endpoint → `reset` or `blackhole`. Every device behind that endpoint drops with it, as when a real gateway reboots | `mode: reset` |
| `byte_order_swap` | device | Sim serves 32-bit values in another word order; refused for a device with no 32-bit points, since nothing would show | swap the word order |
| `downstream_link_lost` | device | Sim freezes values; the link_health bit drops or the heartbeat stops, whichever the map declares | from the map |
| `alarm_storm` | device + transport | Sim chatters one bool point, and the tap replays each webhook for that device | `period: 0.5s`, `replay: 5` |

| Call | Answer |
| --- | --- |
| `POST /faults {fault, target{site, device, point?}, params?, duration?}` | 201 with the instance (id, layer, started_at, expires_at) |
| Bad params, unknown device, or a knob another fault holds | 400 with the reason |
| A lab component failed | 502 |
| `GET /faults` | Active faults, oldest first |
| `DELETE /faults/{id}` | 204; 404 if not active |

**Look up, don't configure.** faultctl finds a device by asking every sim's `/maps` each time. It never keeps its own device list, so a restarted sim or a new scenario can't leave it pointing at stale state.

**Claims.** Each fault claims the knobs it turns ("word order of site-001/elevator-1", "link :1503"). A second fault that wants the same knob gets 400 instead of silently overwriting the first. Two faults on different knobs of the same device are fine: a word swap and a chatter can run together.

**Layered parts.** A sim has one fault setting per device, and the tap one rule list. faultctl keeps each active fault's part separately and sends the merge, so reverting one fault removes only its part. See [ADR 0006](../adr/0006-faultctl-claims-and-layers.md).

**A failed revert stays listed.** If undoing a fault fails (a sim is down), the fault stays in `GET /faults`. A test then sees a dirty lab instead of believing it is clean.

## 4. Why we chose it

| Option | One place for evals and demo | Faults at the right layer | Effort | Verdict |
| --- | --- | --- | --- | --- |
| **Thin Go service over each component's control API** (chosen) | Yes | Yes | ~500 lines | Small, and the layers stay honest |
| Harness calls faultbox, sims and tap directly | No (demo and panel would copy it) | Yes | Less now | Duplicated logic, no shared list of what's on |
| Chaos tool (Chaos Mesh, Pumba) | Partly | Network only, can't swap words or freeze a controller | Kubernetes or privileged containers | Wrong layer for device faults |
| toxiproxy API | Partly | Network only | Low | Same gap |

## 5. Limits

- State lives in memory. Restart faultctl and it forgets what it turned on (the components keep it); a fresh compose project per scenario covers this.
- A target is one device. "Every AHU on site-001" is a loop in the caller.
- No faults yet for the CMMS side beyond what the tap can do (an outage is a `drop` rule).

## 6. How we'd improve it

- On start, read each component's state and adopt or clear what it finds.
- A `GET /faults/catalogue` that serves the params schema, so the panel builds its form from it.
- Fault schedules ("link_drop at 30 s for 90 s, then byte_order_swap") so a demo runs hands-off.

## 7. Try it

```sh
curl -X POST localhost:8080/faults -d '{"fault":"link_drop","target":{"site":"site-001","device":"ahu-1"},"params":{"mode":"blackhole"},"duration":"90s"}'
curl localhost:8080/faults
curl -X DELETE localhost:8080/faults/f1
```

## 8. Interview check

1. Why inject a word-order swap in the device, but a link drop in the network?
2. What should happen when two faults want to change the same setting?
3. Why is "revert failed, fault still listed" better than "revert failed, fault removed"?
4. Why should a fault API look devices up each time instead of caching them?
