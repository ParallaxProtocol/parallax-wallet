#!/usr/bin/env bash
# Generates test/utils/VerifierCopies.json: two copies of the verifier
# (src/SlhDsaSha2_128sVerifier.yul), each changed in one place for a test.
#
#   worstCase  every WOTS+ message digit forced to 0, so the checksum is 480
#              and every chain runs its full length but the checksum's: 510
#              hashes per layer, the most any signature can need. The
#              verifier's gas depends on nothing else a signature controls,
#              so VERIFY_GAS_BOUND is measured on it (test/VerifierGas.t.sol,
#              docs/virtual-sphincsplus-spec.md §8). The forced digits are
#              ORed into wotsDigits' result ANDed with calldataload past the
#              calldata's end: 0 when it runs, but not a constant the
#              optimizer can fold, so the copy still computes the digits and
#              every entry from them as a real signature does. (Forced to a
#              plain constant, the optimizer folds that work away and the
#              copy costs 454 gas less than a real worst case.)
#   rootDelta  the top layer's computed root XORed with the last 32 bytes of
#              the calldata before it is compared with PK.root, so a test can
#              check that a difference in any of the root's 128 bits is
#              refused (Verifier.t.sol, test_RootComparedInFull). No real
#              signature can show that: PK.root is also hashed into H_msg.
#
# CI regenerates the file and fails if it changed. Forge builds one Yul file
# per project, so this compiles the copies with the pinned solc itself, after
# checking that solc and these flags reproduce Forge's build of the verifier
# byte for byte.
set -euo pipefail
cd "$(dirname "$0")/.."
src=src/SlhDsaSha2_128sVerifier.yul
out=test/utils/VerifierCopies.json
version=$(sed -n 's/^solc_version = "\(.*\)"$/\1/p' foundry.toml)
solc=${SOLC:-}
if [ -z "$solc" ]; then
  for d in "$HOME/.svm" "${XDG_DATA_HOME:-$HOME/.local/share}/svm"; do
    if [ -x "$d/$version/solc-$version" ]; then solc="$d/$version/solc-$version"; break; fi
  done
fi
[ -n "$solc" ] || { echo "solc $version not found: run forge build first, or set SOLC" >&2; exit 1; }
flags=(--strict-assembly --evm-version "$(sed -n 's/^evm_version = "\(.*\)"$/\1/p' foundry.toml)"
  --optimize --optimize-runs "$(sed -n 's/^optimizer_runs = \(.*\)$/\1/p' foundry.toml)" --bin)
bin() { "$solc" "${flags[@]}" "$1" | awk '/^Binary representation:$/ { getline; print }'; }

forge build >/dev/null
built=$(jq -r .bytecode.object out/SlhDsaSha2_128sVerifier.yul/SlhDsaSha2_128sVerifier.json)
if [ "0x$(bin "$src")" != "$built" ]; then
  echo "solc $version with ${flags[*]} doesn't reproduce Forge's build of $src" >&2
  exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# copy <name> <line to find, exactly once> <its replacement>
copy() {
  [ "$(grep -cF -- "$2" "$src")" = 1 ] || { echo "$src: expected one '$2'" >&2; exit 1; }
  python3 -I -c 'import sys; s = open(sys.argv[1]).read(); open(sys.argv[2], "w").write(s.replace(sys.argv[3], sys.argv[4]))' \
    "$src" "$tmp/$1.yul" "$2" "$3"
  echo "0x$(bin "$tmp/$1.yul")"
}
worst=$(copy worstCase 'let dd := wotsDigits(shr(128, mload(0x56)))' \
  'let dd := or(and(wotsDigits(shr(128, mload(0x56))), calldataload(calldatasize())), 480)')
root=$(copy rootDelta 'ok := eq(shr(128, mload(0x56)), ' \
  'ok := eq(xor(shr(128, mload(0x56)), calldataload(sub(calldatasize(), 32))), ')
printf '{\n  "generatedBy": "script/gen-test-copies.sh from %s: do not edit",\n  "worstCase": "%s",\n  "rootDelta": "%s"\n}\n' \
  "$src" "$worst" "$root" > "$out"
echo "wrote $out"
