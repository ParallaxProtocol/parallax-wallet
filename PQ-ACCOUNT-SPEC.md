# Parallax post-quantum accounts: specification

|        |                                                                                                                               |
| ------ | ----------------------------------------------------------------------------------------------------------------------------- |
| Status | 1.2, amended to match the wallet as implemented (branch `pq-accounts`); contracts deployed on the dev chain only; not audited |
| Date   | 2026-12-14                                                                                                                    |
| Layer  | Application only: contracts and wallet, no consensus or protocol change                                                       |
| Chain  | Parallax mainnet (chain ID 2110), testnet (2111); no deployment is listed for either yet (§7.5, §11 D22)                      |

## 1. Summary

A Parallax post-quantum account ("PQ account") is a small, immutable smart
contract, one per user, that holds LAX and tokens. Funds move only when a call
carries **both** of these signatures over the same intent:

1. an **SLH-DSA-SHA2-128s** signature (NIST FIPS 205), a hash-based scheme
   built on SHA-256; and
2. a **secp256k1 ECDSA** signature, from a software key or a hardware wallet.

Both signatures cover the same Keccak-256 digest of the intent (§8). The
account's security therefore assumes SHA-256, Keccak-256 and (for key
derivation) HMAC-SHA-512, and nothing
else: no elliptic curve, no lattice.

If secp256k1 is weakened, by classical cryptanalysis or a quantum computer,
the account is still as strong as SLH-DSA alone. If the new SLH-DSA verifier
has a bug, an attacker still needs the ECDSA key. Every component is
immutable and has no owner, admin, proxy or upgrade path. Only a signature
from both of the account's own keys, plus proof that the new keys work, can
change which keys and verifier the account uses. The scheme can therefore
still change later.

The account pays its own transaction fees back to whoever submits it: the
wallet's own gas key, which the account keeps topped up, or a third-party
relayer (§8.5). Users never fund an unprotected address from the account;
the fee reserve's first funds come with the activation, from the standard
account paying it (§9.2). The only funds that sit outside the protected
account are the gas key's float, which is bounded (§8.5). The UI names it
the **fee reserve** and says it is guarded by a standard (ECDSA) key alone;
the wallet reports its balance with the account. (Version 1 has no deposit
addresses: §9.3.)

**An account needs some LAX to act.** Both routes are paid in LAX from the
account (§7.1, step 4). An account holding only tokens therefore can't move
them until it receives some LAX, at least one intent's `maxRefund`. It
receives that LAX at its own address (§9.1).

### Revision history

- **0.1**: first draft.
- **0.2**: review fixes:
  - lock initialisation, gas check placement and payout reserve;
  - relayer verifier check, Trezor-valid paths, hardware driver reality;
  - receiving from 21,000-gas senders, rotation recovery, token-only
    restore;
  - history, owner phrase, gas estimation, cancel, real gas prices.
- **0.3**: review round 1 fixes:
  - proof of possession on `rotate` and a liveness check before deploying
    (§7.1, §7.4);
  - hardware-mode claims made accurate while signing is blind (§6.4);
  - fault-attack countermeasures for SLH-DSA signing (§5.1);
  - hardened, collision-free secondary paths (§6.2);
  - an honest worst-case verification bound and gas formula (§7.2, §8.4);
  - a Berlin-only test chain (§13);
  - relayer race economics and payout visibility (§8.5);
  - deployment versioning in restore (§6.3, §7.5);
  - the wallet's data model and send paths (§10);
  - ERC-7739 for signed messages (§7.1);
  - bounded signed fields, empty-batch behaviour and history details;
  - production pools running proprietary software (now §9.3.3);
  - an uncertain market gas price (§3).
- **0.4**: review round 2 fixes:
  - redundant signing against fault attacks; verifying alone doesn't catch
    them (§5.1);
  - a finality and reorg policy, given that one pool mines most blocks
    (§8.7);
  - Ledger's hashed EIP-712 interface being retired (§6.4);
  - an explicit nonce for `rotate`'s proof of possession (§7.1);
  - a realistic deployment cost (§8.4) and a stronger liveness check
    (§7.3);
  - fee price policy and relayer economics (§8.4, §8.5);
  - two-backup loss risk in hardware mode (§6.4);
  - submission when relayers' keys are breakable (§8.5);
  - offline signer size limits (§10.3) and gas-key drain detection (§8.5);
  - ERC-7739 details (§7.1), history robustness (§10.2), derivation
    hygiene (§6.2);
  - corrected citations (§2.1, §16).
- **0.5**: review round 3 fixes:
  - an end-to-end dry run of the real account before any funds go in (§7.3);
  - hardware mode's protection stated honestly for a secp256k1 break (§6.4);
  - a restore gap shared across deployment-list entries (§6.3);
  - a liveness check without 32 device approvals (§7.3);
  - one intent in flight per account, with batching (§8.8);
  - incident response for a bug in the account contract (§7.6);
  - the hardware Ledger Live scan (§10.4) and gas keys for offline-signed
    accounts (§10.3);
  - ERC-1271 revocation, token-only accounts, persistent faults, chain
    separation of keys, and consistency fixes.
- **0.6**: review round 4 fixes:
  - the dry run now covers deployment itself; migration sends a small amount
    first (§7.3, §10.1);
  - no double payment after a same-nonce merge and a reorganisation (§8.7);
  - **ERC-1271 dropped from version 1**: it can move funds through permits
    (§7.1, §12);
  - hardware-mode fallback for existing accounts, and the Ledger APDU field
    corrected (§6.4);
  - one normative HKDF `info` (§6.2, §15) and per-chain BIP-32 paths (§6.2);
  - FORS covered by the fault countermeasure (§5.1);
  - advisory and update keys: threshold signing, deprecation-only advisories
    (§7.6, §14);
  - an indexed `Rotated` event, longer open-intent deadlines, a deposit gap
    rule, non-executable dry-run signatures, gas kept back for the payout,
    and consistency fixes.
- **0.7**: review round 5 fixes:
  - a dry run that works on this node: CREATE2 wipes overridden storage, so
    the pre-deployment run uses harmless real intents (§7.3);
  - migration and first sweeps never leave an unexposed account's funds
    waiting after exposure (§7.3, §10.1);
  - protocol forks as an account-version trigger (§7.6);
  - received accounts on their own derivation branch (§6.2, §7.4);
  - dual-scheme multi-signature on updates (§14);
  - no pause for an `execute` bug, stated as an accepted risk with
    monitoring (§7.6);
  - recomputed costs, 24-word phrases, memory handling as work to do, and
    consistency fixes.
- **0.8**: review round 6 fixes:
  - restore finds deposits for accounts never deployed (§6.3);
  - full received-account derivation, device-compatible (§6.2);
  - expiry judged by median time past, since timestamps can go backwards
    (§8.7);
  - a defined source for `VERIFY_GAS_BOUND` (§7.5);
  - what runs while the wallet is locked (§10.4);
  - ECDSA signing faults (§5.2), the first-funding formula, `POST_GAS`
    margin, reserve-aware estimation, broader CI opcode checks, ERC-8499
    noted, and consistency fixes.
- **1.0**: review round 7 found no critical or high issues. Its medium and
  low findings are fixed:
  - the fault check compares two complete signatures (§5.1);
  - token transfers that return `false` are confirmed from logs (§10.2);
  - background deposit keys may only sweep to the account (§10.4);
  - no transfer of ownership in version 1 (§7.4);
  - a gap rule for creating accounts (§6.2);
  - verifier helper contracts listed and checked (§7.2, §7.5);
  - Route A cancel replaces the gas key's pending transaction (§8.6);
  - the relayer quote's price is capped by the fee policy (§8.5);
  - `POST_GAS` raised, the dry-run wait dropped, and wording fixes.

  The design is frozen here for the external audit (§13). Further changes
  come from the audit, D1–D13, or implementation findings.

- **1.1** (2026-12-10): owner decisions and implementation-audit amendments:
  - SLH-DSA derivation follows ERC-8499, pinned to commit `e4f5340` (§6.2);
  - version 1 scope narrowed (below);
  - sending to exchanges through an outbox (§8.10);
  - the soak runs on private devnets (§13);
  - the deployment list carries the account creation code (§7.5);
  - fixed gas allowances, since `eth_estimateGas` takes no overrides (§7.3);
  - a defined relayer quote signature (§8.5);
  - spending funds that aren't final yet (§8.7);
  - background sweeps only for deployed accounts (§10.4);
  - auto-lock deferred during a move, and a background mode (§10.4).
- **1.2** (2026-12-14): owner decisions and amendments from the wallet's
  release review, so that the spec states what the wallet does:
  - **Dropped from version 1, on purpose** (owner): deposit addresses and
    their sweeps, background sweeps and "move deposits while locked" (§9.3,
    §10.4); pool mode (§9.3); the exchange outbox (§8.10); the "upgrade"
    flow from plain accounts, its move engine and retired accounts
    (§10.1); the resend list for plain sends (§10.4); a separate
    Quantum-safe page in the app. D5, D9 and D16–D18 re-decided (§11).
  - **The address is shown from creation, before activation** (owner,
    D21). Receive and the not-activated account card warn that some
    exchanges and mining pools pay with a fixed 21,000 gas and can't pay
    the account (§9.1).
  - **Activation** is one `deployAndFund` paid from a standard account in
    the wallet, of the suggested amount (the wallet accepts any amount of
    at least 0.01 LAX), bound to the reviewed total; the first-funding
    split by exposure is dropped (§7.3, §9.2). Its two transactions are
    kept before they are sent; the fee reserve's transfer is followed like
    the activation's, an unfunded reserve is marked, and the user can fund
    it (§8.5, §9.2).
  - **Availability per network** (owner, D22): contracts are deployed only
    on the dev chain; the deployment list has no mainnet or testnet entry,
    and the wallet offers no quantum-safe flow where it has none (§7.5).
  - **Confirmation depth `N` is the user's setting** (owner, D20): default
    3, from 1 to 100, with no floor of the wallet's own. §8.7 states what
    the safety rules rely on and the reorganisation risk left at a low
    setting.
  - **Not in this release** (owner): default relay services (none exist to
    ship, D7), a zero-float setting, approval of a relay fee above 25%, and
    a user-confirmed price ceiling (§8.4, §8.5, D8).
  - Relayer API: a normative wire format with a worked quote (§8.5).
  - Relay hand-off: only a 4xx is a definite refusal; a mined-but-reverted
    transaction, or one without a hash past its grace, is handed on; open
    intents get a deadline from the number of relay services (§8.4, §8.5).
  - Route A is used when the gas key holds `price × G`, the price it
    submits at, not `maxGasPrice × G` (§8.5).
  - Quotes, Send max and the queue are priced by the route the send will
    take, and payments already waiting or queued count against the balance
    (§8.4, §8.8). The reviewed fee, the estimate's slack included, binds
    what is signed, a cancel's too; a queued payment that would fail, or
    a queue with no route, is marked and doesn't hold up the rest, found
    in a bounded number of simulations, and a node that can't answer
    marks nothing (§8.6, §8.8).
  - `G`'s memory term is replaced by the figure measured on the compiled
    account, with a per-call term (§8.4, §15).
  - Finality: a nonce won by an intent the wallet didn't sign is shown as
    not paid; a nonce whose record expired unused gets a new record; the
    payments of an expired record, and those only a losing variant
    carried, are shown as not made and notified, with why (§8.7, §8.9).
  - A payment, cancel or speed-up cut off after it was kept may be out:
    it is reported as sent, unsure, never as a failure (§8.5). A payment
    asked for while a refused one may have run, or may still run behind
    another or until another's block at its nonce is final, is neither
    signed nor queued, and its review says so; a refused cancel holds
    nothing back; a payment the winner carried isn't shown as not made
    under another queue entry (§8.5, §8.7). A
    relayed transaction left waiting where it won't run (below the price
    as it was handed over, behind its sender's unused nonce, or 12 blocks
    on) is handed on; onion services are refused on every request while
    Tor is off, and a relay service on this computer is reached directly,
    only at a loopback address; one service written with and without its
    default port is one (§8.5).
  - A key or address mismatch at creation or activation latches as a signing
    fault for every quantum-safe account until restart, and is said as one;
    the gas key then signs nothing either, a Route A speed-up included, and
    nothing is queued, cancelled or sped up; the gas key's own signature is
    made twice and recovered to it, a mismatch latching the same way (§5.1,
    §9.2). A not-activated account under a deprecated entry stays listed
    while it holds funds, and a release that ships a second entry for a
    chain must not let restore move an account off an address that holds
    funds (§7.5). A phrase's Ledger Live leg paths follow what is known of
    its quantum-safe accounts, forgotten as the wallet locks (§6.3, §10.4).
  - Activation and the fee reserve's funding: nothing is signed over a
    transaction kept to be sent again; a transfer isn't sent again to a
    reserve set aside; one waiting behind a lost payment of the paying
    account is given up on after 6 blocks, its payer paying no second one,
    its reserve funded from no other account, and its account kept while the
    pool still holds it, each said in its own words (an activation from
    another account is allowed, and the held one then pays into the account
    a second time should it run); a cancel is recorded before it's signed,
    and taken back if refused before anything went out, also once the wallet
    unlocks if it locked meanwhile; the account's view says when funding is
    on its way, and when that transfer was cancelled, and it isn't funded
    twice, a cancelled transfer counted until its cancel is final; a send
    cut off at the node (30 s) is reported as sent, unsure (§9.2). Restore
    adopts only an account it checked, never one being activated, and a
    cancel kept from an earlier restore of the same account doesn't stand
    for this one's (§6.3).
  - History counts a token as used when a genuine account ran an intent
    touching it, sent to the account directly (an intent run inside
    another contract's call counts for nothing, and the index writes such
    a use only where it can tell the account genuine); the LAX look-alike
    check also runs on the symbol shown; a block indexed without its
    receipts is looked for again for 30 minutes of a run, and one where
    an account couldn't be told for genuine (a snap sync's) once it can,
    for 30 minutes too should it still not tell then (a damaged state);
    the index is format 6, rebuilt once (§10.2).
  - The gas-key drain rule (a payment taken over goes through relay
    services only), the queue cap, the price bump, the node fee cap
    default, restore's code check and adoption, history genuineness, and
    what runs while locked are stated as implemented (§6.2, §6.3, §8.5,
    §8.8, §8.9, §10.2, §10.4).
  - Still in version 1's scope but not in the wallet yet: rotation, the
    offline signer's version 2 (§10.3) and advisories (§7.6, waiting on
    D12).
  - **Where the code lives** (owner, D2 re-decided 2026-12-15): the
    contracts are in the wallet's repository, under `contracts/`, since
    only this wallet uses them; the reference relayer is its own public
    repository, `parallax-pq-relayer`, for anyone who runs one (§8.5).

### Version 1 scope

Decided 2026-12-10 and amended 2026-12-14 (§11). Where a later section
describes something listed here as left out, that part applies only to a
later version, or, where it is marked dropped, to none.

| In version 1                                                                 | Left out of version 1 (reason)                                                                                                                                                                                   |
| ---------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Software-mode accounts; the offline signer for the SLH-DSA leg               | **Hardware mode** (§6.4): blind signing only, no quantum benefit (D10)                                                                                                                                           |
| LAX payments; activation paid from a standard account in the wallet (§9.2)   | **Token transfers**: the wallet has no token support. Tokens are detected and shown read-only (D14)                                                                                                              |
| `execute`, rotation to the owner's next generation                           | **ERC-1271** (D11); **transfer of ownership** (§7.4)                                                                                                                                                             |
| The account's own address, from creation, with the 21,000-gas warning (§9.1) | **Dropped** (2026-12-14): deposit addresses and sweeps, pool mode (D5, D9); the exchange outbox (D16); the upgrade flow, its move engine and retired accounts (§10.1, D17); the plain-send resend list (§10.4)   |
| Relay services the user sets up, at most 8 (§8.5)                            | **Default relay services**: none ship, as none exist yet (D7). A zero-float setting, approving a relay fee above 25% (D8) and a user-confirmed price ceiling (§8.4): not in this release. **Pool outreach** (D9) |
| Deployment on the dev chain                                                  | Mainnet and testnet entries in the deployment list, until the contracts are audited and deployed (D22). A public testnet: the soak runs on private devnets (D15)                                                 |

## 2. Motivation and threat model

### 2.1 Why now

