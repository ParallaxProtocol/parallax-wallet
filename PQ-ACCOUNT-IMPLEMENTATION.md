# Quantum-safe accounts: wallet implementation plan

|          |                                                                                            |
| -------- | ------------------------------------------------------------------------------------------ |
| Status   | Plan, 2026-12-10. Based on `PQ-ACCOUNT-SPEC.md` 1.1                                        |
| Inputs   | Backend audit, frontend and UX audit, UX research (three independent reviews of this repo) |
| Code ref | `HEAD d106ba7`; core `ParallaxProtocol/parallax/v2@v2.1.6`                                 |

## 1. Decisions (settled 2026-12-10)

All recorded in the spec's §11 (D-numbers in brackets).

| #     | Topic                         | Decision                                                                                                                                                                                                                                                           |
| ----- | ----------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| W1    | Tokens in v1 (D14)            | LAX only. Tokens are detected and shown read-only in history, restore and the upgrade plan; moves warn about them. Token transfers are a later milestone (M-T).                                                                                                    |
| W2    | Testnet (D15)                 | No public testnet. The 4-week soak runs on project-run private devnets (Berlin rules, XHash, real contracts, at least two relayers, scripted reorganisations).                                                                                                     |
| W3    | Sending to exchanges (D16)    | ~~Outbox plus warning (spec §8.10).~~ **Dropped (owner, 2026-12-14):** a payment to an exchange is a payment like any other; the "Sending to an exchange" switch, the outbox branch and the shipped exchange list are gone.                                        |
| W4    | Auto-lock during a move (D17) | ~~Deferred while a move is active, with "Lock now".~~ **Dropped (owner, 2026-12-14)** with the upgrade flow (M9): no move runs.                                                                                                                                    |
| W5    | Background mode (D18)         | Optional tray mode, a setting. **Owner, 2026-12-14:** deposit addresses and "Move deposits while locked" dropped; activation is a payment from another account, and the background signer holds no keys: it only sends again what the gas key signed and notifies. |
| W6    | Default (D19)                 | **Recommended from launch** (onboarding badge and upgrade nudges). At 1 gwei a payment costs about 0.0014 LAX.                                                                                                                                                     |
| W7    | Derivation (D13)              | **ERC-8499 adopted**, pinned to commit `e4f5340` (spec §6.2): `account = net·2^30 + b·2^29 + g·2^10 + x`. BIP-32 secp256k1 paths unchanged.                                                                                                                        |
| D1    | Verifier                      | Fork Everleaf `pq-verifiers`, optimise in Yul.                                                                                                                                                                                                                     |
| D2    | Contracts repo                | New `parallax-pq-account` repository (Foundry), also home of the reference relayer.                                                                                                                                                                                |
| D7/D8 | Relayers                      | The project runs 2–3 relayers (clearnet and onion); relay fee capped at 25% of `maxRefund`.                                                                                                                                                                        |
| D9    | Pools                         | No pool work: pool payouts always go to pool-mode addresses; no outreach, no published list, no starter-pool changes.                                                                                                                                              |
| D10   | Residual risks                | Accepted, with **hardware mode left out of v1**.                                                                                                                                                                                                                   |
| D11   | ERC-1271                      | Not in v1.                                                                                                                                                                                                                                                         |
| D12   | Update/advisory signing keys  | **Open**, decided before the signed-updates work and M11. Advisories wait for it.                                                                                                                                                                                  |

