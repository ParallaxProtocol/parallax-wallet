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
| `SlhDsaSha2_128sVerifier` | ERC-7913 verifier, context `"parallax-pq-account/v1"`. Stateless. Written in Yul.            |
| `DryRunHarness`           | Never deployed: placed by `eth_call` state override for the wallet's pre-deployment dry run. |

Everything is compiled for **Berlin** (Parallax has no London): CI
disassembles every contract and fails on PUSH0, BASEFEE, BLOBHASH,
BLOBBASEFEE, TLOAD, TSTORE and MCOPY.

The verifier (`src/SlhDsaSha2_128sVerifier.yul`) is written in Yul for gas.
Its 35 WOTS+ chains are raw bytecode (`verbatim`) that jumps straight to the
step a chain's digit starts at: `script/check_chains.py` (`make
check-chains`, run by `test-ci`) requires them, byte for byte, to be an
opcode-level template it prints with `--show`, and `proofs/` proves the
verifier's word arithmetic, the chains' entry offsets included, in Lean.
Its tests compare it with Everleaf's
[pq-verifiers](https://github.com/Everleafapp/pq-verifiers) (MIT), vendored
unmodified in `test/vendor/everleaf` (commit in `COMMIT`) as the reference.
Forge builds one Yul file per project and can't `new` or `deployCode` it:
`script/VerifierCode.sol` deploys it from its artifact, and
`script/gen-test-copies.sh` builds the test copies of it (the forced worst
case, and one that exposes the root comparison) with the pinned solc.

## Build and test

Needs Foundry 1.2.3, Go 1.27 (for the test signer) and Python 3 (for the
NIST vectors).

```sh
make test      # builds tools/bin/pqsign, runs forge test
make test-ci   # CI: more fuzzing, opcode gate, verifier test copies current
```

The tests sign with real SLH-DSA through `tools/pqsign` (circl, via
`vm.ffi`), independently of the wallet's signer, and check the wallet's own
signed calldata (`../backend/pq/testdata/eip712-vectors.json`, generated
by `backend/pq`). The SLH-DSA code under the verifier runs every NIST ACVP
SHA2-128s vector without a pre-hash, sigVer and sigGen, from the wallet's
copy (`../backend/pq/testdata/acvp-sha2-128s.json.gz`, served by
`script/acvp_vector.py`), and OpenSSL's signatures with the account's
context (`../backend/pq/testdata/openssl-sha2-128s.json`), which the wallet
replays too. The verifier must refuse a change to any one
byte of a signature or any bit of the key or digest, accept circl's
signatures under random keys, call nothing but the SHA-256 precompile, and
hold no opcode that reads state or the block (`make check-opcodes`).

## Measured (Berlin, solc 0.8.30)

| What                                             | Gas / size                |
| ------------------------------------------------ | ------------------------- |
| `verify`, average of 32 random signatures (cold) | ≈ 524k                    |
| `verify`, forced worst case                      | 945,095                   |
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
