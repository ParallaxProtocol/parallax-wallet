#!/usr/bin/env bash
# Exports the contracts' creation and runtime code, with this repository's
# commit, for the wallet to pin (parallax-wallet backend/pq/testdata/contracts).
#   ./script/export-artifacts.sh <dest dir>
set -euo pipefail
cd "$(dirname "$0")/.."
dest=${1:?destination directory}
mkdir -p "$dest"
forge build >/dev/null
commit=$(git rev-parse HEAD)
dirty=$(git status --porcelain -- src | wc -l)
for c in PQAccount PQAccountFactory SlhDsaSha2_128sVerifier DryRunHarness; do
  printf '{"contract":"%s","commit":"%s","dirty":%s,"creation":"%s","runtime":"%s"}\n' \
    "$c" "$commit" "$([ "$dirty" = 0 ] && echo false || echo true)" \
    "$(forge inspect "$c" bytecode)" "$(forge inspect "$c" deployedBytecode)" > "$dest/$c.json"
done
echo "exported $commit to $dest"