**D6** (gas price): real mainnet price is **1 gwei**. The fee policy uses `eth_gasPrice`, raised only by the 25th percentile of non-miner transactions; the 66-gwei estimator (pools' own payouts) is ignored. A one-call payment costs about 0.0014 LAX.

## 2. Spec amendments from the audit (applied in spec 1.1)

1. The deployment list carries the account creation code (§7.5).
2. Fixed gas allowances for companions, since `eth_estimateGas` takes no state overrides here (§7.3).
3. Relayer quote signature: EIP-191 over `keccak256(abi.encode(chainId, account, gasReserved, gasPrice, relayerFee, validUntil))` (§8.5).
4. Exchange outbox (§8.10).
5. Spending funds that aren't final yet (§8.7).
6. Background sweeps only for deployed accounts (§10.4).
7. Version 1 scope table (§1): no hardware mode, no token transfers, no ERC-1271, no transfer of ownership, no pool outreach, devnet soak.

## 3. Bugs found in existing code (fix regardless of PQ accounts)

| #   | Where                                     | Bug                                                                                                                                                                                                                            | Fix                                                               |
| --- | ----------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------- |
| B1  | `storage.go:534-538`, `sealed.go:243-250` | `Wipe` ("deletes the whole wallet") leaves set-aside `*.damaged-*` copies, including a damaged `vault.json` with encrypted phrases, and stray `.tmp` files.                                                                    | Remove `*.damaged-*` and temp files in `Wipe` and `Move`.         |
| B2  | `session.go:109-114`, `resubmit.go:71-73` | ~~A send racing an auto-lock isn't kept for resubmission.~~ **Dropped (owner, 2026-12-14):** the resend list is gone; a send is gossiped to the node's peers as it's accepted.                                                 | —                                                                 |
| B3  | `resubmit.go:113-121`                     | ~~A shallow reorg that drops a send leaves nothing to resend.~~ **Not a bug (owner, 2026-12-14):** the node re-injects what a reorg drops into its pool (`validation/tx_pool.go`), and peers hold it too. Resend list removed. | —                                                                 |
| B4  | `wallet.go:1198`, `assistant_tx.go:155`   | `Send` doesn't re-check gas against recipient code. The assistant sends with quote-time gas; a recipient that gains code in between gets a 21,000-gas send that reverts and costs the fee.                                     | Re-read code at send; refuse 21,000 gas to a recipient with code. |
| B5  | `tor.go:320-322, 344-364`                 | No request timeout on the Tor HTTP client; one SOCKS credential for all app traffic.                                                                                                                                           | Timeouts via context; per-purpose isolated clients.               |
| B6  | `frontend/src/App.tsx:194`                | `reducedMotion="never"` overrides the user's OS reduced-motion setting for every Motion animation.                                                                                                                             | `"user"`.                                                         |
| B7  | `Send.tsx:791,805`                        | The Sent screen closes itself after 10 s (WCAG 2.2.1).                                                                                                                                                                         | No auto-close.                                                    |
| B8  | `Add.tsx:32-38` vs `Create.tsx:59-65`     | The create flow's progress strip previews different steps than it runs.                                                                                                                                                        | Match them.                                                       |
| B9  | `Activity.tsx:116`, `Requests.tsx`        | Any 0-LAX send to yourself is labelled "Cancelled".                                                                                                                                                                            | Explicit replacement flag from the backend.                       |
| B10 | `translations.ts:1153`, `Activity.tsx`    | "Confirmed" turns green at 1 confirmation, though one pool mines ~77% of blocks.                                                                                                                                               | A "Final" state for every account type.                           |
| B11 | `lib/notifications.tsx`                   | Notifications are memory-only and vanish on restart.                                                                                                                                                                           | Persist "needs you" items.                                        |
| B12 | `lib/api.ts:773-860`                      | Backend errors are translated by matching exact English text; any rewording drops the translation.                                                                                                                             | Stable error codes.                                               |
| B13 | `i18n/index.tsx`                          | No plural support (code branches on `n === 1`).                                                                                                                                                                                | `tn()` with `Intl.PluralRules`.                                   |
| B14 | `Send.tsx:723,838`, `Picker.tsx`          | Jargon in the main path: "21,000 gas at 1 gwei", "Nonce", "Paths".                                                                                                                                                             | Behind a "Technical details" disclosure.                          |

## 4. User experience

### 4.1 Vocabulary

Users never see: intent, relayer, gas key, nonce, SLH-DSA, ECDSA, deployment list, reorg, generation, finality depth.

| Spec term                    | In the app                                            |
| ---------------------------- | ----------------------------------------------------- |
| PQ account                   | **Quantum-safe account** (shield badge)               |
| plain account                | Standard account (only where a contrast is needed)    |
| gas key and float            | **Fee reserve**                                       |
| deposit address              | **Exchange address** (one-time)                       |
| pool-mode address            | **Mining pool address**                               |
| `deployAndFund`              | **Activate** / "Activating your account"              |
| liveness check, dry runs     | "Checking your new account works"                     |
| intent / batch               | payment / "sent together"                             |
| pending finality, `N = 12`   | **Finalizing · 4 of 12** → **Final**                  |
| relayer / Route B            | relay service (Settings and details only)             |
| rotate / move to new version | Update account keys / Move to the new account version |

**One-line explanation** (create intro, upgrade card, badge tooltip):

> A quantum-safe account is protected by a second, quantum-resistant signature, so it stays safe even if today's keys are broken. Payments cost a little more and take about 2 hours to become final.

**Tone:** calm and factual ("safe today; here's the plan"). No red banners or countdowns unless Parallax sets a real deadline. Every upgrade screen carries: "Parallax Wallet only asks you to upgrade inside the app. Never enter your recovery phrase on a website or in reply to a message."

### 4.2 Where it appears

- **Overview card** for standard accounts with a balance:
  - Exposed (has sent before): warn tone, "Protect this account from quantum computers. It has sent before, so its public key is on the network." → Upgrade.
  - Never sent: info tone, "No rush: it has never sent, so its key isn't public yet." Dismissible for 30 days.
- **Settings › Accounts:** "Upgrade to quantum-safe" next to Create and Import; a "Quantum-safe account" option in Add.
- **Onboarding:** "Create a quantum-safe account" as the **Recommended** option (W6), with the standard account still offered.

### 4.3 Create

Steps: How it works · Phrase · Confirm · Check · Done.

1. **How it works:** three facts: "A new 24-word recovery phrase: only Parallax Wallet can restore this account." "Fees are higher." "Signing messages and logging in to apps aren't supported yet." Choice: **Create a new phrase** (default) or **Use a phrase already in this wallet** (with the weakest-copy warning). No 12-word option.
2. **Phrase:** `PhraseGrid`, no "Back up later".
3. **Confirm:** `PhraseQuiz` with 4 words; optional passphrase ("you'll need it to restore too").
4. **Check:** "Making your keys" → "Checking your new account works". On failure: "We couldn't confirm your new account works, so nothing was created. No funds were touched."
5. **Done:** "Your quantum-safe account is ready to receive. Its own address appears once your first deposit activates it. Until then, use the address on the Receive page." Plus "Use this recovery phrase on one computer at a time."

### 4.4 Upgrade (one guided flow, resumable)

1. **Intro:** "We create a quantum-safe account and move your LAX into it. Most of it moves in the next block; it's final after about 2 hours. Your old accounts stay as Retired."
2. **Phrase:** as in Create.
3. **Choose what to move:** funded accounts preselected, sorted by exposure ("Move first" pill on exposed ones). Tokens listed read-only (W1).
4. **What stays behind:** detected token approvals, contract roles, pool payout settings, and "exchanges with this address saved for withdrawals". One "I understand" checkbox.
5. **Review:** "You'll move 1,234.5 LAX from 3 accounts. Fees: about 0.003 LAX (up to 0.005). Ready in about 2 hours."
6. **Progress** (in the flow and as an Overview card, survives restarts): Checking → Activating (next block) → Moving your funds → Finalizing · 4 of 12 → Done.

Behind the scenes, never shown: small-first funding from exposed sources, single broadcast from unexposed ones, the post-deployment check, the fee-reserve bootstrap.

Completion: sources become **Retired** (folded away in the switcher). Funds arriving later at a retired account: "5 LAX arrived at your retired account Main. [Move it]".

### 4.5 Receive

A "Who's sending?" switch, remembered per account:

- **A wallet:** the account address (only once activation is final), with the line "Sending from an exchange or an older wallet? Some can't pay quantum-safe accounts. If you're not sure, use an exchange address: it works with every sender." Before activation: "Your account's own address appears once it's activated. For now, use an exchange address."
- **An exchange:** a one-time address. "Use this address for one deposit. If it's used again, the payment still arrives." "New address" is disabled at the gap limit. Before activation: "Your first deposit needs at least 0.01 LAX, which pays to activate your account. [Pay activation from another account]".
- **A mining pool:** a kept, named pool address. "Payouts move into your account about one block after they arrive, while Parallax Wallet is open. If someone could break today's keys, they could take only payouts not yet moved." The wallet never offers the account address for a pool (D9). Solo miners are told to use the account address as reward address.

Each address gets a name and colour, and the middle characters are shown, not just the ends (address-poisoning defence).

### 4.6 Send

- **Fee line:** "Network fee: up to 0.0018 LAX (usually about 0.001), paid by your account." A fee-reserve top-up shows as "Fee reserve top-up: 0.0018 LAX (stays yours)". A relay fee shows in details unless it exceeds the cap.
- **Not enough for fees:** "Add LAX for fees. This account needs at least 0.002 LAX to send anything." [Get an exchange address]
- **Max:** "Max keeps up to 0.0018 LAX for the fee; whatever isn't used stays in your account."
- **Timing:** "Goes out in the next block (about 10 minutes). Final after 12 blocks (about 2 hours)." Signing shows "Signing securely…" (1–6 s).
- **One at a time:** "A payment from this account is already waiting for a block. This one will go out right after, together with any others you add." [Add to queue]. Queued payments are unsigned, so "Remove from queue" is instant. v1 always merges into the next payment, never replaces a pending one (avoids the 2-hour hold).
- **Exchanges:** ~~sending to an exchange goes through the outbox (W3), or warns.~~ Dropped with W3: paid as anyone else.
- **Sent screen:** "On its way. In the next block, about 10 minutes. Final in about 2 hours. You can close this." No auto-close.
- **Status pills:** Waiting for a block → Finalizing · 4 of 12 (tooltip: "Until then, a replacement of recent blocks could still undo it") → Final. Desktop notifications at inclusion and finality.
- **Speed up:** "Pays a higher fee, up to the limit you signed (0.0018 LAX)." Disabled at the cap.
- **Cancel:** title "Try to cancel this payment?"; body: "We'll send a cancel in its place. If the payment makes it into a block first, the cancel has no effect. After a cancel, this account can't send again until the cancel is final (about 2 hours)." Default button "Keep waiting".

### 4.7 History

| Event                        | Row                                                      |
| ---------------------------- | -------------------------------------------------------- |
| Payment(s) sent              | "Sent" / "Sent · 3 payments", finality pill              |
| Batch failed                 | "Failed: nothing was sent", fee shown, amount struck out |
| Token refused                | "Token refused the transfer: still in your account"      |
| Cancel                       | "Cancelled payment" (explicit flag)                      |
| Expired                      | "Expired: nothing was sent"                              |
| Received                     | "Arriving · 4 of 12" → "Received"                        |
| Deposit moved in             | one "Received · via exchange address" row                |
| Activation                   | "Account activated" (with the real sender)               |
| Block reward                 | existing "Mined · spendable in N blocks"                 |
| Unexplained balance change   | "Other incoming"                                         |
| Replaced by a reorganisation | back to "Waiting for a block", plus a notification       |

Nonce, digest and gas only under "Technical details".

### 4.8 Restore

Inside the existing "Import recovery phrase" flow; users don't need to know the account type. Progress: "Looking for quantum-safe accounts… checked 12". Results group shows balance, fee reserve and waiting deposits ([Move in]). Keys changed elsewhere → watch-only with an explanation. Afterwards: "Getting ready to send: about 2 hours. This makes sure nothing signed on another computer can go through later. You can receive right away."

### 4.9 Hardware mode (later version, not in v1)

Under "Advanced › Use with a Ledger", not a peer option.

1. **What it protects** (check/cross table) with the headline: "Hardware mode doesn't add quantum protection. For large amounts, keep your quantum-safe phrase on an offline computer instead."
2. **Two backups:** "You'll need both your Ledger's recovery phrase and a new quantum-safe recovery phrase. Lose either one and the funds are gone for good." Attestation checkbox for the device phrase; never ask to type it.
3. **Blind signing:** "Turn on Blind signing in your Ledger's Ethereum app. This applies to every account on that Ledger."
4. **Checks:** "Approve 4 requests on your Ledger. They show two codes; they should match the codes here."

### 4.10 Offline signer, advisories, settings

- **Offline:** animated QR ("Hold steady · 23 of 40 parts") with file fallback; the signer's review shows decoded payments and recomputes the digest itself.
- **Advisories:** "Move to the new quantum-safe account version" with the destination named and an explicit confirm. Nothing moves automatically.
- **Per-account settings:** Keep a fee reserve (on/off), Move deposits while locked, Mining pool addresses, Exchange addresses. Global: Relay services.

### 4.11 Errors (examples)

| Situation           | Copy                                                                                                                                                          |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Signing fault       | "Signing stopped: your computer may have a memory fault. Nothing was sent. Restart Parallax Wallet and try again; if it happens again, use another computer." |
| Fee reserve changed | "Your fee reserve changed unexpectedly. Your account's funds are safe. Payments now go through relay services."                                               |
| Simulation failed   | "This payment would fail, so it wasn't sent. Nothing was spent."                                                                                              |
| Needs unlock        | "Unlock to send 2 queued payments."                                                                                                                           |
| Reorganisation      | "A recent block was replaced. Your 5 LAX payment to Bob is waiting again."                                                                                    |

## 5. Backend architecture

### 5.1 Layout

- **`backend/pq/`** (pure, no `Wallet` dependency; reusable by the reference relayer):
  - `derive.go`: HKDF and BIP-32 paths per spec §6.2, bounds, `io.ReadFull`-style reader, nil-reader check.
  - `slhref/`: minimal FIPS 205 SHA2-128s, the independent second implementation.
  - `signer.go`: circl + `slhref` with the same `opt_rand`, byte comparison, verify, process-wide fault latch; ECDSA double-sign; device signature normalisation.
  - `eip712.go`, `abi.go`, `gas.go`, `feepolicy.go`, `finality.go` (MTP computed locally; core's helper is unexported), `relayer.go` (timeouts, 64 KiB response limit).
  - `deployments.go` + embedded `deployments.json` (with creation code, amendment 1).
- **`backend/pq_*.go`** (wallet glue): store, account (create, checks, deploy, deposits), send (quote, sign, simulate, submit, queue, cancel, speed-up), watch (head-driven engine), background signer, restore, offline v2, hardware, history, recipient check.

### 5.2 Storage

- New sealed files `pq.sealed` (account records) and `intents.sealed` (one record per account nonce, every signed variant, decoded calls), both in `walletFiles` with `.1` copies. **Write-ahead**: an intent record is saved before broadcast.
- **Don't extend existing structs** for PQ data: older versions round-trip `walletMeta` and `vaultFile` through Go structs and drop unknown fields. Labels reuse `meta.Names`/`AccountOrder`.
- **Vault format 3** only for offline-signed accounts' online keys (gas key, deposit xprv). `ChangePassword` (`vault.go:412-435`) and `upgradeVault` (`vault.go:212-216`) rebuild the vault field by field, so both must carry the new field, with a test that every vault field survives.
- Owner phrases get `Purpose: "pq"`: `storeSeed` must not add a plain account for them (`seed.go:500-528`), and `RemoveSeed` must refuse while PQ accounts depend on the phrase (`seed.go:760-812`).

### 5.3 Concurrency and lock state

- Per-account mutex (one intent in flight). Lock order: `pqAcct.mu → keyMu → w.mu → sess.mu`. `keyMu` only around key work; relayer HTTP and simulations never under it (it's held across Ledger prompts).
- Every PQ action runs under `w.Hold()`; it aborts before broadcast if the wallet locked meanwhile.
- **Watcher** driven by chain-head events: nonce, `Executed` logs, gas-key nonce and balance, relayer status, MTP. It drives finality, hand-off, drain detection, sweeps, rebroadcasts. The chain is the source of truth, so nothing is lost while locked.
- **Background signer:** ~~a separate memguard keyring that sweeps deposits~~ (dropped with deposit addresses, 2026-12-14). It holds no keys: it rebroadcasts already-signed gas-key transactions and tells the app what waits for an unlock; it never takes `keyMu`.
- BIP-39 seeds derived into memguard without the immutable mnemonic string (`seed.go:871`).

### 5.4 Hooks into existing code

| Where                       | Change                                                                                                              |
| --------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| `known()`, `addresses()`    | include PQ account addresses (never gas keys or deposits)                                                           |
| `Send`, `wallet_replace.go` | refuse PQ senders (`ErrPQUseIntent`); re-check recipient code (B4)                                                  |
| `Quote`                     | known PQ recipient (own or verified contact) → gas allowance even if undeployed                                     |
| `message.go`                | refuse PQ accounts; never fall back to ECDSA                                                                        |
| `seed.go` `candidates`      | Ledger Live `n ∈ {98, 99, 100}` `Reserved`, picks refused: PQ-owning phrases, or unused (phrases only, not devices) |
| `resubmit.go`               | gas-key transactions go through the intent store; plain sends kept until 12 deep (B3)                               |
| `flags.go` / `node.go`      | default `RPCTxFeeCap` 5 LAX; read the cap in effect; new live settings in `liveSettings`                            |
| `history.go`                | index version 3: roles for emitted logs and token transfers, from receipts (reorg undo unchanged)                   |
| `txdetails.go`              | notifications for PQ events; confirmation counts for "Finalizing"                                                   |
| `storage.go`                | new files in `walletFiles`; `Wipe` cleans set-aside copies (B1)                                                     |
| `offline.go`                | v2 documents (base64, 192 KiB cap), digest recomputed by the signer                                                 |
| `hardware.go`               | `signTypedHashHardware` via core `SignData(MimetypeTypedData)`, which already reaches Ledger's V0                   |
| `assistant_tx.go`           | PQ proposals re-quoted at approval; refuse if above what the user saw                                               |
| `tor.go`                    | per-relayer isolated clients with timeouts (B5)                                                                     |

### 5.5 Frontend surface

- `WalletAccount` gains `kind: "standard" | "pq"` and a `pq` block (state, fee reserve, arriving funds, send-blocked-until).
- New API methods: `PQStart`/`PQCreate`, `PQDepositAddress`/`PQSweep`, `PQMigrationPlan`/`PQMigrate`, `PQQuote`/`PQSend`/`PQIntents`/`PQCancel`/`PQSpeedUp`/`PQCancelAllPending`, `PQRestoreScan`/`PQRestoreAdd`, offline v2 and key export/import, settings toggles. One `"pq"` event channel (intent, account, progress, alert, needsUnlock).
- Signing and phrase-carrying methods added to `secretMethods` (`bridge.go:154`).
- About 180 new `pq.*` strings in English and the 7 other locales; `tn()` plurals and `formatDuration()`.
- Components reused: `SettingsFlow`/`Step`, `PhraseGrid`/`PhraseQuiz`, `CardRow`, `Notice`, `GlowCard`, `StepMark`, `ActivityRow`/`PendingSection`, `ReplaceModal`, `MinedDetails`' maturing pattern, `PendingRequests` as the queue model. New: `QuantumSafeBadge`, `RetiredBadge`, `AnimatedQRCode`, an upgrade progress card.

## 6. Milestones

Each is independently testable. Go tests use the existing helpers (`newTestWallet`, `startTestNode`, `GenerateChain` + reorg, `fakeDevice`); UI flows use Playwright in `e2e/tests`.

**Before PQ (no contracts needed):**

| M     | Scope                     | Key tests                                                                                                                      |
| ----- | ------------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| M-Fix | Bugs B1–B14               | wipe removes set-aside copies; lock during send keeps the record; resend after a shallow reorg; reduced motion respected       |
| M0a   | Derivation (ERC-8499)     | ERC-8499's vectors and spec §6.2's table; `(i, g, j, r)` bounds and the account packing; short read errors; nil reader refused |
| M0b   | Signing with fault checks | ACVP vectors; circl vs `slhref` agree; injected faults (layer root, FORS node, output) caught and nothing released             |
| M0c   | EIP-712, ABI, gas         | digests match core `apitypes.TypedData` and contracts-repo vectors on 2110 and 2111                                            |
| M0d   | Fee policy                | 25th percentile, 20-transaction minimum, fallback with the smart fee off                                                       |
| M0e   | Berlin test chains        | Go: `startBerlinTestNode` (no base fee, pre-London refunds, backdatable timestamps). e2e: dev `berlin` genesis option          |
| M1    | Model and storage         | every vault field survives password change and upgrade; v2 build refuses v3 vault; move/wipe carry new files                   |

**Needs contract artifacts** (factory, account, a stub verifier, the dry-run harness, from the contracts repo, pinned in `backend/pq/testdata` and placed by genesis):

| M   | Scope                                                     | Key tests                                                                                                                                                               |
| --- | --------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| M2  | Deployment list, liveness check, dry runs                 | local `predict` = on-chain; code-hash mismatch disables an entry; dry run catches broken digest, domain, chain, verifier                                                |
| M3  | First funding (deposits dropped); Create and Receive UI   | small-first vs single broadcast; address withheld until final; deposit before deployment found; gap rules                                                               |
| M4  | Route A sending, queue, cancel, finality; Send/History UI | one in flight and merging; cancel replaces gas-key transaction; reorg reverses a cancel; MTP expiry with backdated blocks                                               |
| M5  | Relayers (Route B)                                        | fake relayer via `httptest`; price cap; hand-off rules; one open-intent relayer at a time                                                                               |
| M6  | History index v3                                          | token and emitted-log roles survive reorg; refused token shown as refused                                                                                               |
| M7  | Restore                                                   | two deployment entries past 20 indexes; rotated generation; token-only address; cancel-all waits for finality                                                           |
| M8  | Background signer; tray mode (W5)                         | while locked only own-account sweeps and rebroadcasts; SLH-DSA work waits and notifies                                                                                  |
| M9  | ~~Upgrade flow (§4.4) and exchange outbox (W3)~~          | **Dropped (owner, 2026-12-14):** the Overview asks an exposed plain account to move its funds to a Virtual SPHINCS+ account itself; no move engine, no retired accounts |
| M10 | Offline v2                                                | 192 KiB round trip by file and animated QR; signer recomputes the digest and runs fault checks                                                                          |
| M11 | Assistant, contacts, rotation, advisories                 | assistant re-quotes at approval; contacts verified by factory event; move-to-new-version needs confirmation                                                             |

**Separate tracks:** M-Dev (private devnets for the soak: Berlin XHash genesis, bootnodes, two relayers, reorganisation scripts), M-T (token transfers, after v1), hardware mode (after v1), signed updates and advisories (spec §14, after D12).

**External blockers:** contract artifacts before M2; D12 before M11's advisories; private devnets (M-Dev) before the launch soak.

## 7. End-to-end scenarios (Playwright)

Prerequisites: a `config: { devChain: "berlin" }` fixture with the deployment list; dev calls `DevMine(n)`, `DevReorg(depth)`, `DevSendRaw21000`, `DevFaultNextSign`, `DevDrainGasKey`; helpers `createQuantumSafe`, `finalize`, `fundDeposit`.

- **Create:** a new 24-word phrase typed back with no "back up later"; reuse warns; imported-keys-only users get only a new phrase; no own address before activation; a too-small first deposit waits and says how much is needed; activation shows the address once final.
- **Upgrade:** exposed accounts first; never-sent accounts in one go; what stays behind listed first; retired accounts offered later deposits; progress survives restart; locked mid-move pauses and asks.
- **Send:** fee as an upper bound then Finalizing → Final; too little for fees blocks with a way to add LAX; Max keeps the fee aside; queueing and removal; speed-up to its cap; no sends until a cancel is final; a reorganised payment shows as waiting again; a signing fault sends nothing and blocks until restart; a drained fee reserve switches to relays; Sign message unavailable.
- **Receive:** "Who's sending?"; one-time exchange address; a pool address swept after a 21,000-gas payout; unlisted pools never offered the account address.
- **History:** failed batch; refused token; one row per moved-in deposit; maturing block reward.
- **Restore:** finds accounts, deposits and fee reserves; finds a deposit before activation; sending waits after restore, receiving doesn't; accounts across two versions.
- **Offline:** animated QR and file round trips.
- **Advisory:** a move to a new version names the destination and needs confirmation.

Hardware mode stays a manual device test, as today.

## 8. Sources (UX research)

- Pera Wallet Quantum Account: https://support.perawallet.app/en/article/create-or-upgrade-to-a-quantum-account-on-pera-wallet-19d53rn/
- Ambire, exchange deposits from smart accounts: https://intercom.help/ambire/en/articles/13752283-statement-on-native-token-deposits-to-exchanges
- MetaMask smart accounts: https://support.metamask.com/configure/accounts/switch-to-or-revert-from-a-smart-account
- Safe transaction queue: https://help.safe.global/en/articles/40818-transaction-queue
- Bitcoin Core wallet migration bug: https://bitcoincore.org/en/2026/01/05/wallet-migration-bug/
- Bitcoin Design Guide, sending: https://bitcoin.design/guide/daily-spending-wallet/sending/
- CoinCover, self-backup in the wild: https://www.coincover.com/hubfs/CoinCover_Self%20backup%20in%20the%20wild.pdf
- CMU, address poisoning: https://cylab.cmu.edu/news/2026/01/07-blockchain-address-poisoning.html
- Ledger on blind signing: https://www.ledger.com/academy/enable-blind-signing-why-when-and-how-to-stay-safe
