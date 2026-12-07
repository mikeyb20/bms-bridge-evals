# bms-bridge-evals

Black-box evals, simulators and fault lab for [bms-bridge](https://github.com/mikeyb20/bms-bridge), a Go service that reads building equipment over Modbus (BACnet in v2), maps registers to named points, and opens de-duplicated work orders in a CMMS when points alarm.

**This repo decides whether the bridge works.** It is built by a different agent from the bridge, the bridge's builder can read it but never change it, and nothing in here imports bridge code. The bridge's pull requests run these evals at a pinned release tag, and that result is a required check.

## What lives here

| Path | What it is | Status |
| --- | --- | --- |
| `contracts/` | Machine-readable contracts both sides build against: webhook schema, CMMS API, bridge status API, faultctl API, device-map schema, condition vectors. Contracts win over prose. Changes need Michael's approval. | v0 (M-01) |
| `harness/` | Go module that brings up the compose stack per scenario, injects faults, and asserts end state through public interfaces only. | Empty shell (M-01); scenarios from M-09 |
| `lab/` | Go module for the fault lab: `ahu-sim`, `elevator-sim`, `faultbox` (Modbus-aware TCP proxy), `webhook-tap` (HTTP proxy that counts real deliveries), `faultctl` (fault injection API), plus `probe` (reads a sim through faultbox with the reference decoder). One image, component picked by argument. | `ahu-sim`, `faultbox`, `probe` (M-03); `elevator-sim`, `webhook-tap` (M-09); `faultctl`, `lint` (M-19) |
| `lab/sims/<family>/` | Each sim's register map (`map.yaml`, served at `/map`) and default timeline | AHU (M-03), elevator gateway tier (M-09) |
| `scripts/` | CI checks: the no-bridge-deps guard and its self-test, contract structure check. | M-01 |
| `docs/learn/` | Learning pages: what each part is, why it was chosen, how we'd improve it. | Growing |
| `docs/adr/` | Architecture Decision Records for eval-side choices. | Growing |

## Rules this repo enforces

1. **No bridge imports (AC-48).** CI runs `go list -deps -test ./...` and `go list -m all` on every Go module here and fails if any path has a segment named `bms-bridge`. A self-test proves the guard rejects a module that imports a fake `github.com/mikeyb20/bms-bridge/x`, so the guard can't silently rot into always-green. See [docs/learn/eval-separation.md](docs/learn/eval-separation.md).
2. **Public interfaces only.** The harness talks to compose, faultctl, the bridge's `/status` and `/metrics`, the CMMS API and webhook-tap. Nothing else.
3. **Evals must be able to fail.** Every planted bug in the (private-to-this-repo) catalogue must turn at least one eval red (AC-50, from M-24).
4. **No flake tolerance.** A flaking eval is a bug in this repo. No quarantine, no retry-until-green (AC-52).

## Using the lab image

Release tags publish `ghcr.io/mikeyb20/bms-bridge-evals:<tag>`:

```sh
docker network create lab
docker run -d --name ahu-sim  --network lab ghcr.io/mikeyb20/bms-bridge-evals:<tag> ahu-sim -advertise faultbox:1502
docker run -d --name faultbox --network lab -p 1502:1502 -p 8080:8080 ghcr.io/mikeyb20/bms-bridge-evals:<tag> faultbox -route :1502=ahu-sim:502
docker run --rm --network lab ghcr.io/mikeyb20/bms-bridge-evals:<tag> probe -sim http://ahu-sim:8080 -modbus faultbox:1502
curl localhost:8080/stats   # faultbox: frames by function code, connections
```

| Component | Ports | HTTP endpoints |
| --- | --- | --- |
| `ahu-sim` | Modbus 502, HTTP 8080 | `/healthz`, `/maps`, `/map?device=`, `/timeline?device=`, `/stats`, `/control/faults?device=` |
| `faultbox` | one per `-route`, HTTP 8080 | `/healthz`, `/stats` |
| `elevator-sim` | Modbus 502 (gateway, units 1 and 2), HTTP 8080 | same as ahu-sim |
| `webhook-tap` | proxy 8090, HTTP 8080 | `/healthz`, `/deliveries?after=N&path=…`, `/stats`, `/control/rules`, `/control/clock` |
| `faultctl` | HTTP 8080 | `/healthz`, `GET/POST /faults`, `DELETE /faults/{id}` ([contract](contracts/faultctl.openapi.yaml)) |
| `lint` | none (one-shot) | `evalkit lint [-timeline device=file]` exits 1 on an impossible timeline |

The image is distroless (no shell), so compose health checks use the binary itself:

```yaml
healthcheck:
  test: ["CMD", "/evalkit", "healthcheck"]
```

## Running the checks locally

```sh
(cd harness && go test ./...)
(cd lab && go test ./...)
scripts/guard-selftest.sh   # guard must reject the canary and accept the harness
scripts/guard-all.sh        # guard every module
python3 scripts/check_contracts.py contracts
python3 scripts/check_sim_maps.py
```

## Spec

The spec (rev 5) is the source of truth; milestones are cited by ID (M-01 …). Eval-side milestones: M-01 scaffold, M-03 AHU sim + faultbox, M-09 elevator sim + harness v0, M-19 fault hooks + faultctl, M-20 normal-operation scenarios, M-21 failure scenarios, M-24 planted bugs + nightly flake hunt.

## License

MIT. See [LICENSE](LICENSE).
