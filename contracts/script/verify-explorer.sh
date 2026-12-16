#!/usr/bin/env bash
# Publishes the deployed contracts' sources on the block explorer (Blockscout),
# from the deployment list deploy.sh (or Deploy.s.sol) wrote:
#   ./script/verify-explorer.sh <chainId> [explorer URL]
# The factory goes through forge verify-contract. The verifier is a Yul
# object, which forge can't verify: it goes to Blockscout's standard-JSON
# endpoint with language "Yul" and this build's settings (solc 0.8.30,
# optimizer on, 200 runs, Berlin, no metadata), which rebuild it byte for
# byte. Blockscout verifies in the background: check each address's Contract
# tab after a minute.
set -euo pipefail
cd "$(dirname "$0")/.."
chain=${1:?usage: $0 <chainId> [explorer URL]}
explorer=${2:-https://explorer.parallaxprotocol.org}
list="deployments/$chain.json"
factory=$(jq -r '.entries[-1].factory' "$list")
verifier=$(jq -r '.entries[-1].verifier' "$list")

forge build >/dev/null

forge verify-contract "$factory" src/PQAccountFactory.sol:PQAccountFactory \
  --chain-id "$chain" --verifier blockscout --verifier-url "$explorer/api/" \
  --compiler-version 0.8.30 --evm-version berlin --via-ir --num-of-optimizations 200 --watch

input=$(mktemp)
trap 'rm -f "$input"' EXIT
jq -n --rawfile src src/SlhDsaSha2_128sVerifier.yul '{
  language: "Yul",
  sources: { "src/SlhDsaSha2_128sVerifier.yul": { content: $src } },
  settings: {
    optimizer: { enabled: true, runs: 200 },
    evmVersion: "berlin",
    metadata: { bytecodeHash: "none", appendCBOR: false },
    outputSelection: { "*": { "*": ["evm.bytecode.object", "evm.deployedBytecode.object"] } }
  }
}' >"$input"
curl -fsS -X POST "$explorer/api/v2/smart-contracts/$verifier/verification/via/standard-input" \
  --form-string compiler_version=v0.8.30+commit.73712a01 \
  --form-string contract_name=SlhDsaSha2_128sVerifier \
  --form-string license_type=mit \
  --form-string autodetect_constructor_args=false \
  -F "files[0]=@$input;type=application/json;filename=SlhDsaSha2_128sVerifier.json"
echo
echo "verifier submitted: $explorer/address/$verifier?tab=contract"
