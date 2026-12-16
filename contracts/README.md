# Parallax quantum-safe accounts

Contracts for Parallax Wallet's quantum-safe accounts
(`../docs/virtual-sphincsplus-spec.md`): a smart-contract account whose funds
move only with **both** an SLH-DSA-SHA2-128s (FIPS 205) signature and a
secp256k1 ECDSA signature over the same EIP-712 intent.

**Status: not audited.** Deployed on Parallax mainnet (chain ID 2110) on
2026-12-16, without the external audits and the devnet soak of the spec's
§25: the verifier at `0x6061c1E1ed0a1e5D6385a93059E8900EC46B7c82`, the
factory at `0x36Ef0b5AE6fe9BaaeEab41f95b5028119991dfc4`
([`deployments/2110.json`](deployments/2110.json)).

| Contract                  | Role                                                                                         |
| ------------------------- | -------------------------------------------------------------------------------------------- |
| `PQAccount`               | One per user. Immutable, no owner. `execute`, `rotate`, refunds its submitter.               |
| `PQAccountFactory`        | CREATE2 deployment (`predict`, `deploy`, `deployAndFund`). No owner, no state.               |
| `SlhDsaSha2_128sVerifier` | ERC-7913 verifier; the key carries the context. Stateless. Written in Yul.                   |
| `DryRunHarness`           | Never deployed: placed by `eth_call` state override for the wallet's pre-deployment dry run. |

Everything is compiled for **Berlin** (Parallax has no London): CI
disassembles every contract and fails on PUSH0, BASEFEE, BLOBHASH,
BLOBBASEFEE, TLOAD, TSTORE and MCOPY.

The verifier (`src/SlhDsaSha2_128sVerifier.yul`, MIT) is vendored from its
own repository, `slh-dsa-sha2-128s-evm`, at the commit in
`src/SlhDsaSha2_128sVerifier.COMMIT`, the file unchanged. Its key is
`PK.seed ‖ PK.root ‖ ctx`: an account's is the public key followed by
`"parallax/account/v1"`, 51 bytes. Its tests (NIST's vectors, circl, OpenSSL, the Everleaf
reference, every byte and bit, the gas bound), its chain template and the
Lean proofs of its word arithmetic live and run there.
`test/VerifierPinned.t.sol` pins this build to the code tested there by its
hash. To update it, copy the file from a new upstream commit, then update
the `COMMIT` file, that hash, the wallet's pinned artifacts
(`script/export-artifacts.sh`) and, if it changed, `VERIFY_GAS_BOUND` in the
deployment entries. Forge builds one Yul file per project and can't `new` or
`deployCode` it: `script/VerifierCode.sol` deploys it from its artifact.

## Build and test

Needs Foundry 1.2.3, Go 1.27 (for the test signer) and Python 3 (for the
opcode gate).

```sh
make test      # builds tools/bin/pqsign, runs forge test
make test-ci   # CI: more fuzzing, opcode gate, pinned artifacts
```

The tests sign with real SLH-DSA through `tools/pqsign` (circl, via
`vm.ffi`), independently of the wallet's signer, and check the wallet's own
signed calldata (`../backend/pq/testdata/eip712-vectors.json`, generated
by `backend/pq`). The accounts are tested with the real verifier as well
as a mock, and `make check-opcodes` still requires the verifier's runtime
code to hold no opcode that reads state or the block.

## Measured (Berlin, solc 0.8.30)

| What                                             | Gas / size                |
| ------------------------------------------------ | ------------------------- |
| `verify`, average of 32 random signatures (cold) | ≈ 524k                    |
| `verify`, forced worst case (upstream)           | 936,576                   |
| `VERIFY_GAS_BOUND`                               | 950,000                   |
| one-call `execute`, used inside                  | ≈ 615k                    |
| `PQAccount` runtime code                         | 5,572 bytes (budget 8 KB) |
| `SlhDsaSha2_128sVerifier` runtime code           | 17,970 bytes              |

## Deploying

To a Parallax network, with `script/deploy.sh`. `forge script` can't run
against a Parallax node: Foundry forks the chain to simulate, and Parallax
blocks have no `sha3Uncles` field, which its block decoder requires. The
script sends plain transactions with `cast` instead. It deploys the code the
wallet embeds (`../backend/pq/artifacts`, checked against this build first),
at the deployer's nonces 0 (verifier) and 1 (factory), so use a fresh key
held in Foundry's encrypted keystore (`cast wallet import <name>
--interactive`). Both deployments take about 5.6M gas, at most about 0.0067
LAX at 1 gwei with the script's 20% margin.

```sh
./script/deploy.sh <rpc url> <name>              # dry run: addresses, gas, cost; sends nothing
./script/deploy.sh <rpc url> <name> --broadcast  # deploy
```

It waits for each transaction to be mined (blocks come every 10 minutes),
checks the code on chain against the artifacts and reads the verifier's
`VERIFY_GAS_BOUND`. A run cut short can be run again and goes on where it
stopped. On local chains and in the tests, `script/Deploy.s.sol` does the
same through `forge script`.

It writes `deployments/<chainId>.json`, that chain's deployment
list (spec §17) in the format the wallet reads, and records the two transactions in
`deployments/<chainId>-transactions.json`. The wallet ships every
chain's entries in one list, `../backend/pq/deployments.json`:

```sh
jq -s '{version: 1, entries: (map(.entries) | add)}' ../backend/pq/deployments.json deployments/<chainId>.json \
  > /tmp/list.json && mv /tmp/list.json ../backend/pq/deployments.json
```

Then publish the sources on the block explorer:

```sh
./script/verify-explorer.sh <chainId>
```

The factory goes through `forge verify-contract`; the Yul verifier through
Blockscout's standard-JSON endpoint (language `Yul`), whose input rebuilds
the deployed code byte for byte.

## The wallet's copy of the code

The wallet embeds the contracts' code (`../backend/pq/artifacts`) and its
tests pin it (`../backend/pq/testdata/contracts`, written by
`script/export-artifacts.sh`). `make check-artifacts`, part of `make
test-ci`, fails unless both are exactly this build, so a change to `src/`
lands with the code the wallet uses. The wallet's signed intents are read
straight from `../backend/pq/testdata/eip712-vectors.json`.

## Relayer

The reference relay service of the spec's §12 and §13 lives in its own
repository, `parallax-pq-relayer`, for anyone who runs one.
