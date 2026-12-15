# Parallax quantum-safe accounts

Contracts for Parallax Wallet's quantum-safe accounts
(`../docs/virtual-sphincsplus-spec.md`): a smart-contract account whose funds
move only with **both** an SLH-DSA-SHA2-128s (FIPS 205) signature and a
secp256k1 ECDSA signature over the same EIP-712 intent.

**Status: not audited. Do not deploy to mainnet.** Mainnet needs the
external audits and the devnet soak in the spec's §25.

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
| `SlhDsaSha2_128sVerifier` runtime code           | 17,901 bytes              |

## Deploying (devnets)

```sh
forge script script/Deploy.s.sol --rpc-url <url> --broadcast --private-key <key>
```

writes `deployments/<chainId>.json`, the deployment-list entry the wallet
and relayers pin (spec §17).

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
