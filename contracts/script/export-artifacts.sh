#!/usr/bin/env bash
# Exports the contracts' creation and runtime code, with the last commit that
# changed src/, for the wallet to pin (by default ../backend/pq/testdata/contracts;
# check-artifacts.sh holds it and the embedded backend/pq/artifacts to the build).
#   ./script/export-artifacts.sh [dest dir]
set -euo pipefail
cd "$(dirname "$0")/.."
dest=${1:-../backend/pq/testdata/contracts}
mkdir -p "$dest"
forge build >/dev/null
commit=$(git log -1 --format=%H -- src)
dirty=$(git status --porcelain -- src | wc -l)
for c in PQAccount PQAccountFactory SlhDsaSha2_128sVerifier DryRunHarness; do
  printf '{"contract":"%s","commit":"%s","dirty":%s,"creation":"%s","runtime":"%s"}\n' \
    "$c" "$commit" "$([ "$dirty" = 0 ] && echo false || echo true)" \
    "$(forge inspect "$c" bytecode)" "$(forge inspect "$c" deployedBytecode)" > "$dest/$c.json"
done
echo "exported $commit to $dest"