- **NSA advisory (dated 1 Dec 2026 by its PDF's URL path, published 2 Dec).** NSA Cybersecurity Advisory
  "Immediate Actions to Push Toward Post-Quantum" (numbered PP-26-4956 only
  in secondary coverage, not verified at the source; see §16 for the NSA's
  PDF) asks
  organisations to inventory "elliptic curves other than P-384 or P-521". That
  wording covers secp256k1, although the advisory doesn't name it.
- **Joint statement (2 Dec 2026).** NSA, CISA and ONCD say "American SI
  companies have disclosed discoveries that impact the security of some
  cryptography currently in use". They add that these "do not present an
  immediate and widespread threat". The algorithms aren't named. Public
  analysis (Valsorda) reads the concern as a _classical_ weakening of 256-bit
  curves.
- **Ethereum Foundation (6 Dec 2026).** BN254 should be treated as
  "insecure, including against classical, non-quantum attackers". This spec uses no BN254
  or BLS12-381 precompile.
- **Bitcoin developers (7–8 Dec 2026).** Their Delving Bitcoin design moves
  off secp256k1-only signatures. It uses hash-based leaves (SHRINCS,
  SHRINCS+P-521, SHRINCS+P-521+secp256k1) and elliptic-curve leaves (P-521,
  P-521+secp256k1), and says "wallets must provide a SHRINCS spending
  path".

### 2.2 What the attacker can do

| Attacker capability                                            | Plain account (EOA) today                                                              | PQ account                                                                                                                                                                  |
| -------------------------------------------------------------- | -------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Recovers a secp256k1 private key from a revealed public key    | Steals the funds of every account that has ever sent a transaction or signed a message | Can't move account funds: SLH-DSA is still required. Can take the gas-key float (§8.5), and can block Route A (§8.5).                                                       |
| Above, plus reads the mempool                                  | Can also outbid an account's first-ever spend while it waits in the mempool            | Same as above                                                                                                                                                               |
| Breaks SHA-256 (second preimages)                              | —                                                                                      | Can forge SLH-DSA, but still needs the ECDSA key                                                                                                                            |
| Finds Keccak-256 collisions                                    | Can forge transactions                                                                 | Can forge both legs, since both sign the same digest. Out of reach of every known attack.                                                                                   |
| Finds a bug in our SLH-DSA verifier                            | —                                                                                      | Still needs the ECDSA key                                                                                                                                                   |
| Induces a fault while the wallet signs (Rowhammer, bad RAM)    | —                                                                                      | A single faulty SLH-DSA signature, if published, can allow forgeries, even one that still verifies. Prevented by computing every signature twice and comparing (§5.1).      |
| Malware on the user's computer                                 | Steals everything                                                                      | Steals everything, **in hardware mode too** while signing is blind (§6.4)                                                                                                   |
| Malicious relayer or miner                                     | —                                                                                      | Can't change what was signed. Can collect the signed maximum payout, and can choose _when_ within the deadline to run it (MEV on DEX calls; §8.3).                          |
| Majority miner (one pool mined 77.6% of the last 1,008 blocks) | Can reorganise recent blocks and censor transactions                                   | The same: can reorganise recent blocks, undoing a cancel (§8.7), and can censor PQ intents, which are easy to recognise. Can't forge signatures or move funds without them. |

### 2.3 Out of scope

- Funds left in plain accounts: a protocol change is needed to protect them
  in place.
- The P2P layer (RLPx ECIES) and Tor's elliptic-curve handshakes.
- Dapps that only accept signatures from plain accounts.
- The Parallax Vault and Channels projects (research-grade, not used).

## 3. Parallax constraints this design is built on

All checked against `parallax` v2.1.6 and mainnet on 2026-12-09.

| Constraint                  | Value                                                                                                                                                                                                                                                                                                                                             | Consequence                                                                                                                                                                                                                                                                                                                                                                                           |
| --------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Block timestamps            | Must exceed the median of the last 11 (MTP) and be at most 5 minutes ahead of the node's clock (`kernel/xhash/consensus.go:182-187`). Not monotonic.                                                                                                                                                                                              | Expiry is judged by MTP (§8.7).                                                                                                                                                                                                                                                                                                                                                                       |
| EVM fork                    | Berlin. London disabled; no PUSH0, BASEFEE, MCOPY or transient storage (`kernel/chainparams/config.go:55-56`)                                                                                                                                                                                                                                     | Compile everything with `evm_version = "berlin"`. CI must reject any post-Berlin opcode (§13). Reentrancy locks use storage.                                                                                                                                                                                                                                                                          |
| EIP-2929                    | Active (Berlin)                                                                                                                                                                                                                                                                                                                                   | Cold account access costs 2,600 and cold SLOAD 2,100. Precompiles are always warm.                                                                                                                                                                                                                                                                                                                    |
| Gas refunds                 | Pre-London rules: up to half the gas used (`validation/state_transition.go:338`)                                                                                                                                                                                                                                                                  | Submitters get a little gas back that `execute` doesn't see, e.g. 2,800 from resetting the lock. Accepted; bounded by the signed caps.                                                                                                                                                                                                                                                                |
| SHA-256 precompile (0x02)   | 60 + 12 per word                                                                                                                                                                                                                                                                                                                                  | Used by the SLH-DSA-SHA2 verifier                                                                                                                                                                                                                                                                                                                                                                     |
| ecrecover (0x01)            | 3,000                                                                                                                                                                                                                                                                                                                                             | Used for the ECDSA leg                                                                                                                                                                                                                                                                                                                                                                                |
| Calldata                    | 16 gas per non-zero byte, 4 per zero byte; no EIP-7623 floor                                                                                                                                                                                                                                                                                      | A 7,856-byte signature costs about 126k gas                                                                                                                                                                                                                                                                                                                                                           |
| Block gas limit             | 600,000,000                                                                                                                                                                                                                                                                                                                                       | A verification of about 1M gas uses about 0.17% of a block                                                                                                                                                                                                                                                                                                                                            |
| Gas price                   | **1 gwei** on mainnet (owner's measurement, 2026-12-10; D6). That is `eth_gasPrice`, the node's default miner minimum (`node/nodeconfig/config.go:81`). The fee estimator (`eth_estimateSmartFee`, `internal/api/api.go:95`) returns 66.26 gwei, but that only reflects pools paying their own payouts at a configured price in their own blocks. | **Costs in this spec are in gas; LAX figures are at 1 gwei** (66 gwei shown only for comparison). The wallet prices per §8.4, which today's code doesn't (§10.4).                                                                                                                                                                                                                                     |
| Node fee cap                | `RPCTxFeeCap` defaults to 1 LAX (`node/nodeconfig/config.go:88`). The node refuses to submit transactions whose `gasPrice × gasLimit` exceeds it.                                                                                                                                                                                                 | At 132 gwei, any transaction over about 7.5M gas is refused. The wallet's embedded node (unless the user sets another cap) and the reference relayer set the cap to 5 LAX, and the wallet refuses intents whose `maxGasPrice × G` exceeds the cap in effect (§8.4). The embedded node's cap is node-wide: it also bounds the wallet's plain sends and what outside tools send through the node's RPC. |
| Transaction pool size limit | 128 KB (`validation/tx_pool.go:53`)                                                                                                                                                                                                                                                                                                               | Fits even multisig batches                                                                                                                                                                                                                                                                                                                                                                            |
| Contract code size          | 24,576 bytes (EIP-170)                                                                                                                                                                                                                                                                                                                            | The verifier must fit, or be split across helper contracts                                                                                                                                                                                                                                                                                                                                            |
| ERC-4337                    | No EntryPoint and no bundlers (and a ~1M-gas verification would exceed typical ERC-7562 bundler validation limits)                                                                                                                                                                                                                                | Own submit-and-refund design (§8.4); function shapes leave room for a 4337 adapter later                                                                                                                                                                                                                                                                                                              |
| 21,000-gas senders          | Pool payouts on mainnet use `gasLimit 21000` (all 8 transactions in block 67786)                                                                                                                                                                                                                                                                  | They can't pay any contract (§9)                                                                                                                                                                                                                                                                                                                                                                      |
| Devchain                    | The wallet's devchain (chain ID 1337, `backend/devchain.go`) uses `AllCliqueProtocolChanges`, which has **London on**. It also has a base fee, Clique and an 11.5M gas limit.                                                                                                                                                                     | Its refund, `tx.gasprice` and BASEFEE rules differ from mainnet. PQ tests use a Berlin-only test chain (§13).                                                                                                                                                                                                                                                                                         |

## 4. Components

```
                    ┌────────────────────────────┐
 wallet (Go) ──tx──▶│ PQAccountFactory  (shared) │── CREATE2 ──▶ PQAccount (per user)
   │                └────────────────────────────┘                 │  holds LAX/tokens
   │                                                               │  nonce, keys
   └──────────────tx (execute) ───────────────────────────────────▶│
                                                                   │ STATICCALL verify()
                                                   ┌───────────────▼──────────────┐
                                                   │ SlhDsaSha2_128sVerifier      │
                                                   │ (shared, stateless, ERC-7913)│
                                                   └──────────────────────────────┘
```

- **`SlhDsaSha2_128sVerifier`**: one per chain. Stateless and immutable,
  holds no funds, has no owner.
- **`PQAccountFactory`**: one per chain. Has no owner and no fee, and holds
  no state.
- **`PQAccount`**: one per user and key set. Always **full bytecode**, never
  a proxy (§7.1). Its address is fixed by CREATE2 before deployment, and
  the wallet shows it from creation (§9.1).
- **Wallet**: derives the keys, activates the account with a payment from
  another of the user's accounts (§9.2), builds and signs the intent, and
  submits it through the gas key or a relayer.
- A published **deployment list** (§7.5) names every (factory, verifier,
  scheme) combination the wallet supports.

## 5. Cryptography

### 5.1 SLH-DSA leg

- **Parameter set:** SLH-DSA-SHA2-128s (FIPS 205, Table 2).
  - Public key: 32 bytes (`PK.seed ‖ PK.root`).
  - Signature: 7,856 bytes.
  - NIST security category 1.
  - Signature budget: 2^64, so in practice the user can sign without limit.
- **Mode:** _pure_ SLH-DSA (FIPS 205 Algorithm 22/24), **randomized**
  (hedged) signing.
  - The message is the 32-byte intent digest (§8.2).
  - Context string `ctx` = ASCII `"parallax-pq-account/v1"` (22 bytes), so
    `M' = 0x00 ‖ 0x16 ‖ ctx ‖ digest`.
- **Fault countermeasure (normative).** A single SLH-DSA signature corrupted
  during signing can let anyone who sees it graft a subtree and forge
  signatures on any message (Castelnovi–Martinelli–Prest, ePrint 2018/102;
  Genêt et al., 2018/674; Genêt, 2023/042). Such faults can come from
  Rowhammer or a bit flip in non-ECC RAM.
  - **Why verifying isn't enough.** A fault inside an intermediate layer's
    tree computation yields a wrong layer root together with a matching wrong
    authentication path. The upper layer's one-time key then signs that wrong
    root. The result **still verifies**, yet it reuses a one-time key, which is
    what grafting needs. Genêt (2023/042) finds that faults "anywhere in the
    signing procedure" can't be detected by verification, and recommends
    redundancy.
  - **Practical in software.** SLasH-DSA (Boy et al., arXiv 2509.13048)
    demonstrates universal forgery with Rowhammer against OpenSSL 3.5.1's
    SLH-DSA, including SHA2-128s.

  The wallet therefore, before any signature leaves the signing process:
  1. **computes the signature twice** with the same randomizer (`opt_rand`),
     independently, and compares the two byte for byte. Independently means:
     - a fresh goroutine, fresh allocations, no shared caches;
     - the second computation uses a **second, minimal implementation** (a
       straightforward FIPS 205 reference path, not circl). It produces a
       complete, independent signature from the secret key with the same
       `opt_rand`, and the two signatures are compared byte for byte. That
       covers every value a WOTS key signs (`R`, `md`, the FORS public key,
       each layer's root) without needing circl's internal values, which it
       doesn't expose.
     - Passing the same `opt_rand` through
       `SignRandomized(priv, bytes.NewReader(optRand), msg, ctx)` gives
       identical output when nothing is faulty.

     A persistent fault, such as a stuck memory cell or a CPU erratum, would
     otherwise give the same wrong result twice;

  2. **verifies** the signature against the public key as a second, separate
     check;
  3. on any mismatch or failure, releases nothing. It wipes both results,
     logs the event, tells the user the computer may have faulty memory, and
     signs nothing more for any quantum-safe account (no SLH-DSA key made
     or used, no ECDSA leg signature, and no gas-key transaction, not even
     a Route A speed-up's, which reuses an intent signed before) until the
     wallet restarts: the fault may be the computer's, not the key's.
     Nor is a payment queued to be signed later: a send, a cancel and a
     speed-up asked for then are refused at once with the fault's own
     message, the queue and the pool left as they are. Standard accounts
     still sign;
  4. checks that the signature verifies with the deployed verifier through
     `eth_call` before every submission (§8.4).

  The same rules apply to the offline signer (§10.3), to the liveness check
  (§7.3), and to key generation, which is also run twice and compared. At
  creation the wallet builds the BIP-39 seed twice, derives every key
  (SLH-DSA, ECDSA leg, gas key) from each copy, and creates nothing if
  they differ. Before activation it derives them again from the phrase
  and refuses unless they match the stored record (§9.2). Either mismatch
  of keys or address counts as a fault: it latches as a signing fault
  does, and nothing signs until the wallet restarts (a factory or verifier
  that differs from the record is the record's, and doesn't latch). The
  gas key's own transactions (Route A, §8.5) are signed twice too, the
  two compared, and the signature recovered to the gas key's address
  before the transaction is kept; any difference latches in the same way
  and nothing is kept, queued or sent. The gas key holds only the fee
  reserve, which bounds what a fault there could cost (a faulty
  deterministic ECDSA signature can give its key away). The
  fault hooks the tests use live in an internal package
  (`backend/internal/pqfault`) that is linked into the app, as the latch
  itself is, but that only the signer imports outside tests, enforced by a
  test; nothing in the app can clear the latch or inject a fault, and
  there is no development-build gate.
  Signing therefore takes about three times as long, about 0.65 s on the reference
  machine. ECC memory is **required** for custodial setups and strongly
  recommended for large balances. OpenSSL is used only to generate test
  vectors (§13), never to sign.

- **Why this set:**

  | Alternative                                                     | Reason not chosen                                                                                                                                                                                                                                   |
  | --------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
  | Stateful schemes: XMSS, LMS, WOTS chains, SHRINCS stateful path | Reusing a one-time key makes forgery possible (Fluhrer, ePrint 2023/1905). Users restore the same seed on several machines. NIST SP 800-208 restricts stateful signing to non-exportable hardware modules.                                          |
  | SLH-DSA-SHA2-128f                                               | 2.2× the calldata (17,088 bytes) and about 3× the verification gas (about 2.4M)                                                                                                                                                                     |
  | SP 800-230 `-128-24` sets                                       | Still an initial public draft, marked "not approved for general-purpose use", with a hard cap of 2^24 signatures per key. Signing needs about 10^9 hashes, which takes minutes. No Go implementation. The leading rotation target once final (§12). |
  | ML-DSA, Falcon                                                  | Rest on lattice assumptions; EVM verifiers are unaudited and cost 0.5–4M gas                                                                                                                                                                        |
  | P-521                                                           | No EVM precompile; a Solidity big-integer verifier would cost millions of gas and is unaudited                                                                                                                                                      |

- **Measured:** `cloudflare/circl` v1.6.4 on a Ryzen 7 7800X3D: key
  generation 31 ms, signing 216 ms, verification 0.2 ms. Slower laptops are
  expected to take under 6 s with the redundant signing above; this must be
  measured before release.
- **FIPS note.** FIPS 205 expects key seeds to come from an approved random
  bit generator. Deriving them deterministically from a recovery phrase
  (§6.2) is standard wallet practice but not FIPS-conformant key generation.
  The scheme itself is unchanged.

### 5.2 ECDSA leg

- secp256k1 ECDSA over the same 32-byte digest, with no further prefix. The
  data hashed into the digest starts with `0x19 0x01` (EIP-712). No RLP
  transaction or `personal_sign` message starts that way, so a digest can't
  equal a transaction or message hash without a Keccak-256 collision.
- Encoding: 65 bytes `r ‖ s ‖ v`, `v ∈ {27, 28}`.
- **Fault countermeasure for this leg too.** Deterministic ECDSA (RFC 6979)
  leaks its key from a single faulty signature (Poddebniak et al., "Attacking
  Deterministic Signature Schemes using Fault Attacks", EuroS&P 2018). The
  software signer therefore signs twice, compares the two outputs (they are
  identical when correct), and checks with `ecrecover` that the result
  recovers `ecdsaSigner` before release. Otherwise one leg could be silently
  lost.
- `s` must be at most n/2 (low-s rule); otherwise the signature is rejected.
  A device may return a high `s`. The wallet then normalises it
  (`s' = n − s`, flip `v`) before submission, rather than failing.
- The recovered address must equal the account's `ecdsaSigner` and must not
  be `address(0)`.
- The leg may be turned off by a key rotation (§7.4). Turning it off makes
  the account SLH-DSA-only, and only does so with both current signatures.

### 5.3 Combiner

Both legs must succeed (logical AND). The ECDSA leg is checked first
(3k gas) so that bad submissions fail cheaply. Neither leg can stand in for
the other.

## 6. Keys (wallet)

### 6.1 The owner phrase

Every PQ account belongs to exactly one BIP-39 recovery phrase, its **owner
phrase**. The wallet records which one in its sealed metadata. The keys are
derived from that phrase's 64-byte BIP-39 seed (PBKDF2 of mnemonic and
passphrase), as `backend/seed.go` already computes it.

**New phrases are 24 words** (256 bits). The wallet's default today is 12
(`seed.go:54`). The owner phrase is the single root of the account's
post-quantum security, so it gets the larger size. If the phrase uses a
BIP-39 passphrase, restore needs it too, and setup says so.

**Default: a new phrase.** An existing phrase may also live in other wallets
or on a phone, and the PQ account would then be only as safe as its weakest
copy. The create flow therefore generates a new phrase and requires the user
to confirm the backup. Reusing an existing phrase is allowed after a warning
that explains this. As implemented (1.2): the create flow always makes a
new 24-word phrase; an account from a phrase already in the wallet is made
from that phrase's "New account from this phrase", after a one-time dialog
per phrase ("Only as safe as this phrase"), Cancel its default. A phrase
already in the wallet may be shorter than 24 words; it is not refused. A
phrase the create flow made here (recorded with it, `SeedInfo.madeHere`)
had no other copies when made, so no dialog is shown for it.

| User has                                     | Owner phrase                                                                                                    |
| -------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| Any software setup                           | A new phrase (default), or an existing phrase in the wallet after the warning above                             |
| Only imported private keys or keystore files | A new phrase. There is no other option.                                                                         |
| A hardware wallet (§6.4)                     | A new **PQ phrase** generated by the wallet and backed up by the user. It holds every key except the ECDSA leg. |

### 6.2 Derivation

Indexes:

- `i`: the account index, `0 ≤ i < 1000`;
- `g`: the key generation, `0 ≤ g < 1000`; each rotation moves to the next
  one (§7.4);
- `j`: the deposit address index, `0 ≤ j < 2^31`.

The wallet enforces these bounds and refuses to derive outside them.

**Account gap rule.** The wallet doesn't create account `i` while the 20
before it are all unused (§6.3, step 1), so restore's gap of 20 always reaches
every used account.

`i` numbers accounts **per owner phrase, across all deployment-list entries**
(§7.5). An account created under a newer factory takes the next unused `i`,
never reuses one, so two accounts never share a gas key or deposit
addresses.

As implemented (1.2): a new account takes the index after the phrase's
accounts, removed ones included (a removed account's number stays taken).
It skips an index whose generation-0 ECDSA leg path is a plain Ledger Live
account of the same phrase already in the wallet, since that key also
signs for dApps. Where the last 20 indexes are all unused, the gap rule
would refuse every new account for good; the wallet then makes again the
lowest removed account that was never activated (same keys, same
address). Removing a phrase forgets its removed accounts' numbers.

**SLH-DSA key** (ERC-8499, Draft, pinned to commit `e4f5340`):

```
S   = BIP-39 seed (64 bytes); the mnemonic must pass the wordlist and
      checksum checks (ERC-8499)
R   = HKDF-Extract(salt = "HBKD/v1", IKM = S)          // HKDF with SHA-512
net = 0 if chainId == 2110; 1 if chainId == 2111; 2 otherwise (3 reserved)
b   = 0 for the owner's own accounts (x = i); 1 for received accounts (x = r)
account = net·2^30 + b·2^29 + g·2^10 + x               // x, g < 1000; bits 20–28 zero
info = 0x01 ‖ be32(account) ‖ be16(48) ‖ 0x11 ‖ "SLH-DSA-SHA2-128s"   // 25 bytes
okm  = HKDF-Expand(R, info, 48)
SK.seed = okm[0:16]   SK.prf = okm[16:32]   PK.seed = okm[32:48]
(pk, sk) = slh_keygen_internal(SK.seed, SK.prf, PK.seed)   // FIPS 205 Alg. 18
```

- `0x01` is ERC-8499's purpose byte for stateless keys; `"SLH-DSA-SHA2-128s"`
  is its key type (length `0x11`), the FIPS 205 parameter set name.
- **Why ERC-8499.** A standard, externally reviewed derivation with
  independently reproduced test vectors, a standard fingerprint, and future
  recovery tools or devices that implement it can derive the same key.
  - If the draft changes before Final, keys pinned to `e4f5340` simply stop
    being "ERC-8499 keys". Nothing breaks for users.
  - The mainnet key for `i = 0, g = 0` **is** ERC-8499's account-0 key.
- **Chain separation** is per network (mainnet, testnet, other), the same
  split the ECDSA leg's `A` makes, not per full chain ID. Gas and deposit
  keys keep the full chain ID through `C`.
- **Account order.** Mainnet own accounts at generation 0 are ERC-8499
  accounts 0, 1, 2, … in order. Rotated generations, other networks and
  received accounts use higher account numbers, recorded through this
  mapping and `keyGeneration` in `signer()`, as ERC-8499 requires for
  accounts used out of order.
- **Phrase reuse.** Another ERC-8499 application given the same phrase
  derives the same key for the same account number. Forgery across
  protocols is still blocked (FIPS 205 context, EIP-712 domain, AND
  combiner), but the key would be shared. The default of a new phrase (§6.1)
  avoids this.
- **Fingerprint.** Restore shows the ERC-8499 fingerprint: the first 4 bytes
  of SHA-256 of the account-0 public key, as 8 hex digits. It is never
  computed from `S`, `R` or a seed.
- **Future schemes** use their ERC-8499 key type name, or a key type under
  a domain the project controls (`<domain>/<name>`). They never reuse
  `"SLH-DSA-SHA2-128s"`.
- **Known-answer vectors.** ERC-8499's own vectors, plus the table below,
  computed from the mnemonic "abandon ×23 art" with an empty passphrase. The
  public keys come from circl and are fixed when M0a is frozen.

  | Key                    | `account`    | seed (hex)                                                                                         |
  | ---------------------- | ------------ | -------------------------------------------------------------------------------------------------- |
  | mainnet `i=0, g=0`     | `0x00000000` | `9a4f5ec07d81f8f9b5ad67afe96d81793158212491f532a49a3139ac24e971059feb56347e8b95e5c18e1879d3ecf3bd` |
  | mainnet `i=1, g=0`     | `0x00000001` | `252366c24966e7ff3198cff051982545c586d32d1c27d78064fc47b6cd26ec7848f27d83a8b4af172b8dfe9afdc82acd` |
  | mainnet `i=0, g=1`     | `0x00000400` | `e2197b31569dfb07bee5dd134bcc1ae135fbff1b700e7fb5e4d7e3b89a4109b944ef94d0105a9a484edfd352e1e30e3d` |
  | mainnet `i=999, g=999` | `0x000f9fe7` | `5862883b5e107a72d832a36cca25158a5c3e039c3df4412bc177d2e96800e205f9f050a88783fb92c8cb7dc5ce438550` |
  | testnet `i=0, g=0`     | `0x40000000` | `bd0baf12fa167e13d0a97de27063578be186461568fbeec389c192113a882cee9be6974a0e2c71647ed9cc707f0d01b4` |
  | other chain `i=0, g=0` | `0x80000000` | `d2e0dfe812e538ed4a457d0499191bd26e200ecb10f112e1dec28c9b92a2ad73528a3dfc739e46598021daa616faa55a` |
  | received `r=0, g=0`    | `0x20000000` | `339a49ec2e4512231336a8c73c986a91781f3b3830336fe3d3153294776d5ecaa42e0e473cf523d31afca2a66873fd29` |

  The mainnet `i=0, g=0` seed matches ERC-8499's published vector (public key
  `9feb56347e8b95e5c18e1879d3ecf3bd8aa1a5ce8e63e5240b7521b3648b8298`).

- Only HMAC-SHA-512 is involved; no elliptic-curve operation touches the PQ
  secret.
- With circl, pass `SK.seed ‖ SK.prf ‖ PK.seed` to `slhdsa.GenerateKey` as a
  reader. It reads them in that order (`circl@v1.6.4/sign/slhdsa/slhdsa.go:30`).
  circl makes three separate `Read` calls of `n` bytes each and ignores the
  byte count, not `io.ReadFull`
  (`slhdsa.go:114-120`). The reader must therefore return all requested
  bytes in each call, and the wallet's reader returns an **error**, never a
  short count, if it can't (`io.ReadFull` semantics).
- **Don't use circl's `scheme.DeriveKey(seed)`.** It runs MGF1 over a 64-byte
  seed, which is neither this derivation nor ERC-8499's.
- Each scheme has its own key type (§7.5), so keys never coincide across
  schemes. ERC-8499's `info` is length-prefixed, so no two
  `(key type, account)` give the same `info`.
- **Never pass a nil reader.** With a nil reader, circl's `GenerateKey`
  silently uses `crypto/rand` (`slhdsa.go:116-118`), which would give a
  random key that no restore can reproduce. The wallet asserts the reader is
  set, and the known-answer test catches any regression.
- The SLH-DSA private key is derived when a signature is needed and wiped
  afterwards, as far as Go allows. circl's heap structures are not in the
  wallet's locked session memory (`backend/session.go`). The wallet clears
  the `SK.seed` and `SK.prf` that circl's private key keeps after each key
  generation and signature (pinned by a test against circl v1.6.4). What
  stays on the heap until reused: the HMAC state that `PRF_msg` keys with
  `SK.prf` (in circl and in the second implementation), and copies the Go
  runtime makes when it moves stacks. Accepted.
- Pin all of this with a known-answer test, so a library change can't
  silently move users' addresses.
- Hash-based keys have no non-hardened derivation (no "xpub" equivalent),
  which is why every SLH-DSA key comes from the seed through HKDF, never from
  a parent public key.
- **Device passphrases.** In hardware mode, a device passphrase (the "25th
  word") changes the device's keys, hence `ecdsaSigner` and the account
  address. Setup and restore say so.

**Received accounts** (§7.4) use a separate branch, indexed by `r`
(`0 ≤ r < 1000`, counting received accounts) and generation `g`:

| Key               | Derivation                                                                                                      |
| ----------------- | --------------------------------------------------------------------------------------------------------------- |
| SLH-DSA           | as above, with branch bit `b = 1` and `r` in place of `i`                                                       |
| ECDSA leg         | `m/44'/60'/A'/1/(1000·r + g)`: change `1` is allowed by Trezor and is disjoint from owner accounts (change `0`) |
| Gas key           | `m/44'/60'/C'/3'/r'`                                                                                            |
| Deposit addresses | `m/44'/60'/C'/4'/r'/j'`                                                                                         |

Because the branch has its own bit and paths, a received account's keys can
never coincide with one of the owner's own accounts.

**secp256k1 keys (BIP-32):**

| Key               | Path                          | Where it lives                                |
| ----------------- | ----------------------------- | --------------------------------------------- |
| ECDSA leg         | `m/44'/60'/A'/0/(1000·i + g)` | Owner phrase, or the hardware device (§6.4)   |
| Gas key           | `m/44'/60'/C'/1'/i'`          | Owner phrase (the PQ phrase in hardware mode) |
| Deposit addresses | `m/44'/60'/C'/2'/i'/j'`       | Owner phrase (the PQ phrase in hardware mode) |

`C` is the chain ID (2110 on mainnet, 2111 on testnet). `A` is 100 on
mainnet, 99 on testnet and 98 on any other chain, so it stays inside
Trezor's 0–100 range. Below, "account `100'`" means mainnet's `A`.

The deposit-address paths (own and received branch) stay reserved, so no
later key ever takes them; version 1 derives none (deposit addresses were
dropped, §9.3).

- **ECDSA leg path.**
  - It has to fit the Ethereum paths Trezor accepts under its default
    **Strict** safety setting: account 0–100 hardened, change 0 or 1, address
    index 0–1,000,000 (`paths.py:110-112`). Trezor also accepts a few other
    patterns (`m/44'/60'/0'/0/n`, SEP5, Ledger Live legacy), and relaxed
    safety checks allow any path. The wallet relies on neither.
  - The index bounds above make `1000·i + g` unique.
  - The last two levels can't be hardened on Trezor. Anyone holding the
    extended public key of `m/44'/60'/100'/0` plus one child private key can
    compute every sibling, including future generations. The wallet
    therefore never exports that extended public key.
  - **Overlap with Ledger Live account #100.** The wallet's current Ledger
    Live scan reaches `m/44'/60'/n'/0/0` for `n` up to 1,000
    (`seed.go:69,142`), so it includes `m/44'/60'/100'/0/0`. The scan must be
    changed to skip `n = 100` for phrases that own PQ accounts (§10.4). If a
    user did spend from that path as a plain account anyway, the AND combiner
    (§5.3) keeps the PQ account safe.
- **Gas key and deposit keys** are always software keys, never on a device,
  so they can use fully hardened paths. Separate hardened levels per `i` mean
  no index ever collides and no sibling can be derived from another.
- **Keys differ between mainnet, testnet and other chains.** The SLH-DSA key
  includes the chain ID through `info`, and the gas and deposit keys through
  `C`. The ECDSA leg differs through `A`, though `A = 98` is shared by every
  chain other than 2110 and 2111. A testnet build or debug leak therefore never
  exposes mainnet keys. The ECDSA leg's path, under coin type 60, is also an
  ordinary Ethereum key (Ledger Live account #100 on mainnet). The AND
  combiner (§5.3) keeps the account safe regardless.
- **One gas key per PQ account.** A single shared gas key would link all of
  a user's PQ accounts on chain.

### 6.3 Restore

Restoring an owner phrase (plus the device in hardware mode) recovers
everything:

1. For each `i = 0, 1, …`, and **for every entry in the deployment list**
   (§7.5), compute `predict(verifier, pk(i, 0), ecdsa(i, 0), 0)`, the
   generation-0 address.
   - An index counts as used if, under **any** entry, the account address
     has code, a LAX balance, a nonce or any history in the wallet's
     history index, a token received included (step 3). It also counts if
     its gas key has any of these.
     - The address is shown from creation (§9.1), so funds can arrive at
       it before the account is ever deployed. They count as use.
     - (1.1 also counted the first 20 deposit addresses; version 1 has
       none, §9.3.)
   - Stop after 20 indexes in a row that are unused under every entry. The
     gap is over the union, because `i` is shared across entries (§6.2).
2. **Find the current keys.** If the account is deployed, read `signer()`. It
   includes `keyGeneration` (§7.1), so the wallet derives that generation
   directly and checks that its keys match `pqKey` and `ecdsaSigner`.
   - If they don't match, try every generation `g < 1000` under every key
     type before giving up.
   - If none matches, show the account as watch-only and tell the user the
     keys came from elsewhere.
3. **Tokens.** An undeployed account can hold tokens and LAX, since its
   address is shown from creation (§9.1); a reorganisation that undoes a
   `deployAndFund` after tokens arrived leaves one too. Such an account may
   have no code and no LAX. The wallet finds its token history in its
   history index, which records ERC-20 and ERC-721 `Transfer` and
   ERC-1155 `TransferSingle`/`TransferBatch` recipients (§10.2).
   Parallax's chain is short (about 68,000 blocks).
4. **Gas keys.** Each index's gas key is checked in step 1. (1.1 also
   scanned deposit addresses here and offered to sweep them; dropped with
   them, §9.3.)
5. **Intents that may still be pending.** A restored wallet can't know about
   intents signed before the restore that are still valid (up to 24 h). For
   every account it offers **"cancel anything pending"**, which signs an
   empty batch at the current nonce (§8.6).

No local state is needed for **key safety**: SLH-DSA is stateless, the nonce
is on chain, and the generation is read from `signer()`.

The finality rules (§8.7, §8.8) do depend on the local pending-intent store.
After a restore, or on a second computer, the wallet therefore:

- cancels anything pending (step 5);
- waits until that cancel is `N` deep. That is the only rule. An expiry-based
  wait can't account for intents the old computer signed but never
  broadcast;
- only then sends new intents.

**As implemented (1.2):**

- Before scanning, restore (and its dry run, which Find accounts and
  phrase import use to show what would come in) runs each entry's code
  check (§7.5) for the chain. A mismatch refuses the restore with
  `codeMismatch`, and nothing is stored. Without it, a wrong entry would
  quietly find nothing.
- An account the wallet already has but never activated, found deployed,
  is taken exactly as an activation that finds it deployed takes it
  (§7.3 step 3): after step 4's check with the phrase's keys, it gets the
  deployed address, that entry's factory, the verifier from `signer()`,
  the keys and generation, and the "cancel anything pending first" state.
  Restore reads the wallet's accounts for that check before it takes the
  lock that operations hold, and runs the check for each account waiting
  for an activation or on its way then. It takes such an account so only
  if the account waits for an activation when restore stores what it
  found, one that was on its way as restore looked and has come back to
  waiting since included: its check ran. An account whose check didn't
  run (neither waiting nor on its way as restore looked) is taken by its
  next activation instead, and one mid-activation when restore stores
  what it found is left to the activation's own follow-up (§9.2),
  whatever restore found of it.
- The account can't send, and the app offers no Send for it, until its
  cancel is `N` deep, `N` being the user's setting (§8.7). If the cancel's
  record expires unused (its deadline passes before any variant runs), the
  account asks for "cancel anything pending" again; that cancel is signed
  at the account's nonce as it is then, in a record of its own (§8.7). A
  cancel cut off as it went out (the wallet locked) is reported as sent,
  unsure (§8.5); the record of the cancel kept is what the account then
  waits on, though the account's own record couldn't be updated as the
  wallet locked: it's brought up to date by the next engine pass or
  payment, and "cancel anything pending" isn't asked for again. Only a
  cancel at or past the account's nonce as restore found it counts: one
  kept from an earlier restore of the same account, removed since and
  restored again, is below it and cancels nothing signed elsewhere in
  between, so the account asks for its cancel again.
- A phrase that restore or its dry run looked at, typed or in the wallet,
  counts as owning quantum-safe accounts or not, as found, for its Ledger
  Live scans and picks (§10.4), until the wallet locks: what was found,
  a typed phrase's fingerprint among it, is forgotten then, and the
  phrase's Ledger Live accounts at the legs' paths count as kept again
  until a restore looks.

### 6.4 Hardware-wallet mode

> **Not in version 1** (§11, D10). Kept here for a later version, once
> clear signing exists.

Ledger and Trezor can't produce SLH-DSA signatures. In hardware mode:

- The device holds only the ECDSA leg, at the path in §6.2.
- The PQ phrase (§6.1) holds the SLH-DSA key, the gas key and the deposit
  keys, stored like any recovery phrase (scrypt keystore and sealed
  metadata). Sending therefore needs **one** device approval per intent; the
  gas key signs without the device.
- Restore needs the PQ phrase **and** the device connected, because the
  address depends on `ecdsaSigner`.

**What the core drivers support today:**

- **Ledger:** `SignTypedMessage` sends only the domain hash and message hash
  (`parallax/wallet/usbwallet/ledger.go:288`) to Ledger's own Ethereum app.
  - The device shows those two hashes and nothing else, so the user signs
    blind.
  - The Ethereum app must have blind signing turned on
    (`ErrLedgerBlindSigning`, `ledger.go:86`). The driver maps status
    `0x6a80` to that error (`ledger.go:110`), but `0x6a80` also means
    "incorrect data". The wallet therefore checks the app's configuration
    flags (flag `0x01` is blind signing, per app-ethereum's `apdu.md`) to tell
    the two apart. The core driver's `ledgerVersion` currently discards that
    byte, so this needs a `usbwallet` change (§11, D3). app-ethereum's source
    confirms that V0 requires blind signing. That weakens every other
    account on the device too, and the setting may reset when the app is
    updated (unverified). Until the user turns it back on, the PQ account can't spend; the
    wallet detects this and explains it.
  - **This interface is being retired.** Ledger's migration guide says
    `hw-app-eth` stops working with the Ethereum app after September 2026,
    a date already past,
    and lists no replacement for hashed EIP-712 signing (APDU INS `0x0C`,
    P2 `0x00`, "V0"), which is what the core driver uses. app-ethereum's
    current `doc/apdu.md` still lists V0, alongside a full-message V1 and a
    V2 flow that is not blind when Ledger-signed descriptors exist. Whether current Ethereum-app
    firmware still accepts it is unverified.
- **Trezor:** `SignTypedMessage` returns `ErrNotSupported`
  (`parallax/wallet/usbwallet/trezor.go:202`). Trezor One firmware supports
  hash-only signing (`EthereumSignTypedHash`); Model T and Safe models need the
  full `EthereumSignTypedData`.
- The wallet backend doesn't call `SignTypedMessage` anywhere today.

**Fallback if Ledger's hashed signing stops working.**

- **New accounts:** the ECDSA leg is signed by the offline signer (§10.3) on
  an air-gapped computer, from a phrase kept only there.
- **Existing accounts:** their `ecdsaSigner` is the device's key, and
  changing it needs `rotate`, which needs a signature from that device. If a
  Ledger app update removes V0, those accounts can only spend by loading the
  **device's recovery phrase** into the air-gapped offline signer, which
  derives the same key. The wallet says so in setup.
- **Ahead of that:** the project watches app-ethereum releases. If a removal
  of V0 is announced, the wallet warns hardware-mode users to rotate to keys
  they can still sign with before updating the app. V1 (full EIP-712)
  support in `usbwallet` is planned (§11, D3), so accounts aren't tied to V0
  forever. That keeps the property hardware mode exists for: no
  single computer holds both legs. Hardware mode ships only after D3's device
  test passes on current firmware (§11).

**Two backups, both needed (headline warning in setup).** In hardware mode
the account needs **both** the device's recovery phrase **and** the PQ
phrase. There is no recovery role, so losing either one loses the funds for
good. Setup verifies both backups before showing the address, and recommends
the multisig variant (§12) for large balances.

**What version 1 of hardware mode protects against, stated in the UI:**

| Threat                                                                           | Protected? |
| -------------------------------------------------------------------------------- | ---------- |
| Theft of the wallet file or the PQ phrase alone, while secp256k1 holds           | Yes        |
| Theft of the wallet file or the PQ phrase alone, **after secp256k1 is broken**   | **No**     |
| Theft of the device alone                                                        | Yes        |
| Malware on the computer while the wallet is unlocked and the device is connected | **No**     |

**Why the second row is "No".** Every `execute` reveals the ECDSA leg's
public key on chain, since it can be recovered from the signature. Once
secp256k1 is broken, the device adds nothing, and the account is only as
strong as the PQ phrase and the SLH-DSA key on the computer. Hardware mode
protects against theft of the device or the phrase today. **It is not the
answer to the post-quantum threat.** For large balances the answer is to
keep the SLH-DSA leg off the online computer: the offline signer (§10.3)
holds the PQ phrase and signs the SLH-DSA leg.

Against malware, blind signing protects nothing. The unlocked wallet already
holds the SLH-DSA key, and the "decoded intent" shown beside the hashes comes
from the same compromised computer. Malware can show a harmless intent beside
the hashes of a draining one.

- **Optional independent check (version 1):** the offline signer (§10.3) on a
  separate, air-gapped computer decodes the intent, recomputes the digest
  itself, and shows the two hashes. The user compares them with the
  device's screen.
- **Malware resistance requires clear signing,** where the device itself
  decodes and shows the calls. That needs:
  - Trezor: EIP-712 support (`EthereumSignTypedData`) in the core driver;
  - Ledger: the full EIP-712 message flow in the core driver, plus Ledger's
    clear-signing metadata for the PQ account's types. That metadata goes
    through Ledger's own registry, which the project doesn't control.

  Until then, hardware mode is never described as malware-resistant (§11,
  D3).

## 7. Contracts

All contracts: Solidity 0.8.x with `evm_version = berlin`, optimizer on,
no external dependencies, no `delegatecall`, no `selfdestruct`, and
reproducible builds verified on the Blockscout explorer.

### 7.1 `PQAccount`

**Why full bytecode and not an EIP-1167 clone.** On Berlin, a clone forwards
plain LAX transfers with DELEGATECALL to a usually cold implementation
(2,600 gas). That exceeds the 2,300-gas stipend of `transfer()`/`send()`, so
the transfer fails; this was reproduced on anvil with `--hardfork berlin`. The
account's receive path must therefore read no storage and call no other
contract.

**Storage:**

| Slot | Field                   | Notes                                                                                                       |
| ---- | ----------------------- | ----------------------------------------------------------------------------------------------------------- |
| 0    | `address verifier`      | ERC-7913 verifier for the PQ leg                                                                            |
| 1    | `bytes pqKey`           | `PK.seed ‖ PK.root` (32 bytes) for 128s. Kept as `bytes` so a rotation to a scheme with a longer key works. |
| 2    | `address ecdsaSigner`   | `address(0)` means the ECDSA leg is off                                                                     |
| 3    | `uint256 nonce`         | Sequential, starts at 0                                                                                     |
| 4    | `uint256 lock`          | Reentrancy lock: 1 unlocked, 2 locked (no transient storage on Berlin)                                      |
| 5    | `uint256 keyGeneration` | Informational, for restore (§6.3). Set at deployment and by `rotate`; never used for authorisation.         |

**Constructor**
`(address verifier, bytes pqKey, address ecdsaSigner, uint256 keyGeneration)`:

- Requires:
  - `verifier.code.length > 0`;
  - `pqKey.length == IKeyLength(verifier).keyLength()` (§7.2);
  - `ecdsaSigner != 0`. Only a later `rotate` can turn the ECDSA leg off
    (§11, D4).
- **Sets `lock = 1`.** A lock left at 0 would make every `execute` revert
  with `Reentrant()`, and with no admin the funds would be stuck for good.
  §13 tests `execute` on a freshly deployed account.
- There is no proof of possession at deployment: the funds are protected by
  the wallet's liveness check before deployment (§7.3).

**No immutables.** Everything per-user lives in storage, so every
`PQAccount` has the same runtime code and code hash. Relayers (§8.5) rely on
this to recognise genuine accounts with one `EXTCODEHASH` comparison.

**`receive() external payable`**: emits `Received(msg.sender, msg.value)` and
nothing else. It measures 1,491 gas under `transfer()` on Berlin (cold
account, solc 0.8.30). A test keeps it at or under 2,300.

**Token callbacks:** `onERC721Received`, `onERC1155Received` and
`onERC1155BatchReceived` return their selectors. `supportsInterface` covers
ERC-165, ERC-721 receiver and ERC-1155 receiver.

**`execute`:**

```solidity
struct Call { address target; uint256 value; bytes data; }

function execute(
    Call[] calldata calls,
    uint256 nonce_,
    uint256 deadline,
    uint256 callsGas,        // gas reserved for the batch
    uint256 baseGas,         // gas outside execute's own metering (§8.4)
    uint256 maxGasPrice,     // wei per gas
    uint256 maxRefund,       // cap on the gas refund, wei
    uint256 relayerFee,      // flat fee on top of the refund, wei (0 when self-submitted)
    address refundReceiver,  // 0 = tx.origin, whoever submitted the transaction
    bytes calldata pqSig,    // 7,856 bytes for 128s
    bytes calldata ecdsaSig  // 65 bytes, or empty when the leg is off
) external returns (bool success, uint256 payout);
```

Order of operations (normative):

1. `gasStart = gasleft()`.
2. `lock == 1`, else revert `Reentrant()`; set `lock = 2`.
3. Bounds and freshness, each reverting with `BadParams()`, `BadNonce()` or
   `Expired()`:
   - `nonce_ == nonce`;
   - `block.timestamp <= deadline`;
   - `callsGas <= 2^32`, `baseGas <= 2^32`, `0 < maxGasPrice <= 2^64`,
     `maxRefund <= 2^128`, `relayerFee <= 2^128`.

   With these bounds no later arithmetic can overflow. Once the signature is
   accepted, `execute` never reverts because of the signed numbers.

4. `reserve = maxRefund + relayerFee`. Require
   `address(this).balance >= reserve`, else revert `CannotPay()`. Checked
   before the expensive verification, so a relayer's simulation catches it.
5. `digest` = EIP-712 digest of the intent (§8.2), with the domain separator
   computed from `block.chainid` and `address(this)` on every call.
6. If `ecdsaSigner != 0`: check `ecdsaSig` as in §5.2, else revert
   `BadEcdsaSig()`.
7. STATICCALL `verifier.verify(pqKey, digest, pqSig)`. The call must succeed,
   return exactly 32 bytes, and that whole word must equal `0x024ad318`
   (ERC-7913) left-aligned with 28 zero bytes after it, else revert
   `BadPqSig()`. A verifier that reverts or runs out of gas reverts the whole
   transaction.
8. `nonce = nonce + 1`.
9. **Run the batch.** If `calls.length == 0`, skip to step 10 with
   `success = true`: the intent is a cancel (§8.6). Otherwise, in inline
   assembly:
   1. ABI-encode the self-call `executeBatch(calls, reserve)` into memory
      first. This copies `calls` and pays for the memory expansion before the
      gas check.
   2. Immediately before the CALL, require
      `gasleft() >= max(callsGas * 64 / 63, callsGas + 2_500) + 500 + POST_GAS`,
      where `POST_GAS = 140,000` covers the payout call (cold payee 2,600,
      value 9,000, 25,000 for an empty payee and 50,000 forwarded), the
      `Executed` and `Refunded` events and the storage after the batch. That
      is about 93,000 at worst, plus a margin of at least 50%. §13 measures
      it. Else
      revert `InsufficientGas()`. This is Safe's check. Because the copying
      is already paid for, a submitter can't starve the batch and still use
      up the nonce.
   3. `CALL(callsGas, address(this), 0, …)` with no output buffer.
   4. On failure, copy at most **256 bytes** of the returned data with
      `RETURNDATACOPY`. A callee returning a huge error can't blow up memory
      costs.
   - `executeBatch` is `onlySelf`. It runs the calls in order, each a CALL
     with no output buffer, so returned data is never copied on success. If
     a call fails, it reverts with `CallFailed(uint256 index, bytes reason)`,
     where `reason` is at most the callee's first 128 bytes. The whole error
     therefore stays under the outer 256-byte limit. At the end it requires
     `address(this).balance >= reserve`, else reverts `ReserveSpent()`.
   - Either revert undoes the whole batch. A batch therefore can't empty the
     account below what the payout needs: it simply fails, and the payout is
     still made.
10. **Pay the submitter:**
    `payout = min(maxRefund, (gasStart - gasleft() + baseGas) * min(tx.gasprice, maxGasPrice)) + relayerFee`.
    Step 4 and the reserve check guarantee the balance covers it.
    - Send it with `call{value: payout, gas: 50_000}("")` to
      `refundReceiver != 0 ? refundReceiver : tx.origin`.
    - The gas limit stops a contract receiver burning the remaining gas.
    - `tx.origin` is used only to choose who is paid, never to authorise
      anything. It names the account that actually paid for the transaction.
    - A failed payout **does not** revert: the nonce stays used and the batch
      result stands.
11. Emit `Executed(nonce_, digest, success, failure)` and
    `Refunded(receiver, payout, ok)`. Set `lock = 1`. Return
    `(success, payout)`; relayers read both from `eth_call` (§8.5).

Steps 8–11 run whether the batch succeeds or fails. A signed intent is
therefore used exactly once, and whoever submitted it is paid either way.

One exception: an empty batch (a cancel) skips step 9, which holds the only
gas check, so its payout call gets whatever gas the submitter left, possibly
less than 50,000. Whoever submits a cancel can therefore starve the payout
to a contract `refundReceiver` whose `receive` needs more than the 2,300-gas
stipend: the payout fails and the nonce is used. That submitter paid the
transaction's gas, so the payee loses only a payout it hadn't spent anything
for, but a contract `refundReceiver` must not rely on being paid. An EOA,
such as the wallet's gas key or the reference relayer's address, always is.

**Self-only administration** (reachable only as calls inside an `execute`
batch):

- `rotate(address newVerifier, bytes newPqKey, address newEcdsaSigner, uint256 newKeyGeneration, bytes newPqSig, bytes newEcdsaSig)`
  - The same checks as the constructor apply, except that `newEcdsaSigner`
    may be zero.
  - **Proof of possession (normative).** The new keys must sign
    `rotationDigest = EIP712(Rotate(uint256 nonce, address verifier, bytes32 pqKeyHash, address ecdsaSigner, uint256 keyGeneration))`,
    in the account's own EIP-712 domain (§8.1: its chain ID and address), so
    the proof binds to this account. `nonce` is the nonce of the `execute`
    carrying the rotation.
    `execute` increments the stored nonce (step 8) before the batch runs, so
    `rotate` uses **`nonce() − 1`**, which equals that intent's nonce. When
    estimating `callsGas` (§8.4, step 1) the stored nonce hasn't moved, so a
    batch containing `rotate` isn't estimated by simulating `executeBatch`.
    The wallet adds the fixed `ROTATE_GAS = VERIFY_GAS_BOUND(new verifier) + 150,000`
    instead, and step 6 of §8.4 simulates the whole signed `execute`.
    - `rotate` checks `newPqSig` with `newVerifier` and `newPqKey`, and
      `newEcdsaSig` with `ecrecover` against `newEcdsaSigner` (skipped when
      it is zero).
    - Either failing reverts the batch, so the old keys stay.
    - This proves, on chain, that the new keys exist, that the user holds
      them, and that the new verifier accepts their signatures. A mistyped
      key, the wrong verifier or a derivation bug can no longer lock the
      account. A rotation costs about two verifications.
  - Emits `Rotated` as defined under **Events** below.
  - Used to change keys, turn the ECDSA leg on or off, or move to a new
    scheme (§12).
  - Turning the ECDSA leg off removes the defence in depth against a
    verifier bug (§5.3). Version 1 of the wallet doesn't offer it in the UI.

**No ERC-1271 in version 1.** `isValidSignature` always returns
`0xffffffff`, and `supportsInterface` doesn't claim ERC-1271.

- **Why.** A valid ERC-1271 signature is enough to move an account's tokens
  in many contracts: Permit2 calls `isValidSignature` whenever the signer has
  code, ERC-2612 permits that accept ERC-1271, off-chain order books and
  meta-transaction forwarders.
  - A bug in signature parsing (ERC-7739's nested typed data is the most
    complex code an account would contain) would therefore put funds at
    risk, exactly like a bug in `execute`.
  - A message signature can't be revoked by the nonce either.
- **Consequence.** Version 1 PQ accounts can't sign messages, permits or
  off-chain orders. Dapps that need those keep working through `execute`
  (approve and call), which the user reviews like any transaction.
- **Later.** ERC-1271 with ERC-7739 is planned as a new account version
  (§12), with its own audit scope treated as funds-critical. Users would
  migrate to it with §7.6's "move to a new account version".

**Views:** `nonce()`, `signer()` returning
`(verifier, pqKey, ecdsaSigner, keyGeneration)`, `domainSeparator()`, and
EIP-5267 `eip712Domain()`.

**Events:**

- `Received(address indexed from, uint256 value)`
- `Executed(uint256 indexed nonce, bytes32 digest, bool success, bytes failure)`
- `Refunded(address indexed to, uint256 amount, bool ok)`
- `Rotated(bytes32 indexed pqKeyHash, address indexed ecdsaSigner, address verifier, bytes pqKey, uint256 keyGeneration)`.
  Indexing the hash of `pqKey` lets a restore find accounts that were rotated
  to its keys from another owner (§7.4), with `eth_getLogs`.

### 7.2 `SlhDsaSha2_128sVerifier`

- Interface (ERC-7913, Final):
  `verify(bytes key, bytes32 hash, bytes signature) external view returns (bytes4)`,
  plus `keyLength() external pure returns (uint256)`, which returns 32.
  `keyLength()` is this project's own extension, not part of ERC-7913.
- `key` is 32 bytes. `signature` is exactly 7,856 bytes; anything else
  returns `0xffffffff`.
- It builds `M'` with the fixed context from §5.1 and runs FIPS 205
  Algorithm 20 (`slh_verify_internal`). Every SHA-256 call goes through the
  `0x02` precompile; it uses no other contract.
- Implementation pitfalls that §13's test vectors must cover:
  - compressed addresses (`ADRSc`) in the SHA2 instantiation;
  - `PK.seed` padded to a 64-byte block;
  - the SHA-256-versus-SHA-512 split for `H_msg` and `PRF_msg` (128s uses
    SHA-256 throughout);
  - MGF1 and the bit extraction of `md`, `idx_tree` and `idx_leaf` from the
    message digest.
- No storage, no constructor arguments, no owner.
- Size: at most 24,576 bytes. If optimised code doesn't fit, it may be split
  into stateless **helper contracts** reached by STATICCALL. Helpers are then
  part of the verifier:
  - the verifier refers to them by constant addresses;
  - each helper's address and code hash is listed in the deployment-list
    entry (§7.5);
  - the wallet and relayers check them exactly like the verifier itself.

  "Uses no other contract" above then means no contract outside that listed
  set.

- **Gas.** Cost varies with the signature: each one-time signature's chains
  run `Σ(15 − dᵢ)` steps, about 270 on average (including the 3 checksum
  chains) and up to about 510 per
  layer.
  - Over the 7 layers that is about 1,800 hashes on average and about 3,600
    at worst, plus about 250 fixed for FORS and authentication paths. **The
    worst case is about 1.8× the average.**
  - The verifier publishes `VERIFY_GAS_BOUND`, the true worst case, measured
    by a test harness that forces the worst-case chain lengths.

  | Verifier                                                                                     | Average (random signatures) | `VERIFY_GAS_BOUND` (≈1.8×) |
  | -------------------------------------------------------------------------------------------- | --------------------------- | -------------------------- |
  | Everleaf `pq-verifiers` (measured)                                                           | 802k–869k                   | ≈ 1.55M                    |
  | dallonby optimised Yul (reported, `verifyDigest32` entry point, not FIPS 205 with a context) | ≈ 554k                      | ≈ 1.0M                     |
  | **Target for ours (§11, D1)**                                                                | ≤ 600k                      | ≤ 1.1M                     |

- Source: §11, decision D1. Whatever the source, it is rebuilt for Berlin and
  goes through §13 in full.

### 7.3 `PQAccountFactory`

- `predict(verifier, pqKey, ecdsaSigner, keyGeneration) view returns (address)`:
  the CREATE2 address with `salt = 0`, from the creation code plus encoded
  constructor arguments.
- `deploy(verifier, pqKey, ecdsaSigner, keyGeneration) returns (address)`:
  anyone may call it. It is idempotent: if the account already exists it
  returns that address without reverting.
- `deployAndFund(verifier, pqKey, ecdsaSigner, keyGeneration) payable returns (address)`:
  deploys if needed, then forwards `msg.value` to the account.
- Both emit `AccountDeployed(address indexed account, address verifier, bytes pqKey, address ecdsaSigner)`
  on first deployment. The wallet treats another person's PQ account (for
  example a contact's) as genuine only if this event from a listed factory
  names it **with that entry's verifier** (the event's `verifier` equal to
  the listed entry's), and the account's current `signer().verifier` is a
  listed verifier not marked deprecated. The factory deploys for any
  verifier, one that accepts every signature included, and a deployed
  account can later rotate to any verifier, so the event alone doesn't show
  that the post-quantum leg is real. The current verifier is read at each
  check, never only once. A matching code hash alone isn't enough either,
  because arbitrary creation code can return the genuine runtime code with
  odd storage.

**Liveness check and dry run before funding (normative).** Before the
wallet deploys an account, shows its address or sends it any funds:

1. **Verifier check.** It signs 32 fresh random digests with the new SLH-DSA
   key and checks each through `eth_call` against the **deployed** verifier.
2. **ECDSA check.** In software mode, it signs the same digests with the ECDSA
   key and checks them with `ecrecover`. In hardware mode it never asks for 32
   blind approvals of random hashes. Since `ecdsaSigner` comes from the
   device, there is nothing separate to compare here; the dry runs below
   are the real check. The dry runs below need the device to sign
   their intents: up to **four blind approvals** in total, two before
   deployment and two after.
3. **End-to-end dry run of the real account path.** Checking the verifier
   alone never exercises the account's own code: the EIP-712 digest built from
   the calls, the domain, the ABI layout and the ECDSA checks.
   - Using `eth_call` with a **state override** (`internal/api/api.go:876`,
     `913`), it places a small **test harness** contract at an unused
     address, and gives it a balance.
   - In one call, the harness calls the **real, listed factory's**
     `deployAndFund`, which runs the real creation code and constructor.
     Constructor bugs, the storage layout of `pqKey` and `lock`
     initialisation are all exercised. The harness then calls `execute` on
     the new account with two fully signed intents:
     - nonce 0: an empty batch (cancel);
     - nonce 1: one call sending **0 LAX** to the account's own gas key.
   - Both must return `success = true` with the expected payout.
   - **These signatures are real but harmless.** CREATE2 creates a fresh
     account (`script/pvm.go:426-431`, `validation/state/statedb.go:573-609`),
     which wipes any storage override, and the harness can't write the new
     account's storage. The nonce therefore can't be overridden here. So the
     two intents are built to be harmless even if they ever reached the
     chain:
     - `refundReceiver` = the account's own gas key, `relayerFee = 0`;
     - `maxRefund` = 0.001 LAX;
     - `deadline` = now + 15 minutes.

     At worst, they use up nonces 0 and 1 and pay the user's own gas key
     0.002 LAX. The wallet doesn't wait for them to expire. If one ever does
     reach the chain, the real intent for that nonce fails with `BadNonce()`
     and is re-signed for the next one.

   - Making them unrunnable on chain isn't possible here: the overridden
     nonce doesn't survive CREATE2 (above), and the node's `eth_call` takes
     no block override, so a deadline already past on chain would fail the
     dry run too.
   - **An account already deployed isn't dry-run.** Whoever sees the call
     (the node, or anyone it passes it to) can deploy the account, which
     anyone may, and run the two intents, so nonce 0 is used and every later
     dry run fails with `BadNonce()`. Before this step, at creation and
     again at activation, the wallet therefore reads the code at the
     predicted address. If a listed entry's account code is there, it skips
     the dry run and takes the account as a restore does (§6.3): its keys
     from `signer()`, the generation the phrase holds them at (watch-only if
     none), step 4's check, and anything pending elsewhere cancelled before
     a payment. An activation that finds it deployed sends nothing.

4. **After deployment,** the same checks run through `eth_call` against the
   real, deployed account. Here a `stateDiff` override (`api.go`,
   `OverrideAccount.StateDiff`) sets only the nonce slot to `2^255`, and the
   intents are signed for that nonce, so they can never execute. A balance
   override covers the intents' reserve, since a small first deposit is
   below a real intent's `maxRefund`.
5. It aborts on any failure.

**When the checks run (1.2).** Steps 1–3 run at creation, before the
account is stored and its address shown. Step 3 runs again at activation,
after the keys the phrase derives now are compared with the stored record
(§9.2). Step 4 runs once the activation's block is `N` deep (§8.7); only
then is the account marked deployed. If step 4 fails, the account stays
"activating", the check is tried again on later passes, and the wallet
sends nothing from it.

**How the first funds arrive (1.2).** The account is activated by one
`deployAndFund` from a standard account in the wallet (§9.2), carrying the
suggested amount: five times the deployment's cost plus the fees and the
fee reserve's float, 0.01 LAX at least. The app has no field to change it;
the wallet accepts any amount of at least 0.01 LAX, bound to the reviewed
total. The amount is not capped by the paying account's exposure, and the
rest of a balance moves with ordinary payments to the address whenever
the user sends them.

- The pre-deployment dry run (step 3) runs the real factory, constructor
  and `execute` with the keys just checked against the record, so the
  activation doesn't wait for step 4.
- What 1.1 bounded here, funds arriving before step 4 passes, is the
  suggested amount in version 1: a failure of step 4 after the dry run passed
  would leave whatever was sent at an account the wallet doesn't spend
  from. The review shows the amount; nothing else moves on its own.
- The address is shown from creation (§9.1), so funds may already be there
  before activation; they become spendable once it is final.

  1.1's split by the source's exposure (a small first `deployAndFund` of
  `min(1 LAX, max(0.01 LAX, 1%))` from an exposed source, one broadcast with
  fixed gas allowances from an unexposed one) belonged to the upgrade flow
  from plain accounts, which was dropped (§10.1). Nothing in version 1
  sends companion transfers in the activation's broadcast.

This catches derivation bugs, wrong verifier addresses, verifier bugs that
reject valid signatures, and any mismatch between how the wallet and the
contract build the digest, before real funds arrive. Without it, such a
mismatch would lock every account for good, since the account is immutable
and has no admin.

**Signature-specific failures are recoverable.** If the `eth_call` check of
a signed intent fails (§8.4, step 6), the wallet retries twice: once with
fresh `opt_rand`, and once with `deadline + 1`, which changes the digest. A
verifier bug that rejects only some signatures or some digests therefore
doesn't lock an account.

**Residual risk.** A verifier bug that rejects valid signatures for **some
keys** could pass 32 checks, and would lock an account for good: `rotate`
itself needs the current verifier. It is reduced by
differential fuzzing with key-structure edge cases (§13), and stated in §11
(D10).

There is deliberately no "deploy and execute". Every account is deployed
before it is spent from, so `baseGas` never includes deployment.

### 7.4 Rotation semantics

- `rotate` changes the keys but not the address.
- **Transfer of ownership isn't offered in version 1.** The contract allows a
  rotation to someone else's keys, but doing it safely needs more than a
  rotation:
  - a two-party exchange: the receiver's keys must sign the proof of
    possession for the giver's intent nonce, and re-sign whenever that nonce
    moves;
  - revoking the giver's token approvals (`Approval` and `ApprovalForAll`
    logs), which survive `rotate`;
  - waiting out the giver's same-nonce variants (§8.7).

  None of this is specified yet. In version 1, giving funds to someone means
  moving them to the receiver's own PQ account. The received branch below is
  reserved for a later version, and restore already searches it, so accounts
  received later are never missed.

- **Received accounts (later version).** Keys for a **received** account come from a
  separate branch of the new owner's phrase:
  - SLH-DSA key with branch bit `b = 1` (§6.2);
  - ECDSA leg, gas key and deposit paths as in the received-branch table
    (§6.2), with `r` counting received accounts.

  They therefore never collide with the new owner's own accounts at index `i`.
  - The new owner's backup records the account address.
  - Restore also searches `Rotated` events for the hashes of received-branch
    keys at generation 0, for `r = 0, 1, …` with a gap of 20 (§6.3). The
    search is bounded, a few dozen key derivations, and finds a received
    account even without the address.
  - The event alone proves nothing: any account can rotate to a key it
    doesn't hold, through a verifier that accepts anything, with the ECDSA
    leg off. Restore therefore filters on the received key's ECDSA leg
    (`ecdsaSigner`, which takes that leg's signature to name), requires the
    event's `verifier` and the emitter's code to be one listed entry's, and
    checks every matching event, preferring the newest whose account still
    holds the key. What restore finds at another address never changes an
    account already in the wallet.
  - Later rotations of a received account move to the next generation within
    the received branch, and restore reads it from `keyGeneration`.

- **The wallet always rotates to the next generation** `g + 1` of the same
  owner phrase (§6.2), and passes it as `newKeyGeneration`. Restore can then
  find the current keys from the phrase and `signer()` (§6.3).
- Rotating to keys that don't come from the owner phrase is possible on
  chain. The wallet only does it through an explicit "transfer ownership"
  flow that requires a new backup.
- The new keys' proof of possession (§7.1) means a rotation can never leave
  the account with keys that can't sign.
- Rotating to the same keys is allowed and does nothing (useful for tests).
- **Moving a lost-key account to new keys is impossible**, by design: there
  is no recovery role. Custodial setups that need one use the multisig variant
  (§12).

### 7.5 Deployment list and versioning

The wallet ships, and the project publishes, a **deployment list**. Each
entry is:

- chain ID;
- factory address and code hash;
- verifier address and code hash;
- the `PQAccount` runtime code hash;
- the ERC-8499 key type used in derivation (§6.2), e.g. `"SLH-DSA-SHA2-128s"`;
- the account's creation code (or its init-code prefix and constructor ABI),
  so the wallet and the offline signer can compute `predict` locally without
  `eth_call`;
- the addresses and code hashes of any verifier helper contracts (§7.2);
- the verifier's `VERIFY_GAS_BOUND` (§7.2). Every implementation (wallet,
  offline signer, relayers) takes `G` from it, so they all compute it the
  same way.

- New accounts are created with the newest entry.
- Restore (§6.3) and contact checks (§7.3) go through **every** entry,
  taking each entry's factory and verifier together: an account found
  through one entry's factory but with another verifier is not that
  entry's. A later factory or verifier, deployed because of a bug or a new
  scheme, therefore never hides older accounts.
- An entry is never removed, only marked deprecated: "rotate away" for a
  verifier problem, or "move to a new account" for an account-code problem
  (§7.6).

**Checks (1.2).**

- When the list is parsed, some suffix of each entry's account creation
  code must hash to its listed account code hash (Solidity appends the
  runtime code to the creation code, and `PQAccount` has no immutables).
  This catches a creation code and a code hash taken from different
  builds; it doesn't prove that running the creation code returns that
  suffix. What does is the chain: an account counts as genuine only with
  the listed code hash at its address, and the pinned-artifacts test
  checks each shipped entry against the contracts' build. An entry that
  fails makes the list invalid.
- The code check (`CheckCode`) compares the factory's, the verifier's and
  the helpers' on-chain code hashes with the entry, and requires the
  factory's code to contain the entry's account creation code. Activation
  and restore run it before anything is sent or scanned, and refuse with
  `codeMismatch`.
- A deprecated entry is never used to create or activate an account:
  activation, its quote and the suggested amount refuse with `deprecated`.
  An account of it that wasn't activated keeps whatever its address
  received, which only an activation under that entry could move. The
  rule (1.2): such an account stays listed, and the app never suggests
  removing it while its address holds a balance (the `deprecated` text
  says to keep it while it holds funds, and the removal view shows what the
  address holds); removing it is still allowed, and its phrase finds it
  again with its balance (§6.3). Moving such funds out, by an activation
  made only for that, is left to the release that first deprecates an
  entry; none can be deprecated in 1.2 (no entry ships but the dev
  chain's).
- An account the wallet made under one entry, never activated, that
  restore finds deployed under another (an older entry's factory) is
  taken at the deployed address (§6.3), and its record leaves the address
  shown since it was made, with whatever that address received. Keeping
  that address listed while it holds a balance needs two addresses per
  account index, which the account's identity (phrase, chain, branch,
  index) doesn't allow. It can't happen in 1.2, which ships one entry per
  chain; the release that ships a second entry for a chain keeps such an
  address listed while it holds a balance, or doesn't adopt the account
  while it does.
- Every shipped entry must match the contract artifacts pinned in the
  wallet (a test). The verifier's build is pinned too: the contracts'
  `test_BuildPinned` checks its runtime code hash (`0x4d8ec36c…5def`),
  because the vendored SLH-DSA code passes values between memory-safe
  blocks above the free-memory pointer, which another compiler or
  optimizer setting could break.

**Availability (1.2, D22).** The shipped list has no entry for mainnet or
testnet: the contracts are deployed only on the dev chain (chain ID 1337),
whose genesis places them and whose list the wallet builds from it. The
wallet reports whether the node's network has a listed entry that isn't
deprecated (`pqAvailable`). Where it hasn't, the app offers no
quantum-safe flow and recommends none, and making a phrase, creating,
restoring and activating refuse with `noDeployment`.

### 7.6 Incident response

`rotate` can change keys and verifier, but never the account's code. A bug in
the `PQAccount` contract itself therefore can't be patched in place. The plan:

- **Advisory channel.** The wallet checks a signed advisory feed, signed
  under the same threshold as updates (§14).
  - An advisory can **only** mark an existing deployment-list entry
    deprecated and say which action applies. It can't add an entry.
  - New entries arrive only in signed wallet releases. The wallet checks each
    entry's code hashes against the chain before using it.
  - Every move to a new account version needs the user's explicit
    confirmation, showing the destination entry.

  A stolen advisory key could therefore cause alarm, but never send funds to
  an attacker's contract.

- **"Move to a new account version".** The wallet derives the next free `i`
  under the new deployment-list entry and runs the full liveness check and
  dry run (§7.3) on it. It then signs one intent from the old account that
  moves every token balance and all LAX except the intent's own reserve to
  the new account. The UI makes this a single action.
  - The unused part of the reserve stays behind, about 40% of `maxRefund`.
  - A final sweep at a low price and a tight `maxRefund` moves most of the
    rest. A little dust always remains, because an intent can never spend
    its own reserve.
- **Protocol forks.** The account's constants assume Berlin's gas schedule:
  `POST_GAS`, the 50,000-gas payout call, `receive` fitting the 2,300 stipend,
  pre-London refunds, and calldata pricing in `baseGas`. **Every Parallax hard
  fork is checked against the deployed `PQAccount` before activation**, with
  the §13 gas tests run on the fork's rules. A fork that would break them
  either keeps the old pricing for existing accounts or is preceded by a new
  account version and a "move" advisory. `POST_GAS` keeps a margin of at
  least 50% over the measured figure for this reason.
- **No pause.** The account has no pause or freeze, by design: nobody could
  hold that power safely. If an exploitable bug in `execute` itself were
  found, moving to a new version would be a race against attackers, and users
  who are offline would lose it. Accepted (§11, D10). The project runs
  monitoring on deployed accounts so that it can raise an advisory
  immediately. It watches for:
  - `rotate` to a verifier not in the deployment list;
  - outflows from many accounts in the same block or few blocks;
  - `execute` transactions that don't match the account's own ABI, or that
    pass with malformed signatures in replays against a fresh verifier;
  - any `Executed` whose digest doesn't match the transaction's decoded
    intent.
- **Prepared in advance.** The move intent's calls are built and dry-run on
  every wallet release against the latest entry, so an incident needs no new
  code path.
- **Keep the immutable surface small.** Version 1 implements only what §7.1
  lists, and leaves out ERC-1271 (§7.1). Every function in the account is
  treated as funds-critical in the audit (§13).

## 8. Intent signing

### 8.1 EIP-712 domain

```
EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)
name = "Parallax PQ Account", version = "1",
chainId = block.chainid, verifyingContract = the account
```

The contract reads `block.chainid` at run time, never a constant.

### 8.2 Types

```
Call(address target,uint256 value,bytes data)
Execute(Call[] calls,uint256 nonce,uint256 deadline,uint256 callsGas,uint256 baseGas,uint256 maxGasPrice,uint256 maxRefund,uint256 relayerFee,address refundReceiver)
Rotate(uint256 nonce,address verifier,bytes32 pqKeyHash,address ecdsaSigner,uint256 keyGeneration)
```

- Per EIP-712, a type string includes the types it references, so
  `EXECUTE_TYPEHASH = keccak256("Execute(Call[] calls,uint256 nonce,uint256 deadline,uint256 callsGas,uint256 baseGas,uint256 maxGasPrice,uint256 maxRefund,uint256 relayerFee,address refundReceiver)Call(address target,uint256 value,bytes data)")`.
- `Call[]` is hashed as `keccak256` of the concatenated `hashStruct` of each
  call.
- `digest = keccak256(0x19 ‖ 0x01 ‖ domainSeparator ‖ hashStruct(Execute))`.
- Both legs sign this same `digest`.
- The wallet checks an intent's signed-field bounds (§15) and its chain ID
  before it signs (1.2).
- §13 checks every encoding against an independent EIP-712 implementation
  (for example ethers or viem).

### 8.3 Replay protection

Signatures can't be replayed across chains (`chainId`), across accounts
(`verifyingContract`), within an account (`nonce`), or after expiry
(`deadline`). An observer who copies a pending `execute` can only run exactly
what the user signed, and the payout still goes to `refundReceiver`.

The submitter does choose **when**, within the deadline, the intent runs.
Calls whose outcome depends on timing, such as DEX swaps, must carry their
own protection (minimum output, own deadline). The wallet keeps deadlines
short for such calls.

### 8.4 Gas, refunds and estimation

Every transaction on Parallax has to come from a plain secp256k1 account that
pays the gas up front; a contract can't start one. The PQ account therefore
**pays the fees back** inside the same transaction (§7.1, step 10).

**What the signed fields mean**

- **`baseGas`** covers what `execute` can't measure:
  - 21,000 intrinsic gas;
  - the transaction's calldata (16 per non-zero byte, 4 per zero byte);
  - a tail for the payout call and the events after the last `gasleft()`:
    15,000 when the payee is `tx.origin` (already warm), 25,000 for any other
    `refundReceiver` (cold access 2,600 and value transfer 9,000);
  - plus 25,000 when `refundReceiver` is an empty account. Sending value to
    one costs that much extra; `tx.origin` is never empty, because it has
    just paid for gas;
  - plus 50,000 when `refundReceiver` has code, which may use the payout
    call's whole gas allowance (§7.1, step 10).
- **Refund:** pays back what the submitter spent, at its own gas price, up to
  `maxGasPrice` and `maxRefund`. Pre-London gas refunds (§3) mean the
  submitter's real cost is a little lower. Accepted.
- **`relayerFee`:** a flat amount on top, which is what a third party earns
  for submitting. Zero when the wallet submits through its own gas key.
- **On PoW**, a miner who submits can set `tx.gasprice` to `maxGasPrice` and
  pay the fee to itself, so its gain is the whole payout. The signed caps
  (`maxGasPrice`, `maxRefund`, `relayerFee`) are what the user can lose, and
  the wallet keeps them close to the real price.

**How the wallet estimates** (normative order; there is no circularity):

1. `callsGas` = `eth_estimateGas` of `executeBatch(calls, reserve)` with
   `from` = the account, × 1.2. This works: `eth_call` and `eth_estimateGas`
   skip the sender checks for calls (`validation/state_transition.go:217-234`),
   and `onlySelf` passes because the caller is the account. For a cancel,
   `callsGas = 0`.
   - `reserve` comes from a first pass: estimate with `reserve = 0`, compute
     `G` and `maxRefund`, then estimate again with the real `reserve`. A batch
     that would dip into the reserve then fails here instead of on chain.
   - **"Send max"** sends `balance − maxRefund − relayerFee`, less what is
     already committed (1.2): the worst case of the intents still waiting
     (their calls and reserve) and the values of the queued payments, and
     the batch's own reserve and fee-reserve top-up, priced by the route
     the send will take (below).
2. Compute `G`:

   ```
   G = ceil(callsGas × 64 / 63) + 143,000        // gas check, CALL, POST_GAS kept back
     + VERIFY_GAS_BOUND + 3,000                  // PQ verifier, ecrecover
     + 60,000                                    // account logic, storage, events
     + 2,500·n + 4·(7·w + w² / 512)              // execute's own frame: n calls, w words
     + baseGas
   ```

   `baseGas` is computed from the exact calldata size, which is fixed in
   advance: signatures have fixed lengths. Every non-zero byte is counted at
   16 gas. `n` is the number of calls in the batch and `w` the 32-byte words
   of `executeBatch(calls, reserve)`'s ABI-encoded arguments.

   The batch term is the figure measured on the compiled account (1.2):
   `execute`'s own frame (hashing each call, copying the calls into
   `executeBatch`'s calldata, and the memory that takes) costs about 18 gas
   a word plus `w²/128`, and about 2,000 gas a call. 1.1's `4·(3w + w²/512)`
   undercounted it. The contracts' `test/MemoryTerm.t.sol` checks the bound
   from 1 to 300 calls and up to about 2 MB of call data (one call of
   2 MB, two of 500 kB, eight of 125 kB), and the wallet's `G` uses the
   same figures. The quadratic part is exactly the measured `w²/128`, so
   the whole margin is in the linear part: `28·w` allowed against about
   `18.4·w` spent; the tests require at least `9·w` of it for every batch
   above 1,000 words.

3. `price`, from the fee policy below.
4. `maxGasPrice` = 1.25 × `price`, at most a user-confirmed ceiling.
   `maxRefund = maxGasPrice × G`. The wallet refuses an intent whose
   `maxGasPrice × G` exceeds the node fee cap (§3).
   - **Not in this release (1.2, owner):** there is no user-confirmed
     ceiling; `maxGasPrice` is always 1.25 × the policy price (for a relay
     service, its quoted price when that is lower, §8.5).
5. Sign, and verify the signature locally (§5.1).
6. Before broadcasting, `eth_estimateGas` the fully signed `execute` from the
   submitting address. It must succeed, use no more than `G`, and return
   `success = true` from `eth_call`. Otherwise the wallet doesn't submit and
   shows the error.

**Fee policy** (D6, decided 2026-12-10). Real mainnet transactions are mined
at **1 gwei**, the miners' default minimum. The fee estimator's 66.26 gwei
equals, to the wei, what the dominant pool pays on its own payouts in its own
blocks, so it doesn't reflect what ordinary senders need. The wallet
therefore:

- uses `price` = the node's `eth_gasPrice` (1 gwei today);
- raises it only if transactions **from senders other than the block's
  miner** show otherwise: when at least 20 such transactions were mined in
  the last 144 blocks and their **25th-percentile** price is higher, that
  percentile is used;
- ignores `eth_estimateSmartFee` for PQ intents while its figure comes from
  miners' own transactions;
- shows the price and lets the user raise it ("Speed up" stays available up
  to `maxGasPrice`).

**Typical costs** (worst-case gas reserved; actual usage is lower):

| Action                                           | Gas reserved | At 1 gwei (mainnet) | At 66 gwei (comparison) |
| ------------------------------------------------ | ------------ | ------------------- | ----------------------- |
| One-call `execute`, verifier at the target bound | ≈ 1.44M      | ≈ 0.0014 LAX        | ≈ 0.095 LAX             |
| One-call `execute`, Everleaf-class verifier      | ≈ 1.9M       | ≈ 0.0019 LAX        | ≈ 0.125 LAX             |
| `rotate` (two verifications)                     | ≈ 2.7M       | ≈ 0.0027 LAX        | ≈ 0.18 LAX              |
| Deployment (`deployAndFund`), until measured     | ≈ 1.1–2.0M   | ≈ 0.0011–0.002 LAX  | ≈ 0.07–0.13 LAX         |
| A plain transfer, for comparison                 | 21,000       | ≈ 0.00002 LAX       | ≈ 0.0014 LAX            |

The refund pays for execution gas actually used, typically about 60% of what
is reserved. `baseGas` is paid in full whatever is used: its calldata part
prices every byte at 16 gas, and its tail allowances are flat. A miner who
bundles several intents into one transaction collects 21,000 intrinsic gas for
each, a bounded overpayment within `maxRefund`.

**Deployment cost.** Accounts can't be clones (§7.1), so every user pays for
deploying full bytecode: 200 gas per byte of runtime code, about 22,100 per
storage slot set (6 slots), and 32,000 for the creation. An account with EIP-712
hashing, the assembly batch, `rotate` and the token callbacks
is plausibly 4–8 KB, hence 0.9–1.8M gas. **Runtime code is budgeted at 8 KB
or less.** The real figure replaces this estimate once compiled.

**Wallet defaults:** `deadline` = now + 24 h for Route A and pinned relayers
(§8.5). An open intent's deadline must exceed the hand-off window (3
blocks) times the number of relayers tried, plus the relayers' 3-block
margin. As implemented (1.2) it is exactly that, at the 90th-percentile
block time, counted from the head block's time:

```
OpenDeadline(r) = r × 3 × 1,588 s + RelayerDeadlineMargin   // r = relay services set up, at least 1
RelayerDeadlineMargin = 3 × 1,588 s + 5 min                 // about 84 minutes
clamped to between 6 h and 24 h                             // 6 h for up to 3 services; about 12 h with 8
```

Calls that depend on timing get shorter deadlines (§8.3).

**Priced by route (1.2).** The quote, Send max, the max fee shown and the
queue's funds check use the route the send will take, picked by the same
test as the send (§8.5 strategy step 1). Route B is priced with the
tail for a payee other than `tx.origin` and the worst-case relay fee, 25%
of `maxRefund`, so the intent's reserve is `maxRefund + relayerFee`. The
max fee shown is that reserve and the estimate's 10% slack, rounded up,
which is also the most the send may sign (§8.8). When neither route can
send (the fee reserve can't, and no relay service is set up), the quote
says so.

### 8.5 Submitting: the gas key and relayers

The wallet uses two routes. Neither requires the user to fund anything outside
the PQ account once its fee reserve has its first funds (Bootstrap, below).

**Route A: the wallet's own gas key (default)**

- The account's gas key (`m/44'/60'/C'/1'/i'`, §6.2) submits the transaction
  through the user's own node. The intent is signed with
  `refundReceiver = gas key` and `relayerFee = 0`.
- **Float:** the gas key needs what one transaction costs up front,
  `F = maxGasPrice × G` of the largest intent it submits. For a one-call
  intent at 1.25 × 1 gwei that is about 0.0018 LAX.
- **Keeping the float level:** every refund puts back what was spent.
- **Top-up:** if the gas key's balance is below `F` but still covers the
  current intent's own up-front cost, the intent goes through Route A and
  carries a call `Call(gasKey, F − balance, "")`. If it can't cover even that,
  the intent goes through Route B carrying the same top-up call. Either way
  the protected account tops the gas key up itself; the user doesn't,
  except to fund a reserve the activation left unfunded (below).
- **Bootstrap:** the gas key is funded with `F` by the activation (§9.2): a
  plain 21,000-gas transfer from the paying account at the nonce after its
  `deployAndFund`, when a plain transaction is being sent anyway. The
  transfer is kept and followed like the activation itself. If it isn't
  sent (the node refuses it) or another transaction takes its nonce, the
  activation still succeeds and the reserve is marked unfunded. An empty
  gas key can't submit, so the account's first payment can then carry
  the top-up only through Route B; with no relay service set up (the
  default in 1.2) it can't send until the user funds the reserve from a
  standard account (§9.2). The user funds it only then, or when it holds
  less than one payment takes at the current price (`feeReserveLow`).
- **Risk:** the gas key's public key is exposed. Someone who breaks it can:
  - take up to `F`;
  - keep replacing the gas key's pending transactions, blocking Route A;
  - simply empty it between intents. Every top-up would refill it, so the
    loss could repeat up to `F` per intent.

  The account's funds are never at stake. **On any change to the gas key the
  wallet didn't make** (a nonce increase, a lower balance, or a replaced
  transaction), the wallet stops topping it up, switches that account to
  Route B, and warns the user.

  The wallet learns of its own changes from the chain, not just from local
  records: `Refunded` and `Executed` events and its pending-intent store.
  Opening the same owner phrase on two computers would otherwise look like a
  drain. Setup also recommends using one owner phrase on one computer at a
  time.

  **Drain rule as implemented (1.2).** The wallet watches the gas key's
  nonce, not its balance:
  - Gas-key nonces past every transaction the wallet signed for it count
    as its own when the chain shows them running the account's own
    `Executed` intents (another computer with the same phrase). It checks
    up to 64 such nonces, among the account's newest 512 `Executed`
    events, and remembers the nonces it accepted.
  - Otherwise the account is marked drained, with a reason: `takenOver`
    when a payment's gas-key nonce was used by a transaction not signed
    here, `unexpected` when gas-key transactions ran nothing of the
    account's. A payment taken over is signed again through relay services
    only, the account being drained; with none set up it waits, and lapses
    at its deadline as not made (§8.7, §8.9). Only a payment whose gas-key
    nonce went to a transaction of the wallet's own that ran nothing (it
    reverted, a speed-up's replaced one among them) is signed again from
    the gas key's next nonce, while the reserve can pay it.
  - A drained account gets no top-ups and sends through Route B. The app
    shows the drain, and the user can clear it ("trust the fee reserve
    again"), which accepts the gas-key nonces up to then.
  - A Route A transaction a speed-up replaced is still the wallet's own:
    if it is mined and reverts, that isn't taken for a drain.

- **Zero-float option:** a setting turns Route A off, so the gas key holds
  nothing and every intent uses Route B. **Not in this release (1.2,
  owner):** every account keeps a fee reserve; the only way off Route A is
  a drain (above).

**Route B: relayers**

Anyone can submit any signed intent and is paid back by the account. A
relayer is trusted with nothing:

| What a relayer can do                                             | What it can't do                                  |
| ----------------------------------------------------------------- | ------------------------------------------------- |
| Decline or delay submission                                       | Change the calls, amounts or recipients           |
| Choose when, within the deadline, to submit                       | Collect more than the signed payout               |
| Learn which account is spending, and the IP the request came from | Replay the intent; the nonce is used exactly once |

The wallet reaches relayers over Tor when Tor is on, to hide the IP. As
implemented (1.2), each (relay service, account) pair gets its own circuit,
so a service can't link the user's accounts by circuit; status queries
aren't staggered, so their timing still can. Accepted.

**Relayer API, version 1** (HTTPS or onion, JSON):

| Endpoint                  | Request                                    | Response                                                   |
| ------------------------- | ------------------------------------------ | ---------------------------------------------------------- |
| `POST /v1/quote`          | `{chainId, account, gasReserved}`          | `{relayer, gasPrice, relayerFee, validUntil, signature}`   |
| `POST /v1/submit`         | `{chainId, to, data}` (`to` = the account) | `{txHash}`                                                 |
| `GET /v1/status/{txHash}` | —                                          | `{state: pending\|mined\|dropped, blockNumber?, success?}` |

- A quote is signed by the relayer's address: an EIP-191 personal signature
  over `keccak256(abi.encode(chainId, account, gasReserved, gasPrice,
relayerFee, validUntil))`. It commits the relayer to
  submitting an intent that matches it within `validUntil`.
- (1.1 said a relayer that takes a quoted intent and doesn't submit it goes
  down the wallet's preference order. As implemented, services are tried in
  the order the user set; one that fails is waited out instead, below.)

**Wire format (normative, 1.2).** What the wallet (`backend/pq/relayer.go`)
sends and accepts, and what the reference relayer
(the `parallax-pq-relayer` repository) serves. A third-party service that follows
it is used like the reference one.

- **Transport.** The service is named by a base URL: `https`, or `http` only
  to a `.onion` host or to this computer (`localhost`, `127.0.0.1`, `::1`);
  no user info, query (a bare `?` included) or fragment, no trailing dot
  on the host, and no port 0 or above 65535. The host is taken in lower
  case and the port without leading zeros or the scheme's own (443 for
  `https`, 80 for `http`), so one service written in two cases or with
  and without its port is one, and a trailing `/` is dropped. Paths are
  appended to it. The wallet never follows a redirect: a 3xx answer is a
  failure, not a definite refusal. When Tor is on, each (service, account)
  pair gets its own Tor circuit; an onion service is skipped while Tor is
  off, checked again on each request, so an onion name never reaches the
  system's resolver, even when Tor is turned off while a client made
  earlier is in use. A service on this computer is reached directly,
  also while Tor is on (Tor's exit can't reach it), and only at a
  loopback address. Requests time out after 30 s (a status query after
  10 s). The user sets at most 8 services.
- **Bodies.** UTF-8 JSON, one object, `Content-Type: application/json` on
  requests. Answers are read up to 64 KiB; a longer one is a failure. The
  wallet ignores fields it doesn't know in an answer. The reference
  relayer refuses unknown fields and trailing data in a request, and reads
  at most 4 KiB of a quote request and 192 KiB of a submit.
- **Encodings** (Ethereum JSON-RPC conventions):
  - _quantity_: a `0x`-prefixed hex string with no leading zeros (`"0x0"`
    for zero). `chainId` (the chain ID), `gasReserved` (gas),
    `gasPrice` and `relayerFee` (wei), `validUntil` (Unix seconds) and
    `blockNumber` are quantities.
  - _address_: `0x` and 40 hex digits; any case is accepted, the reference
    relayer answers in lower case.
  - _data_: `0x` and an even number of hex digits (`data`, `signature`).
  - _hash_: `0x` and 64 hex digits (`txHash`, and the path of a status
    query).
- **HTTP status.** `200` with the body below is success. A `4xx` is a
  definite refusal: the service took nothing. Anything else (no answer, a
  timeout, a `5xx`, a body that doesn't decode) is not definite; after a
  submit the service may hold the intent (§8.5 strategy step 3). Error
  bodies are plain text. The reference relayer answers `400` to a
  malformed request, `403` to an account that isn't genuine (rule 1),
  `422` to an intent it refuses under rules 2–6, `429` when rate-limited,
  `404` to a status query for a hash it didn't send, and `503` when busy,
  out of funds or without its node.

`POST /v1/quote`

- Request: `chainId`, `account` (the PQ account), `gasReserved`: the `G`
  (§8.4) of the intent the wallet means to sign for this service, priced
  for a payee other than `tx.origin` before it knows the service's address.
- Answer: `relayer` (the address that will submit and be paid), `gasPrice`,
  `relayerFee`, `validUntil`, `signature`.
- `signature` is 65 bytes `r ‖ s ‖ v`, `v` 27 or 28 (the wallet also takes
  0 or 1), a secp256k1 signature by `relayer` over

  ```
  quoteHash = keccak256(abi.encode(uint256 chainId, address account, uint256 gasReserved,
                                   uint256 gasPrice, uint256 relayerFee, uint256 validUntil))
  signed    = keccak256("\x19Ethereum Signed Message:\n32" ‖ quoteHash)
  ```

  with `chainId`, `account` and `gasReserved` taken from the **request**,
  each field ABI-encoded as one 32-byte word.

- The wallet accepts a quote only if: it decodes; `gasPrice > 0` and
  `relayerFee ≥ 0`; the signature recovers `relayer`; `validUntil` is more
  than 30 s ahead of the wallet's clock; `gasPrice` is at most 1.25 × the
  policy price (§8.4); `relayerFee` is at most 25% of the resulting
  `maxRefund`; the account can pay the payments, `maxRefund`, the fee and
  any fee-reserve top-up; and the intent's reserve is within what the user
  reviewed (§8.8). It then signs the intent with `refundReceiver =
relayer`, `maxGasPrice = gasPrice` and the quoted `relayerFee`, with a
  24-hour deadline, and submits it to the same service. Otherwise the
  service is skipped for the next one; there is no asking the user (1.2,
  D8).
- What a quote commits the reference relayer to: until `validUntil` it
  accepts a pinned intent for that account whose `relayerFee` is at least
  the smallest fee among its live quotes for that account with
  `gasReserved` at or above the intent's `G` (or its fee at the current
  price when none is live). Its fee is 10% of `gasReserved × gasPrice`
  and its price 10% above the node's, by default.

`POST /v1/submit`

- Request: `chainId`, `to` (the account) and `data`: the complete calldata
  of `execute(...)`, selector included, in its canonical ABI encoding
  (rule 2), with the 7,856-byte SLH-DSA signature and the 65-byte ECDSA
  signature, or an empty one when the account's ECDSA leg is off. A
  pinned intent pays `refundReceiver = relayer`; an open one pays
  `refundReceiver = 0` (whoever submits).
- Answer: `txHash`, non-zero: the transaction the service sent (the same
  hash again for the same intent).
- The wallet keeps the signed variant **before** it submits. If the node
  knows `txHash`, the transaction must be sent to the account, carry
  exactly `data` as its input, and have a gas limit of at least `G`;
  otherwise the service has failed for sure (strategy step 3). A hash the
  node doesn't know proves nothing yet.

`GET /v1/status/{txHash}`

- Answer: `state`, one of `"pending"`, `"mined"`, `"dropped"`; when mined,
  `blockNumber` and `success` (the intent's `Executed.success`). Any other
  `state` is a failure. The wallet acts only on `"dropped"`; whether an
  intent ran it reads from the chain's `Executed` event.

**Worked quote** (checkable with `pq.VerifyQuote`). Relayer key
`0x4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318`
(address `0x2c7536e3605d9c16a7a3d7b1898e529396a65c23`), chain 2110, an
account at `0x1111…1111`, `G` = 1,500,000 gas, a price of 1.1 gwei (a node
price of 1 gwei plus the reference relayer's 10% markup), its default fee
of 10% of `G × price` = 0.000165 LAX, valid until 2026-12-14 00:00:00 UTC:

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

With a policy price of 1 gwei, the wallet takes it: 1.1 gwei ≤ 1.25 gwei,
and the fee is about 10% of `maxRefund` (1.1 gwei × the signed intent's `G`),
within 25%.

**Rules for relayers** (normative, so that relaying stays safe for them):

1. **Check the account is genuine.**
   - `EXTCODEHASH(to)` must equal a listed `PQAccount` runtime code hash, and
     `signer().verifier` must be a listed verifier (§7.5).
   - Code-hash matching alone isn't enough. An attacker can deploy a genuine
     account whose verifier passes in `eth_call` but reverts or burns gas in
     the real block. It can do this by reading `block.coinbase`, the block
     number, or state it changes just before.
   - Listed verifiers are immutable and have no storage, so they behave the
     same in simulation as on chain.
2. **Simulate.**
   - `eth_call` from the relayer's own address at its gas price, against the
     latest block, returns `(success, payout)` (§7.1).
   - `eth_estimateGas` gives the gas.
   - Submit only if `payout` is at least the gas cost plus the quoted fee.
     The gas cost is what the transaction is charged, not `eth_estimateGas`
     times the price: the estimate includes the `callsGas × 64/63` and
     `POST_GAS` headroom that `execute` checks for but doesn't spend, so it
     sits above every honest refund. It is the gas `execute` measured
     (`payout − relayerFee`, divided by the price, less `baseGas`), plus the
     intrinsic and calldata gas of the exact bytes sent, plus the payout's
     tail (§8.4). When the refund reaches `maxRefund`, the cost is taken as
     the estimate times the price, which must fit under `maxRefund`.
   - The calldata sent must be exactly the canonical ABI encoding of the
     decoded intent and its signatures. Extra or non-canonical bytes cost
     calldata gas that `baseGas` doesn't cover and the refund never pays.
   - The batch can't push the payout below what simulation showed: `execute`
     reserves it (§7.1, steps 4 and 9).
3. **Submit directly to the account,** never through a multicall contract.
   The wallet's history decodes intents from the transaction input (§10.2).
   - `gasLimit` = the intent's own `G` (§8.4), not just the simulated gas.
     `G` isn't a signed field; relayers take it as `G = maxRefund / maxGasPrice`
     (`maxGasPrice` is never 0, §7.1 step 3),
     which is how the wallet sets `maxRefund` (§8.4, step 4).
     A batch can use more gas in the real block than in simulation, up to
     `callsGas`.
   - Rebroadcast until mined or `deadline` passes.
4. **Never ask the wallet to re-sign.** If the price moves above
   `maxGasPrice`, drop the intent and report `dropped`.
5. **Refuse intents close to their deadline.** If `deadline` is less than
   3 blocks, at the 90th-percentile block time (about 80 minutes today,
   1,588 s per block), plus the 5-minute future-timestamp allowance away
   from now, decline. Otherwise a successful
   simulation can still revert with `Expired()` in the real block.
6. **Limit what one account can cost you.** Even with rules 1–3, an
   account's owner can make a relayer lose money. It front-runs the relayer's
   transaction with another intent using the same nonce, and the relayer's
   transaction then reverts at the nonce check (step 3). That loses about the
   intrinsic gas plus calldata, roughly 150k gas. No contract change can
   prevent this. Relayers rate-limit by account and stop serving accounts
   that do it repeatedly.

**Wallet strategy** (designed so honest users never cause same-nonce races):

1. If Route A is on and the gas key holds at least this intent's up-front
   cost (`maxGasPrice × G`), use it.
2. Otherwise, get quotes from the configured relayers in order. Sign the intent
   with `refundReceiver` = the quoting relayer's address, its `relayerFee`,
   and `maxGasPrice = min(quote.gasPrice, 1.25 × the policy price)` (§8.4),
   then submit to it. A relayer quoting above that cap is skipped, so it
   can't charge more than the policy allows. Pinning the receiver means a front-runner
   who copies the transaction pays the gas but the payout still goes to the
   chosen relayer, so copying gains nothing.
3. **Hand off only on a definite failure:** the relayer reports `dropped`,
   its quote's `validUntil` passes without a transaction hash, or 3 blocks
   pass with neither the transaction mined nor its hash known to the
   wallet's node.
   - A relayer may send transactions straight to a pool, so not seeing them
     in the wallet's own mempool within seconds doesn't mean they weren't
     submitted.
   - Only then sign a new intent **with the same nonce** for the next
     relayer. Re-signing is safe because SLH-DSA is stateless, and two
     intents with the same nonce can't both execute.
4. **Open intent:** if every relayer fails, sign with `refundReceiver = 0`
   (pay whoever submits) and a 6-hour deadline, and offer it to **one**
   relayer at a time, in order. Handing it to every relayer at once would
   guarantee that all but one lose a race. Open intents mostly end up with
   miners, who can include them without racing anyone.

**As implemented (1.2):**

- **Step 1.** Route A is used when the account isn't drained and the gas
  key holds `price × G`, the price the gas key submits at, not
  `maxGasPrice × G`. More payments go through the fee reserve that way; a
  speed-up the gas key then can't pay isn't offered (§8.9).
- **Step 2.** A service whose quote fails, is past or within 30 s of
  `validUntil`, is priced above the cap, asks a fee above 25% of
  `maxRefund`, or asks a fee the account can't keep in reserve beside the
  payment, is skipped for the next. A fee above 25% is never put to the
  user (D8, not in this release). A service above what the user reviewed
  is skipped too (§8.8).
- **Step 3, definite failure.** Only a `4xx` answer to a submit is a
  definite refusal. The variant is still kept, marked refused and without
  its signed bytes, so that if the service runs it anyway the chain's
  digest still matches it and nothing it paid is paid again. A timeout,
  no answer, a `5xx`, a `3xx`, an answer that doesn't decode, or a named
  transaction that isn't the payment's leaves the variant kept and live,
  and the nonce waits for it. A kept variant is handed on when:
  - the service reports `dropped`;
  - its named transaction is in a block and the account's nonce there is
    still at or below the intent's (it reverted, for example with too
    little gas, and nothing will run it again);
  - the node knows a transaction by that hash that isn't the payment
    (another target or input, or a gas limit below `G`);
  - it has no transaction hash and `min(signed + 30 min, the quote's
validUntil)` has passed (a quote's `validUntil` is clamped to now + 30
    min when kept; an open intent has none, so 30 min applies);
  - or 3 blocks passed with its transaction neither mined nor known, or
    known and waiting where it won't run: at a gas price below the policy
    price (§8.4) as it was handed over (kept with it; a price that rose
    since is no fault of the service's, and doesn't hand an honest one
    on), or behind a nonce of its sender's not yet used (a gap, or the
    sender's own transaction that doesn't run), or, whatever it is, 12
    blocks after it was handed over. A service could otherwise name the
    exact transaction where no block takes it and hold the payment until
    its deadline.
- **Step 4.** The open intent's deadline is `OpenDeadline` (§8.4), its fee
  10% of `maxRefund`. It is offered to one service at a time; handed on, the
  same signed intent goes round every other service in turn, from the next
  one, and is never signed again.
- **Waiting out failing services.** The background engine remembers, per
  account nonce and service (pinned and open intents apart), a service
  that fails to quote, quotes outside the caps, or refuses or fails a
  submit. It asks it again for that nonce after 1 minute, doubling up to
  30 minutes, and signs no open intent while every service is waiting. A
  success clears it. Payments, cancels and speed-ups the user asks for try
  every service. This memory is in memory only; a restart asks every
  service again.
- **Nothing taken.** A payment the user asked for that no service takes
  fails with `noRelayerNow`, a cancel with `noRelayerCancel` (the payment
  it was for still waits): nothing was sent. What was signed stays kept
  only as refused (step 3), out of the payment's way, so a service that
  runs it all the same is still recognised. Only the engine's hand-off of
  a payment it already holds keeps it live and tries again (`noRelayer`).
  Once the account's nonce is past such a nonce, and the engine (every 15
  seconds) hasn't seen what used it, a payment the user asks for is
  neither signed nor queued (`refusedMayHaveRun`): told nothing was sent,
  the user may be sending the same payment again, which queued behind the
  one that ran would be paid twice. Once the engine has looked, the
  payment shows as made, or not. Before the nonce is used, a payment the
  user asks for is signed at that same nonce, so only one of the two can
  run; but while another payment of the wallet's waits there (signed
  after the refusal), or is in a block there that isn't final, which a
  reorganisation can take away, one is neither queued behind it nor
  signed past it (`refusedMayHaveRun`) until that nonce's block is
  final: should the refused one run there, the same payment would go out
  again. Nor are the queued payments the refused one carries sent past
  it meanwhile: they wait in the queue, and go once that block is final.
  The review says so beforehand (`PQQuote.refusedMayRun`). Refused and
  live variants are compared payment by payment, each counted, the fee
  reserve's top-up aside: a refused variant holds back only a payment
  that no live variant at its nonce, nor the one that ran there, makes as
  many times. So a refused hand-off of a payment still waiting with
  another service, or a refused variant whose payments a live one makes
  among others, holds nothing back, and nor does a refused cancel, which
  pays nothing.
- **May be out.** A payment, cancel or speed-up the user asked for that was
  kept and then cut off as it went out (the wallet locked, its time ran
  out, a service didn't answer a submit) may be out. It isn't reported as
  a failure, which would invite sending it again: it returns as sent,
  marked unsure, with no transaction hash, shows as waiting for its
  block, and the engine follows it (and sends a Route A one again). Its
  time (2 minutes for a payment or a cancel, the restore's cancel among
  them, 1 minute for a speed-up) starts once it has the accounts to
  itself, not while it waits for an engine pass. An activation, or a
  funding of the fee reserve, has 30 s at the node once kept, its own
  time, which a lock doesn't cut short (§9.2).

**Who runs relayers:**

- The Parallax project runs a reference relayer (open source, Go) on clearnet
  and onion.
- Mining pools are encouraged to run one: they can include the transactions
  in their own blocks and collect both the gas and the payout.
- Users can add their own relayer URLs in settings.
- **1.2:** no relay service ships as a default, as none exists yet to ship
  (D7). With none set up, an account whose fee reserve can't send can't
  pay, and the app points to Settings › General › Relay services.

**Relayer economics.** A relayer earns `relayerFee`. It can lose a race in
two honest cases:

- a user cancels (§8.6);
- the wallet hands off after a definite failure that turns out not to be one
  (step 3).

The wallet keeps these rare by handing off only on a definite failure and by
using cancel sparingly. Rule 6 bounds what a malicious account can cost a
relayer. The default fee cap (§11, D8) must cover expected race losses,
including cancels, and is set after testnet measurement.

**When secp256k1 is broken, relayers can be blocked too.** Every relayer
submits from a plain account. Someone who can derive that account's key from
its first broadcast can keep replacing its pending transactions, just as with
the gas key. In that world intents reach the chain reliably only when a miner
includes them directly, without a public broadcast. The reference relayer
can use **private submission** to a pool if one ever offers it; version 1
doesn't pursue this (§11, D9). Funds are never at risk this way, only the
ability to spend.

### 8.6 Cancelling a signed intent

Until it is mined, a signed intent can be cancelled. The wallet signs an
**empty batch** (`calls = []`, `callsGas = 0`) with the same nonce and
submits it through either route. Whichever is mined first uses the nonce; the
other reverts with `BadNonce()`. An empty batch skips the batch call and
records `success = true` (§7.1, step 9).

- **Cancelling is best-effort.** If whoever holds the original intent gets
  it mined first, the cancel fails instead. The wallet says so.
- The cancel costs one verification (§8.4).
- The UI offers "cancel" on every pending intent, and especially on open
  intents, which a relayer may hold until their deadline.
- A cancel is final only under the finality rule in §8.7.
- **Priced before it is sent (1.2).** The wallet can price a cancel without
  signing anything, by the same route the cancel would take: a
  replacement of the gas key's transaction at a bumped price, a race from
  the gas key's next nonce, or a relay service at the worst-case 25% fee.
  It reports the most it can cost, the typical cost, whether it goes
  through a relay service, whether there is no route at all, and whether
  the account can pay it beside what its other waiting payments may still
  take. A cancel carries no calls, so it never tops up the fee reserve.
  The most it can cost is shown with the estimate's 10% slack, and the
  cancel is bound to it as a payment is (§8.8): a replacement or race from
  the gas key that would cost more isn't sent, a relay service asking more
  is skipped, and the cancel fails with `priceChanged`, to be priced
  again. When no relay service takes it, it fails with `noRelayerCancel`:
  nothing was sent, and the payment still waits for its block.

### 8.7 Finality and reorganisations

One pool mined 77.6% of the last 1,008 mainnet blocks (`mining_stats`,
2026-12-09), and the status page grades decentralisation "critical". A miner
with that share can reorganise recent blocks at will. Waiting a fixed number
of confirmations can't protect against it, only make it slower and more
visible. The wallet's rules:

- **Confirmation depth `N`** before it treats anything as final. 1.1 fixed
  `N = 12` blocks (about two hours). **As of 1.2 `N` is the user's setting**
  ("Confirmations needed", Settings; D20): 3 blocks (about 30 minutes) by
  default, any whole number from 1 to 100, with no floor of the wallet's
  own beneath it. `N` deep means the block and `N − 1` above it. The
  wallet waits until `N` deep before it treats as final:
  - a nonce as used, which also makes every other signed variant of that
    nonce dead;
  - a cancel as successful;
  - an intent as expired: the **median time past** (MTP) of the head, the
    median of the last 11 timestamps, must be greater than `deadline`, and
    that head must be `N` blocks deep.
    - Parallax only requires a block's timestamp to exceed the MTP and to be
      at most 5 minutes in the future (`kernel/xhash/consensus.go:182-187`).
      Timestamps can therefore go **backwards**, and a block after one past
      the deadline can run the intent again.
    - Every later block must have a timestamp above the MTP, which is above
      the deadline. Only that makes an intent permanently dead.
    - A miner with most of the hashrate can hold the MTP back on purpose, so
      expiry is slow, never wrong;
  - an incoming payment, and an activation, as received.
- **No conflicting re-send before finality.** Whenever a nonce has signed
  variants with different calls (a cancel, a hand-off, a merge under §8.8),
  no intent at a later nonce may contain any call from a variant that didn't
  win, until the winner is `N` deep. Queued sends wait until then. In
  particular, after a cancel, the wallet
  doesn't let the user send a different payment to replace the cancelled one
  until the cancel is `N` deep. Otherwise a reorganisation could include the
  original at nonce `n` and the replacement at `n + 1`, and both would be
  paid. A variant every relay service refused counts here as one that
  didn't win (as of 1.2): a service may run it all the same (§8.5,
  "Nothing taken"). While its record is in a block another variant took
  that isn't `N` deep yet, the queued payments the refused variant
  carried stay in the queue, shown as queued, and aren't signed at a
  later nonce; they go once the winner is `N` deep. Should a
  reorganisation leave nonce `n` waiting again, they stay queued while it
  waits, and go at `n` if it expires, or past it once the payment there
  is `N` deep. A payment the user asks
  for meanwhile is refused (`refusedMayHaveRun`) rather than signed past
  it, and the review says so beforehand, unless what the refused variant
  pays is made, as many times, by a live variant or by the winner; a
  refused cancel, which pays nothing, holds nothing back.
- **Watch every variant.** The pending-intent store (§10.4) keeps every
  signed variant of a nonce until one of them is `N` deep. It alerts the
  user if a reorganisation replaces the one that had been mined.
- **The UI says "pending finality"** until `N` confirmations.
- **Censorship.** The same miner can refuse PQ intents, which are easy to
  recognise. The wallet can't prevent that: §2.2 lists it, and launch
  criteria (§13) include miner concentration.
- **Spending funds that aren't final.** The account's on-chain balance is
  spendable at once; the UI shows incoming funds as "Arriving" until `N`
  deep. If a reorganisation removes funds a payment relied on, the batch
  fails (`ReserveSpent()` or a failed call) and the payout is still made.
- `N` is the user's setting (above, §15). Its default is revisited as
  mining decentralises.

**What these rules rely on, and the risk left at a low `N` (1.2).** Every
safety argument in this section holds against reorganisations **shallower
than `N` blocks**, and only those:

- _No conflicting re-send._ A payment queued behind a cancel (or behind any
  nonce whose variants differ) goes out only once the winner is `N` deep.
  A reorganisation that replaces `N` or more blocks can still put the
  original at `n` and the queued payment at `n + 1`, and both are paid.
- _Cancels and restore._ A cancel counts as successful, and a restored
  account may send again, once the cancel is `N` deep; a deeper
  reorganisation can still let the cancelled intent, or one the other
  computer signed, run.
- _Expiry._ An intent counts as expired by the median time past of the
  block `N` deep; a deeper reorganisation can bring back a chain where it
  hadn't expired.
- _Finality is not re-checked._ A record marked final, or expired, is
  never read again from the chain. A reorganisation deeper than `N` that
  changes its outcome goes unnoticed: the wallet keeps showing what it
  showed, for example "Cancelled" for a payment that ran.

With `N = 1` a cancel is final in its own block: a reorganisation of a
single block, which a pool with most of the hashrate (§2.2) can make at
will, is enough to pay a recipient twice in the case above. The default of
3 needs a reorganisation of 3 blocks; the user can raise it to 100. The
settings text says that more confirmations are safer against recent blocks
being replaced. The reference relayer follows its own transactions to 12
blocks, independently of the wallet's setting. Accepted by the owner
(D20), and listed with the residual risks (D10).

**Records (1.2).**

- **A nonce won by an intent not signed here.** When the `Executed` digest
  at a nonce matches none of the variants the wallet signed for it
  (refused ones included), the record is marked as executed by an intent
  not signed here. It still becomes mined and final, but it is shown with
  its calls as **not paid**. The wallet doesn't queue them again on its
  own; the user may send them again. A reorganisation clears the mark.
- **Payments not made.** A record shows, for the user to send again,
  the payments it signed that weren't made and never will be: all of an
  expired record's, unless it was being cancelled, and, once a variant of
  the wallet's own that pays is `N` deep, those only the nonce's other
  variants carried (a payment signed at a nonce that a refused variant,
  run anyway, then won). Their queue entries no longer count as sent:
  one the account's file still lists (its save was lost) waits in the
  queue again instead, and isn't shown as not made, nor is it once a
  later record has paid it from there. Everything the winner carried
  counts as paid, under whichever queue entry: the same payment, sent
  again at the nonce of a refused one that then ran, isn't shown as not
  made. The app is told once, as a notification,
  as payments are found not made, with why: the record expired
  (`expired`), or a variant of its own that pays became final without
  them (`replaced`). It is told from what the engine has just kept, so
  the wallet locking meanwhile doesn't lose it. A cancelled payment that
  expires is what the user asked for: no notification. In the app, each
  payment not made is a row on the account's Overview, as a foreign
  record's is ("A payment of X LAX wasn't made": it expired, or another
  version of the payment went out without it), with Send again
  (prefilled; put away once the same amount goes to the same address
  from that account) and Done to put it away. Each is put away by its
  record and an ID of its own (`PQCallView.id`: what it pays and which
  copy of that it is), which stays the same as other payments come off
  the list; the notification opens that Overview.
- **One open record per nonce.** A nonce has at most one record that
  isn't expired. A record expires while its nonce is still unused on
  chain, so the nonce can be signed for again: a payment, a cancel or a
  restore's cancel at that nonce starts a **new** record beside the
  expired one, which stays as it ended, for history. A final record still
  refuses anything more at its nonce.

### 8.8 One intent at a time

Nonces are sequential, and relayers simulate against the latest block
(§8.5, rule 2), so intent `n + 1` fails simulation while `n` is pending. Each
account therefore has **one intent in flight** at a time, about one per
block: 685 s on average, about 1,600 s at the 90th percentile.

- **Batching.** Sends the user queues while an intent is pending are merged
  into the next intent's batch. The wallet may instead replace the pending
  one with a same-nonce intent containing both. In that case, if the
  original wins, the queued sends wait until it is `N` deep before going into
  a later intent (§8.7), so a reorganisation can never pay them twice.
- **The UI shows the queue,** and explains that a stuck intent holds up the
  account until it is mined, cancelled (§8.6) or expires.
- High-volume users, such as pools paying out from a PQ account, batch their
  payouts into one intent.

**As implemented (1.2):**

- **Merging.** A payment asked for while an intent waits is queued, never
  merged into the waiting nonce; queued payments go out together in the
  next intent. A payment asked for while a cancel waits is queued too, not
  refused. Only a restored account's wait (§6.3) refuses a payment.
- **Cap.** At most 32 payments wait in an account's queue
  (`queueFull`), and one intent carries at most 32 of them, oldest first.
- **Moving a payment out of the queue is idempotent.** Each signed variant
  records which queued payments it pays, in the pending-intent store,
  before it is broadcast. A queued payment that a kept variant carries
  counts as sent, whatever the account's own file still says after a
  crash, a lock or a save that failed: it can't be taken off the queue and
  is never signed again. A variant is kept only if every payment it
  carries is still queued at that moment, so one taken off the queue while
  it was being signed is never sent; the queue tries again on the next
  pass.
- **Unsettled nonces.** The queue is never signed at nonce `n` while a kept
  intent below `n` is still unaccounted for (pending). A payment asked for
  then is queued.
- **Funds.** A payment is checked against what the account can pay before
  it is queued, counting what the waiting intents may still take and the
  payments queued before it (§8.4). Queued payments the account can't pay
  beside those before them stay queued and are marked as such; later ones
  that fit go out.
- **Bound to the review.** A payment carries the max fee the user reviewed,
  and a queued payment keeps it. The review shows the intent's reserve
  (`maxRefund + relayerFee`) and 10% (the estimate's slack), rounded up,
  as the most it can cost, and that is the bound: an intent whose reserve
  is above it isn't signed: "the fee went up, review again"
  (`priceChanged`); a queued batch over it is marked so and waits. A
  cancel is bound to its own review the same way.
- **Queued payments that can't go.** One that would fail now (its
  recipient refuses it, at any amount or at its own) is marked `wouldFail`
  and waits while the others go, and isn't priced into later reviews; so
  is, oldest first, each that makes the batch fail beside those kept
  before it (a recipient that refuses a second payment), all found in one
  look of at most two tries a payment; and, when not even that can be
  found, the whole batch. When the payments as they are fail, those the
  balance couldn't hold beside them are each tried at their amounts too,
  and each that fails alone is marked in the same round. A send drops
  what fails in at most 4 such rounds; the last still simulates what it
  picked, sends what of it runs, and marks only what fails, those it
  couldn't afford waiting for funds; nothing is marked without its batch
  simulated.
  What the node can't answer (no connection, state it can't read, its
  time up) isn't a payment failing: nothing is marked, and the next look
  tries again. A queue that neither the fee reserve nor a relay service
  can send is marked `noRoute`, and no payment is queued behind a waiting
  one while that's so. The fee
  reserve's top-up isn't bound: it is the user's own money moved to their
  own fee reserve, at most `F`. An activation is bound to its reviewed
  total (amount, fees and float) with no slack (§9.2).

### 8.9 Cancel and speed-up on Route A

On Route A the gas key's own transaction is what's pending.

- A **speed-up** replaces that transaction at the **same account nonce of the
  gas key**, with at least the pool's price bump (10%), up to the intent's
  `maxGasPrice`.
- A **cancel** (§8.6) is likewise sent from the gas key at that same nonce,
  replacing the pending transaction. A cancel at the next nonce would just
  queue behind the stuck one and never win.
- If the replacement can't be accepted (the price bump would exceed the
  intent's cap, or the gas key can't cover it), the cancel goes out through
  Route B instead.

**As implemented (1.2):**

- The bump is the node's configured transaction-pool price bump
  (`--txpool.pricebump`), not a fixed 10%, for the speed-up, the cancel and
  whether a speed-up is offered.
- A cancel whose replacement the node refuses falls back to the relay
  services when any are set up.
- A speed-up applies only when the newest live variant of the nonce is the
  gas key's own transaction; it is never sent over a newer relayed
  variant, such as a cancel through a relay service.
- No speed-up is offered once another transaction has taken the payment's
  gas-key nonce, or when the gas key can't pay the bumped price
  (`bumpReserve`). Such a payment is signed again by the background
  engine (`gasNonceTaken`), unless every variant's deadline is already
  behind the head block's time; then it lapses and expires (§8.7), shown
  as not made (`gasNonceLapsed`). When another's transaction took the
  nonce, the fee reserve counts as drained (§8.5), so the payment can go
  again only through a relay service; with none set up the speed-up says
  so (`gasNonceNoRoute`), and the payment waits for one until it lapses.

### 8.10 Sending to exchanges (outbox)

> **Dropped from version 1** (owner, 2026-12-14; §11, D16). A payment to an
> exchange is a payment like any other: there is no "sending to an
> exchange" switch, no outbox branch and no shipped exchange list. The
> outbox path stays reserved (§15). Kept here as a record of the design.

Exchanges often don't credit native coins sent **from** a contract account:
they don't watch the internal transfer a contract makes, so the coins reach
the exchange's deposit address but aren't credited (Ambire, 3 Nov 2026).

- **When it applies.** The recipient is a known exchange deposit address
  (from a list shipped with the wallet), or the user says on the Send screen
  that the recipient is an exchange.
- **How.** The payment goes through a one-time plain **outbox** address at
  `m/44'/60'/C'/5'/i'/k'` (hardened, its own branch; `k` counts outboxes):
  1. The intent's batch sends the outbox exactly the amount plus the gas for
     one plain transfer.
  2. Once that is mined, the outbox sends the amount to the exchange with a
     plain transaction, which exchanges credit normally.
- **Exposure.** The outbox key is revealed only by its one forwarding
  transaction, which is in the mempool for about a block. It holds the
  amount only between the two transactions, then nothing. Accepted, and
  stated in the UI.
- **Signing.** The forward is signed by the same background signer rules as
  sweeps (§10.4): it may only pay the exchange address recorded with that
  outbox.
- **Restore** scans the outbox branch with a gap of 20, like deposits (§6.3,
  step 4), and offers to finish or return any outbox holding funds.
- **Otherwise** (an unknown recipient the user doesn't mark as an exchange),
  the wallet sends directly. After any direct send to an address later found
  to be an exchange, it offers "Copy details for support" (transaction hash,
  "sent from a smart-contract account (internal transaction)", amount).

## 9. Receiving funds

### 9.1 Directly, and when the account is deployed

**As of 1.2 (owner decision, D21): the wallet shows the account's address
from creation, before activation, and copies it like any other.** Its
address is fixed by CREATE2 from the moment the keys exist (§7.3), so it is
shown once the liveness check and the pre-deployment dry run have passed at
creation (§7.3, steps 1–3).

- **Why.** Payments to the address arrive before activation as well as
  after. An undeployed address has no code, so any sender can pay it, and
  what arrives is the account's once it is activated: the not-activated
  account card shows a balance already there, which the account can send
  once activated. Withholding the address doesn't remove the hazard 1.1
  hid it for (below): a 21,000-gas sender set up at any time fails once the
  account is deployed. The wallet tells the user instead.
- **The 21,000-gas notice.** Receive (for every quantum-safe account) and
  the account card while the account isn't activated carry a warning: some
  exchanges and mining pools send with a fixed 21,000 gas, which isn't
  enough to pay a quantum-safe account; receive from them on a standard
  account, then send it on. Deposit addresses and pool mode, which 1.1
  offered for these senders, are dropped (§9.3), so this notice is the
  wallet's only answer to them.
- **Before activation** the account can't send, and its Receive page stays
  off, but payments to its address still arrive. Send and Receive open once
  the activation is final (`N` deep, §8.7) and step 4 has passed (§7.3).

  1.1's rule, kept for the record: the wallet never showed the address of an
  account whose deployment wasn't final, because an undeployed address
  accepts 21,000-gas senders and a deployed one doesn't, so a pool or
  exchange set up during the first period would later break silently.

- **An account is deployed in the transaction that first funds it,**
  through `factory.deployAndFund` (§7.3), after the liveness check. In
  version 1 that transaction is the activation, paid from a standard
  account in the wallet (§9.2). (1.1 also deployed through migration and a
  deposit address's first sweep; both are dropped, §9.3, §10.1.)
- Once deployed, the address works for:
  - senders that estimate gas, such as wallets using `eth_estimateGas`;
  - contracts using `transfer()` (§7.1);
  - ERC-20 transfers, which run no code at the recipient.
- **The wallet's own send quote.** The wallet currently uses exactly 21,000
  gas when the recipient has no code at quote time (`backend/wallet.go:1131`).
  It must also estimate gas when the recipient is a PQ account the wallet
  knows of, its own or a contact's, deployed or not (§10.4). As
  implemented (1.2): any recipient with code gets an estimate, and the
  wallet's own PQ accounts do whether deployed or not, at no less than
  30,000 gas; a contact's undeployed account is quoted as a plain address,
  which it still is.
- **Coming from other wallets:** a sender whose wallet hard-codes 21,000
  gas fails to pay the account, and loses only the fee. The wallet's
  Receive screen says so (above).

### 9.2 Activation (version 1)

An account is activated by a payment from another of the user's accounts:
one `deployAndFund` transaction (§7.3) sent from a **standard account in
the wallet whose key is on this computer** (the app offers no watch-only or
hardware account to pay it) that holds enough.

- **Amount.** The suggested amount: five times the deployment's cost plus
  the fees and the fee reserve's float, 0.01 LAX at least. The app always
  pays that amount and has no field to change it. The wallet itself
  accepts any amount of at least 0.01 LAX (`activation` below that),
  bound to the reviewed total like the suggested one.
- **Fee reserve.** The gas key's float `F` (§8.5) goes in a second plain
  transfer from the same account at the next nonce. If it isn't signed or
  sent (the node refused it), or another transaction takes its nonce (a
  cancel), the activation still
  stands, and the account's record keeps the reserve marked unfunded
  (`reserveUnfunded`). The account view also says when the reserve, in
  use, holds less than one payment's most fee at the current price
  (`feeReserveLow`), and shows the gas key's address. Through a relay
  service the account's first payment tops the reserve up; with none set
  up (the default, L40) it can't send at all (`feeReserve`) until the
  reserve is funded. The user funds it with **fund the fee reserve**: a
  plain transfer from a standard account in the wallet to the gas key,
  topping it up to `F` at the current price, reviewed (amount, fee,
  total) and bound to that total with no slack (`priceChanged`). It is
  refused while the reserve is set aside (`reserveDrained`, §8.5), when
  it holds `F` already, what's on its way to it counted, and while a
  transfer of the wallet's to it is followed, even one the pool lost or
  one cancelled whose cancel isn't final yet, which may still win
  (`reserveFull`): a second would make the record forget the first, which
  may still come. Nor is it funded, from any account, while a transfer to
  it given up on behind a gap (below) is still in this computer's pool
  (`reserveFull`). The account view says while such a transfer is on its
  way or held (`reserveFunding`), a cancelled one until its cancel is
  final, and that it was cancelled (`reserveCancelling`) or is held
  behind a gap (`reserveHeld`), so the app says so in neutral words
  rather than that it's coming, and keeps Relay services to send
  meanwhile.
  The mark goes once a float transfer of the wallet's is final, or the
  reserve holds what one payment takes. The app offers **Fund fee
  reserve** wherever it matters: on the activating card while the mark is
  set, on the Overview while the reserve is unfunded or low (saying the
  account can't send with no relay service set up, or that payments go
  through relay services meanwhile), in the review of a payment nothing
  can send and beside a send refused with `feeReserve`, beside queued
  payments nothing can send (`noRoute`), and in the cancel dialog of a
  payment whose cancel nothing can send. It isn't offered while the
  reserve is set aside (`drained`, §8.5) or a transfer to it is on its way
  (`reserveFunding`, a cancelled one included); these places say so
  instead.
- **Kept before sent.** Both transactions are signed first, then kept in
  the account's record, and only then handed to the node, so a lock, a crash
  or a failed save after it can't lose them and a retry can't pay twice.
  Neither an activation nor a reserve's funding is signed at a nonce of
  the paying account where an activation or reserve transfer it keeps
  waits to be sent again (`payerWaiting`): it would take that one's place.
  If the record can't be saved, nothing is sent. If the paying account's
  nonce was taken in between by another of its transactions, or the node
  refuses the activation, nothing went out and the record goes back
  (`payerRaced`, or the node's refusal). If only the reserve's transfer is
  refused, the activation stands with the reserve unfunded. A send cut
  off after the record was saved (its 30 s at the node ran out) is
  reported as sent, unsure, and followed (below). The fee reserve's
  funding transfer follows the same order.
- **Review.** The review shows the paying account, the amount, the fees and
  the float. The activation pays only from the account the review was
  priced for, and is bound to the reviewed total (amount, fees and float)
  with no slack: if it would cost more, it fails with `priceChanged`,
  nothing is sent, and the review is priced again.
- **Checks before anything is sent.** The entry must not be deprecated and
  must pass its code check (§7.5). The keys the phrase derives now must
  equal the stored record: SLH-DSA key, ECDSA leg, gas key, predicted
  address, factory and verifier. Another factory or verifier is the
  record's or the list's (`keyMismatch`); a key or address that differs
  may be this computer's fault, stops signing until restart (§5.1), and is
  said as one (`signingFault`), not as advice to remove the account. Then the
  pre-deployment dry run (§7.3 step 3) runs with them; its failure is
  said as the activation's (`activationCheck`: nothing was sent, the
  account is as it was), not as a creation's. An account found already
  deployed is taken as restore takes it, with nothing sent
  (`alreadyActive`, or `alreadyWatch` when its keys were changed
  elsewhere).
- **No payer.** When the wallet has no account that can pay, the
  activation panel says that activation is paid from a standard account in
  this wallet and offers to create one from the quantum-safe account's own
  phrase, then opens its Receive. 1.1's deposit-to-activate is dropped.
- **Following it.** The wallet keeps the paying account, the nonce and the
  signed transaction. While unlocked, the background engine follows it
  without needing its receipt:
  - in a block and `N` deep: step 4 runs (§7.3), then the account is
    deployed; a failed transaction returns the account to "not activated".
    If the factory's `AccountDeployed` event names another transaction,
    someone deployed the account first and the activation only funded it:
    it is taken as restore takes it (§6.3), keys perhaps changed
    elsewhere, anything signed elsewhere cancelled before a payment;
  - a speed-up of it (from this wallet, or another holding the paying
    key) is found through the factory's `AccountDeployed` event from the
    same sender at the same nonce, and followed;
  - a deployment by anyone else is taken as restore takes it (§6.3), once
    final;
  - if the paying account's nonce moves past it with no deployment (a
    cancel or another replacement), the account returns to "not
    activated" and can be activated again, once that nonce is used `N`
    deep, since a shallow reorganisation could still bring the activation
    back;
  - if it was dropped and nothing waits at its nonce, the kept transaction
    is sent again, never over another pending transaction of that
    account, and only the transaction the record follows (its hash). A
    cancel made from Activity stops this, and a speed-up replaces what is
    sent again. The fee reserve's transfer is followed the same way until
    its nonce is used `N` deep: sent again while dropped, and once final,
    the reserve counts as funded if it ran, as unfunded if another
    transaction took its nonce. It isn't sent again to a gas key set aside
    or with the reserve off (§8.5), though it's still followed; one
    cancelled whose cancel is gone from the pool too counts as unfunded
    at once. An account whose activation isn't final can't be removed
    (`removeActivating`);
  - it waits behind a gap in the paying account's nonces (an earlier plain
    transaction of that account gone from the pool and the chain, which
    nothing sends again, §10.4), it's sent again into the pool's queue, and
    given up on 6 blocks (about an hour) after the gap was first seen: the
    account returns to "not activated", and can be activated again. Should
    the earlier transaction come back and the activation run after it, the
    next activation finds the account deployed and takes it as restore does.
    A reserve transfer behind a gap is given up on the same way, the reserve
    then counting as unfunded. One given up on stays in the node's pool,
    queued, where anything that fills the gap (a transaction of the paying
    account at its nonce) lets it run. So while it's there, the paying
    account pays no activation and no reserve funding (`payerHeld`), which
    could pay a second time; a held reserve transfer's reserve isn't funded
    from another account either (`reserveFull`); and the account isn't
    removed (`removeHeld`, the removal view's `held`), which it would
    activate or fund out of sight. This lasts until it leaves the pool: it
    runs, or the app restarts, which empties this computer's pool (it keeps
    no journal), though peers that still hold it may bring it back, unheld.
    A plain payment from the paying account still fills the gap: the
    activation then runs, into the user's own account, and the next
    activation takes it as above. An activation paid meanwhile from another
    account is allowed, nothing of that account's being held, but it leaves
    the earlier one to fund the account a second time once it runs (the
    amount into the account, its float into the gas key, both still the
    user's); `payerHeld` therefore doesn't suggest paying from another
    account. A reserve's funding is refused from every account instead
    (`reserveFull`, above), since the record follows only one transfer to
    it.
- **While locked** the background signer sends a kept activation
  transaction, and a kept fee-reserve transfer, again under the same rule
  (its nonce unused, nothing waiting at it, only the transaction
  followed); a speed-up or cancel updates what it would send at once
  (§10.4). A cancel is recorded before it's signed, so neither a lock nor
  the app quitting after it brings the activation or transfer back. A
  cancel refused before anything went out (a mistyped password, a price
  the pool won't take, too little to pay it, the device or the node
  refusing it) takes that record back, if the record still follows the
  same transaction and the pool still holds it: the activation or
  transfer is sent again as before. One refused because the wallet
  locked before the cancel was marked (a device's prompt open as the
  auto-lock came) is taken back as the wallet unlocks, with the same
  checks then, the background signer sending the activation or transfer
  again meanwhile. Should the cancel be cut off at the
  node, so that it may be out, the one it cancelled is followed as
  cancelled (it may still run, and isn't sent again). A speed-up made as
  the wallet locked, which the record can't take then, stops anything
  being sent again at that nonce at once, and is recorded as the wallet
  unlocks; should the app quit first, the slower transaction is what's
  sent again, which pays the same.
- Plain sends are otherwise not sent again (§10.4); only the activation's
  transaction and the fee reserve's transfers (the activation's and one
  funding it) are.

### 9.3 Deposit addresses and pool mode (dropped)

> **Dropped from version 1** (owner, 2026-12-14; §11, D5, D9). The wallet
> derives no deposit address, sweeps nothing, has no pool mode, and keeps
> no deposit key in memory while locked. Senders that pay with a fixed
> 21,000 gas are handled by the notice in §9.1. The subsections below are
> 1.1's design, kept as a record; nothing in the wallet implements them.

#### 9.3.1 Deposit addresses, for senders that send exactly 21,000 gas

A plain value transfer with a 21,000-gas limit has no gas left to run any
code. Only code that starts with `STOP` (0 gas) would accept it, and no
useful account can be written that way. Mainnet pool payouts use exactly
21,000 (block 67786), and exchanges may too.

For these senders the wallet shows a **deposit address**: a plain account at
`m/44'/60'/C'/2'/i'/j'` (§6.2).

- **One-time deposit address (exchanges, one-off payments):** used once,
  then never shown again for new payments. It stays watched and swept for
  good, because exchanges reuse saved withdrawal addresses.
- **Gap rule.** The wallet doesn't issue a new deposit address while 20
  issued ones have never been funded, so restore's gap of 20 (§6.3) always
  reaches every funded one.
- **Sweeping LAX:** when the deposit address holds more than 50 × the sweep
  fee, the wallet sends `balance − gasLimit × gasPrice` to the PQ account.
  - The **first** sweep also deploys the account (`deployAndFund`, about
    0.9–1.8M gas). It needs its own threshold: the deposit must be at least
    5 × that cost. Until then the deposit waits. While its key has never
    signed, the deposit is protected by its address hash alone, which a
    secp256k1 break doesn't defeat. The UI shows that it is waiting, and
    why.
  - The user can instead pay the deployment from another of their funded
    addresses; then the deposit sweeps at the normal threshold.
  - `gasLimit` = estimated gas + 10%. The unspent remainder stays behind as
    dust.
- **Sweeping tokens:** the PQ account first sends exactly the gas needed, as
  a `Call(depositAddress, n × gasLimit × gasPrice, "")` in an intent's batch.
  The wallet then sends all `n` token sweeps at once with consecutive nonces,
  so they are usually mined in the same block, though nothing guarantees it.
  (Token sweeps come after version 1; see the scope table in §1.)
- **Exposure:** the deposit key's public key is visible from the first
  broadcast until that block, about one block.
- Restore finds deposit addresses with funds left (§6.3, step 4).
- **Privacy:** sweeps link deposit addresses to the PQ account on chain. That
  can't be avoided and is stated in the UI.

#### 9.3.2 Pool mode

Pool payout addresses are configured once and reused for every payout, so a
one-time address doesn't fit. In **pool mode** the deposit address is
dedicated to one pool, kept, and swept after every payout:

- **Accepted risk, stated in the UI:**
  - After the first sweep, the key is exposed for good.
  - Each new payout sits on it until the next sweep: about one block while
    the wallet is running, longer while it isn't.
  - Someone who can break secp256k1 could take **at most the payouts not yet
    swept**, never the PQ account's funds.
- The wallet never suggests the PQ account address as a pool payout address
  (§9.3.3).
- **Solo miners** who set a PQ account as their block reward address
  (coinbase) are paid without any code running, so that always works. The
  wallet shows those rewards from the mined-block index (§10.2).

#### 9.3.3 Pool software

The pools that real Parallax miners use run **proprietary software** that the
project can't change. Mainnet shows those pools pay out with a fixed
21,000-gas limit (block 67786). Whether they check receipts is unknown.

- **The wallet must not assume any pool can pay a contract.** Pool payouts
  always go to a pool-mode address (§9.3.2). The UI never suggests putting a PQ
  account address into a pool's settings.
- **No pool work in version 1** (§11, D9): no outreach to operators, no
  published list, and no changes to the starter pool (`miningcore-xhash`),
  which also records payouts as paid without checking receipts
  (`EthereumPayoutHandler.cs:815`).

## 10. Wallet integration

### 10.1 Moving existing funds

> **Version 1 (1.2): the upgrade flow is dropped** (owner, 2026-12-14; §11,
> D17). There is no move engine, no "what stays behind" plan, no retired
> accounts and no auto-lock hold. The wallet tracks which standard accounts
> are exposed (§14): an account that has sent, or signed a message, with a
> balance above one plain transfer's fee, is asked on the Overview to move
> its funds to a quantum-safe account, for the reason that applies; one
> that never sent is told there's no rush. Either can be dismissed for 30
> days. "Move funds" opens Send prefilled to an activated quantum-safe
> account, or else that account's activation, or else creating one. The
> user moves funds with ordinary sends. The flow below is 1.1's design,
> kept as a record.

"Upgrade to a quantum-safe account" flow:

1. Pick the owner phrase (§6.1), derive the keys, and run the liveness check
   (§7.3).
2. **Order by exposure:** move accounts whose public key is exposed first
   (on-chain nonce above 0, or a signature recorded locally).
3. For each plain account the user picks:
   - The order follows §7.3, "How the first funds arrive":
     - **If the PQ account isn't deployed yet,** deploy it from an
       **exposed** source with a small `deployAndFund`: an exposed account
       being migrated, or the gas key once funded. Wait for step 4 against
       the deployed account.
     - If **every** source is unexposed, the first one moves everything in a
       single `deployAndFund`, after the pre-deployment dry run.
   - Then, for each source: the LAX balance minus the token transfers' fees,
     each token balance (one transaction per token), and any LAX left over,
     all broadcast together.
   - An unexposed source's first broadcast reveals its public key. Its
     remaining transactions are therefore sent in the same broadcast, and
     so as little as possible is replaceable from the public mempool.
   - These are ordinary ECDSA transactions.
4. Warn about anything that stays tied to the old address: token approvals,
   contract ownership or roles, ENS-style names, and pool payout settings.
   Pool payouts move to pool mode (§9.3.2).
5. Mark the old account "retired". Keep it watch-only so incoming funds are
   still visible, and offer to sweep them.

### 10.2 History

The history index records only the transactions sent from or to each address,
and the blocks each address mined (`backend/history.go`). It doesn't see
value moving inside contract calls, so a PQ account's history is built from
its events, the mined-block index and the wallet's own records:

- **Outgoing:** each `Executed` event (`eth_getLogs` on the account
  address), joined with the `execute` transaction. The wallet decodes the
  `calls` from its input: recipients, amounts, token transfers and gas-key
  top-ups. (1.1 also listed deposit funding; deposit addresses are dropped,
  §9.3.) `Executed.digest` links each event to the wallet's own
  pending-intent record (§10.4).
  - The history must **not** assume the transaction's input is the
    `execute` call. Relayer rule 3 can't bind miners or front-runners, who
    may wrap it in another contract.
  - When the input isn't a direct `execute`, the wallet uses the decoded
    calls stored in its own pending-intent record. If there is none (for
    example after a restore), it shows the event without its call details.
  - Transactions are fetched by block number and index, not by hash. The
    node keeps hash lookups only for the last 52,560 blocks
    (`TxLookupLimit`, `node/nodeconfig/config.go:71`).
- **A failed batch is shown as failed.** The transaction succeeds and the
  submitter is still paid, so the wallet reads `Executed.success`, not the
  receipt status.
- **Token transfers are confirmed from logs.** Some tokens return `false`
  instead of reverting, and the account treats any call that doesn't revert
  as a success. A payment (or, once it ships, a "move to a new account
  version", §7.6) involving a token is therefore shown as done
  only once the receipt contains the matching `Transfer` log. Otherwise
  it's shown as "token refused the transfer". (1.1 also named sweeps,
  migration and retiring a source here; all are dropped, §9.3, §10.1.)
- **Incoming LAX:** `Received` events, which cover transfers from contracts
  as well as plain transactions. When the sender is a listed factory
  (`deployAndFund`), the wallet shows the transaction's sender instead.
- **Block rewards:** from the mined-block index, for accounts used as a
  coinbase. Rewards are credited 100 blocks after the block
  (`kernel/xhash/consensus.go:445-455`), with no event, so they show as
  "maturing" until then.
- **Payments without an event** (a contract's `SELFDESTRUCT` paying the
  account): the wallet reconciles the account's balance with the sum of what
  it knows about, and shows any difference as "other incoming".
- **Tokens:** `Transfer` / `TransferSingle` / `TransferBatch` logs, as in
  §6.3.
- **Fees:** `Refunded` events give what each transaction cost the account.

**As implemented (1.2):**

- **Genuine accounts only.** The history index, history pages, CSV export
  and notifications read an address's `Executed`, `Received` and
  `Refunded` events, and LAX paid from inside an `execute`, only when the
  address holds a listed account runtime code hash for the chain (the
  deployment list's, or the dev chain's), read at the head state, and the
  `Executed` nonce and digest equal the intent decoded from the calldata
  (its EIP-712 digest for the chain and account). Otherwise any contract
  could emit `Executed` and fake "Received" rows and notifications for any
  address. The index is lenient (it keeps an entry when the state can't
  be read, or the chain lists no account code); reads are strict. A token
  use through an intent is the exception: the index writes it only under
  the strict check (Tokens, below). The
  index records the code hashes it checked against and rebuilds once when
  a release lists a new one for the chain.
- **Tokens.** Zero-amount transfers aren't shown. A transfer out of the
  account in a transaction it didn't make isn't shown unless the account
  has used the token itself. It made a transaction it sent, or one that is
  `execute` on the account itself whose `Executed` nonce and digest are
  the intent's in the input, whoever submitted it (its gas key, a relay
  service, or someone who copied it). It used a token when it called the
  token in a transaction it sent, sent a transaction the token emitted an
  event in, or (a genuine account, under the strict check) ran such a
  direct `execute` that called the token or that the token emitted an
  event in. An intent run inside another contract's call doesn't make the
  transaction the account's or the token used: whoever wraps it can do
  more in the same transaction, such as have a spam token emit a
  `Transfer` out of the account to a look-alike of its payee. The index
  writes a use through an intent only when the chain lists account code
  and the head's state shows the account's to be listed: one account a
  transaction at most, the one it is sent to. Where it can't tell (no code
  listed, as on mainnet until an entry ships, or the state not readable),
  it writes none, and the reads, which check strictly, couldn't count it
  anyway. Nor can it tell an account isn't genuine in a block past the
  head whose state it reads (the account may have been deployed by
  then), as in a snap sync, which indexes the blocks it downloads while
  its head is still its first block. The payees of such a block are
  listed at once (the index takes an address it can't tell, and the
  reads check again). Such a block, or one where the head's state
  couldn't be read, is marked where the chain lists code, and indexed
  again once the head's state is there and at or past it (below), its
  uses written then. Other transfers of tokens it never used, in
  transactions it didn't make, are marked unverified. The index keeps
  these uses by address and token, so a use is found however much newer
  history there is. A standard account that only signed a permit hasn't
  used the token on chain, and such transfers stay hidden or unverified.
  Symbols are ASCII only, and one that reads as LAX, as given or once kept
  to ASCII, after look-alike letters are folded, is withheld and the token
  flagged.
- **Activation.** Only the transaction in which a listed factory's
  `AccountDeployed` names the account is its activation; a later
  `deployAndFund` deposit, which anyone may send, is a receipt from its
  sender.
- A reverted `execute` sent to the account by someone else (a lost
  `BadNonce` race, an expired intent) isn't part of its history.
- A failed batch's reason is decoded: `CallFailed(index, reason)` as "call
  N failed: reason", or "call N failed" when the call gave none, which the
  app words in the user's language; and `ReserveSpent()`.
- Refused tokens: an ERC-721 `transferFrom` is matched by token ID, and a
  fee-on-transfer ERC-20 that delivered less than asked counts as done.
- CSV export and balance reconciliation use the same decoded history;
  fee-reserve top-ups count as fees. Reconciliation is incomplete while a
  batch's calls are unknown.
- A payment between the wallet's own quantum-safe and standard accounts is
  announced once, as the quantum-safe account's. "Final" announcements
  follow changes of the confirmations setting without repeats or gaps.
- Blocks indexed before their receipts were available are indexed again
  once they are, and those where an account couldn't be told for genuine
  once it can (above; waiting for that isn't counted against the 30
  minutes, but a block it still can't tell once it should, the head's
  state at or past it yet unreadable, as a damaged one is, is counted as
  missing receipts are); a reorganisation takes back what both indexings
  of a block wrote. Repair runs whenever the index is at the head (on
  each new block, and every 5 seconds). Each pass continues from where
  the last stopped and goes round, indexing at most 64 blocks; a block
  whose receipts are still missing, or whose accounts still can't be
  told, 30 minutes after the run first looked at it is left until the app
  next starts, its mark kept. The index is
  format 6 (token uses, an intent's only when sent to the account
  directly), rebuilt once from older formats.
- A history read whose pages come back empty because spam used up a
  page's item budget keeps reading the next page, so restore's gap scan
  (§6.3) still sees a used address under any amount of spam.

### 10.3 Offline signer

> **Not in the wallet yet (1.2).** The offline signer still speaks only
> version 1 (8 KiB documents) and signs no PQ intent. What follows is the
> design.

The existing offline signer (`backend/offline.go`) extends to PQ intents in a
version 2 of the request format:

- The request carries the decoded intent: calls, nonce, gas fields, deadline,
  account and chain. It **never** carries a digest for the signer to trust.
  The signer recomputes the digest itself from what it shows the user.
- The answer carries a 7,856-byte signature, sent as a file or an animated
  QR code (BC-UR, about 40 frames, 8–12 s).
- **Size limit.** Today's offline documents are capped at 8 KiB
  (`maxOfflineDoc`, `offline.go:50`, also checked in `message.go:278,351`).
  The signature alone is about 15.7 KB in hex, or 10.5 KB in base64.
  Version 2 documents are binary-safe (base64) and capped at 192 KiB, above
  the node's 128 KB transaction limit, so any intent that could be submitted
  can also be signed offline.
- **The signer applies the fault countermeasure** in §5.1: it computes twice,
  compares, and verifies before releasing a signature.
- The request's gas limit stays within `maxRequestGas` (30M,
  `offline.go:54`). That covers any version 1 intent, and the node fee cap
  (§3) bounds it as well.
- The same offline signer also serves as the independent check for hardware
  mode (§6.4).
- **Gas and deposit keys for offline-signed accounts.** The owner phrase lives
  only on the air-gapped computer, but the gas key and deposit keys must sign
  on the online one. At setup the offline signer exports **only** the gas key
  and the hardened extended private key of the account's deposit branch
  (`m/44'/60'/C'/2'/i'`, which covers every `j`), never the phrase or the
  SLH-DSA key,
  as an encrypted file, into the online wallet. The setup screen states that
  these keys are online. Their exposure is bounded as in §8.5 and §9.3.1. A user
  who refuses the export uses Route B only, and has no deposit addresses.
  (1.2: version 1 has no deposit addresses, so only the gas key would be
  exported.)

### 10.4 Changes to existing wallet code

Today's wallet models only plain accounts: an address plus a key, a seed
entry or a hardware path (`WalletAccount`, `wallet.go:86-112`). Every send
path assumes the sender signs its own transaction. Version 1 of PQ accounts
needs these changes:

- **Account model:** a new `pq` account kind holding:
  - owner phrase ID, `i`, current `g`;
  - deployment list entry (§7.5) and deployment state;
  - the hidden gas-key sub-account (and, in 1.1's design, deposit
    sub-accounts), never shown as ordinary accounts.
- **Pending-intent store,** sealed like the rest of the wallet's data (one
  record per nonce):
  - every signed variant (digest, route, relayer, deadline);
  - the decoded calls;
  - its state.

  It drives the status display, cancel (§8.6), hand-off (§8.5) and history
  (§10.2).

- **Pricing:** `wallet.go:1101`, `wallet_replace.go:152` and
  `offline.go:776,852` use `SuggestGasPrice`, which returns 1 gwei today.
  PQ intents use the fee estimator (§8.4).
- **Send quote:** estimate gas for PQ recipients (§9.1; `wallet.go:1131`).
- **Speed-up and cancel:** for PQ accounts these follow §8.6 and §8.9. The existing
  replace logic (`wallet_replace.go`), which assumes a plain sender at
  21,000 gas, doesn't apply.
- **Resubmission and mempool tracking** (`resubmit.go`, `mempool.go`)
  follow gas-key transactions and relayer status for PQ accounts.
  - **1.2 (owner):** the resend list for plain sends (`resubmit.go`) is
    removed. A plain send no peer took before the app quits is lost with
    the node's pool, which keeps no journal; a reorganisation's dropped
    transactions are re-injected by the node. The PQ engine sends again
    the gas key's kept transactions, the activation's and the fee
    reserve's transfers (§9.2) itself.
- **Signing messages:** version 1 PQ accounts can't sign messages (§7.1).
  "Sign message" is disabled for them, and never falls back to an ECDSA-only
  `personal_sign`. `message.go` gains this kind.
- **Seed and device scans:** the Ledger Live scan skips `m/44'/60'/A'/0/0`
  for `A` in {98, 99, 100}, the ECDSA leg's accounts on every chain (§6.2),
  for phrases that own PQ accounts (`seed.go:69,142`). The hardware-device
  scan doesn't: a Ledger can't sign PQ intents, so no device path is an
  ECDSA leg, and its accounts 98 to 100 are listed and added as any other.
  If a user picks a reserved path by hand, the wallet refuses it.
  The wallet also leaves these paths out where nothing was ever done with
  them, under any phrase, so they aren't started on as plain
  accounts before a phrase makes a PQ account; a used one under a phrase
  known to own none is still listed, to be brought in. A pick of one left
  out is refused. As implemented (1.2): a phrase owns PQ accounts when the
  wallet holds any of its, or held them before they were removed, or a
  restore of it (or its dry run) found some. Where none of these has said
  either way (an import with no dry run, as onboarding's) and PQ accounts
  can be made on the network, ownership is unknown and the paths are kept,
  used or not; where they can't be made, a phrase owns none.
- **Built-in assistant (MCP):** 1.1 let `request_transaction`
  (`assistant_tx.go:72`) prepare PQ intents for the user's approval. **As
  implemented (1.2) the assistant doesn't handle quantum-safe accounts:**
  they aren't in its account list, and a selected one is reported as no
  selection.
- **Contacts.** A contact paid from a quantum-safe account counts as
  recently paid, as for plain sends.
- **Embedded node:** set `RPCTxFeeCap` to 5 LAX (§3). Users can override it
  (`flags.go:280-284`), so the wallet checks intents against the cap actually
  in effect.
- **Build:** `crypto/mldsa` is unavailable in the FIPS 140-3 v1.0.0 module
  mode, so builds must not set `GOFIPS140=v1.0.0`.
- **Key material in memory (new work).** Today only the sealed password key
  and the wallet key are held in memguard (`session.go:25-35`). BIP-39 seeds
  are derived on the ordinary Go heap and cleared afterwards
  (`seed.go:875-876`). PQ signing moves the BIP-39 seed and the derived
  SLH-DSA seeds into memguard buffers. circl's own allocations during
  signing stay on the Go heap; accepted and stated.
- **What runs while the wallet is locked (1.2).** The wallet auto-locks
  after 15 minutes idle (`session.go:41`) and on sleep, and keys are usable
  only while unlocked. The session forgets every key as it locks, so:
  - **The background signer holds no keys.** While locked it sends again
    the gas keys' transactions already signed, and a kept activation
    transaction or fee-reserve transfer (§9.2) while its nonce is unused
    and nothing waits at it.
    It tells the app which accounts have payments waiting for an unlock
    to be signed (a hand-off to a relay service needs a new signature).
    It signs nothing.
  - **Anything that needs a new SLH-DSA signature** (hand-off, cancel,
    top-ups, the queue) waits for an unlock. The wallet sends a
    notification.
  - **While unlocked**, the same loop (every 15 seconds) runs the accounts'
    engine whatever page is shown: activations followed, intents followed,
    sent again or handed on, the queue sent. It runs under the app's
    memory erasing (`runtime/secret`) where the build supports it, relay
    requests included (measured at about 13 µs more per request on a
    kept-alive connection, well under a millisecond a pass); the locked
    pass reads no password. A pass that panics is recovered; the
    first writes a crash report, and passes then pause for 1 minute,
    doubling up to 1 hour.
  - **Background mode.** Closing the window quits the app unless the user
    turns on "Keep running in the background" (off until chosen; §11,
    D18). It keeps the app in the tray, so the node stays in sync and
    payments waiting for a block keep going out. On a Linux desktop with no
    tray host the setting is unavailable and says so, and closing quits.
  - **Dropped (owner, 2026-12-14):** background deposit keys, background
    sweeps and "move deposits while locked" (with deposit addresses,
    §9.3), and auto-lock deferred during a move (with the upgrade flow,
    §10.1, D17).
- **Locking and concurrency (1.2).** One operation that signs or sends for
  the accounts runs at a time: an engine pass, a payment, a speed-up, a
  cancel, an activation, funding the fee reserve, a restore's cancel, and
  removing an account. Each takes its turn first and only then starts its
  time and reads the price and head, so waiting for an engine pass takes
  nothing from it. The store's lock is never
  held across the node, a relay service or signing: each operation works
  on a copy of its account and writes back only what it changed (renames,
  settings and queue changes made meanwhile survive). Locking the wallet
  ends whatever operation is running, creating and restoring included:
  nothing more is signed with the password it was given. A broadcast or
  relay submit cut off this way keeps its variant and is reported as
  sent, unsure (§8.5). Copying the wallet elsewhere holds the store
  and locks the wallet once its files are copied.
- **Sync mode:** PQ accounts need a full or snap-synced node. The GUI already
  refuses light sync (`node.go:610-611`), so this is a constraint to keep, not
  a change.

## 11. Decisions

| ID  | Question                                              | Recommendation                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| --- | ----------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| D1  | Verifier source                                       | **Decided 2026-12-10:** fork Everleaf `pq-verifiers` (ACVP-tested) as reference and test harness; build the deployed verifier in optimised Yul to the §7.2 target.                                                                                                                                                                                                                                                                                                                   |
| D2  | Where the contracts live                              | **Decided 2026-12-10:** a new `parallax-pq-account` repository (Foundry), pinned through the deployment list (§7.5). **Re-decided 2026-12-15 (owner):** the contracts moved, with their history, into the wallet's repository under `contracts/`; the reference relayer to its own public repository, `parallax-pq-relayer`.                                                                                                                                                         |
| D3  | Hardware signing                                      | **Not needed for version 1** (hardware mode left out, D10). Before a later version adds it: the device test on current Ledger firmware, Trezor `EthereumSignTypedData`, and clear signing.                                                                                                                                                                                                                                                                                           |
| D4  | Allow accounts without the ECDSA leg at creation?     | No. Only `rotate` can turn the leg off, as a deliberate later decision.                                                                                                                                                                                                                                                                                                                                                                                                              |
| D5  | Deposit addresses on by default?                      | **Re-decided 2026-12-14 (owner): none in version 1.** Deposit addresses, their sweeps and pool mode are dropped; Receive warns about 21,000-gas senders instead (§9.1, §9.3). 1.1: shown when the user picks "receiving from an exchange or pool", and automatically for new users with no funds yet.                                                                                                                                                                                |
| D6  | Gas price (§3, §8.4)                                  | **Decided 2026-12-10:** real mainnet price is 1 gwei. The fee policy uses `eth_gasPrice`, raised only by the 25th percentile of non-miner transactions (§8.4); the estimator is ignored for PQ intents.                                                                                                                                                                                                                                                                              |
| D7  | Reference relayer: where it lives and who operates it | **Decided 2026-12-10:** in the contracts repository; the project operates 2–3 relayers (clearnet and onion), shipped as editable defaults. **Amended 2026-12-14 (owner):** no defaults ship in this release, as no relayer URLs exist yet; users add their own (§8.5).                                                                                                                                                                                                               |
| D8  | Default `relayerFee` cap                              | **Decided 2026-12-10:** 25% of `maxRefund`, revisited after the devnet soak. **Amended 2026-12-14 (owner):** the user can't approve more in this release; a service asking more is skipped (§8.5).                                                                                                                                                                                                                                                                                   |
| D9  | Pools (§9.3.3)                                        | **Decided 2026-12-10:** no pool work in version 1: no outreach, no published list, no starter-pool changes. **Re-decided 2026-12-14 (owner):** pool mode is dropped too, so pool payouts have no address of their own; Receive and the not-activated card warn that pools paying with 21,000 gas can't pay the account and suggest a standard account (§9.1).                                                                                                                        |
| D10 | Accepted residual risks                               | **Decided 2026-12-10:** accepted: (1) a verifier bug that rejects valid signatures for some keys locks those accounts (§7.3); (2) a majority miner can reorganise and censor (§8.7); (4) no pause (§7.6); (5) a protocol fork could break gas assumptions (§7.6). Risk (3) avoided by leaving hardware mode out of version 1. **Added 2026-12-14:** (6) a reorganisation of `N` or more blocks, `N` being the user's setting (D20), can undo what the wallet counts as final (§8.7). |
| D11 | ERC-1271 in version 1?                                | **Decided (2026-12-09): no** (§7.1). Revisit as a separate account version once its audit scope is agreed.                                                                                                                                                                                                                                                                                                                                                                           |
| D12 | Advisory and update signing keys (§7.6, §14)          | **Open, decided later** (before the signed-updates work and the advisories milestone): 2-of-3 multi-signature, each key an ML-DSA-87 + SLH-DSA pair, held offline; who holds them is undecided. Advisories wait for this.                                                                                                                                                                                                                                                            |
| D13 | Align derivation with ERC-8499? (§6.2)                | **Decided 2026-12-10: adopted**, pinned to commit `e4f5340`, with the account packing in §6.2.                                                                                                                                                                                                                                                                                                                                                                                       |
| D14 | Tokens in version 1                                   | **Decided 2026-12-10:** LAX only; tokens detected and shown read-only (history, restore). Token transfers are a later milestone. **Amended 2026-12-14:** 1.1's warning about tokens in a move went with the upgrade flow (§10.1, D17).                                                                                                                                                                                                                                               |
| D15 | Testnet                                               | **Decided 2026-12-10:** no public testnet; the soak runs on project-run private devnets (§13).                                                                                                                                                                                                                                                                                                                                                                                       |
| D16 | Sending to exchanges                                  | **Decided 2026-12-10:** outbox plus warning (§8.10). **Re-decided 2026-12-14 (owner): dropped.** A payment to an exchange is a payment like any other.                                                                                                                                                                                                                                                                                                                               |
| D17 | Auto-lock during a move                               | **Decided 2026-12-10:** deferred while a move is active. **Re-decided 2026-12-14 (owner): moot.** The upgrade flow and its move engine are dropped (§10.1); no move runs, and auto-lock is never deferred.                                                                                                                                                                                                                                                                           |
| D18 | Background (tray) mode                                | **Decided 2026-12-10:** optional; on by default when a mining-pool address is set up. **Re-decided 2026-12-14 (owner):** optional and off until the user turns it on (there are no pool addresses); it keeps the node in sync and waiting payments going out, and signs nothing while locked (§10.4).                                                                                                                                                                                |
| D19 | Default or opt-in                                     | **Decided 2026-12-10:** recommended from launch. At 1 gwei a payment costs about 0.0014 LAX (§8.4). **Amended 2026-12-14:** recommended, and offered at all, only where the network has a listed deployment (D22).                                                                                                                                                                                                                                                                   |
| D20 | Confirmation depth `N` (§8.7)                         | **Decided 2026-12-14 (owner):** the user's setting, 3 by default, from 1 to 100, with no hidden floor. Overrides 1.1's fixed 12. The residual risk is stated in §8.7 and D10.                                                                                                                                                                                                                                                                                                        |
| D21 | Address before activation (§9.1)                      | **Decided 2026-12-14 (owner):** shown and copyable from creation, with a warning on Receive and the not-activated card that some exchanges and mining pools pay with a fixed 21,000 gas and can't pay the account. Overrides 1.1's "never shown before the deployment is final".                                                                                                                                                                                                     |
| D22 | Networks with accounts                                | **Decided 2026-12-14 (owner):** the contracts are deployed only on the dev chain for now; the deployment list has no mainnet or testnet entry. The wallet reports availability per network and hides or disables every quantum-safe entry point where it is unavailable (§7.5).                                                                                                                                                                                                      |

## 12. Planned extensions (outside version 1, each for the reason given)

- **`PQMultisigAccount` (M-of-N hybrid signers) for custodial funds.**
  - Design: a signer list of `(verifier, pqKey, ecdsaSigner)` and a
    threshold. One `execute` carries M signature pairs. A 3-of-5 setup
    reserves about 3.5M gas: about 0.23 LAX at 66 gwei, or 0.0035 LAX at
    1 gwei.
  - _Reason it is separate:_ it is a sizable contract with its own invariants
    and needs its own audit scope. It reuses the version 1 verifier unchanged.
- **Moving to another signature scheme via `rotate`:**
  - SP 800-230 `-128-24` sets once final: 3,856-byte signatures and about
    142k gas;
  - a SHRINCS stateless verifier if Bitcoin standardizes it;
  - a P-521 leg if a verifier is audited;
  - a native precompile if Parallax ever adopts one.

  _Trigger:_ the relevant standard is final and a verifier has passed §13.
  Each scheme gets its own ERC-8499 key type and deployment-list entry
  (§6.2, §7.5).

- **ERC-1271 with ERC-7739 (signing messages, permits, orders).** A new
  account version (§7.1). _Reason it is separate:_ signature validation can
  move funds through permits, so it needs its own funds-critical audit
  scope. Users move to it with §7.6.
- **Spending limits and time locks.** _Reason it is separate:_ they add
  audit surface to the most critical contract. They can be added as a
  separate account type later.

## 13. Verification and release plan

Every item is required before mainnet funds go in.

1. **Verifier correctness**
   - NIST ACVP SLH-DSA sigVer vectors for SHA2-128s, plus vectors with the
     §5.1 context generated by circl and by OpenSSL 3.5. All must agree.
   - Differential fuzzing (Foundry and Go): random keys, messages and
     signature mutations, checked against circl. Any disagreement blocks the
     release.
   - Malformed input: wrong lengths, truncated or extended signatures, a
     zero key, a signature for another context. Each must return
     `0xffffffff`, never revert unexpectedly.
   - The pitfalls in §7.2 each have a dedicated vector.
   - `VERIFY_GAS_BOUND` measured with forced worst-case chain lengths.
2. **Account**
   - `execute` works on a freshly deployed account (lock initialised).
   - Unit and fuzz tests for every revert path, and invariant tests:
     - the nonce is strictly increasing;
     - no balance decreases without a valid hybrid signature, apart from the
       payout;
     - the payout is always covered, whatever the batch does;
     - after any accepted signature, `execute` never reverts because of the
       signed values or the batch. It may still revert with
       `InsufficientGas()` when a submitter supplies too little gas; then the
       nonce isn't used and the intent can be resubmitted.
   - `rotate`: rejected without valid proof of possession, a wrong key length
     or a non-verifier; accepted with it; `keyGeneration` updated; the proof
     of possession is checked against `nonce() − 1`, both on chain and in a
     full-`execute` simulation.
   - Symbolic check (halmos) of `execute` ordering and payout bounds.
   - Gas tests:
     - `receive` stays at or under 2,300 gas when called through `transfer()`
       with the account cold;
     - the worst-case `execute` stays under `G`;
     - starving the batch fails with `InsufficientGas()` and never uses up
       the nonce, including with batches near the 128 KB size limit;
     - a callee returning a huge error doesn't make `execute` revert;
     - an empty batch records `success = true`.
   - Payout tests:
     - the payout never exceeds `min(maxRefund, gas cost) + relayerFee`;
     - a batch that tries to spend the reserve fails with `ReserveSpent()`
       and the payout is still made;
     - a failing or gas-burning `refundReceiver` leaves the nonce used;
     - extreme signed values are rejected in step 3, never overflow later.
   - EIP-712 encodings match an independent implementation
     (ethers or viem), on chain IDs 2110 and 2111.
3. **Test chain matching mainnet rules.** The wallet's devchain runs London
   (§3), so all payout, gas and end-to-end tests run on a **Berlin-only dev
   genesis**: the XHash mainnet configuration (so coinbase maturity and
   rewards match, `kernel/xhash/consensus.go:445-455`) with `LondonBlock =
nil`, no base fee, a 600M gas limit and a low difficulty. They are repeated on testnet 2111.
4. **Relayer and gas key**
   - The reference relayer rejects unlisted code hashes, unlisted verifiers,
     failing simulations and unprofitable intents.
   - Honest hand-off never produces a same-nonce race; a forced race leaves
     exactly one executed.
   - Cancel: an empty batch with the same nonce stops a pending intent, or
     fails cleanly if the original wins.
   - Gas-key top-up, and the switch to Route B when a gas-key transaction
     is replaced. (The zero-float mode isn't in this release, 1.2.)
   - The relayer client goes through Tor when Tor is on.
5. **Build**
   - CI **disassembles** the deployed bytecode (scanning raw bytes would flag
     push data) and fails on any post-Berlin opcode: PUSH0 (`0x5f`), BASEFEE
     (`0x48`), BLOBHASH (`0x49`), BLOBBASEFEE (`0x4a`), TLOAD/TSTORE
     (`0x5c`/`0x5d`), MCOPY (`0x5e`).
   - The reference verifiers build for Shanghai or Cancun (Everleaf,
     dallonby), so their gas figures are re-measured on Berlin bytecode before
     the §7.2 target is relied on.
   - Reproducible build; sources verified on the Blockscout explorer.
6. **Wallet**
   - **Added in 1.2:** the simulation gate refuses a reverting intent before
     anything is kept or sent, with the gas key, the pool and the relay
     services untouched beyond one quote; a signed open intent is handed on
     unchanged after `HandoffBlocks`, past a service that names another
     transaction; refusals before activation return their codes; every
     error value that can reach the user has a stable code (a test parses
     them all); the shared EIP-712 vectors include `Rotate` vectors,
     replayed by the contracts' tests; a `-race` run of the Go tests in CI.
     A CI job that builds the contracts and compares their bytecode with
     the wallet's pinned artifacts waits on the contracts repository being
     published.
   - Known-answer tests for §6 derivation: a fixed mnemonic gives fixed
     keys and a fixed predicted address for several `(i, g, j)`, including
     the index bounds.
   - Signing fault checks (§5.1):
     - a fault injected into an intermediate layer's tree computation is
       caught by the doubled computation, even when the faulty signature
       still verifies;
     - a fault in the final output is caught by verification;
     - in both cases nothing is released, and the same holds in the offline
       signer.
   - Finality (§8.7): a reorganisation that reverses a mined cancel is
     detected and alerted; no conflicting re-send is allowed before `N`
     confirmations; expiry uses the head's median time past, `N` deep.
   - Gas-key drain: a change to the gas key the wallet didn't make switches
     the account to Route B and stops top-ups; the same phrase used on a
     second computer is recognised from chain events, not reported as a
     drain.
   - The pre-funding dry run (§7.3) catches a deliberately broken digest
     encoding, wrong domain, wrong chain ID and a broken constructor, through
     the state-override harness. Its signatures can't execute on chain.
   - Activation follows §9.2: keys re-derived and compared before the dry
     run; bound to the reviewed total; a sped-up, cancelled, replaced or
     dropped activation followed to its outcome. The pre-deployment dry-run
     intents are harmless. (1.1's split of first funding by exposure is
     dropped with the upgrade flow.)
   - The post-deployment dry run uses a `stateDiff` nonce override, so its
     signatures can't execute.
   - Received accounts are found by restore through `Rotated` events, and
     never share keys with the owner's own accounts.
   - Restore finds an account whose address was paid before it was ever
     deployed (1.2: deposit addresses are dropped).
   - A token that returns `false` is shown as refused, not paid (§10.2).
   - While locked, the background signer signs nothing: it only sends again
     kept gas-key and activation transactions (§10.4).
   - Route A cancel and speed-up replace the gas key's pending transaction
     (§8.9).
   - The relayer quote's price is capped by the fee policy (§8.5).
   - The account gap rule stops a 21st unused account (§6.2).
   - Received-branch derivation, including the device path
     `m/44'/60'/A'/1/(1000·r + g)`, is pinned by known-answer tests run by
     both the wallet and the offline signer.
   - Expiry: on the Berlin test chain, blocks with backdated timestamps never
     let an intent the wallet declared expired execute (§8.7).
   - ECDSA leg: an injected signing fault is caught before release (§5.2).
   - While locked, SLH-DSA re-signs wait for unlock with a notification.
     (Background sweeps are dropped, 1.2.)
   - The §13 gas tests are rerun on the rules of every proposed Parallax hard
     fork (§7.6).
   - A merged same-nonce intent plus a forced reorganisation never pays a
     queued send twice (§8.7, §8.8).
   - A fault injected into a FORS tree node is caught by the redundant
     computation (§5.1).
   - Restore finds accounts split across two deployment-list entries with
     more than 20 indexes under the first.
   - Queued sends are merged into one batch while an intent is pending
     (§8.8).
   - "Move to a new account version" (§7.6) moves every token balance and all
     LAX but the reserve in one intent, and the final sweep leaves only dust.
   - Offline signer v2 round-trips a full intent and signature through both
     file and animated QR.
   - The liveness check before deployment rejects a wrong verifier and a
     corrupted key.
   - End-to-end tests on the Berlin-only test chain:
     - deploy through `deployAndFund`;
     - spend, batch, failed batch shown as failed, rotate;
     - restore: rotated accounts, accounts holding only tokens, a second
       deployment-list entry, and "cancel anything pending" (1.2: deposit
       sweeps and pool mode are dropped);
     - send quotes to undeployed PQ accounts;
     - speed-up, cancel and history display.
   - Hardware mode on real Ledger devices, and on Trezor once D3 is done:
     paths accepted, blind-signing display, offline-signer cross-check.
7. **External audits**
   - One cryptography-focused review (verifier, derivation, encoding,
     signing fault handling).
   - One smart-contract audit (account, factory).
8. **Devnet soak** of at least 4 weeks on project-run private devnets
   (Berlin rules, XHash, the real contracts and at least two relayers), with
   scripted reorganisations and backdated timestamps, followed by a public
   bug bounty (§11, D15). Launch also requires miner
   concentration (§8.7) to be reviewed and accepted at the time.
9. **Mainnet**
   - Deploy the verifier and factory once and publish them in the deployment
     list (§7.5).
   - The wallet and the reference relayer pin the list and refuse anything
     else.

## 14. Wallet hardening shipped alongside (no contracts)

- **Exposure tracking:** mark plain accounts whose public key is known: an
  on-chain nonce above 0, or any signed message, typed data or transaction in
  local history. Offer "move to a fresh address" and "upgrade". (1.2: the
  Overview asks an exposed account to move its funds to a quantum-safe
  account with ordinary sends; there is no upgrade flow, §10.1.)
- **Signed updates:** sign `SHA256SUMS.txt` under a **2-of-3
  multi-signature** of offline keys whose public keys are built into the app
  (§11, D12).
  - Each of the three keys is a **pair**: an ML-DSA-87 key (Go standard
    library `crypto/mldsa`) **and** an SLH-DSA key (circl). A signature counts
    only if both schemes verify, so updates don't rest on lattices alone,
    matching the accounts' hash-only stance.
  - Builds are reproducible, so anyone can check a release against its
    source.
  - **Bootstrap:** the first release that introduces this check is still
    installed through today's hash-only path. Its key fingerprints are
    therefore also published out of band (website, signed announcement).
    The release notes ask users to check them. The updater (`backend/updater.go:442`) currently checks only a hash
    file served from the same GitHub release.
- **TLS:** keep Go's default hybrid key exchange (X25519MLKEM768); never set
  `CurvePreferences`.

## 15. Constants

| Name                    | Value                                                                                                                                                                                                                                                                                                                                               |
| ----------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| SLH-DSA parameter set   | SLH-DSA-SHA2-128s                                                                                                                                                                                                                                                                                                                                   |
| SLH-DSA context         | `"parallax-pq-account/v1"`                                                                                                                                                                                                                                                                                                                          |
| HKDF salt / info        | ERC-8499 (`e4f5340`): salt `"HBKD/v1"`; info `0x01 ‖ be32(account) ‖ be16(48) ‖ 0x11 ‖ "SLH-DSA-SHA2-128s"`, `account = net·2^30 + b·2^29 + g·2^10 + x` (§6.2)                                                                                                                                                                                      |
| Index bounds            | `i < 1000`, `g < 1000`, `j < 2^31`                                                                                                                                                                                                                                                                                                                  |
| ECDSA leg path          | `m/44'/60'/A'/0/(1000·i + g)`; `A` = 100 mainnet, 99 testnet, 98 other chains                                                                                                                                                                                                                                                                       |
| Gas key / deposit paths | `m/44'/60'/C'/1'/i'` / `m/44'/60'/C'/2'/i'/j'`; `C` = chain ID. Deposit paths reserved, unused in version 1 (§9.3)                                                                                                                                                                                                                                  |
| EIP-712 name / version  | `"Parallax PQ Account"` / `"1"`                                                                                                                                                                                                                                                                                                                     |
| ERC-7913 magic          | `0x024ad318`                                                                                                                                                                                                                                                                                                                                        |
| Signed-field bounds     | `callsGas, baseGas ≤ 2^32`; `maxGasPrice ≤ 2^64`; `maxRefund, relayerFee ≤ 2^128`                                                                                                                                                                                                                                                                   |
| Batch gas check         | `gasleft() >= max(callsGas·64/63, callsGas + 2,500) + 500 + 140,000`, right before the CALL                                                                                                                                                                                                                                                         |
| Failure data kept       | 256 bytes outer, 128 bytes of the callee's error                                                                                                                                                                                                                                                                                                    |
| Payout call gas         | 50,000                                                                                                                                                                                                                                                                                                                                              |
| `baseGas` tail          | 15,000 (payee `tx.origin`) or 25,000 (other payee); +25,000 for an empty payee; +50,000 for a payee with code                                                                                                                                                                                                                                       |
| Fee price source        | `eth_gasPrice` (1 gwei), raised only by the 25th percentile of non-miner prices when there are at least 20 (§8.4); `maxGasPrice` = 1.25 × that                                                                                                                                                                                                      |
| `G` (§8.4)              | `ceil(callsGas·64/63) + 143,000 + VERIFY_GAS_BOUND + 3,000 + 60,000 + 2,500·n + 4·(7w + w²/512) + baseGas`                                                                                                                                                                                                                                          |
| Node fee cap            | `RPCTxFeeCap` = 5 LAX by default (wallet node and reference relayer); the cap in effect is checked                                                                                                                                                                                                                                                  |
| Relayer API             | `/v1/quote`, `/v1/submit`, `/v1/status/{txHash}`                                                                                                                                                                                                                                                                                                    |
| Relayer hand-off        | on `dropped`, a `4xx` to the submit, a named transaction that isn't the payment or reverted in a block, no transaction hash after `min(signed + 30 min, validUntil)`, or 3 blocks without the transaction or with it waiting below the policy price as it was handed over or behind its sender's unused nonce; 12 blocks waiting in any case (§8.5) |
| Deadlines               | 24 h (Route A, pinned relayer); open intent `OpenDeadline(r)` = `r × 3 × 1,588 s + RelayerDeadlineMargin`, clamped to 6–24 h; 15 min (pre-deployment dry run); shorter for timing-sensitive calls                                                                                                                                                   |
| Restore gap limit       | 20 (accounts)                                                                                                                                                                                                                                                                                                                                       |
| Liveness check          | 32 fresh signatures checked through `eth_call` before deployment                                                                                                                                                                                                                                                                                    |
| Confirmation depth `N`  | the user's setting: 3 by default, 1 to 100 (D20; 1.1: 12 blocks); expiry when the head's MTP `N` deep is past `deadline` (§8.7)                                                                                                                                                                                                                     |
| `ROTATE_GAS`            | `VERIFY_GAS_BOUND + 150,000`                                                                                                                                                                                                                                                                                                                        |
| Relayer deadline margin | 3 blocks at the 90th-percentile block time (1,588 s) plus 5 minutes, about 84 minutes                                                                                                                                                                                                                                                               |
| Relay fee cap           | 25% of `maxRefund` (D8); an open intent's fee is 10% of `maxRefund`                                                                                                                                                                                                                                                                                 |
| Relay services          | at most 8; a failing one waited out 1 min, doubling to 30 min, per account nonce (§8.5)                                                                                                                                                                                                                                                             |
| Relay requests          | 30 s each, 10 s for a status query; answers at most 64 KiB                                                                                                                                                                                                                                                                                          |
| Queue                   | at most 32 payments per account, and per intent (§8.8)                                                                                                                                                                                                                                                                                              |
| Reviewed-fee slack      | the reserve plus 10%, rounded up, is the max fee shown and the exact bound, a cancel's too; activation and funding the fee reserve: bound to the reviewed total, no slack (§8.8, §9.2)                                                                                                                                                              |
| Activation              | the suggested 5 × the deployment's cost plus fees and float, at least 0.01 LAX (§9.2)                                                                                                                                                                                                                                                               |
| Offline v2 document cap | 192 KiB                                                                                                                                                                                                                                                                                                                                             |
| Outbox path             | `m/44'/60'/C'/5'/i'/k'` (§8.10), reserved; the outbox is dropped                                                                                                                                                                                                                                                                                    |
| Account gap rule        | no new account while the 20 before it are unused; then the lowest removed, never-activated account is made again (§6.2)                                                                                                                                                                                                                             |
| Account runtime budget  | 8 KB                                                                                                                                                                                                                                                                                                                                                |

## 16. References

- NSA advisory "Immediate Actions to Push Toward Post-Quantum" (PDF): https://media.defense.gov/2026/Dec/01/2004039413/-1/-1/0/CSA_Immediate_Actions_Push_Toward_PQC.PDF
- NSA/CISA/ONCD joint statement, 2 Dec 2026: https://www.cisa.gov/news-events/news/joint-statement-recent-advances-cryptographic-and-cybersecurity-capabilities
- Analysis of NSA advisory PP-26-4956: https://pqc-security.org/articles/nsa-december-2026-post-quantum-advisory-elliptic-curves , https://words.filippo.io/nsa-advisory/
- Bitcoin cryptography upgrade design: https://delvingbitcoin.org/t/design-for-a-bitcoin-cryptography-upgrade/3338
- SHRINCS draft BIP: https://github.com/SHRINCS/shrincs-bip/blob/main/SHRINCS.md
- FIPS 205 (SLH-DSA): https://doi.org/10.6028/NIST.FIPS.205
- NIST SP 800-230 ipd: https://csrc.nist.gov/pubs/sp/800/230/ipd
- NIST SP 800-208: https://doi.org/10.6028/NIST.SP.800-208
- Fluhrer, WOTS reuse: https://eprint.iacr.org/2023/1905
- Fault attacks on SPHINCS+: https://eprint.iacr.org/2018/102 , https://eprint.iacr.org/2018/674 , https://eprint.iacr.org/2023/042
- Everleaf pq-verifiers: https://github.com/Everleafapp/pq-verifiers
- dallonby pq-multisig-slhdsa: https://github.com/dallonby/pq-multisig-slhdsa
- nconsigny SPHINCS-: https://github.com/nconsigny/SPHINCS-
- Trezor firmware path rules: https://github.com/trezor/trezor-firmware/blob/main/core/src/apps/common/paths.py
- EIP-2929: https://eips.ethereum.org/EIPS/eip-2929
- EIP-712: https://eips.ethereum.org/EIPS/eip-712
- ERC-1271: https://eips.ethereum.org/EIPS/eip-1271
- ERC-7739: https://eips.ethereum.org/EIPS/eip-7739
- ERC-7913: https://eips.ethereum.org/EIPS/eip-7913
- EIP-5267: https://eips.ethereum.org/EIPS/eip-5267
- Ledger hw-app-eth migration guide: https://developers.ledger.com/docs/device-interaction/dmk-ts/integration/migrations/signers/eth/hw_app_eth_to_dmk
- ERC-8499 (BIP-39 to post-quantum seeds, Draft): https://eips.ethereum.org/EIPS/eip-8499
- Poddebniak et al., fault attacks on deterministic signatures (EuroS&P 2018)
- SLasH-DSA, Rowhammer against SLH-DSA: https://arxiv.org/abs/2509.13048
- Safe `execTransaction` gas check and refund model (the gas check grew out of safe-smart-account #100 and #274 on `safeTxGas` enforcement and failure handling; Code4rena Brahma 2023 on unsigned refund fields): https://github.com/safe-global/safe-smart-account/blob/v1.4.1/contracts/Safe.sol
- CIRCL SLH-DSA: https://pkg.go.dev/github.com/cloudflare/circl/sign/slhdsa
- BC-UR multipart guide: https://github.com/BlockchainCommons/Research/blob/master/papers/bcr-2024-001-multipart-ur.md
- BC-UR (animated QR): https://github.com/BlockchainCommons/Research/blob/master/papers/bcr-2020-005-ur.md
