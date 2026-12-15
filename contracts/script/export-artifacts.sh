#!/usr/bin/env bash
# Exports the contracts' creation and runtime code, with the last commit that
# changed src/ (the vendored verifier: its upstream commit), for the wallet to pin (by default ../backend/pq/testdata/contracts;
# check-artifacts.sh holds it and the embedded backend/pq/artifacts to the build).
#   ./script/export-artifacts.sh [dest dir]
set -euo pipefail
cd "$(dirname "$0")/.."
source script/code.sh
dest=${1:-../backend/pq/testdata/contracts}
mkdir -p "$dest"
forge build >/dev/null
commit=$(git log -1 --format=%H -- src)
dirty=$(git status --porcelain -- src | wc -l)
# The verifier is vendored: its commit is upstream's (src/SlhDsaSha2_128sVerifier.COMMIT).
upstream=$(awk '{print $2}' src/SlhDsaSha2_128sVerifier.COMMIT)
for c in PQAccount PQAccountFactory SlhDsaSha2_128sVerifier DryRunHarness; do
  cc=$commit
  [ "$c" = SlhDsaSha2_128sVerifier ] && cc=$upstream
  printf '{"contract":"%s","commit":"%s","dirty":%s,"creation":"%s","runtime":"%s"}\n' \
    "$c" "$cc" "$([ "$dirty" = 0 ] && echo false || echo true)" \
    "$(code "$c" creation)" "$(code "$c" runtime)" > "$dest/$c.json"
done
echo "exported $commit to $dest"
