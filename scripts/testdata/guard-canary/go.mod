// Canary for scripts/guard-selftest.sh. This module deliberately imports a
// fake bridge package so the AC-48 guard has something it must reject.
// It is never built into the harness.
module example.com/guard-canary

go 1.24

require github.com/mikeyb20/bms-bridge v0.0.0

replace github.com/mikeyb20/bms-bridge => ./fakebridge
