#!/usr/bin/env bash
# Proves the AC-48 guard can fail (an eval that cannot fail proves nothing).
#
# 1. scripts/testdata/guard-canary imports github.com/mikeyb20/bms-bridge/x,
#    served by a local fake module through a replace directive. The guard
#    must FAIL on it and name the bridge path.
# 2. The real harness module must PASS.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
guard="$here/check-no-bridge-deps.sh"

out="$("$guard" "$here/testdata/guard-canary" 2>&1)" && {
  echo "SELFTEST FAIL: guard passed a module that imports github.com/mikeyb20/bms-bridge/x" >&2
  echo "$out" >&2
  exit 1
}
if ! grep -q 'github.com/mikeyb20/bms-bridge/x' <<<"$out"; then
  echo "SELFTEST FAIL: guard failed on the canary but did not name the bridge package:" >&2
  echo "$out" >&2
  exit 1
fi
echo "selftest ok: guard rejects the canary"
echo "$out" | sed 's/^/  | /'

"$guard" "$here/../harness"
echo "selftest ok: guard accepts the harness"
