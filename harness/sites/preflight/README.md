# Pre-flight broken site dirs (AC-40)

Each directory is a copy of `../eval/` with exactly one seeded error. `bridge validate --config <dir>` must exit non-zero on each, and faultbox must see 0 connections while it runs (validate is offline).

| Dir | Seeded error | Real-world cause |
| --- | --- | --- |
| `bad-address/` | `filter_dp` at input address 70000 (past the 16-bit address space) | Typo, or a 5/6-digit "4xxxxx" register reference pasted in as an offset |
| `unknown-rule-point/` | `freeze_stat_trip` names point `freeze_stats` | Rule edited after a point rename |
| `shared-address/` | `ahu-1` (endpoint id `ahu-1`) moved to `faultbox:1503`, the address of endpoint `elevator-gw` | Two devices behind one gateway, declared as separate endpoints: the bridge would open two sessions to a gateway that allows one |
