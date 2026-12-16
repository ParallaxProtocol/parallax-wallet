#!/usr/bin/env bash
# Deploys the verifier and the factory to a real network with cast, and
# writes that chain's deployment list (docs/virtual-sphincsplus-spec.md §17)
# to deployments/<chainId>.json:
#
#   ./script/deploy.sh <rpc url> <keystore account>              # dry run
#   ./script/deploy.sh <rpc url> <keystore account> --broadcast  # deploy
#
# forge script can't run against a Parallax node: Foundry forks the chain
# to simulate, and Parallax blocks have no sha3Uncles field, which its
# block decoder requires. cast sends plain transactions and doesn't decode
# blocks. (Deploy.s.sol stays for local chains and the tests.)
#
# What it deploys is the code the wallet embeds (../backend/pq/artifacts),
# held to this build by check-artifacts.sh first. The contracts go at the
# deployer's nonces 0 (verifier) and 1 (factory), so use a fresh key; a run
# cut short can be run again and goes on where it stopped. After deploying
# it checks the code on chain against the artifacts and the verifier's
# VERIFY_GAS_BOUND, and writes the list only if all of it matches. The two
# transactions are recorded in deployments/<chainId>-transactions.json.
set -euo pipefail
cd "$(dirname "$0")/.."

rpc=${1:?usage: $0 <rpc url> <keystore account> [--broadcast]}
account=${2:?usage: $0 <rpc url> <keystore account> [--broadcast]}
broadcast=${3:-}
art=../backend/pq/artifacts

say() { printf '%s\n' "$*" >&2; }
die() {
  say "error: $*"
  exit 1
}
addr() { cast compute-address "$1" --nonce "$2" | awk '{print $NF}'; }
codehash() { cast keccak "$(cast code "$1" --rpc-url "$rpc")"; }

./script/check-artifacts.sh >/dev/null || die "the pinned artifacts don't match the build"

chain=$(cast chain-id --rpc-url "$rpc")
say "Unlocking $account to read its address:"
deployer=$(cast wallet address --account "$account")
nonce=$(cast nonce "$deployer" --rpc-url "$rpc")
# A transaction an earlier run sent may still wait to be mined: sending
# again would put a second one at its nonce. Wait for it instead.
pending=$(cast nonce "$deployer" --block pending --rpc-url "$rpc")
if [ "$pending" -gt "$nonce" ]; then
  say "$deployer has $((pending - nonce)) transaction(s) waiting to be mined (nonce $nonce, pending $pending)."
  [ "$broadcast" = --broadcast ] || die "run again once they are mined, or with --broadcast to wait for them"
  say "Waiting for them (blocks come about every 10 minutes)..."
  until [ "$(cast nonce "$deployer" --rpc-url "$rpc")" -ge "$pending" ]; do sleep 30; done
  nonce=$(cast nonce "$deployer" --rpc-url "$rpc")
  say "Mined: nonce $nonce."
fi
price=$(cast gas-price --rpc-url "$rpc")
balance=$(cast balance "$deployer" --rpc-url "$rpc")

verifier_creation=$(jq -r .creation "$art/SlhDsaSha2_128sVerifier.json")
factory_creation=$(jq -r .creation "$art/PQAccountFactory.json")
verifier_hash=$(cast keccak "$(jq -r .runtime "$art/SlhDsaSha2_128sVerifier.json")")
factory_hash=$(cast keccak "$(jq -r .runtime "$art/PQAccountFactory.json")")
account_hash=$(cast keccak "$(jq -r .runtime "$art/PQAccount.json")")
account_creation=$(jq -r .creation "$art/PQAccount.json")

verifier=$(addr "$deployer" 0)
factory=$(addr "$deployer" 1)

# What is already done: a run cut short goes on from there
deployed() { [ "$(cast code "$1" --rpc-url "$rpc")" != 0x ]; }
need_verifier=1
need_factory=1
if deployed "$verifier"; then
  [ "$(codehash "$verifier")" = "$verifier_hash" ] || die "$verifier holds code that isn't the verifier"
  need_verifier=0
fi
if deployed "$factory"; then
  [ "$(codehash "$factory")" = "$factory_hash" ] || die "$factory holds code that isn't the factory"
  need_factory=0
fi
expected_nonce=$((2 - need_verifier - need_factory))
[ "$nonce" = "$expected_nonce" ] ||
  die "$deployer has nonce $nonce, expected $expected_nonce: the contracts go at its nonces 0 and 1, so use a fresh key"

