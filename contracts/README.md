# Contracts v0

> Destination: `bms-bridge-evals/contracts/`. Owned by the eval side; changes need Michael's approval. The builder reads these and never edits them.

| File | Describes | Producer | Consumer |
| --- | --- | --- | --- |
| `webhook-event.schema.json` | Alarm event body the bridge POSTs | bridge | cmms-mock, webhook-tap, harness |
| `cmms-api.openapi.yaml` | cmms-mock HTTP API incl. heartbeats and events | cmms-mock | bridge, harness, GUI screen 4 |
| `bridge-status.openapi.yaml` | `/healthz`, `/status`, `/status/devices/{id}`, `/debug/raw`, `/api/v1/shelves` | bridge | GUI, harness, `bridge shelve` CLI |
| `faultctl.openapi.yaml` | Fault injection API | faultctl (evals) | harness, demo, fault lab panel |
| `device-map.schema.json` | Per-site YAML device map | humans | bridge (load-time validation, `bridge validate`), sims (map agreement) |
| `bridge-config.schema.json` | Optional bridge-wide settings file `bridge.yaml` (timers, notify budget, default timezone); all fields defaulted (D-35) | humans, eval site files | bridge |
| `condition-vectors.json` | Expected results for the `condition` rule language (rev 4.3). In `points`, `<point>_for_s` gives the seconds a point has held its value | evals | any `ConditionEngine` |

Versioning: `schema_version` in payloads and maps; a breaking change bumps it and ships with a migration note. v0 means fields may still be added before M1a closes; nothing is removed without a decision-log entry.
