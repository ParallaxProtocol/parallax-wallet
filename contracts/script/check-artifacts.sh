#!/usr/bin/env bash
# Fails unless the code the wallet pins (backend/pq/artifacts, embedded in
# the app, and backend/pq/testdata/contracts, its tests' copy) is exactly
# what these sources build.
set -euo pipefail
cd "$(dirname "$0")/.."
forge build >/dev/null
status=0
for c in PQAccount PQAccountFactory SlhDsaSha2_128sVerifier DryRunHarness; do
  creation=$(forge inspect "$c" bytecode)
  runtime=$(forge inspect "$c" deployedBytecode)
  for f in ../backend/pq/artifacts/"$c".json ../backend/pq/testdata/contracts/"$c".json; do
    if [ "$(jq -r .runtime "$f")" != "$runtime" ]; then
      echo "$f: runtime code differs from the build" >&2
      status=1
    fi
    pinned=$(jq -r '.creation // empty' "$f")
    if [ -n "$pinned" ] && [ "$pinned" != "$creation" ]; then
      echo "$f: creation code differs from the build" >&2
      status=1
    fi
  done
done
[ "$status" = 0 ] && echo "pinned artifacts match the build"
exit "$status"