# The node's estimate plus 20%. (ETH_PASSWORD, if set for the sends, would
# make cast estimate want a keystore too.)
gas_for() {
  local g
  g=$(env -u ETH_PASSWORD cast estimate --rpc-url "$rpc" --from "$deployer" --create "$1") ||
    die "the node couldn't estimate the $2's deployment"
  [[ "$g" =~ ^[0-9]+$ ]] || die "the node's estimate for the $2 isn't a number: $g"
  echo $((g * 12 / 10))
}
verifier_gas=0
factory_gas=0
if [ "$need_verifier" = 1 ]; then verifier_gas=$(gas_for "$verifier_creation" verifier); fi
if [ "$need_factory" = 1 ]; then factory_gas=$(gas_for "$factory_creation" factory); fi
# Wei amounts outgrow bash's integers: python does the sums
cost=$(python3 -c "print(($verifier_gas + $factory_gas) * $price)")

say ""
say "chain        $chain"
say "deployer     $deployer (nonce $nonce, balance $(cast from-wei "$balance") LAX)"
say "verifier     $verifier $([ "$need_verifier" = 1 ] && echo "to deploy, gas limit $verifier_gas" || echo "already deployed")"
say "factory      $factory $([ "$need_factory" = 1 ] && echo "to deploy, gas limit $factory_gas" || echo "already deployed")"
say "gas price    $(cast from-wei "$price" gwei) gwei; at most $(cast from-wei "$cost") LAX"
say ""
python3 -c "import sys; sys.exit(0 if $balance >= $cost else 1)" ||
  die "the deployer holds less than the deployment can cost"

if [ "$broadcast" != --broadcast ]; then
  say "Dry run: nothing sent. Run again with --broadcast to deploy."
  exit 0
fi

txs="deployments/$chain-transactions.json"
[ -f "$txs" ] || echo '{}' >"$txs"

# Sends one creation, then waits until it is mined and checks it
send() { # name creation gas expected-address
  say "Sending the $1 (unlock $account):"
  local out tx
  # cast logs on stdout too (a Parallax block it fails to decode, for one):
  # the hash is the last 32-byte hex it prints
  out=$(cast send --rpc-url "$rpc" --account "$account" --from "$deployer" --legacy \
    --gas-price "$price" --gas-limit "$3" --async --create "$2" 2>&1) || die "sending the $1 failed: $out"
  tx=$(grep -oE '0x[0-9a-fA-F]{64}' <<<"$out" | tail -1)
  [ -n "$tx" ] || die "cast send gave no transaction hash for the $1: $out"
  jq --arg k "$1" --arg tx "$tx" '.[$k] = $tx' "$txs" >"$txs.tmp" && mv "$txs.tmp" "$txs"
  say "$1: $tx, waiting for it to be mined (blocks come about every 10 minutes)"
  local r
  until r=$(cast receipt "$tx" --rpc-url "$rpc" --async --json 2>/dev/null) && [ -n "$r" ] && [ "$r" != null ]; do
    sleep 30
  done
  [ "$(jq -r .status <<<"$r")" = 0x1 ] || die "the $1's transaction $tx failed"
  [ "$(cast to-check-sum-address "$(jq -r .contractAddress <<<"$r")")" = "$(cast to-check-sum-address "$4")" ] ||
    die "the $1 went to $(jq -r .contractAddress <<<"$r"), not $4"
  say "$1: mined in block $(cast to-dec "$(jq -r .blockNumber <<<"$r")")"
}
if [ "$need_verifier" = 1 ]; then send verifier "$verifier_creation" "$verifier_gas" "$verifier"; fi
if [ "$need_factory" = 1 ]; then send factory "$factory_creation" "$factory_gas" "$factory"; fi

# The code on chain is exactly the wallet's
[ "$(codehash "$verifier")" = "$verifier_hash" ] || die "the verifier's code on chain isn't the pinned build"
[ "$(codehash "$factory")" = "$factory_hash" ] || die "the factory's code on chain isn't the pinned build"
bound=$(env -u ETH_PASSWORD cast call "$verifier" 'VERIFY_GAS_BOUND()(uint256)' --rpc-url "$rpc" | awk '{print $1}')

out="deployments/$chain.json"
jq -n \
  --argjson chainId "$chain" \
  --arg factory "$(cast to-check-sum-address "$factory")" --arg factoryCodeHash "$factory_hash" \
  --arg verifier "$(cast to-check-sum-address "$verifier")" --arg verifierCodeHash "$verifier_hash" \
  --arg accountCodeHash "$account_hash" --arg accountCreationCode "$account_creation" \
  --argjson verifyGasBound "$bound" \
  '{version: 1, entries: [{chainId: $chainId, factory: $factory, factoryCodeHash: $factoryCodeHash,
    verifier: $verifier, verifierCodeHash: $verifierCodeHash, helpers: [],
    accountCodeHash: $accountCodeHash, accountCreationCode: $accountCreationCode,
    keyType: "SLH-DSA-SHA2-128s", verifyGasBound: $verifyGasBound, deprecated: ""}]}' >"$out"

say ""
say "Deployed and checked. Wrote $out and $txs:"
jq '.entries[0] | del(.accountCreationCode)' "$out"
