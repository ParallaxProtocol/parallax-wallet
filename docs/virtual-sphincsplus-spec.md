# Virtual SPHINCS+ accounts: specification

|           |                                                                                                          |
| --------- | -------------------------------------------------------------------------------------------------------- |
| Version   | 1 (draft)                                                                                                |
| Date      | 2026-12-16                                                                                               |
| Status    | **Not audited.** Deployed on Parallax mainnet on 2026-12-16 without the external audits and soak of §25. |
| Layer     | Application only: smart contracts and wallet. No consensus or protocol change.                           |
| Networks  | Parallax mainnet (chain ID 2110); testnet (2111) has no deployment (§17.4).                              |
| Contracts | [`contracts/`](../contracts) in this repository                                                          |
| Relayer   | Reference implementation: the `parallax-pq-relayer` repository                                           |

The key words **MUST**, **MUST NOT**, **SHOULD**, **SHOULD NOT** and **MAY**
are to be read as described in RFC 2119. Sections and paragraphs marked
_normative_ define behaviour that interoperating implementations (wallets,
relayers, offline signers, indexers) must follow. Everything else explains
the design or describes how Parallax Wallet uses it.

## Contents

1. [Summary](#1-summary)
2. [Motivation and threat model](#2-motivation-and-threat-model)
3. [Chain environment](#3-chain-environment)
4. [Components](#4-components)
5. [Cryptography](#5-cryptography)
6. [Key derivation](#6-key-derivation)
7. [The account contract](#7-the-account-contract)
8. [The verifier](#8-the-verifier)
9. [The factory](#9-the-factory)
10. [Intents](#10-intents)
11. [Gas, refunds and fees](#11-gas-refunds-and-fees)
12. [Submitting intents](#12-submitting-intents)
13. [Relay service API](#13-relay-service-api)
14. [Cancel, speed-up and one intent at a time](#14-cancel-speed-up-and-one-intent-at-a-time)
15. [Finality and reorganisations](#15-finality-and-reorganisations)
16. [Account lifecycle](#16-account-lifecycle)
17. [Deployment list](#17-deployment-list)
18. [Restore](#18-restore)
19. [History and genuineness](#19-history-and-genuineness)
20. [Incident response and upgrades](#20-incident-response-and-upgrades)
21. [Security considerations](#21-security-considerations)
22. [Not in version 1](#22-not-in-version-1)
23. [Constants](#23-constants)
24. [Test vectors](#24-test-vectors)
25. [Verification and release requirements](#25-verification-and-release-requirements)
26. [References](#26-references)

---

## 1. Summary

A **Virtual SPHINCS+ account** (also called a quantum-safe account, or PQ
account in code) is a small, immutable smart contract, one per user, that
holds LAX and tokens on Parallax. Funds move only when a call carries
**both** of these signatures over the same intent:

1. an **SLH-DSA-SHA2-128s** signature (NIST FIPS 205, the standardised form
   of SPHINCS+), a stateless hash-based scheme built on SHA-256; and
2. a **secp256k1 ECDSA** signature.

Both signatures cover the same Keccak-256 EIP-712 digest of the intent
(§10). The account's security therefore rests on SHA-256 and Keccak-256
(and, for key derivation, HMAC-SHA-512). No elliptic curve and no lattice
assumption is needed for the post-quantum leg.

- If secp256k1 is broken, by classical cryptanalysis or a quantum computer,
  the account is still as strong as SLH-DSA alone.
- If the on-chain SLH-DSA verifier has a bug, an attacker still needs the
  ECDSA key.

"Virtual" refers to how SPHINCS+ is brought to Parallax: the chain itself
still only understands secp256k1 transactions, so the post-quantum check
runs inside a contract, with no change to consensus.

Every component is immutable and has no owner, admin, proxy, pause or
upgrade path. Only a signature from both of the account's current keys,
together with on-chain proof that the new keys work, can change which keys
and verifier the account uses (§7.7).

Transactions on Parallax must still be sent from a plain secp256k1 account
that pays gas up front. The account therefore **pays the fees back** to
whoever submits its intent, from its own balance and up to limits the user
signed (§11): either the wallet's own per-account **gas key** (the "fee
reserve", §12.1) or a third-party **relay service** (§12.2). The gas key's
small float is the only value outside the protected account, and it is
bounded.

An account needs some LAX to act: every intent pays its submitter in LAX
from the account. An account holding only tokens can't move them until it
receives at least one intent's worth of LAX.

## 2. Motivation and threat model

### 2.1 Why

Standard Parallax accounts (externally owned accounts, EOAs) are protected
by secp256k1 ECDSA alone. Once an account has sent a transaction or signed
a message, its public key is public, and anyone who can solve the elliptic
curve discrete logarithm problem for secp256k1 can take its funds. During
December 2026 several government agencies and major cryptocurrency
communities called for moving off 256-bit elliptic curves (see §26), and
some public analysis reads the concern as a possible _classical_ weakening,
not only a quantum one.

Protecting funds left in plain accounts in place needs a protocol change.
Virtual SPHINCS+ accounts give users a place to move funds to **today**,
with no fork.

### 2.2 What an attacker can do

| Attacker capability                                         | Plain account (EOA)                                                                    | Virtual SPHINCS+ account                                                                                                                                                            |
| ----------------------------------------------------------- | -------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Recovers a secp256k1 private key from a revealed public key | Steals the funds of every account that has ever sent a transaction or signed a message | Can't move account funds: SLH-DSA is still required. Can take the gas key's small float, and can keep Route A from working (§12.1).                                                 |
| The above, and watches the mempool                          | Can also outbid an account's first spend while it is pending                           | Same as above                                                                                                                                                                       |
| Breaks SHA-256 (second preimages)                           | —                                                                                      | Can forge SLH-DSA, but still needs the ECDSA key                                                                                                                                    |
| Finds Keccak-256 collisions                                 | Can forge transactions                                                                 | Can forge both legs, since both sign the same digest. Out of reach of every known attack.                                                                                           |
| Finds a bug in the SLH-DSA verifier                         | —                                                                                      | Still needs the ECDSA key                                                                                                                                                           |
| Induces a fault while the wallet signs (Rowhammer, bad RAM) | —                                                                                      | A single faulty SLH-DSA signature, once published, can allow forgeries, even if it still verifies. Prevented by computing every signature twice and comparing (§5.4).               |
| Malware on the user's computer while the wallet is unlocked | Steals everything                                                                      | Steals everything. Both keys are on that computer.                                                                                                                                  |
| Malicious relay service or miner                            | —                                                                                      | Can't change what was signed. Can collect at most the signed payout, and can choose _when_ before the deadline to run the intent (§10.4).                                           |
| Miner with most of the hashrate                             | Can reorganise recent blocks and censor transactions                                   | The same: can reorganise recent blocks, for example undoing a cancel (§15), and can censor intents, which are easy to recognise. Can't forge signatures or move funds without them. |

### 2.3 Out of scope

- Funds left in plain accounts.
- The peer-to-peer layer (RLPx ECIES) and Tor's elliptic-curve handshakes.
- Applications that only accept signatures from plain accounts (§7.8).

## 3. Chain environment

The design depends on these properties of Parallax (checked against
`parallax` v2.1.6):

| Property                  | Value                                                                                                                         | Consequence                                                                                                                                                         |
| ------------------------- | ----------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| EVM rules                 | **Berlin.** London is not active: no PUSH0, BASEFEE, MCOPY or transient storage. No EIP-1559 base fee.                        | Everything is compiled with `evm_version = "berlin"`; CI rejects any later opcode (§25). The reentrancy lock uses storage. `tx.gasprice` is the whole fee per gas.  |
| EIP-2929                  | Active                                                                                                                        | Cold account access 2,600 gas, cold SLOAD 2,100. Precompiles are always warm.                                                                                       |
| Gas refunds               | Pre-London: up to half the gas used                                                                                           | A submitter gets a little gas back that `execute` can't see (for example from resetting the lock). Bounded by the signed caps; accepted.                            |
| SHA-256 precompile (0x02) | 60 + 12 per word                                                                                                              | Used for every hash in the verifier                                                                                                                                 |
| `ecrecover` (0x01)        | 3,000 gas                                                                                                                     | Used for the ECDSA leg                                                                                                                                              |
| Calldata                  | 16 gas per non-zero byte, 4 per zero byte; no EIP-7623 floor                                                                  | A 7,856-byte SLH-DSA signature costs up to about 126k gas                                                                                                           |
| Block gas limit           | 600,000,000                                                                                                                   | A worst-case verification uses about 0.16% of a block                                                                                                               |
| Transaction size limit    | 128 KB in the transaction pool                                                                                                | Bounds the size of a batch                                                                                                                                          |
| Contract code size        | 24,576 bytes (EIP-170)                                                                                                        | The verifier must fit, or be split into listed helper contracts (§8)                                                                                                |
| Block timestamps          | Must exceed the median of the previous 11 (median time past, MTP) and be at most 5 minutes in the future. Not monotonic.      | Expiry is judged by MTP, never by a single timestamp (§15.3).                                                                                                       |
| Block time                | 10 minutes target; about 685 s mean and 1,588 s at the 90th percentile when measured                                          | Used for relay hand-off windows and deadlines (§12, §13)                                                                                                            |
| Node fee cap              | `RPCTxFeeCap` (1 LAX by default in the node): the node refuses to submit a transaction whose `gasPrice × gasLimit` exceeds it | Parallax Wallet's embedded node and the reference relayer set it to 5 LAX. Wallets MUST refuse an intent whose `maxGasPrice × G` exceeds the cap in effect (§11.3). |
| ERC-4337                  | No EntryPoint or bundlers; a ~1.5M-gas verification would exceed typical bundler validation limits                            | Own submit-and-refund design (§11, §12). Function shapes leave room for a 4337 adapter later.                                                                       |
| 21,000-gas senders        | Some mining pools and exchanges pay out with a fixed 21,000-gas limit                                                         | They can't pay any contract, including a deployed Virtual SPHINCS+ account (§16.6).                                                                                 |

## 4. Components

```
                    ┌────────────────────────────┐
 wallet ──── tx ───▶│ PQAccountFactory  (shared) │── CREATE2 ──▶ PQAccount (one per user)
   │                └────────────────────────────┘                 │  holds LAX and tokens
   │                                                               │  nonce, keys
   └─── tx (execute), from the gas key or a relay service ────────▶│
                                                                   │ STATICCALL verify()
                                                   ┌───────────────▼──────────────┐
                                                   │ SlhDsaSha2_128sVerifier      │
                                                   │ (shared, stateless, ERC-7913)│
                                                   └──────────────────────────────┘
```

- **`SlhDsaSha2_128sVerifier`** (§8): one per chain. Stateless and
  immutable, holds no funds, has no owner.
- **`PQAccountFactory`** (§9): one per chain. No owner, no fee, no state.
- **`PQAccount`** (§7): one per user and key set. Always full bytecode,
  never a proxy. Its address is fixed by CREATE2 before deployment.
- **`DryRunHarness`** (§9.2): never deployed. Placed by an `eth_call` state
  override for the wallet's pre-deployment check.
- **The wallet** derives the keys (§6), activates the account (§16),
  builds and signs intents (§10), and submits them (§12).
- **Relay services** (§13) submit intents for a fee. They are trusted with
  nothing.
- A published **deployment list** (§17) names every (factory, verifier,
  account code) combination wallets accept.

## 5. Cryptography

### 5.1 SLH-DSA leg _(normative)_

- **Parameter set:** SLH-DSA-SHA2-128s (FIPS 205, Table 2).
  - Public key: 32 bytes, `PK.seed ‖ PK.root`.
  - Signature: 7,856 bytes.
  - NIST security category 1.
  - Signature budget: 2^64 signatures per key, so in practice unlimited.
- **Mode:** _pure_ SLH-DSA (FIPS 205 Algorithms 22 and 24), with
  randomized (hedged) signing.
  - The message `M` is the 32-byte intent digest (§10.3).
  - The context string `ctx` is the ASCII string
    `"parallax/account/v1"` (19 bytes), so
    `M' = 0x00 ‖ 0x13 ‖ ctx ‖ M`.
  - The account's key (`pqKey`, §7.2) is the public key followed by the
    context, `PK.seed ‖ PK.root ‖ ctx` (51 bytes): the verifier reads the
    context from the key (§8). The wallet makes only keys ending in this
    context and accepts no other.
- The scheme is **stateless**: the same key can be used on several
  computers, restored from backup, and used without limit. Stateful
  hash-based schemes (XMSS, LMS, WOTS chains) were rejected because reusing
  a one-time key after a restore makes forgery possible.

**Why this parameter set:**

| Alternative                              | Reason not chosen                                                                                                                                           |
| ---------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Stateful schemes: XMSS, LMS, WOTS chains | Reusing a one-time key (for example after restoring a seed on a second machine) enables forgery. NIST SP 800-208 restricts them to non-exportable hardware. |
| SLH-DSA-SHA2-128f                        | 2.2× the signature size (17,088 bytes) and about 3× the verification gas                                                                                    |
| SP 800-230 reduced-signature-count sets  | Still a draft, with a hard cap on signatures per key and very slow signing. A candidate for a later rotation (§22).                                         |
| ML-DSA, Falcon                           | Rest on lattice assumptions; EVM verifiers are unaudited and expensive                                                                                      |
| P-521                                    | No EVM precompile; a big-integer Solidity verifier would cost millions of gas                                                                               |

Measured with `cloudflare/circl` v1.6.4 on a desktop CPU (Ryzen 7 7800X3D):
key generation 31 ms, one signature 216 ms, verification 0.2 ms. With the
redundant signing of §5.4, one signature takes about 0.65 s there.

**FIPS note.** FIPS 205 expects key seeds from an approved random bit
generator. Deriving them deterministically from a recovery phrase (§6) is
standard wallet practice but is not FIPS-conformant key generation. The
signature scheme itself is unchanged.

### 5.2 ECDSA leg _(normative)_

- secp256k1 ECDSA over the same 32-byte digest, with no further prefix. The
  hashed data starts with `0x19 0x01` (EIP-712), which no RLP transaction or
  `personal_sign` message starts with, so a digest can't equal a
  transaction or message hash without a Keccak-256 collision.
- Encoding: 65 bytes `r ‖ s ‖ v`, with `v ∈ {27, 28}`.
- `s` MUST be at most `n/2` (low-s). The contract rejects a high `s`. A
  signer that produces one MUST normalise it (`s' = n − s`, flip `v`)
  before submission.
- The recovered address MUST equal the account's `ecdsaSigner` and MUST NOT
  be `address(0)`.
- The leg can be turned off only by a rotation signed by both current keys
  (§7.7), which makes the account SLH-DSA-only. Accounts are always created
  with the leg on.

### 5.3 Combiner _(normative)_

Both legs MUST succeed (logical AND). The contract checks the ECDSA leg
first, since it costs about 3,000 gas, so invalid submissions fail cheaply.
Neither leg can stand in for the other.

### 5.4 Fault countermeasures

A single SLH-DSA signature corrupted during signing can let anyone who sees
it graft a subtree and forge signatures on any message
(Castelnovi–Martinelli–Prest; Genêt et al.; Genêt 2023). Such faults can come
from Rowhammer or a bit flip in non-ECC memory, and SLasH-DSA (Boy et al., 2025) demonstrated universal forgery by Rowhammer against a production
SLH-DSA implementation, SHA2-128s included.

**Verifying alone does not catch this.** A fault inside an intermediate
layer's tree computation yields a wrong layer root together with a matching
wrong authentication path; the upper layer's one-time key then signs that
wrong root. The result still verifies, yet it reuses a one-time key, which
is what grafting needs.

A conforming signer (wallet or offline signer) MUST, before any signature
leaves the signing process:

1. **Compute the signature twice** with the same randomizer (`opt_rand`),
   independently, and compare the two byte for byte. "Independently" means
   fresh allocations, no shared caches, and the second computation done by
   a **second, separate implementation** of FIPS 205 that produces a
   complete signature from the secret key. Comparing two complete
   signatures covers every value a one-time key signs (`R`, the message
   digest, the FORS public key and each layer's root). A persistent fault,
   such as a stuck memory cell or a CPU erratum, would otherwise give the
   same wrong result twice.
2. **Verify** the signature against the public key, as a separate check.
3. On any mismatch or failure, **release nothing**, wipe both results,
   tell the user the computer may have faulty memory, and sign nothing more
   for any Virtual SPHINCS+ account (no SLH-DSA signature, no ECDSA-leg
   signature, no gas-key transaction) until the application restarts. The
   fault may be the computer's, not the key's.
4. Check, through `eth_call` against the deployed verifier, that the
   signature verifies there, before submitting it (§11.3 step 6).

The same applies to:

- **The ECDSA leg.** Deterministic ECDSA (RFC 6979) leaks its key from a
  single faulty signature (Poddebniak et al., 2018). The signer signs twice,
  compares (the outputs are identical when correct), and checks with
  `ecrecover` that the result recovers `ecdsaSigner`.
- **The gas key's transactions,** signed twice, compared and recovered to
  the gas key's address before they are kept or sent.
- **Key generation.** At creation, Parallax Wallet computes the BIP-39 seed
  twice and derives every key (SLH-DSA, ECDSA leg, gas key) from each copy,
  creating nothing if they differ. Before activation it derives the keys
  again from the phrase and refuses unless they match what it stored. A
  mismatch is treated as a signing fault.

ECC memory is strongly recommended for large balances and required for
custodial setups.

## 6. Key derivation _(normative)_

### 6.1 The owner phrase

Every account belongs to exactly one BIP-39 recovery phrase, its **owner
phrase**. All of its keys come from that phrase's 64-byte BIP-39 seed
(PBKDF2 of the mnemonic and optional passphrase). The mnemonic MUST pass the
BIP-39 wordlist and checksum checks.

- New phrases SHOULD be 24 words (256 bits): the phrase is the single root of
  the account's post-quantum security.
- A wallet SHOULD create a **new** phrase for these accounts by default. An
  existing phrase may also live in other wallets or on a phone, and the
  account would be only as safe as its weakest copy. Parallax Wallet allows
  reusing a phrase already in the wallet after a warning, and never warns
  for a phrase it generated itself.
- If the phrase has a BIP-39 passphrase, restore needs it too.

### 6.2 Indexes

| Index | Meaning                                                    | Bounds         |
| ----- | ---------------------------------------------------------- | -------------- |
| `i`   | account index, per owner phrase                            | `0 ≤ i < 1000` |
| `g`   | key generation; each rotation moves to the next one (§7.7) | `0 ≤ g < 1000` |
| `r`   | received-account index (reserved for a later version)      | `0 ≤ r < 1000` |

Implementations MUST refuse to derive outside these bounds.

- `i` numbers accounts per owner phrase **across all deployment-list
  entries** (§17). An account created under a newer factory takes the next
  unused `i`; an index is never reused, so two accounts never share a gas
  key.
- **Account gap rule.** A wallet MUST NOT create account `i` while the 20
  indexes before it are all unused (§18), so restore's gap of 20 always
  reaches every used account. (Parallax Wallet, when this rule would block
  every new account for good, recreates the lowest removed account that was
  never activated instead: same keys, same address.)

### 6.3 SLH-DSA key

The SLH-DSA key follows **ERC-8499** (Draft), pinned to commit `e4f5340`:

```
S       = BIP-39 seed (64 bytes)
R       = HKDF-Extract(hash = SHA-512, salt = "HBKD/v1", IKM = S)
net     = 0 if chainId == 2110; 1 if chainId == 2111; 2 otherwise   (3 reserved)
b       = 0 for the owner's own accounts (x = i); 1 for received accounts (x = r)
account = net·2^30 + b·2^29 + g·2^10 + x                           (bits 20–28 are zero)
info    = 0x01 ‖ be32(account) ‖ be16(48) ‖ 0x11 ‖ "SLH-DSA-SHA2-128s"   (25 bytes)
okm     = HKDF-Expand(R, info, 48)
SK.seed = okm[0:16]    SK.prf = okm[16:32]    PK.seed = okm[32:48]
(pk, sk) = slh_keygen_internal(SK.seed, SK.prf, PK.seed)            (FIPS 205 Algorithm 18)
```

- `0x01` is ERC-8499's purpose byte for stateless keys. `"SLH-DSA-SHA2-128s"`
  (length `0x11`) is its key type, the FIPS 205 parameter-set name.
- The mainnet key for `i = 0, g = 0` **is** ERC-8499's account-0 key, so
  other ERC-8499 tools can derive it. Rotated generations, other networks
  and received accounts use higher account numbers through the packing
  above, recorded on chain by `keyGeneration` (§7.2).
- Chain separation is **per network class** (mainnet, testnet, other), the
  same split as the ECDSA leg's `A` below, not per chain ID. All chains
  other than 2110 and 2111 share `net = 2`.
- The ERC-8499 **fingerprint** of a phrase is the first 4 bytes of SHA-256
  of the account-0 public key, shown as 8 hex digits. It is never computed
  from `S`, `R` or any seed.
- Future schemes use their own ERC-8499 key type name and never reuse
  `"SLH-DSA-SHA2-128s"`. Because `info` is length-prefixed, no two
  `(key type, account)` pairs share an `info`.
- Only HMAC-SHA-512 touches the secret; no elliptic-curve operation does.
- Hash-based keys have no non-hardened derivation (no "xpub"), so every
  SLH-DSA key comes from the seed through HKDF.

**Implementation notes** (for `cloudflare/circl`):

- Pass `SK.seed ‖ SK.prf ‖ PK.seed` to `slhdsa.GenerateKey` as a reader. circl
  reads three `n`-byte values with separate `Read` calls and ignores short
  counts, so the reader MUST return every requested byte or an error, never
  a short count.
- **Never pass a nil reader.** circl then silently uses `crypto/rand`,
  producing a random key no restore can reproduce.
- **Don't use circl's `DeriveKey(seed)`**: it runs MGF1 over the seed, which
  is neither this derivation nor ERC-8499's.
- Pin the derivation with known-answer tests (§24.1), so a library change
  can't silently move users' addresses.

### 6.4 secp256k1 keys (BIP-32)

| Key       | Own accounts                  | Received accounts (reserved)  |
| --------- | ----------------------------- | ----------------------------- |
| ECDSA leg | `m/44'/60'/A'/0/(1000·i + g)` | `m/44'/60'/A'/1/(1000·r + g)` |
| Gas key   | `m/44'/60'/C'/1'/i'`          | `m/44'/60'/C'/3'/r'`          |
| Reserved  | `m/44'/60'/C'/2'/i'/j'`       | `m/44'/60'/C'/4'/r'/j'`       |
| Reserved  | `m/44'/60'/C'/5'/i'/k'`       | —                             |

- `C` is the chain ID (2110 on mainnet, 2111 on testnet), hardened.
- `A` is 100 on mainnet, 99 on testnet and 98 on any other chain.
- The reserved branches (once meant for deposit and outbox addresses) are
  never derived in version 1 and MUST NOT be used for anything else.

**ECDSA leg path.** It fits the Ethereum paths Trezor accepts under its
default _Strict_ safety checks (account 0–100 hardened, change 0 or 1,
address index up to 1,000,000), so a future hardware mode can use it. The
index bounds make `1000·i + g` unique. Because the last two levels are
unhardened, anyone holding the extended public key of `m/44'/60'/A'/0` and
one child private key could compute every sibling. Wallets MUST NOT export
that extended public key.

**Overlap with Ledger Live paths.** `m/44'/60'/A'/0/0` for `A ∈ {98, 99,
100}` is also Ledger Live's account `A` under coin type 60. A wallet that
scans Ledger Live paths from a phrase SHOULD skip these for phrases that own
Virtual SPHINCS+ accounts, and SHOULD refuse to use them as plain accounts.
If a user spends from that path as a plain account anyway, the AND combiner
(§5.3) still protects the Virtual SPHINCS+ account.

**Gas keys** are always software keys and use fully hardened paths, so no
sibling can be derived from another. There is **one gas key per account**:
a shared gas key would link all of a user's accounts on chain.

### 6.5 Network separation

Keys differ between mainnet, testnet and other chains: the SLH-DSA key
through `net`, the ECDSA leg through `A`, the gas key through `C`. A test
build or debug leak therefore never exposes mainnet keys.

## 7. The account contract

The account and the factory: Solidity 0.8.30, `evm_version = berlin`,
via-IR, optimizer on (200 runs), no metadata hash, no external
dependencies, no `delegatecall`, no `selfdestruct`. The verifier (§8) is
Yul, compiled by the same solc with the same optimizer settings. Builds are
reproducible.

### 7.1 Why full bytecode, not a clone

On Berlin, an EIP-1167 clone forwards a plain LAX transfer with
DELEGATECALL to a usually cold implementation (2,600 gas), which exceeds the
2,300-gas stipend of Solidity's `transfer()`/`send()`, so the transfer
fails. The account's receive path therefore reads no storage and calls no
other contract, and every account carries its full runtime code (5,572
bytes).

The account has **no immutables**: everything per user lives in storage, so
every `PQAccount` has the same runtime code hash. Relay services and
wallets rely on this to recognise genuine accounts (§19.1).

### 7.2 Storage _(normative)_

| Slot | Field                   | Notes                                                                                              |
| ---- | ----------------------- | -------------------------------------------------------------------------------------------------- |
| 0    | `address verifier`      | ERC-7913 verifier for the post-quantum leg                                                         |
| 1    | `bytes pqKey`           | `PK.seed ‖ PK.root ‖ ctx` (51 bytes) for 128s (§5.1); `bytes` so any verifier's key fits           |
| 2    | `address ecdsaSigner`   | `address(0)` means the ECDSA leg is off                                                            |
| 3    | `uint256 nonce`         | Sequential, starts at 0                                                                            |
| 4    | `uint256 lock`          | Reentrancy lock: 1 unlocked, 2 locked                                                              |
| 5    | `uint256 keyGeneration` | Informational, for restore (§18). Set at deployment and by `rotate`; never used for authorisation. |

### 7.3 Constructor

`constructor(address verifier, bytes pqKey, address ecdsaSigner, uint256 keyGeneration)`

- Reverts `BadVerifier()` unless `verifier` has code and its
  `validKey(pqKey)` (§8) answers with one word, 0 or 1.
- Reverts `BadKey()` if `validKey(pqKey)` is false, and if
  `ecdsaSigner == address(0)`. The account doesn't look at the key's
  context: the wallet is what insists on its own (§5.1).
- Sets `lock = 1`. A lock left at 0 would make every `execute` revert, and
  with no admin the funds would be stuck for good.
- There is no proof of possession at deployment. Funds are protected by the
  wallet's checks before anything is sent (§16.2).

### 7.4 Receiving

- `receive() external payable` emits `Received(msg.sender, msg.value)` and
  nothing else. It uses about 1,500 gas under `transfer()` with the account
  cold, within the 2,300-gas stipend.
- `onERC721Received`, `onERC1155Received` and `onERC1155BatchReceived`
  return their selectors.
- `supportsInterface` returns true for ERC-165 (`0x01ffc9a7`), ERC-721
  receiver (`0x150b7a02`) and ERC-1155 receiver (`0x4e2312e0`) only.

### 7.5 `execute` _(normative)_

```solidity
struct Call { address target; uint256 value; bytes data; }

function execute(
    Call[] calldata calls,
    uint256 nonce_,
    uint256 deadline,
    uint256 callsGas,        // gas given to the batch
    uint256 baseGas,         // gas outside execute's own metering (§11.1)
    uint256 maxGasPrice,     // wei per gas
    uint256 maxRefund,       // cap on the gas refund, wei
    uint256 relayerFee,      // flat fee on top of the refund, wei (0 when self-submitted)
    address refundReceiver,  // 0 = tx.origin
    bytes calldata pqSig,    // 7,856 bytes for 128s
    bytes calldata ecdsaSig  // 65 bytes, or empty when the leg is off
) external returns (bool success, uint256 payout);
```

Order of operations:

1. `gasStart = gasleft()`.
2. Require `lock == 1`, else revert `Reentrant()`. Set `lock = 2`.
3. Bounds and freshness:
   - `nonce_ == nonce`, else `BadNonce()`;
   - `block.timestamp <= deadline`, else `Expired()`;
   - `callsGas ≤ 2^32`, `baseGas ≤ 2^32`, `0 < maxGasPrice ≤ 2^64`,
     `maxRefund ≤ 2^128`, `relayerFee ≤ 2^128`, else `BadParams()`.

   With these bounds no later arithmetic can overflow, and once the
   signatures are accepted `execute` never reverts because of the signed
   numbers.

4. `reserve = maxRefund + relayerFee`. Require
   `address(this).balance ≥ reserve`, else `CannotPay()`. This runs before
   the expensive verification, so a simulation catches it cheaply.
5. `digest` = the EIP-712 digest of the intent (§10), with the domain
   separator computed from `block.chainid` and `address(this)` on every call.
6. If `ecdsaSigner != 0`: check `ecdsaSig` as in §5.2, else revert
   `BadEcdsaSig()`.
7. STATICCALL `verifier.verify(pqKey, digest, pqSig)`. The call must succeed
   and return exactly 32 bytes equal to `0x024ad318` (the ERC-7913 magic
   value) left-aligned with 28 zero bytes after it, else revert
   `BadPqSig()`. A verifier that reverts or runs out of gas reverts the
   whole transaction.
8. `nonce = nonce_ + 1`.
9. **Run the batch.** If `calls` is empty, `success = true` (the intent is a
   cancel, §14.1). Otherwise:
   1. ABI-encode the self-call `executeBatch(calls, reserve)` into memory
      first, so the copy and its memory expansion are paid for before the
      gas check.
   2. Immediately before the call, require
      `gasleft() ≥ max(callsGas·64/63, callsGas + 2,500) + 500 + POST_GAS`
      with `POST_GAS = 140,000`, else revert `InsufficientGas()`. Because
      the copy is already paid for, a submitter can't starve the batch and
      still use up the nonce. (`POST_GAS` covers the payout call, the
      events and the storage writes after the batch, about 93,000 at worst,
      with a margin of at least 50%.)
   3. `CALL(callsGas, address(this), 0, …)` with no output buffer.
   4. On failure, keep at most the first **256 bytes** of returned data as
      `failure`, so a callee returning a huge error can't blow up memory
      costs.

   `executeBatch(Call[] calls, uint256 reserve)` is callable only by the
   account itself (`NotSelf()` otherwise). It runs the calls in order, each a
   CALL with all remaining gas and no output buffer. If a call fails it
   reverts with `CallFailed(uint256 index, bytes reason)`, `reason` being at
   most the callee's first 128 bytes. At the end it requires
   `address(this).balance ≥ reserve`, else reverts `ReserveSpent()`. Either
   revert undoes the whole batch; a batch can never spend what the payout
   needs.

10. **Pay the submitter:**
    `payout = min(maxRefund, (gasStart − gasleft() + baseGas) · min(tx.gasprice, maxGasPrice)) + relayerFee`,
    sent with `call{value: payout, gas: 50,000}("")` to
    `refundReceiver != 0 ? refundReceiver : tx.origin`.
    - Steps 4 and 9 guarantee the balance covers it.
    - The 50,000-gas limit stops a contract receiver burning the rest of the
      gas.
    - `tx.origin` only chooses who is paid; it never authorises anything.
    - A failed payout does **not** revert: the nonce stays used and the
      batch result stands.
11. Emit `Executed(nonce_, digest, success, failure)` and
    `Refunded(receiver, payout, ok)`, set `lock = 1`, and return
    `(success, payout)`. Relay services read both from `eth_call`.

Steps 8–11 run whether the batch succeeds or fails, so a signed intent is
used exactly once, and whoever submitted it is paid either way.

**Cancel payouts.** An empty batch skips step 9, which holds the only gas
check, so its payout call gets whatever gas the submitter left, possibly
less than 50,000. A contract `refundReceiver` whose `receive` needs more than
the 2,300-gas stipend can therefore be starved of a cancel's payout. The
submitter paid the gas, so the payee loses only a payout it spent nothing
for, but a contract `refundReceiver` MUST NOT rely on being paid. An EOA
always is.

### 7.6 Views

- `nonce() → uint256`
- `signer() → (address verifier, bytes pqKey, address ecdsaSigner, uint256 keyGeneration)`
- `domainSeparator() → bytes32`
- `eip712Domain()` (EIP-5267): fields `0x0f`, name, version, chain ID,
  verifying contract.

### 7.7 Rotation _(normative)_

```solidity
function rotate(address newVerifier, bytes newPqKey, address newEcdsaSigner,
                uint256 newKeyGeneration, bytes newPqSig, bytes newEcdsaSig) external;
```

`rotate` is reachable only as a call inside an `execute` batch
(`NotSelf()` otherwise), so it needs both current signatures.

- The constructor's checks apply, except that `newEcdsaSigner` may be zero
  (turning the ECDSA leg off).
- **Proof of possession.** The new keys MUST sign
  `rotationDigest = EIP712(Rotate(uint256 nonce, address verifier, bytes32 pqKeyHash, address ecdsaSigner, uint256 keyGeneration))`
  in the account's own EIP-712 domain, where `pqKeyHash = keccak256(newPqKey)`
  and `nonce` is the nonce of the `execute` carrying the rotation. `execute`
  has already incremented the stored nonce (step 8), so `rotate` uses
  `nonce() − 1`.
  - `newPqSig` is checked with `newVerifier` and `newPqKey`;
    `newEcdsaSig` with `ecrecover` against `newEcdsaSigner` (skipped when
    zero). Either failing reverts `BadRotationSig()`, which fails the batch,
    so the old keys stay.
  - This proves on chain that the new keys exist, that the user holds them,
    and that the new verifier accepts their signatures. A mistyped key, the
    wrong verifier or a derivation bug can't lock the account.
- Emits `Rotated(bytes32 indexed pqKeyHash, address indexed ecdsaSigner, address verifier, bytes pqKey, uint256 keyGeneration)`.
- `rotate` changes the keys and verifier, never the address or the code.
- A wallet rotates to the next generation `g + 1` of the same owner phrase
  and passes it as `newKeyGeneration`, so restore can find the current keys
  from the phrase and `signer()` (§18).
- Rotating to the same keys is allowed and does nothing.
- Because `rotate` needs the current verifier to accept a signature, a
  lost-key account can't be recovered. There is no recovery role by design.
- **Gas estimation.** When a batch contains `rotate`, the stored nonce hasn't
  moved during estimation, so wallets don't simulate `executeBatch` for it.
  They add `ROTATE_GAS = VERIFY_GAS_BOUND(new verifier) + 150,000` to
  `callsGas` instead, and simulate the whole signed `execute` (§11.3).

Turning the ECDSA leg off removes the defence in depth against a verifier
bug. Parallax Wallet doesn't offer it.

### 7.8 No ERC-1271

`isValidSignature` always returns `0xffffffff`, and `supportsInterface`
doesn't claim ERC-1271.

A valid ERC-1271 signature is enough to move an account's tokens in many
contracts (Permit2 calls `isValidSignature` whenever the signer has code;
ERC-2612 permits that accept ERC-1271; off-chain order books;
meta-transaction forwarders). A parsing bug there (ERC-7739's nested typed
data is the most complex code an account would contain) would put funds at
risk exactly like a bug in `execute`, and a message signature can't be
revoked by the nonce.

So version 1 accounts can't sign messages, permits or off-chain orders.
Applications that need those still work through `execute` (approve, then
call), which the user reviews like any transaction. Wallets MUST NOT fall
back to an ECDSA-only `personal_sign` for these accounts.

### 7.9 Events and errors

| Event                                                                                                                   | When                  |
| ----------------------------------------------------------------------------------------------------------------------- | --------------------- |
| `Received(address indexed from, uint256 value)`                                                                         | A plain LAX transfer  |
| `Executed(uint256 indexed nonce, bytes32 digest, bool success, bytes failure)`                                          | Every accepted intent |
| `Refunded(address indexed to, uint256 amount, bool ok)`                                                                 | Every accepted intent |
| `Rotated(bytes32 indexed pqKeyHash, address indexed ecdsaSigner, address verifier, bytes pqKey, uint256 keyGeneration)` | A successful rotation |

Indexing `keccak256(pqKey)` in `Rotated` lets a restore find, with
`eth_getLogs`, an account that was rotated to its keys.

Errors: `Reentrant()`, `BadParams()`, `BadNonce()`, `Expired()`,
`CannotPay()`, `BadEcdsaSig()`, `BadPqSig()`, `InsufficientGas()`,
`ReserveSpent()`, `NotSelf()`, `BadVerifier()`, `BadKey()`,
`BadRotationSig()`, `CallFailed(uint256 index, bytes reason)`.

## 8. The verifier _(normative)_

`SlhDsaSha2_128sVerifier` implements ERC-7913:

```solidity
function verify(bytes key, bytes32 hash, bytes signature) external view returns (bytes4);
function validKey(bytes key) external pure returns (bool);   // this project's extension
function VERIFY_GAS_BOUND() external pure returns (uint256);   // 950,000
function verifyInternal(bytes32 pk, bytes mPrime, bytes signature) external view returns (bool);
```

- `key` is `PK.seed ‖ PK.root ‖ ctx`: the 32-byte public key, then the
  signing context, 0 to 255 bytes. `key` MUST be 32 to 287 bytes and
  `signature` exactly 7,856 bytes; anything else returns `0xffffffff`, as
  does a signature that doesn't verify, or an argument not ABI-encoded
  wholly within the calldata. The verifier never reverts on its input. An
  unknown function or a call with value reverts.
- It builds `M' = 0x00 ‖ len(ctx) ‖ ctx ‖ hash`, for the account's key
  `0x00 ‖ 0x13 ‖ "parallax/account/v1" ‖ hash`, and runs FIPS 205
  Algorithm 20 (`slh_verify_internal`). Every SHA-256 call goes through the
  `0x02` precompile, and no other contract is called. One deployed verifier
  serves every context; a signature made under one context is refused
  under a key carrying any other.
- `validKey(key)` is true exactly for keys of 32 to 287 bytes, so the
  account refuses one `verify` would never accept before storing it.
- `verifyInternal` runs Algorithm 20 over any `M'`, so that NIST's test
  vectors, which use other contexts and messages, run on the deployed code.
  Accounts never call it.
- No storage, no constructor arguments, no owner. Listed verifiers are
  immutable and stateless, so they behave the same in simulation as on chain.
- **Implementation.** The verifier is written in Yul for this project and
  published on its own, under MIT, as the `slh-dsa-sha2-128s-evm`
  repository; the wallet vendors it at a pinned commit
  (`contracts/src/SlhDsaSha2_128sVerifier.yul`, the commit in
  `SlhDsaSha2_128sVerifier.COMMIT` beside it). Each of a layer's 35
  WOTS+ chains is raw EVM bytecode (Yul `verbatim`) that jumps straight to
  the step its digit starts at and runs its steps as straight-line code;
  that repository's `script/check_chains.py` requires every byte of it, and
  the Yul around it, to be exactly an opcode-level template, which it
  prints. Its Lean proofs (`proofs/`) show the verifier's word arithmetic is
  FIPS 205's for every input: the digits and checksum, each chain's entry
  offset for its digit, the digest's fields, every compressed address, each
  tree level's index and node order, `H_msg`'s input and the comparison with
  `PK.root`. The verifier is held to NIST's ACVP vectors for
  SLH-DSA-SHA2-128s; to signatures by circl, OpenSSL and the wallet's own
  implementation (`slhref`, in the wallet's own tests); to differential
  fuzzing against Everleaf's `pq-verifiers` library (MIT), kept there as the
  reference; and to the rest of §25 item 1.
- **Build pinning.** The wallet embeds the verifier's exact runtime code,
  and its code hash is pinned by a test: a different compiler or setting
  is a different verifier.
- **Helper contracts.** A verifier too large for EIP-170 may be split into
  stateless helpers reached by STATICCALL at constant addresses. Each
  helper's address and code hash is then listed in the deployment-list entry
  (§17) and checked like the verifier itself. The current verifier uses none.

**Gas.** Cost varies with the signature: each one-time signature's chains
run `Σ(15 − dᵢ)` hash steps, about 270 per layer on average and up to 510,
over 7 layers, plus about 250 fixed hashes for FORS and authentication
paths. Nothing else in the verifier's cost depends on the signature: it has
no early exit, and chooses the left or right order on authentication paths
without a branch.

| Measure (Berlin, solc 0.8.30)                                    | Gas       |
| ---------------------------------------------------------------- | --------- |
| `verify`, average of 32 random signatures (a cold call)          | ≈ 524,000 |
| `verify`, every chain forced to full length (510 hashes a layer) | 945,095   |
| `VERIFY_GAS_BOUND`                                               | 950,000   |

`VERIFY_GAS_BOUND` is measured, in the verifier's repository, on a copy of
the verifier generated with every WOTS+ message digit forced to 0, the configuration that needs the
most hashes, and is within 2% above it. Every implementation takes it from
the deployment list (§17) when computing `G` (§11.2).

## 9. The factory

### 9.1 `PQAccountFactory` _(normative)_

- `predict(verifier, pqKey, ecdsaSigner, keyGeneration) view → address`:
  the CREATE2 address with `salt = 0`, from `PQAccount`'s creation code
  followed by the ABI-encoded constructor arguments.
- `deploy(verifier, pqKey, ecdsaSigner, keyGeneration) → address`: anyone
  may call it. Idempotent: if the account already has code, it returns the
  address and does nothing else.
- `deployAndFund(verifier, pqKey, ecdsaSigner, keyGeneration) payable → address`:
  deploys if needed, then forwards `msg.value` to the account (reverting
  `FundingFailed()` if that fails).
- On first deployment both emit
  `AccountDeployed(address indexed account, address verifier, bytes pqKey, address ecdsaSigner)`.

Because the address depends only on the factory, the keys, the verifier and
`keyGeneration`, a wallet can compute and show it before the account is
deployed, and anyone may pay it.

There is deliberately no "deploy and execute": every account is deployed
before it is spent from, so `baseGas` never includes deployment.

### 9.2 `DryRunHarness`

Never deployed. A wallet places its runtime code at an unused address with
an `eth_call` state override, gives it a balance, and calls
`run(factory, deployCall, value, executes[])`. It calls the real factory's
`deployAndFund`, then runs each `execute` calldata on the new account,
returning every raw result without reverting. This exercises the real
creation code, constructor, digest, ABI layout and both signature checks
before any funds go in (§16.2).

## 10. Intents _(normative)_

### 10.1 EIP-712 domain

```
EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)
name = "Parallax PQ Account", version = "1",
chainId = block.chainid, verifyingContract = the account
```

The contract reads `block.chainid` at run time; it never stores a constant.

### 10.2 Types

```
Call(address target,uint256 value,bytes data)
Execute(Call[] calls,uint256 nonce,uint256 deadline,uint256 callsGas,uint256 baseGas,uint256 maxGasPrice,uint256 maxRefund,uint256 relayerFee,address refundReceiver)
Rotate(uint256 nonce,address verifier,bytes32 pqKeyHash,address ecdsaSigner,uint256 keyGeneration)
```

- As EIP-712 requires, a type string includes the types it references:
  `EXECUTE_TYPEHASH = keccak256("Execute(Call[] calls,…,address refundReceiver)Call(address target,uint256 value,bytes data)")`.
- `hashStruct(Call) = keccak256(abi.encode(CALL_TYPEHASH, target, value, keccak256(data)))`.
- `Call[]` is hashed as `keccak256` of the concatenated `hashStruct` of each
  call (32 bytes each); an empty array hashes to `keccak256("")`.

### 10.3 Digest

```
digest = keccak256(0x19 ‖ 0x01 ‖ domainSeparator ‖ hashStruct(Execute))
```

Both legs sign this same `digest`. A signer MUST check the intent's
signed-field bounds (§7.5 step 3) and its chain ID before signing.

### 10.4 Replay protection and timing

Signatures can't be replayed across chains (`chainId`), across accounts
(`verifyingContract`), within an account (`nonce`), or after expiry
(`deadline`). Anyone who copies a pending `execute` can only run exactly what
the user signed, and the payout still goes to `refundReceiver`.

The submitter does choose **when** before the deadline the intent runs.
Calls whose outcome depends on timing, such as DEX swaps, MUST carry their
own protection (minimum output, own deadline), and wallets SHOULD give them
shorter deadlines.

## 11. Gas, refunds and fees

### 11.1 Signed fields

- **`baseGas`** covers what `execute` can't measure:
  - 21,000 intrinsic gas;
  - the transaction's calldata, every byte priced at 16 gas (the
    signatures' bytes aren't known when `baseGas` is chosen, their length
    is);
  - a tail for the payout call and events after the last `gasleft()`:
    15,000 when the payee is `tx.origin` (already warm), 25,000 for any other
    `refundReceiver`;
  - plus 25,000 when that `refundReceiver` is an empty account;
  - plus 50,000 when it has code (it may use the payout call's whole
    allowance).
- **Refund:** pays back what the submitter spent, at its own gas price, up to
  `maxGasPrice` and `maxRefund`.
- **`relayerFee`:** a flat amount on top, which is what a third party earns.
  Zero when the wallet submits through its own gas key.
- On proof of work, a miner who submits can set `tx.gasprice` to
  `maxGasPrice` and pay the fee to itself, so its gain is the whole payout.
  The signed caps are what the user can lose, and wallets keep them close to
  the real price.

### 11.2 The gas reservation `G` _(normative)_

```
G = ceil(callsGas × 64 / 63) + 143,000          // gas check, CALL, POST_GAS kept back
  + VERIFY_GAS_BOUND + 3,000                    // PQ verifier, ecrecover
  + 60,000                                      // account logic, storage, events
  + 2,500·n + 4·(7·w + ⌊w² / 512⌋)              // execute's own frame
  + baseGas
```

- `n` is the number of calls and `w` the number of 32-byte words of
  `executeBatch(calls, reserve)`'s ABI-encoded arguments.
- The frame term was measured on the compiled account: about 2,000 gas per
  call, and about 18.4 gas per word plus `w²/128` for hashing and copying
  the calls. The formula allows `28·w + w²/128`; a contract test checks the
  bound from 1 to 300 calls and up to about 2 MB of call data.
- `maxRefund = maxGasPrice × G`. A relay service recovers `G` as
  `maxRefund / maxGasPrice` (`maxGasPrice` is never zero).

### 11.3 How a wallet estimates _(normative order)_

1. `callsGas` = `eth_estimateGas` of `executeBatch(calls, reserve)` with
   `from` = the account, × 1.2. (`eth_call` skips sender checks, and
   `onlySelf` passes because the caller is the account.) A cancel has
   `callsGas = 0`. `reserve` comes from a first pass with `reserve = 0`,
   then the estimate is repeated with the real reserve, so a batch that
   would dip into the reserve fails here rather than on chain.
2. Compute `G` (§11.2), with `baseGas` from the exact calldata length,
   which is fixed in advance because the signatures have fixed lengths.
3. `price` from the fee policy (§11.4).
4. `maxGasPrice = ⌈1.25 × price⌉`; `maxRefund = maxGasPrice × G`. Refuse the
   intent if `maxGasPrice × G` exceeds the node fee cap in effect.
5. Sign, applying §5.4.
6. Before broadcasting, `eth_estimateGas` the fully signed `execute` from the
   submitting address. It MUST succeed, use no more than `G`, and return
   `success = true` from `eth_call`. Otherwise don't submit; show the error.
   If the failure is in signature verification, retry twice: once with a
   fresh `opt_rand`, once with `deadline + 1` (which changes the digest), so
   a verifier bug that rejects only some signatures or digests doesn't lock
   the account.

"Send max" sends `balance − maxRefund − relayerFee`, less whatever is
already committed: the worst case of intents still waiting and the values of
queued payments (§14.3).

### 11.4 Fee policy

On Parallax mainnet, ordinary transactions are mined at the miners' default
minimum of 1 gwei, while `eth_estimateSmartFee` reflects pools paying their
own payouts in their own blocks at a configured, much higher price. Parallax
Wallet therefore:

- uses `price` = the node's `eth_gasPrice`;
- raises it only if transactions **from senders other than each block's
  miner** show otherwise: when at least 20 such transactions were mined in
  the last 144 blocks and their 25th-percentile price (nearest rank) is
  higher, that is used;
- ignores `eth_estimateSmartFee` for these intents;
- signs `maxGasPrice = 1.25 × price`, leaving room for a speed-up.

### 11.5 Deadlines

The deadline is counted from the **later** of the local clock and the head
block's timestamp (the head's time alone would already be past after a long
gap between blocks).

| Intent                                         | Deadline                                                                                                                         |
| ---------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------- |
| Through the gas key, or a pinned relay service | 24 hours                                                                                                                         |
| Open intent (§12.3)                            | `OpenDeadline(r) = r × 3 × 1,588 s + RelayerDeadlineMargin`, clamped to 6–24 hours; `r` = relay services configured (at least 1) |
| Pre-deployment dry run (§16.2)                 | 15 minutes                                                                                                                       |
| Timing-sensitive calls                         | Shorter                                                                                                                          |

`RelayerDeadlineMargin = 3 × 1,588 s + 5 min` (about 84 minutes): three
blocks at the 90th-percentile block time plus the future-timestamp
allowance. With up to 3 relay services the open deadline is 6 hours; with 8,
about 12 hours.

### 11.6 Costs

Figures with the current verifier (`VERIFY_GAS_BOUND` 950,000) at 1 gwei,
with `maxGasPrice` = 1.25 gwei.

| Action                                   | Gas reserved (`G`) | Most it can cost (`maxRefund`) | Typically charged          |
| ---------------------------------------- | ------------------ | ------------------------------ | -------------------------- |
| One-call LAX payment through the gas key | ≈ 1.43M            | ≈ 0.0018 LAX                   | ≈ 0.77M gas, ≈ 0.00077 LAX |
| The same through a relay service         | ≈ 1.43M            | ≈ 0.0018 LAX + fee (≤ 25%)     | as above + fee             |
| Cancel (empty batch)                     | ≈ 1.32M            | ≈ 0.0017 LAX                   | slightly less              |
| `rotate` (two verifications)             | ≈ 2.64M            | ≈ 0.0033 LAX                   | ≈ 1.5M gas                 |
| Deployment (`deployAndFund`)             | —                  | —                              | ≈ 1.36M gas, ≈ 0.0014 LAX  |
| A plain transfer, for comparison         | 21,000             | —                              | 0.000021 LAX               |

- A one-call `execute` uses about 615k gas inside the contract, plus
  21,000 intrinsic and about 137k of calldata (an 8,580-byte call, almost
  all of it the SLH-DSA signature).
- The refund pays for execution gas actually used. `baseGas` is paid in
  full whatever is used: its calldata part prices every byte at 16 gas, and
  its tails are flat. A miner bundling several intents in one transaction
  collects the intrinsic gas for each, a bounded overpayment within
  `maxRefund`.
- Deployment is full bytecode (§7.1): 200 gas per byte of 5,572 bytes of
  runtime code, six storage slots and the creation itself.

## 12. Submitting intents

Every transaction on Parallax comes from a plain secp256k1 account. A
wallet uses two routes; neither requires the user to fund anything outside
the account once its fee reserve has its first funds (§16.4).

### 12.1 Route A: the account's gas key (the "fee reserve")

- The account's gas key (§6.4) submits through the user's own node. The
  intent is signed with `refundReceiver = gas key` and `relayerFee = 0`.
- **Float:** the gas key needs one transaction's up-front cost,
  `F = maxGasPrice × G` of the largest intent it submits: a full queue of
  payments, the one that joins it and the float's top-up, in one batch
  (§14.3), each payment allowed the gas of one to an account already on
  chain. About 0.0026 LAX at 1 gwei. A one-call payment needs about 0.0014
  LAX of it.
- **Level:** every refund puts back what was spent.
- **Top-up:** if the gas key holds less than `F`, the next intent carries
  `Call(gasKey, F − balance, "")`. If the gas key can't cover even the
  current intent, that intent goes through Route B carrying the same
  top-up. The protected account tops its own gas key up; the user doesn't.
- **When Route A is used:** the account isn't marked drained (below) and
  the gas key holds at least `price × G`, the price it submits at.
- **Risk.** The gas key's public key is public. Whoever breaks it can take
  up to `F`, empty it between intents (each top-up refills it, so up to `F`
  per intent), or keep replacing its pending transactions to block Route A.
  The account's own funds are never at stake.
- **Drain detection.** A wallet MUST watch the gas key's nonce. Nonces it
  didn't sign for are accepted as its own only when the chain shows them
  running this account's own `Executed` intents (the same phrase on another
  computer). Anything else marks the account **drained**: no more top-ups,
  every intent through Route B, and a warning. The user may clear the mark
  ("trust the fee reserve again"). Setup SHOULD recommend using one owner
  phrase on one computer at a time.

### 12.2 Route B: relay services

Anyone can submit any signed intent and is paid back by the account. A
relay service is trusted with nothing:

| A relay service can                                                       | It can't                                          |
| ------------------------------------------------------------------------- | ------------------------------------------------- |
| Decline or delay submission                                               | Change the calls, amounts or recipients           |
| Choose when, before the deadline, to submit                               | Collect more than the signed payout               |
| Learn which account is spending, and the IP address the request came from | Replay the intent: the nonce is used exactly once |

Parallax Wallet reaches relay services over Tor when Tor is on, with a
separate circuit per (service, account) pair, so a service can't link a
user's accounts by circuit. The user configures at most 8 services; none
ship by default.

### 12.3 Wallet strategy

Designed so that honest use never causes same-nonce races:

1. If Route A applies (§12.1), use it.
2. Otherwise, get a quote from each configured relay service **in order**
   (§13.2). Accept the first that passes every check, sign with
   `refundReceiver` = that service's address, its `relayerFee`, and
   `maxGasPrice = quote.gasPrice`, and submit to it. Pinning the receiver
   means a front-runner who copies the transaction pays its gas while the
   payout still goes to the chosen service.
3. **Hand off only on a definite failure** (§12.4). Only then sign a new
   intent **with the same nonce** for the next service. This is safe because
   SLH-DSA is stateless and two intents with the same nonce can't both run.
4. **Open intent.** If every service fails, sign once with
   `refundReceiver = 0` (pay whoever submits), a deadline of
   `OpenDeadline` (§11.5) and a fee of 10% of `maxRefund`, and offer it to
   **one** service at a time, in order. The same signed intent goes round
   the services; it is never signed again. Offering it to every service at
   once would guarantee that all but one lose a race. Open intents may also
   end up with miners, who can include them without racing anyone.

A service that fails to quote, quotes outside the caps, or refuses or fails
a submit is waited out for that account nonce: asked again after 1 minute,
doubling to 30 minutes. While every service is waiting, no open intent is
signed. Payments the user asks for directly try every service.

### 12.4 Hand-off rules

A wallet MUST keep each signed variant **before** submitting it, with the
payments it carries, so that whatever the outcome, a payment is never made
twice.

- Only a `4xx` answer to a submit is a **definite refusal**. The variant is
  still remembered (without its signature), so that if the service runs it
  anyway, its digest is recognised.
- No answer, a timeout, a `3xx` or `5xx`, or an undecodable body is **not**
  definite: the service may hold the intent, and the nonce waits for it.
- A kept variant is handed on when:
  - the service reports `dropped`;
  - its transaction is in a block and the account's nonce there hasn't moved
    past the intent (it reverted, for example with too little gas);
  - the node knows the named transaction hash but it isn't this payment
    (another target or input, or a gas limit below `G`);
  - no transaction hash was returned and `min(signed + 30 min, the quote's
validUntil)` has passed;
  - 3 blocks passed with the transaction neither mined nor known, or known
    but waiting where it won't run: priced below the policy price as it was
    when handed over, or behind an unused nonce of its sender;
  - 12 blocks passed since it was handed over, in any case.

  Without the last two rules, a service could name a real transaction that
  no block will take and hold the payment until its deadline.

### 12.5 Relay service rules _(normative for relay services)_

1. **Check the account is genuine.** `EXTCODEHASH(to)` MUST equal a listed
   `PQAccount` runtime code hash, and `signer().verifier` MUST be a listed,
   non-deprecated verifier (§17). A code hash alone isn't enough: a genuine
   account rotated to an unlisted verifier could pass in `eth_call` and
   revert or burn gas in the real block (by reading `block.coinbase`, the
   block number, or state changed just before). Listed verifiers have no
   storage and behave the same in simulation as on chain.
2. **Simulate.** `eth_call` from the service's own address at its gas price,
   against the latest block, returns `(success, payout)`; `eth_estimateGas`
   gives the gas. Submit only if `payout` covers the gas cost plus the
   quoted fee, where the gas cost is what the transaction is **charged**,
   not the estimate times the price (the estimate includes headroom
   `execute` checks for but doesn't spend). It is the gas `execute`
   measured (`(payout − relayerFee) / price − baseGas`), plus the intrinsic
   and calldata gas of the exact bytes sent, plus the payout tail. When the
   refund reaches `maxRefund`, take the estimate times the price, which must
   fit under `maxRefund`.
3. **Send canonical calldata.** The calldata MUST be exactly the canonical
   ABI encoding of the decoded intent and its signatures: extra bytes cost
   calldata gas that `baseGas` doesn't cover.
4. **Submit directly to the account,** never through a multicall contract,
   with `gasLimit = G = maxRefund / maxGasPrice` (a batch can use more gas in
   the real block than in simulation, up to `callsGas`). Rebroadcast until
   mined or the deadline passes.
5. **Never ask the wallet to re-sign.** If the price moves above
   `maxGasPrice`, drop the intent and report `dropped`.
6. **Refuse intents close to their deadline:** less than
   `RelayerDeadlineMargin` (about 84 minutes) away. Otherwise a successful
   simulation could still revert with `Expired()` in the real block.
7. **Limit what one account can cost.** An account's owner can front-run a
   service's transaction with another intent at the same nonce; the
   service's transaction then reverts at the nonce check, losing about the
   intrinsic and calldata gas (roughly 150k gas). No contract change can
   prevent this. Services rate-limit by account and stop serving accounts
   that do it repeatedly.

A service earns `relayerFee`. Besides rule 7, it can lose a race honestly
when a user cancels (§14.1) or a wallet hands off after what looked like a
definite failure. Fees are set to cover these.

If secp256k1 is broken, a relay service's own sending account can be
blocked like a gas key. Intents then reach the chain reliably only when a
miner includes them directly. Funds are never at risk this way, only the
ability to spend.

## 13. Relay service API _(normative)_

Version 1. A third-party service that follows this section is used exactly
like the reference implementation (`parallax-pq-relayer`).

### 13.1 Transport and encoding

- **Base URL.** `https`, or `http` only to a `.onion` host or to the local
  computer (`localhost`, `127.0.0.1`, `::1`). No user info, query (not even
  a bare `?`) or fragment; no trailing dot on the host; port 1–65535.
  Clients normalise the host to lower case, drop a default or zero-padded
  port and a trailing `/`, so one service written two ways is one. Paths are
  appended to the base URL.
- **Redirects** are never followed: a `3xx` is a failure, not a refusal.
- **Tor.** With Tor on, onion and clearnet services are reached through
  Tor; a local service is reached directly, only at a loopback address. With
  Tor off, onion services are skipped and their names never reach the
  system resolver.
- **Timeouts:** 30 s per request, 10 s for a status query.
- **Bodies:** UTF-8 JSON, one object, `Content-Type: application/json` on
  requests. Clients read answers up to 64 KiB and ignore unknown fields.
  The reference service refuses unknown fields and trailing data in
  requests, and reads at most 4 KiB of a quote request and 192 KiB of a
  submit.
- **Encodings** (Ethereum JSON-RPC conventions):
  - _quantity_: `0x`-prefixed hex, no leading zeros (`"0x0"` for zero):
    `chainId`, `gasReserved`, `gasPrice`, `relayerFee` (wei), `validUntil`
    (Unix seconds), `blockNumber`;
  - _address_: `0x` and 40 hex digits, any case accepted;
  - _data_: `0x` and an even number of hex digits (`data`, `signature`);
  - _hash_: `0x` and 64 hex digits.
- **Status codes.** `200` with the documented body is success. A `4xx` is a
  definite refusal: the service took nothing. Anything else is not
  definite. Error bodies are plain text. The reference service answers
  `400` to a malformed request, `403` to an account that isn't genuine,
  `422` to an intent it refuses under §12.5, `429` when rate-limited, `404`
  to a status query for a hash it didn't send, and `503` when busy, out of
  funds or without its node.

### 13.2 `POST /v1/quote`

Request: `{chainId, account, gasReserved}`, where `gasReserved` is the `G`
of the intent the wallet means to sign for this service, priced for a payee
other than `tx.origin`.

Answer: `{relayer, gasPrice, relayerFee, validUntil, signature}`.

`relayer` is the address that will submit and be paid. `signature` is 65
bytes `r ‖ s ‖ v` (`v` 27 or 28; clients also accept 0 or 1), a secp256k1
signature by `relayer` over:

```
quoteHash = keccak256(abi.encode(uint256 chainId, address account, uint256 gasReserved,
                                 uint256 gasPrice, uint256 relayerFee, uint256 validUntil))
signed    = keccak256("\x19Ethereum Signed Message:\n32" ‖ quoteHash)
```

`chainId`, `account` and `gasReserved` are taken from the **request**; each
field is one 32-byte ABI word.

A wallet accepts a quote only if all of these hold:

- it decodes, `gasPrice > 0` and `relayerFee ≥ 0`;
- the signature recovers `relayer`;
- `validUntil` is more than 30 s ahead of the wallet's clock;
- `gasPrice ≤ 1.25 ×` the policy price (§11.4);
- `relayerFee ≤ 25%` of the resulting `maxRefund`;
- the account can pay the payments, `maxRefund`, the fee and any top-up;
- the intent's total reserve is within what the user reviewed.

Otherwise the service is skipped for the next one.

A quote commits the service, until `validUntil`, to accept an intent for
that account pinned to it whose `relayerFee` is at least the smallest fee
among its live quotes for the account with `gasReserved` at or above the
intent's `G`. The reference service's defaults: price 10% above its node's,
fee 10% of `gasReserved × gasPrice`.

### 13.3 `POST /v1/submit`

Request: `{chainId, to, data}`, where `to` is the account and `data` the
complete calldata of `execute(...)`, selector included, in canonical ABI
encoding, with the 7,856-byte SLH-DSA signature and the 65-byte ECDSA
signature (or an empty one when the leg is off). A pinned intent has
`refundReceiver = relayer`; an open one has `refundReceiver = 0`.

Answer: `{txHash}`, non-zero: the transaction the service sent (the same
hash again for the same intent).

If the wallet's node knows `txHash`, that transaction MUST be sent to the
account, carry exactly `data` as its input, and have a gas limit of at
least `G`; otherwise the service has definitely failed. A hash the node
doesn't know yet proves nothing: services may send straight to a pool.

### 13.4 `GET /v1/status/{txHash}`

Answer: `{state, blockNumber?, success?}` where `state` is `"pending"`,
`"mined"` or `"dropped"`; when mined, `blockNumber` and `success` (the
intent's `Executed.success`). Any other `state` is a failure. Wallets act
only on `"dropped"`; whether an intent ran they read from the chain's
`Executed` event.

### 13.5 Worked quote

Relayer key `0x4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318`
(address `0x2c7536e3605d9c16a7a3d7b1898e529396a65c23`), chain 2110, account
`0x1111…1111`, `G` = 1,500,000 gas, a price of 1.1 gwei (node price 1 gwei
plus a 10% markup), fee 10% of `G × price` = 0.000165 LAX, valid until
2026-12-14 00:00:00 UTC:

```
→ POST /v1/quote
{"chainId":"0x83e","account":"0x1111111111111111111111111111111111111111","gasReserved":"0x16e360"}

← 200
{"relayer":"0x2c7536e3605d9c16a7a3d7b1898e529396a65c23","gasPrice":"0x4190ab00",
 "relayerFee":"0x96110e635000","validUntil":"0x6b1f3180",
 "signature":"0x28295707594b2fb283175537173a2fd411f12d2ba5aaec9203e9d9061b7c908c592470cf65a7c1d7a17cf1db6811476ae00ef7650cef02ec465c739e7b800e941b"}

quoteHash = 0xaeb4799561d26fbba642fa1391cc70ae2c0dc687b05bd292ed616a0b31c59d98
signed    = 0x750511533ec763b157096b4d18137ed8fec93a7bb838c81fc9c152647b70f071
```

With a policy price of 1 gwei, a wallet takes it: 1.1 gwei ≤ 1.25 gwei, and
the fee is about 10% of `maxRefund`, within 25%.

## 14. Cancel, speed-up and one intent at a time

### 14.1 Cancel

Until it is mined, a signed intent can be cancelled by signing an **empty
batch** (`calls = []`, `callsGas = 0`) at the same nonce and submitting it
through either route. Whichever is mined first uses the nonce; the other
reverts with `BadNonce()`.

- Cancelling is best-effort: if whoever holds the original gets it mined
  first, the cancel fails instead. Wallets say so.
- A cancel costs one verification (§11.6) and is priced and reviewed before
  it is signed, like a payment.
- A cancel counts as successful only once final (§15).

### 14.2 On Route A

On Route A the gas key's own transaction is what is pending.

- A **speed-up** replaces it at the same gas-key nonce, with at least the
  node's transaction-pool price bump (10% by default), up to the intent's
  `maxGasPrice`. It applies only while the newest live variant of the nonce
  is the gas key's own transaction.
- A **cancel** is sent from the gas key at that same nonce, replacing the
  pending transaction (a cancel at the next nonce would queue behind it and
  never win). If the replacement can't be accepted (the bump would exceed
  the cap, or the gas key can't pay it), the cancel goes through Route B.
- If another transaction has taken the payment's gas-key nonce, no speed-up
  is offered. If that transaction wasn't the wallet's, the account counts as
  drained (§12.1) and the payment can go again only through a relay service.

### 14.3 One intent in flight

Nonces are sequential and relay services simulate against the latest block,
so intent `n + 1` fails simulation while `n` is pending. Each account has
**one intent in flight** at a time.

- Payments asked for while an intent waits are **queued**, and go out
  together in the next intent's batch. Parallax Wallet never merges new
  payments into an already-signed nonce.
- At most 32 payments wait per account, and one intent carries at most 32,
  oldest first.
- **Idempotent queueing.** Each signed variant records which queued payments
  it carries, before it is broadcast. A payment a kept variant carries
  counts as sent and is never signed again, whatever a crash or failed save
  left behind.
- **Bound to the review.** A payment carries the maximum fee the user
  reviewed: the intent's reserve (`maxRefund + relayerFee`) plus 10%,
  rounded up. An intent whose reserve would exceed it isn't signed; the
  user reviews again.
- **Funds.** A payment is checked against what the account can pay before it
  is queued, counting what waiting intents may still take and the payments
  queued before it. A queued payment that would fail now (its recipient
  refuses it) is set aside, and the rest go.
- High-volume senders batch their payments into one intent.

## 15. Finality and reorganisations

A miner with most of the hashrate can reorganise recent blocks at will.
Waiting a fixed number of confirmations can't protect against that, only
make it slower and more visible.

### 15.1 Confirmation depth `N`

Parallax Wallet treats something as final once it is `N` blocks deep (the
block itself and `N − 1` above it). `N` is the **user's setting**: 3 by
default (about 30 minutes), from 1 to 100. Until then the UI shows "pending
finality" or, for incoming funds, "arriving". Final means:

- a nonce as used, which makes every other signed variant of it dead;
- a cancel as successful;
- an intent as expired (§15.3);
- an incoming payment, or an activation, as received.

### 15.2 No conflicting re-send before finality _(normative for wallets)_

Whenever a nonce has signed variants that pay different things (a cancel, a
hand-off, a refused variant that may still run), no intent at a later nonce
may carry a payment from a variant that didn't win until the winner is `N`
deep. Queued payments wait until then.

In particular, after a cancel the wallet doesn't let the user send a
different payment to replace the cancelled one until the cancel is `N`
deep. Otherwise a reorganisation could include the original at nonce `n` and
the replacement at `n + 1`, and both would be paid.

The pending-intent store keeps every signed variant of a nonce until one of
them is `N` deep, and alerts the user if a reorganisation replaces the one
that had been mined.

### 15.3 Expiry

Parallax only requires a block's timestamp to exceed the median time past
(MTP, the median of the last 11 timestamps) and to be at most 5 minutes in
the future, so timestamps can go **backwards**: a block after one past the
deadline can still run the intent.

An intent is expired only when the **MTP of the block `N` deep** is greater
than its `deadline`. Every later block must have a timestamp above that MTP,
hence above the deadline, so `execute`'s deadline check fails for good. A
miner with most of the hashrate can hold the MTP back, so expiry can be slow,
but never wrong.

### 15.4 What remains at a low `N`

Every rule in this section protects only against reorganisations
**shallower than `N` blocks**:

- a deeper reorganisation can put the original at `n` and a queued payment
  at `n + 1`, paying both;
- it can let a cancelled intent, or one signed on another computer before a
  restore, run;
- it can bring back a chain where an intent hadn't expired;
- records already marked final are not re-checked, so the wallet keeps
  showing what it showed.

With `N = 1`, a one-block reorganisation is enough to pay a recipient twice
in the case above. Users holding large balances, or facing a concentrated
mining pool, SHOULD raise `N`.

### 15.5 Outcomes shown to the user

- A nonce won by an intent the wallet didn't sign (its `Executed` digest
  matches none of the wallet's variants) is shown with its calls as **not
  paid**; the user may send them again.
- Payments of a record that expired, and payments only a losing variant
  carried, are shown as **not made**, with why, and offered to send again.
- A payment, cancel or speed-up cut off as it went out (the wallet locked,
  its time ran out, a service didn't answer) **may be out**. It is reported
  as sent but unsure, never as a failure, which would invite sending it
  again, and the wallet follows it on chain.
- Spending funds that aren't final is allowed: if a reorganisation removes
  funds a payment relied on, the batch fails (`ReserveSpent()` or a failed
  call) and the submitter is still paid.

## 16. Account lifecycle

### 16.1 Creation

1. Derive the keys for the next account index (§6), twice, and compare
   (§5.4).
2. Run the verifier, ECDSA and pre-deployment checks (§16.2 steps 1–3).
3. Store the account and show its address (§16.6).

Nothing is sent to the chain at creation.

### 16.2 Liveness check and dry runs _(normative)_

Without these checks, a derivation bug, a wrong verifier address, a verifier
bug that rejects valid signatures, or any mismatch between how the wallet
and the contract build the digest would lock every account for good: the
account is immutable and has no admin.

1. **Verifier check.** Sign 32 fresh random digests with the SLH-DSA key and
   check each through `eth_call` against the **deployed** verifier.
2. **ECDSA check.** Sign the same digests with the ECDSA key and check them
   with `ecrecover`.
3. **Pre-deployment dry run.** With an `eth_call` state override, place
   `DryRunHarness` (§9.2) at an unused address with a balance, and in one call
   have it run the **real, listed factory's** `deployAndFund` and then
   `execute` two fully signed intents on the new account:
   - nonce 0: an empty batch (cancel);
   - nonce 1: one call sending 0 LAX to the account's own gas key.

   Both MUST return `success = true` with the expected payout.

   These signatures are real but harmless. CREATE2 creates a fresh account,
   wiping any storage override, so the nonce can't be overridden, and the
   node's `eth_call` takes no block override, so a past deadline would fail
   the dry run too. So the intents are built to be harmless even if they
   reached the chain: `refundReceiver` = the account's own gas key,
   `relayerFee = 0`, `maxRefund` = 0.001 LAX, `deadline` = now + 15 minutes.
   At worst they use up nonces 0 and 1 and pay the user's own gas key 0.002
   LAX; a real intent for that nonce would then fail with `BadNonce()` and be
   signed again for the next one.

   **An account already deployed isn't dry-run**: anyone who saw the call
   could deploy it and run the two intents. The wallet first reads the code
   at the predicted address; if a listed account is there, it takes the
   account as a restore does (§18).

4. **After deployment,** the same intents are checked through `eth_call`
   against the real, deployed account, with a `stateDiff` override setting
   only the nonce slot to `2^255` (the intents are signed for that nonce, so
   they can never execute) and a balance override covering their reserve.
5. Abort on any failure.

Steps 1–3 run at creation. Step 3 runs again at activation, after the keys
derived from the phrase are compared with the stored record. Step 4 runs
once the activation is `N` deep; only then is the account marked
deployed and able to send.

**Residual risk.** A verifier bug that rejects valid signatures for **some
keys** could pass 32 checks and would lock that account for good, since
`rotate` itself needs the current verifier. It is reduced by differential
fuzzing with key-structure edge cases (§25).

### 16.3 Activation

An account is deployed and first funded by **one `deployAndFund`**
transaction, paid from a standard account in the same wallet whose key is on
this computer.

- **Amount.** Five times the deployment's cost plus the fees and the fee
  reserve's float, and at least 0.01 LAX. The rest of a user's funds move
  with ordinary payments to the address.
- **Review.** The review shows the paying account, the amount, the fees and
  the float. The activation is bound to that reviewed total with no slack;
  if it would cost more, nothing is sent and it is priced again.
- **Checks first.** The deployment-list entry must not be deprecated and
  must pass its code check (§17.2). The keys derived now must equal the
  stored record. The pre-deployment dry run runs again.
- **Kept before sent.** The signed transactions are stored before they are
  handed to the node, so a lock, crash or failed save can't lose them and a
  retry can't pay twice.
- **Followed to its outcome.** The wallet follows the activation through
  speed-ups, cancels, replacements and drops (sending the kept transaction
  again if the node lost it). If someone else deployed the account first,
  the activation only funded it, and the account is taken as a restore
  takes it.

### 16.4 The fee reserve's first funds

The gas key is funded with `F` by a plain 21,000-gas transfer from the
paying account at the nonce after its `deployAndFund`. If that transfer
isn't sent or another transaction takes its nonce, the activation still
stands and the reserve is marked unfunded. The account's first payment can
then top the reserve up only through a relay service. With none configured,
the user funds the reserve with a plain transfer from a standard account
("fund the fee reserve"), which the wallet also offers when the reserve
holds less than one payment needs.

### 16.5 Before activation

The account can't send before its activation is final and the
post-deployment check (§16.2 step 4) has passed. Payments to its address
still arrive and are spendable once it is active.

### 16.6 Receiving funds

The address is fixed by CREATE2 from the moment the keys exist, and Parallax
Wallet shows it from creation.

- Before deployment the address has no code, so any sender can pay it, and
  restore finds what arrives (§18).
- Once deployed, it accepts senders that estimate gas, contracts using
  `transfer()` (§7.4), and token transfers.
- **21,000-gas senders can't pay a deployed account.** A plain transfer with
  a 21,000-gas limit has no gas left to run any code, and some exchanges and
  mining pools pay out exactly that way. The sender's transaction fails and
  it loses only the fee. Wallets MUST warn about this where the address is
  shown, and suggest receiving such payments on a standard account and
  sending them on.
- Wallets sending **to** an account SHOULD estimate gas rather than use a
  fixed 21,000. Parallax Wallet estimates for any recipient with code and
  for its own Virtual SPHINCS+ accounts (deployed or not), at no less than
  30,000 gas.
- Solo miners may use the account as a coinbase address: block rewards run
  no code and always arrive.

## 17. Deployment list

### 17.1 Format _(normative)_

Wallets ship, and the project publishes, a deployment list:

```json
{
  "version": 1,
  "entries": [
    {
      "chainId": 2110,
      "factory": "0x…",
      "factoryCodeHash": "0x…",
      "verifier": "0x…",
      "verifierCodeHash": "0x…",
      "helpers": [{ "address": "0x…", "codeHash": "0x…" }],
      "accountCodeHash": "0x…",
      "accountCreationCode": "0x…",
      "keyType": "SLH-DSA-SHA2-128s",
      "verifyGasBound": 950000,
      "deprecated": ""
    }
  ]
}
```

- `accountCreationCode` lets wallets and offline signers compute `predict`
  locally without `eth_call`.
- `verifyGasBound` is the verifier's `VERIFY_GAS_BOUND`; every
  implementation takes `G` from it, so they all compute the same `G`.
- `deprecated` is `""`, `"rotate-away"` (a verifier problem: rotate to
  another entry's verifier) or `"move-new-version"` (an account-code
  problem: move funds to a new account, §20).
- Parsers MUST reject unknown fields, an unknown `version`, `keyType` or
  `deprecated` value, an incomplete helper, a `verifyGasBound` of zero or
  above 30,000,000, and an entry whose creation code doesn't end with code
  hashing to `accountCodeHash` (Solidity appends the runtime code, and the
  account has no immutables).

### 17.2 Use

- New accounts are created with the newest non-deprecated entry for the
  chain. A deprecated entry is never used to create or activate one.
- Before activation and restore, the wallet runs a **code check**: the
  on-chain code hashes of the factory, verifier and helpers must match the
  entry, and the factory's code must contain the entry's account creation
  code. On a mismatch, nothing is sent or scanned.
- Restore and genuineness checks go through **every** entry, taking each
  entry's factory and verifier together, so a later factory or verifier
  never hides older accounts.
- Entries are never removed, only marked deprecated. An account that
  holds funds under a deprecated entry stays listed.

### 17.3 Versioning

New entries arrive only in signed wallet releases; the wallet checks their
code hashes against the chain before using them. A new verifier or scheme
is reached by `rotate`; a new account code by moving funds (§20).

### 17.4 Availability

The published list has one entry, for **Parallax mainnet** (chain ID
2110), deployed on 2026-12-16
([`contracts/deployments/2110.json`](../contracts/deployments/2110.json)):

| Contract  | Address                                      | Runtime code hash                                                    | Deployed in                                                                        |
| --------- | -------------------------------------------- | -------------------------------------------------------------------- | ---------------------------------------------------------------------------------- |
| Verifier  | `0x6061c1E1ed0a1e5D6385a93059E8900EC46B7c82` | `0xdd5833af7ae42b0a91c722d7f566c84f48cf295d68c70a3ee440567e72f59b15` | block 68,700, `0xcf95dc37acd18b826fcd27861a72dfdaaa30a2385d01252d252e8c28749b10ba` |
| Factory   | `0x36Ef0b5AE6fe9BaaeEab41f95b5028119991dfc4` | `0xada431318db3b85fb25c30890d8790c2b5b8fdb033fd36b7c7d826e554e85405` | block 68,701, `0x9ab4042ffeeb230c8b339b068e55b5e98f7b1b3ccf8dea5ae97cb18893257a85` |
| PQAccount | (one per user, by the factory)               | `0x76aa982b7c1f16240aefabe60a8b80e570edf4efc41cd5d015e25ea4e18face6` |                                                                                    |

Its `verifyGasBound` is 950,000 and it has no helpers. Testnet has no
entry. Development chains have the contracts too (Parallax Wallet's dev
chain places them in its genesis). Where the node's network has no
non-deprecated entry, Parallax Wallet offers no Virtual SPHINCS+ flow.

## 18. Restore

Restoring an owner phrase recovers everything; no local state is needed for
**key safety** (SLH-DSA is stateless, the nonce is on chain, and the key
generation is read from `signer()`).

1. **Find used indexes.** For each `i = 0, 1, …` and for every deployment-list
   entry, compute the generation-0 address
   `predict(verifier, pk(i, 0), ecdsa(i, 0), 0)`, `pk` the account's key
   (§5.1: public key and context). An index is used if, under
   **any** entry, the address has code, a LAX balance, a nonce or any
   history (a token received included), or if its gas key has any of these.
   Funds can arrive before deployment (§16.6); they count as use. Stop after
   20 indexes in a row unused under every entry.
2. **Find the current keys.** For a deployed account, read `signer()`,
   derive the generation it names, and check that the keys match `pqKey`
   (public key and the account's context) and
   `ecdsaSigner`. If they don't, try every generation `g < 1000`. If none
   matches, show the account as watch-only: its keys came from elsewhere.
3. **Tokens.** An undeployed account may hold tokens and no LAX. Restore
   finds them in the history index, which records ERC-20 and ERC-721
   `Transfer` and ERC-1155 `TransferSingle`/`TransferBatch` recipients.
4. **Received accounts** (later version): restore also searches `Rotated`
   events for the hashes of received-branch keys at generation 0, `r = 0,
1, …` with a gap of 20. The event alone proves nothing (any account can
   rotate to a key it doesn't hold, through a verifier that accepts
   anything), so restore requires the event's `ecdsaSigner` to be the
   received key's ECDSA leg, its verifier and the emitter's code to be one
   listed entry's, and prefers the newest match whose account still holds
   the key.
5. **Cancel anything pending.** A restored wallet can't know about intents
   signed elsewhere that are still valid. Before sending, it signs an empty
   batch at the account's current nonce and waits until that cancel is `N`
   deep. Only then may the account send. An expiry-based wait can't account
   for intents another computer signed but never broadcast.

Before scanning, restore runs each entry's code check (§17.2); a wrong entry
would otherwise quietly find nothing.

## 19. History and genuineness

### 19.1 Genuine accounts _(normative)_

Anyone can deploy contracts that emit the same events, or that return the
genuine runtime code from arbitrary creation code with odd storage. So:

- A third party's account (for example a contact's) is treated as genuine
  only if a listed factory's `AccountDeployed` names it **with that entry's
  verifier**, and its current `signer().verifier` is a listed,
  non-deprecated verifier, read at each check. The factory deploys for any
  verifier, including one that accepts every signature, and a deployed
  account can later rotate to any verifier.
- History shows `Executed`, `Received` and `Refunded` events, and LAX paid
  from inside an `execute`, only when the address holds a listed account
  runtime code hash and the `Executed` nonce and digest equal the intent
  decoded from the transaction's calldata. Otherwise any contract could fake
  "received" rows for any address.

### 19.2 Building an account's history

An account's value moves inside contract calls, which a plain
sender/recipient index doesn't see. History is built from:

- **Outgoing:** each `Executed` event joined with its transaction, whose
  input is decoded for recipients, amounts and gas-key top-ups.
  `Executed.digest` links the event to the wallet's own pending-intent
  record. History MUST NOT assume the input is a direct `execute` call
  (relay rule 4 can't bind miners or front-runners, who may wrap it); when
  it isn't, the wallet uses its own record, or shows the event without call
  details. An intent run inside another contract's call doesn't make that
  transaction the account's.
- **A failed batch is shown as failed.** The transaction succeeds and the
  submitter is paid, so wallets read `Executed.success`, not the receipt
  status, and decode `CallFailed(index, reason)` and `ReserveSpent()`.
- **Token transfers are confirmed from logs.** Some tokens return `false`
  instead of reverting, and the account treats any call that doesn't revert
  as a success, so a token payment is shown as done only once the receipt
  has the matching `Transfer` log.
- **Incoming LAX:** `Received` events. When the sender is a listed factory
  (`deployAndFund`), the transaction's sender is shown instead. Only the
  transaction in which `AccountDeployed` names the account is its
  activation; later `deployAndFund` deposits are receipts.
- **Block rewards:** from the mined-block index, shown as maturing until the
  100-block maturity has passed.
- **Payments without an event** (for example a contract's `SELFDESTRUCT`):
  the balance is reconciled with what is known, and the difference shown as
  "other incoming".
- **Fees:** `Refunded` events give what each transaction cost the account;
  gas-key top-ups count as fees.
- **Token spam.** Transfers of a token the account never used, in
  transactions it didn't make, are marked unverified; zero-amount transfers
  aren't shown; token symbols that read as "LAX" after folding look-alike
  characters are withheld and flagged.
- A reverted `execute` sent by someone else (a lost race, an expired intent)
  isn't part of the account's history.

## 20. Incident response and upgrades

`rotate` can change keys and verifier but never the account's code, so a bug
in `PQAccount` itself can't be patched in place.

- **A verifier problem:** the entry is marked `rotate-away`, and accounts
  rotate to another listed verifier, signed by their current keys.
- **An account-code problem:** the entry is marked `move-new-version`. The
  wallet derives the next free `i` under a new entry, runs the full checks
  of §16.2 on it, and signs one intent that moves every token balance and
  all LAX except the intent's own reserve to the new account. A final sweep
  at a low price moves most of the rest; a little dust always remains,
  because an intent can't spend its own reserve.
- **Advisories** (planned): a signed feed that can **only** mark an existing
  entry deprecated and name the action. It can't add an entry; every move
  needs the user's confirmation showing the destination. A stolen advisory
  key could cause alarm, never send funds to an attacker's contract.
- **No pause.** The account has no pause or freeze: nobody could hold that
  power safely. If an exploitable bug in `execute` were found, moving would
  be a race against attackers, and offline users could lose it. This is an
  accepted risk. Monitoring of deployed accounts (rotations to unlisted
  verifiers, correlated outflows, unexpected `execute` calls, `Executed`
  digests that don't match the decoded intent) is planned.
- **What version 1 ships (accepted).** Of the above, only deprecation in a
  wallet release exists: there is no advisory feed (its signing keys are
  undecided), no monitoring, and Parallax Wallet has no flow for `rotate`
  or for moving to a new account version. A deprecated entry stops new
  accounts and activations under it; funds in existing accounts are moved
  out with ordinary payments, each signed by the account's own keys. A
  verifier bug that needs a rotation therefore waits for the wallet release
  that adds the rotation flow, and an incident is answered only as fast as
  a wallet release reaches users. This is an accepted compromise for
  version 1.
- **Protocol forks.** The account's constants assume Berlin's gas schedule
  (`POST_GAS`, the 50,000-gas payout call, `receive` within the 2,300
  stipend, pre-London refunds, calldata pricing in `baseGas`). Every Parallax
  hard fork MUST be checked against the deployed account, with the gas tests
  of §25 run on the fork's rules. A fork that would break them either keeps
  the old pricing for existing accounts or is preceded by a new account
  version.
- The immutable surface is kept small: version 1 implements only what §7
  lists, and every function is treated as funds-critical.

## 21. Security considerations

- **Both keys live on the user's computer** in version 1. Malware with access
  to the unlocked wallet can sign anything. The post-quantum protection is
  against key recovery from public data, not against a compromised host.
  Keeping the SLH-DSA leg on an air-gapped offline signer is planned (§22).
- **Phrase reuse.** Another ERC-8499 application given the same phrase
  derives the same SLH-DSA key for the same account number. Forgery across
  protocols is still blocked (FIPS 205 context, EIP-712 domain, AND
  combiner), but the key would be shared. Use a new phrase.
- **Gas key exposure** is bounded by `F` per intent (§12.1).
- **Relay services** learn which account is spending and, without Tor, the
  user's IP address. Status queries aren't staggered, so their timing can
  still link a user's accounts.
- **Censorship.** Intents are easy to recognise; a dominant miner can refuse
  them. Nothing in the contract can prevent that.
- **Reorganisations** deeper than `N` can undo what the wallet counts as
  final (§15.4).
- **Verifier bugs** that reject valid signatures for some keys can lock an
  account (§16.2). Verifier bugs that accept invalid signatures are covered
  by the ECDSA leg while it is on.
- **Memory hygiene.** The wallet derives the SLH-DSA private key only when a
  signature is needed and clears circl's copies of `SK.seed` and `SK.prf`
  afterwards. The HMAC state keyed by `SK.prf` and copies the Go runtime
  makes when it moves stacks can stay on the heap until reused. Accepted.
- **Fault attacks** are handled by redundant signing (§5.4); ECC memory is
  recommended.
- **Unlocked-only signing.** While the wallet is locked, nothing is signed.
  A background loop may only rebroadcast transactions already signed (the
  gas key's, an activation, a fee-reserve transfer); anything that needs a
  new signature waits for an unlock.

## 22. Not in version 1

| Feature                                  | Status and reason                                                                                                                                                            |
| ---------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Hardware-wallet ECDSA leg                | Later. Ledger and Trezor can only sign these intents blind, which adds nothing against malware, and Ledger's hashed EIP-712 interface is being retired. Needs clear signing. |
| Offline signer for the SLH-DSA leg       | Planned: a version 2 offline document carrying the decoded intent (never a digest to trust), up to 192 KiB, returned as a file or animated QR code, with §5.4 applied.       |
| Rotation in the wallet                   | The contract supports it (§7.7); the wallet doesn't offer it yet.                                                                                                            |
| Token transfers from the wallet          | Tokens are detected and shown read-only; the contract can move them.                                                                                                         |
| ERC-1271 / ERC-7739 message signing      | A separate account version with its own audit scope (§7.8).                                                                                                                  |
| Transfer of ownership, received accounts | Needs a two-party proof-of-possession exchange and revoking token approvals (which survive `rotate`). The received-key branch is reserved and restore already searches it.   |
| Deposit addresses for 21,000-gas senders | Not offered; wallets warn instead (§16.6).                                                                                                                                   |
| Multisig (`PQMultisigAccount`)           | M-of-N hybrid signers for custodial funds; its own contract and audit.                                                                                                       |
| Other schemes                            | SP 800-230 sets once final, SHRINCS, a P-521 leg, or a native precompile, each through `rotate` and a new deployment-list entry.                                             |
| Spending limits, time locks              | Would add audit surface to the most critical contract; possible as a separate account type.                                                                                  |
| Default relay services                   | None exist yet to ship; users add their own.                                                                                                                                 |

## 23. Constants

| Name                    | Value                                                                                                        |
| ----------------------- | ------------------------------------------------------------------------------------------------------------ |
| SLH-DSA parameter set   | SLH-DSA-SHA2-128s; public key 32 bytes, signature 7,856 bytes                                                |
| SLH-DSA context         | `"parallax/account/v1"` (19 bytes)                                                                           |
| Account key (`pqKey`)   | `PK.seed ‖ PK.root ‖ "parallax/account/v1"` (51 bytes; the verifier reads the context from the key)          |
| HKDF                    | SHA-512; salt `"HBKD/v1"`; info `0x01 ‖ be32(account) ‖ be16(48) ‖ 0x11 ‖ "SLH-DSA-SHA2-128s"`               |
| ERC-8499 account number | `net·2^30 + b·2^29 + g·2^10 + x`; `net` 0 mainnet, 1 testnet, 2 other                                        |
| Index bounds            | `i, r, g < 1000`                                                                                             |
| ECDSA leg path          | `m/44'/60'/A'/0/(1000·i + g)`; `A` = 100 mainnet, 99 testnet, 98 other                                       |
| Gas key path            | `m/44'/60'/C'/1'/i'`; `C` = chain ID                                                                         |
| EIP-712 name / version  | `"Parallax PQ Account"` / `"1"`                                                                              |
| ERC-7913 magic          | `0x024ad318`                                                                                                 |
| Signed-field bounds     | `callsGas, baseGas ≤ 2^32`; `0 < maxGasPrice ≤ 2^64`; `maxRefund, relayerFee ≤ 2^128`                        |
| Batch gas check         | `gasleft() ≥ max(callsGas·64/63, callsGas + 2,500) + 500 + 140,000`                                          |
| `POST_GAS`              | 140,000                                                                                                      |
| Payout call gas         | 50,000                                                                                                       |
| Failure data kept       | 256 bytes outer; 128 bytes of the callee's error                                                             |
| `baseGas` tail          | 15,000 (payee `tx.origin`) or 25,000 (other); +25,000 empty payee; +50,000 payee with code                   |
| `G`                     | `⌈callsGas·64/63⌉ + 143,000 + VERIFY_GAS_BOUND + 3,000 + 60,000 + 2,500·n + 4·(7w + ⌊w²/512⌋) + baseGas`     |
| `VERIFY_GAS_BOUND`      | 950,000 (current verifier)                                                                                   |
| `ROTATE_GAS`            | `VERIFY_GAS_BOUND(new verifier) + 150,000`                                                                   |
| Fee policy              | `eth_gasPrice`, raised to the 25th percentile of non-miner prices over 144 blocks when there are at least 20 |
| `maxGasPrice`           | `⌈1.25 × price⌉`                                                                                             |
| Node fee cap            | 5 LAX (wallet node and reference relayer); the cap in effect is checked                                      |
| Relay fee cap           | 25% of `maxRefund`; open intents pay 10%                                                                     |
| Deadlines               | 24 h (gas key, pinned relay service); open `OpenDeadline(r)`, 6–24 h; 15 min (dry run)                       |
| `RelayerDeadlineMargin` | `3 × 1,588 s + 5 min` ≈ 84 min                                                                               |
| Hand-off                | 3 blocks; 12 blocks in any case; 30 min without a transaction hash                                           |
| Relay services          | at most 8; failing ones waited out from 1 min, doubling to 30 min                                            |
| Relay requests          | 30 s (status 10 s); answers ≤ 64 KiB                                                                         |
| Confirmation depth `N`  | user setting, default 3, range 1–100                                                                         |
| Liveness check          | 32 signatures through `eth_call`                                                                             |
| Dry-run intents         | `maxRefund` 0.001 LAX each, to the gas key; post-deployment nonce `2^255`                                    |
| Restore gap             | 20                                                                                                           |
| Queue                   | at most 32 payments per account and per intent                                                               |
| Reviewed-fee bound      | reserve + 10%, rounded up; activation bound to its reviewed total exactly                                    |
| Activation minimum      | 0.01 LAX                                                                                                     |
| Account runtime code    | 5,572 bytes                                                                                                  |

## 24. Test vectors

### 24.1 SLH-DSA key seeds

Mnemonic `"abandon abandon … abandon art"` (23 × "abandon", then "art"),
empty passphrase. `seed` is `SK.seed ‖ SK.prf ‖ PK.seed` (48 bytes).

| Key                    | `account`    | seed (hex)                                                                                         |
| ---------------------- | ------------ | -------------------------------------------------------------------------------------------------- |
| mainnet `i=0, g=0`     | `0x00000000` | `9a4f5ec07d81f8f9b5ad67afe96d81793158212491f532a49a3139ac24e971059feb56347e8b95e5c18e1879d3ecf3bd` |
| mainnet `i=1, g=0`     | `0x00000001` | `252366c24966e7ff3198cff051982545c586d32d1c27d78064fc47b6cd26ec7848f27d83a8b4af172b8dfe9afdc82acd` |
| mainnet `i=0, g=1`     | `0x00000400` | `e2197b31569dfb07bee5dd134bcc1ae135fbff1b700e7fb5e4d7e3b89a4109b944ef94d0105a9a484edfd352e1e30e3d` |
| mainnet `i=999, g=999` | `0x000f9fe7` | `5862883b5e107a72d832a36cca25158a5c3e039c3df4412bc177d2e96800e205f9f050a88783fb92c8cb7dc5ce438550` |
| testnet `i=0, g=0`     | `0x40000000` | `bd0baf12fa167e13d0a97de27063578be186461568fbeec389c192113a882cee9be6974a0e2c71647ed9cc707f0d01b4` |
| other chain `i=0, g=0` | `0x80000000` | `d2e0dfe812e538ed4a457d0499191bd26e200ecb10f112e1dec28c9b92a2ad73528a3dfc739e46598021daa616faa55a` |
| received `r=0, g=0`    | `0x20000000` | `339a49ec2e4512231336a8c73c986a91781f3b3830336fe3d3153294776d5ecaa42e0e473cf523d31afca2a66873fd29` |

The mainnet `i=0, g=0` seed matches ERC-8499's published vector (public
key `9feb56347e8b95e5c18e1879d3ecf3bd8aa1a5ce8e63e5240b7521b3648b8298`).

### 24.2 Intents

[`backend/pq/testdata/eip712-vectors.json`](../backend/pq/testdata/eip712-vectors.json)
holds signed intents (domain, fields, digest, ECDSA signature and full
`execute` calldata) generated by the wallet. The contracts' tests replay
them, including `Rotate` vectors. Their post-quantum leg uses a mock
verifier's scheme; real SLH-DSA vectors come from NIST ACVP
([`backend/pq/testdata/acvp-sha2-128s.json.gz`](../backend/pq/testdata)) and
from signatures made by the test signer during the contract tests.

### 24.3 Relay quote

§13.5.

## 25. Verification and release requirements

Each of these is required before a mainnet deployment entry is published.
The mainnet entry of 2026-12-16 (§17.4) was published with items 1 to 5
and 8 met and **without** items 6 (external audits) and 7 (soak and bug
bounty).

1. **Verifier correctness:** NIST ACVP SLH-DSA sigVer vectors for SHA2-128s;
   vectors with this context from two independent implementations;
   differential fuzzing against circl and against a reference verifier (any
   disagreement blocks the release); malformed inputs (wrong lengths,
   truncated or extended signatures, a zero key, another context, arguments
   not encoded within the calldata) all returning `0xffffffff`; a change to
   any byte of a signature or any bit of the key or digest refused; the
   comparison with `PK.root` shown to cover all 128 bits; dedicated vectors
   for compressed addresses, `PK.seed` block padding, MGF1 and the
   extraction of `md`, `idx_tree` and `idx_leaf`; statelessness (no opcode
   that reads state or the block, no call but to `0x02`);
   `VERIFY_GAS_BOUND` measured with forced worst-case chains.
2. **Account:** `execute` on a freshly deployed account; every revert path;
   invariants (nonce strictly increasing; no balance decrease without a
   valid hybrid signature apart from the payout; the payout always covered;
   no revert after an accepted signature except `InsufficientGas()`, which
   leaves the nonce unused); `rotate` with and without valid proof of
   possession; gas tests (`receive` within 2,300 gas cold; worst-case
   `execute` under `G`; starving the batch never uses up the nonce, up to
   the 128 KB size limit; a huge callee error doesn't revert `execute`);
   payout bounds; EIP-712 encodings matched against an independent
   implementation on chain IDs 2110 and 2111.
3. **Berlin test chain:** payout, gas and end-to-end tests run on a
   Berlin-only chain with mainnet's rules (no base fee, 600M gas limit), not
   on a London-enabled development chain.
4. **Build:** CI disassembles every contract and fails on PUSH0, BASEFEE,
   BLOBHASH, BLOBBASEFEE, TLOAD, TSTORE or MCOPY; reproducible builds; the
   code the wallet embeds must be byte-identical to the contracts' build;
   sources verified on the block explorer.
5. **Wallet:** derivation known-answer tests; fault-injection tests proving
   that a fault in an intermediate tree or a FORS node is caught even when
   the signature still verifies, and that an ECDSA fault is caught;
   finality, expiry (with backdated timestamps) and reorganisation tests;
   drain detection, including the same phrase on two computers; dry runs
   that catch a broken digest, domain, chain ID or constructor; restore
   across two deployment-list entries and of accounts paid before
   deployment; relay hand-off without same-nonce races; a race-detector run
   of the test suite.
6. **External audits:** a cryptography review (verifier, derivation,
   encoding, fault handling) and a smart-contract audit (account, factory).
7. **Soak:** at least four weeks on private devnets with Berlin rules, XHash,
   the real contracts and at least two relay services, with scripted
   reorganisations and backdated timestamps, followed by a public bug bounty.
   Mining concentration is reviewed at launch.
8. **Mainnet:** the verifier and factory are deployed once and published in
   the deployment list; wallets and the reference relay service pin it.

## 26. References

- FIPS 205, Stateless Hash-Based Digital Signature Standard (SLH-DSA): https://doi.org/10.6028/NIST.FIPS.205
- NIST SP 800-208 (stateful hash-based signatures): https://doi.org/10.6028/NIST.SP.800-208
- NIST SP 800-230 (initial public draft): https://csrc.nist.gov/pubs/sp/800/230/ipd
- ERC-8499, BIP-39 to post-quantum seeds (Draft): https://eips.ethereum.org/EIPS/eip-8499
- ERC-7913, signature verifiers: https://eips.ethereum.org/EIPS/eip-7913
- EIP-712, typed structured data hashing and signing: https://eips.ethereum.org/EIPS/eip-712
- EIP-5267, retrieval of EIP-712 domain: https://eips.ethereum.org/EIPS/eip-5267
- EIP-2929, gas cost increases for state access opcodes: https://eips.ethereum.org/EIPS/eip-2929
- ERC-1271, standard signature validation for contracts: https://eips.ethereum.org/EIPS/eip-1271
- ERC-7739, readable typed signatures for smart accounts: https://eips.ethereum.org/EIPS/eip-7739
- NSA, "Immediate Actions to Push Toward Post-Quantum": https://media.defense.gov/2026/Dec/01/2004039413/-1/-1/0/CSA_Immediate_Actions_Push_Toward_PQC.PDF
- NSA/CISA/ONCD joint statement, 2 December 2026: https://www.cisa.gov/news-events/news/joint-statement-recent-advances-cryptographic-and-cybersecurity-capabilities
- F. Valsorda on the NSA advisory: https://words.filippo.io/nsa-advisory/
- Design for a Bitcoin cryptography upgrade (Delving Bitcoin): https://delvingbitcoin.org/t/design-for-a-bitcoin-cryptography-upgrade/3338
- SHRINCS draft BIP: https://github.com/SHRINCS/shrincs-bip/blob/main/SHRINCS.md
- Fluhrer, WOTS one-time key reuse: https://eprint.iacr.org/2023/1905
- Fault attacks on SPHINCS+: https://eprint.iacr.org/2018/102 , https://eprint.iacr.org/2018/674 , https://eprint.iacr.org/2023/042
- SLasH-DSA, Rowhammer against SLH-DSA: https://arxiv.org/abs/2509.13048
- Poddebniak et al., "Attacking Deterministic Signature Schemes using Fault Attacks", EuroS&P 2018
- Everleaf `pq-verifiers`: https://github.com/Everleafapp/pq-verifiers
- Safe `execTransaction` gas check and refund model: https://github.com/safe-global/safe-smart-account/blob/v1.4.1/contracts/Safe.sol
- CIRCL SLH-DSA: https://pkg.go.dev/github.com/cloudflare/circl/sign/slhdsa
- Trezor firmware path rules: https://github.com/trezor/trezor-firmware/blob/main/core/src/apps/common/paths.py
- BC-UR (animated QR codes): https://github.com/BlockchainCommons/Research/blob/master/papers/bcr-2020-005-ur.md
