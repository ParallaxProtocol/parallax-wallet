#!/usr/bin/env bash
# Disassembles every deployable contract's creation and runtime code and
# fails on any post-Berlin opcode (docs/virtual-sphincsplus-spec.md §25 item 4).
# The verifier's runtime code must also be stateless (§8): see check_opcodes.py.
set -euo pipefail
cd "$(dirname "$0")/.."
source script/code.sh
forge build >/dev/null
python3 -I script/check_opcodes.py --self-test
args=()
for c in PQAccount PQAccountFactory SlhDsaSha2_128sVerifier DryRunHarness; do
  args+=("$c.runtime=$(code "$c" runtime)")
  args+=("$c.creation=$(code "$c" creation)")
done
args+=("stateless:SlhDsaSha2_128sVerifier.runtime=$(code SlhDsaSha2_128sVerifier runtime)")
python3 -I script/check_opcodes.py "${args[@]}"
