// Package lab holds the eval-side fault lab: simulators, faultbox,
// webhook-tap and faultctl. All of them ship in one container image,
// ghcr.io/mikeyb20/bms-bridge-evals, and the first argument picks the
// component.
//
// At v0.0.1 (M-01) every component is a placeholder that only answers
// GET /healthz, so the bridge repo's compose file can pin the image before
// the real components exist. M-03 replaces ahu-sim and faultbox, M-09
// elevator-sim and webhook-tap, M-19 faultctl.
package lab
