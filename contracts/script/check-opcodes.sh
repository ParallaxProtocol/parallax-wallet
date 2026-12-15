#!/usr/bin/env bash
# Disassembles every deployable contract's creation and runtime code and
# fails on any post-Berlin opcode (PQ-ACCOUNT-SPEC.md §13.5).
set -euo pipefail
cd "$(dirname "$0")/.."
python3 -I script/check_opcodes.py --self-test
args=()
for c in PQAccount PQAccountFactory SlhDsaSha2_128sVerifier DryRunHarness; do
  args+=("$c.runtime=$(forge inspect "$c" deployedBytecode)")
  args+=("$c.creation=$(forge inspect "$c" bytecode)")
done
python3 -I script/check_opcodes.py "${args[@]}"
