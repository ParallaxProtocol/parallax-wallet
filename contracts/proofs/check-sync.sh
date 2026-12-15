#!/usr/bin/env bash
# The Lean proofs (VerifierProofs/) restate lines of the verifier's Yul by
# hand. This fails unless every line they model (modelled-lines.txt) is
# still in src/SlhDsaSha2_128sVerifier.yul verbatim: a change to one of them
# must come with a change to its proof and to the list.
set -euo pipefail
cd "$(dirname "$0")"
src=../src/SlhDsaSha2_128sVerifier.yul
status=0
while IFS= read -r line; do
  [ -n "$line" ] || continue
  if ! grep -qF -- "$line" "$src"; then
    echo "modelled in the proofs but not in $src: $line" >&2
    status=1
  fi
done < modelled-lines.txt
[ "$status" = 0 ] && echo "every line the proofs model is in $src"
exit "$status"
