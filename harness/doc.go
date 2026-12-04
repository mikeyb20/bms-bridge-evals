// Package harness runs bms-bridge eval scenarios against a docker compose
// stack and checks the end state through public interfaces only: compose,
// faultctl, the bridge's /status and /metrics, the CMMS API and webhook-tap.
//
// It must never import bridge code. CI enforces that with
// scripts/check-no-bridge-deps.sh (AC-48). Scenarios arrive in M-09.
package harness
