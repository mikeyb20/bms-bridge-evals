#!/usr/bin/env bash
# AC-48 guard: the harness must never depend on bridge code.
#
# Usage: scripts/check-no-bridge-deps.sh [module-dir]   (default: harness)
#
# Fails if any package in the build graph (including test-only imports), or
# any module in the module graph, is the bridge module or lives under it.
# A path matches when it has a segment named exactly "bms-bridge", e.g.
#   github.com/mikeyb20/bms-bridge            (the bridge module itself)
#   github.com/mikeyb20/bms-bridge/internal/x (any bridge package)
#   github.com/someone-else/bms-bridge/x      (a fork of it)
# and does NOT match this repo, github.com/mikeyb20/bms-bridge-evals/...
#
# Fails closed: if `go list` itself errors, the guard fails, so a broken
# build can never pass as "no bridge deps found".
set -euo pipefail

dir="${1:-harness}"
pattern='(^|/)bms-bridge(/|$)'

cd "$dir"

if ! pkgs="$(go list -deps -test ./... 2>&1)"; then
  echo "GUARD FAIL (AC-48): go list -deps failed in $dir; refusing to pass blind:" >&2
  echo "$pkgs" >&2
  exit 1
fi
if ! mods="$(go list -m all 2>&1)"; then
  echo "GUARD FAIL (AC-48): go list -m all failed in $dir:" >&2
  echo "$mods" >&2
  exit 1
fi

hits="$( { printf '%s\n' "$pkgs"; printf '%s\n' "$mods" | awk '{print $1}'; } \
  | grep -E "$pattern" | sort -u || true)"

if [[ -n "$hits" ]]; then
  echo "GUARD FAIL (AC-48): $dir depends on bridge code. Evals must test the bridge only through public interfaces." >&2
  printf '  %s\n' $hits >&2
  exit 1
fi

n="$(printf '%s\n' "$pkgs" | wc -l | tr -d ' ')"
echo "guard ok (AC-48): $dir has $n packages in its dependency graph, none from bms-bridge"
