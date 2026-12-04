# faultbox: the wire between the bridge and the equipment

## 1. What it is

faultbox is a TCP proxy that sits on the network path between the bridge and every simulated device. The bridge's config points at `faultbox:1502`, not at the sim. It passes everything through unchanged until told otherwise. Since M-09 it can drop a link two ways (below); later it injects more of the faults that happen on real sites at this layer: a link that resets, a link that silently swallows packets (blackhole), a gateway that swaps word order.

Even as a pass-through it is a **witness**: it reads every Modbus frame the bridge sends and counts it by function code, and it tracks how many connections are open at once.

## 2. Where it sits

```mermaid
flowchart LR
  BR[bridge] -- TCP :1502 --> FB[faultbox] -- TCP :502 --> SIM[ahu-sim]
  FB -- GET /stats --> H[harness]
  FC[faultctl M-19] -. inject/revert .-> FB
```

## 3. How it interacts

| Direction | Handling |
| --- | --- |
| Bridge → sim | Parsed as Modbus TCP frames: 7-byte MBAP header (transaction id, protocol id 0, length 2–254, unit id), then the PDU whose first byte is the function code. Each frame is counted and forwarded whole. |
| Sim → bridge | Copied unparsed. |
| Malformed header | Counted (`malformed_conns`), then the rest of the connection is copied raw. faultbox never "fixes" what a broken client sends. |
| Upstream down | Client connection closed, `dial_failures` counted. |

**Link modes (M-09)**, set through the internal `POST /control/link {"route": ":1502", "mode": ...}` that faultctl drives:

| Mode | Real-world equivalent | What the bridge sees |
| --- | --- | --- |
| `pass` | Healthy network | Normal replies |
| `reset` | Gateway reboot, switch port bounce | Open connections get a TCP RST; new ones are reset on connect. Errors arrive at once |
| `blackhole` | Cable pulled behind a switch, firewall silently dropping | Connections open but nothing ever answers. Only timeouts: the slower, harder case to detect |

A route is named by its configured listen address (`:1502`), its bound address, `:<bound port>`, or its upstream (`ahu-sim:502`). faultctl uses `:<port>` taken from the device's published endpoint address.

**Never-reachable devices (M-19).** `-start-mode :1504=reset` puts a route in a fault mode from the very first connection. That models a device listed in the site file that was never commissioned or is on a dead VLAN: the bridge must report it unreachable from boot, not just after it was once seen.

On the way back from `blackhole` to `pass`, connections that were held are closed, because their byte stream is out of step (a real TCP stack would also give up on them).

`GET /stats` per route (also `mode`, `reset_conns`, `blackholed_conns`): `conns_active`, `conns_max`, `conns_total`, `dial_failures`, `frames_by_fc`, `write_frames`, `malformed_conns`.

**Why it counts writes the bridge should never send.** The bridge is read-only by construction (no write function codes compiled in). AC-01 says faultbox sees 0 frames with FC 05, 06, 15 or 16 across a whole eval run. faultbox also counts FC 22 (mask write) and 23 (read/write multiple) as writes, since both change device state; that's stricter than the AC on purpose.

**Why it tracks concurrent connections.** Gateways often accept only one or two TCP connections. AC-02 checks the bridge's `max_conns: 1` really means one connection, measured on the wire, not reported by the bridge.

## 4. Why we chose it

| Option | Sees real traffic | Can inject network faults | Effort | Verdict |
| --- | --- | --- | --- | --- |
| **Own Modbus-aware Go proxy** (chosen) | Yes, frame by frame | Yes, at the right layer | ~250 lines | Exactly what the evals need |
| toxiproxy | Bytes only | Latency, reset, timeout | Low | Can't count function codes or swap words |
| tc/netem on the docker network | No | Loss, delay | Medium, needs privileges | Not frame-aware; flaky in CI |
| Count in the sim | Yes | No | Lowest | The sim isn't independent of scenario wiring; a second witness is stronger |

## 5. Limits

- Frame-aware only in the client → server direction.
- One upstream per route; a route maps one listen port to one sim. Many devices behind one IP is the [gateway sim](simulators.md), so a link drop takes every unit behind that port down together, as on site.
- Counters are cumulative per process; scenarios start a fresh compose project, so they start at zero.

## 6. How we'd improve it

- Add a reset endpoint so a long-lived lab can zero counters between demo runs.
- Record a pcap per scenario for the evidence bundle.
- A BACnet/IP (UDP, BVLC-aware) sibling for v2.

## 7. Try it

```sh
evalkit faultbox -route :1502=ahu-sim:502
evalkit faultbox -route :1502=ahu-sim:502 -route :1504=ahu-sim:502 -start-mode :1504=reset
curl localhost:8080/stats
```

## 8. Interview check

1. What's in a Modbus TCP MBAP header, and what does its length field count?
2. Why is a proxy a better witness for "the bridge never writes" than the bridge's own logs?
3. Which Modbus function codes change device state?
4. Why does a gateway's connection limit matter to a BMS integrator?
