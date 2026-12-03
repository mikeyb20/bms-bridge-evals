#!/usr/bin/env bash
# Run the AC-48 guard on every Go module in the repo (testdata excluded), so a
# new module can't slip past by not being listed anywhere.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
mapfile -t mods < <(cd "$root" && find . -name go.mod -not -path '*/testdata/*' -printf '%h\n' | sort)
if [[ ${#mods[@]} -eq 0 ]]; then
  echo "GUARD FAIL: no Go modules found" >&2
  exit 1
fi
for m in "${mods[@]}"; do
  "$root/scripts/check-no-bridge-deps.sh" "$root/$m"
done
