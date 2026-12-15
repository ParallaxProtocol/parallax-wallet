// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

// The quantum-safe accounts' own records (PQ-ACCOUNT-IMPLEMENTATION.md
// §5.2), sealed apart from everything an earlier version of the app reads:
// such a version reads the labels (walletMeta) and the vault into its own
// structs and writes them back, dropping any field it doesn't know. So
// nothing of these accounts is kept in either.
//
//   - pq.sealed: one record per account: its keys' place under its owner
//     phrase, its deployment, its settings and its queue.
//   - intents.sealed: one record per account and nonce, with every
//     signed variant of it, the calls it makes and the queued payments it
//     carries, written before any of them is broadcast, so the finality
//     rules (spec §8.7) always know every variant that could still run.
//
// A phrase is an account's owner phrase exactly when a record here names
// it; the vault keeps no mark of it.

// Account states.
const (
	PQCreated   = "created"   // keys made and checked; not deployed
	PQDeploying = "deploying" // its deployAndFund sent, not yet final
	PQDeployed  = "deployed"  // deployed and final, checked: it sends and receives
	PQWatch     = "watch"     // keys changed elsewhere: watch-only (spec §6.3)
)

// pqSettings are an account's own settings (implementation plan §4.10).
// A gas-key drain isn't one: it's pqAccount.Drained, which the user can
// clear (PQTrustFeeReserve).
type pqSettings struct {
	FeeReserve bool `json:"feeReserve"` // Route A on: the gas key holds a float
}

// pqAccount is one quantum-safe account's record.
type pqAccount struct {
	Address     string        `json:"address"`
	Name        string        `json:"name,omitempty"`
	SeedID      string        `json:"seedId"` // the owner phrase
	ChainID     uint64        `json:"chainId"`
	Branch      uint8         `json:"branch"`
	Index       uint32        `json:"index"`      // i (or r)
	Generation  uint32        `json:"generation"` // g
	Factory     string        `json:"factory"`
	Verifier    string        `json:"verifier"`
	PQKey       hexutil.Bytes `json:"pqKey"`
	ECDSASigner string        `json:"ecdsaSigner"`
	GasKey      string        `json:"gasKey"`
	State       string        `json:"state"`
	DeployTx    string        `json:"deployTx,omitempty"`
	// DeployFrom and DeployNonce are the plain account and nonce the
	// activation (DeployTx) was sent from, and DeployRaw that signed
	// transaction: with them the activation is followed when DeployTx has
	// no receipt, sped up, cancelled or dropped (pqaccount.go,
	// followDeployment), and sent again while it waits
	DeployFrom    string        `json:"deployFrom,omitempty"`
	DeployNonce   uint64        `json:"deployNonce,omitempty"`
	DeployRaw     hexutil.Bytes `json:"deployRaw,omitempty"`
	DeployedBlock uint64        `json:"deployedBlock,omitempty"`
	// DeployGap is one past the head at which the activation was first
	// seen waiting behind a gap in the paying account's nonces (an earlier transaction
	// of it gone from the pool and the chain, which nothing sends again):
	// past keptGapBlocks of it, the activation is given up on
	// (pqaccount.go, behindGap). 0 while there's none
	DeployGap uint64 `json:"deployGap,omitempty"`
	// FloatTx is a plain transfer of the fee reserve's float to the gas key
	// (the activation's second transaction, or PQFundReserve's), sent from
	// FloatFrom at FloatNonce, and FloatRaw that signed transaction: sent
	// again while its nonce is unused and nothing waits at it, as an
	// activation is, until that nonce is final (pqaccount.go, followFloat)
	FloatTx    string        `json:"floatTx,omitempty"`
	FloatFrom  string        `json:"floatFrom,omitempty"`
	FloatNonce uint64        `json:"floatNonce,omitempty"`
	FloatRaw   hexutil.Bytes `json:"floatRaw,omitempty"`
	// FloatGap is DeployGap for the fee-reserve transfer
	FloatGap uint64 `json:"floatGap,omitempty"`
	// ReserveUnfunded: the fee reserve wasn't funded with the activation (its
	// transfer wasn't signed or sent, or another transaction took its
	// nonce), and nothing funded it since. Cleared once a float transfer of
	// the wallet's is final, or the reserve holds what one payment takes
	ReserveUnfunded bool       `json:"reserveUnfunded,omitempty"`
	Settings        pqSettings `json:"settings"`
	Created         int64      `json:"created"`
	// Added orders it among its phrase's accounts (seedRef.Added); 0 for
	// one made before it was kept, listed first
	Added int64 `json:"added,omitempty"`
	// Queue are payments asked for while an intent waits for its block:
	// unsigned, they go out together in the next one (spec §8.8)
	Queue []pqQueued `json:"queue,omitempty"`
	// Drained is set when the gas key changed in a way the wallet didn't
	// make (spec §8.5): its float is no longer topped up, and payments go
	// through the relay services until the user trusts it again
	// (PQTrustFeeReserve). DrainReason says what was seen (DrainTakenOver,
	// DrainUnexpected).
	Drained     bool   `json:"drained,omitempty"`
	DrainReason string `json:"drainReason,omitempty"`
	// GasNonceKnown: the gas key's transactions below this nonce are
	// accounted for, though the wallet didn't sign them here (another
	// computer's payments through the account, found on chain), or the user
	// trusted the fee reserve again at it
	GasNonceKnown uint64 `json:"gasNonceKnown,omitempty"`
	// Restore is set on an account a restore found deployed (spec §6.3
	// step 5): "cancel" until anything pending is cancelled, "waiting"
	// until that cancel, at RestoreNonce, is final. While "cancel",
	// RestoreNonce is the account's nonce as the restore found it (0 in
	// records kept before it was): a kept cancel below it isn't this
	// restore's (keptRestoreCancel)
	Restore      string `json:"restore,omitempty"`
	RestoreNonce uint64 `json:"restoreNonce,omitempty"`
}

// Why an account's gas key counts as drained (pqAccount.DrainReason).
const (
	// DrainTakenOver: a transaction the wallet didn't sign used the gas-key
	// nonce of one of its payments, which then never ran
	DrainTakenOver = "takenOver"
	// DrainUnexpected: the gas key sent transactions the wallet can't
	// account for: none of them ran one of the account's intents
	DrainUnexpected = "unexpected"
)

// pqQueued is one payment waiting for the next intent.
type pqQueued struct {
	ID       string `json:"id"`
	To       string `json:"to"`
	ValueWei string `json:"valueWei"`
	Added    int64  `json:"added"`
	// MaxFeeWei is the most fee the user reviewed for the batch it was
	// queued into (PQSend); "" for no bound
	MaxFeeWei string `json:"maxFeeWei,omitempty"`
	// GasPriceWei is the gas price the user chose on the Send page for it,
	// above the policy price; "" for the policy price. The batch it goes
	// out in pays the highest its entries chose (queuePrice)
	GasPriceWei string `json:"gasPriceWei,omitempty"`
}

// queueStuck notes, in memory, why queued payments couldn't go out on the
// last try (StuckNoFunds, StuckPriceChanged), by queue ID, for the view:
// each try works it out again.
type queueStuck struct {
	mu sync.Mutex
	m  map[string]string
}

// set notes ids stuck for why; "" clears them.
func (q *queueStuck) set(ids []string, why string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.m == nil {
		q.m = map[string]string{}
	}
	for _, id := range ids {
		if why == "" {
			delete(q.m, id)
		} else {
			q.m[id] = why
		}
	}
}

func (q *queueStuck) get(id string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.m[id]
}

// pqStoreFile is pq.sealed.
type pqStoreFile struct {
	Version  int         `json:"version"`
	Accounts []pqAccount `json:"accounts"`
	// Exposed are plain accounts that signed a message here: their public
	// keys are out though they may never have sent
	Exposed []string `json:"exposed,omitempty"`
	// Removed are accounts taken from this computer: their numbers stay
	// taken (pqremove.go)
	Removed []pqRemoved `json:"removed,omitempty"`
}

const pqStoreVersion = 1

// Intent states (spec §8.7).
const (
	IntentPending = "pending" // signed; may be broadcast, not in a block
	IntentMined   = "mined"   // a variant is in a block, not yet N deep
	IntentFinal   = "final"   // a variant is N deep: the nonce is used
	IntentExpired = "expired" // every variant's deadline is final past
)

// intentCall is one call of an intent, kept decoded for history (§10.2).
type intentCall struct {
	Target string        `json:"target"`
	Value  string        `json:"value"` // decimal wei
	Data   hexutil.Bytes `json:"data,omitempty"`
}

// intentVariant is one signed version of an account's nonce: the payment,
// a merge, a hand-off to another relayer, or a cancel.
type intentVariant struct {
	Digest   util.Hash    `json:"digest"`
	Route    string       `json:"route"`             // "A" (gas key), "B" (relayer), "open"
	Relayer  string       `json:"relayer,omitempty"` // B and open
	Deadline uint64       `json:"deadline"`
	Cancel   bool         `json:"cancel,omitempty"`
	Calls    []intentCall `json:"calls"`
	// Raw is the signed transaction (Route A) or execute calldata (B), to
	// send again; dropped once the nonce is final
	Raw    hexutil.Bytes `json:"raw,omitempty"`
	TxHash string        `json:"txHash,omitempty"`
	// PrevTxHashes are the transactions TxHash replaced (speed-ups): any of
	// them may be the one in a block
	PrevTxHashes []string `json:"prevTxHashes,omitempty"`
	GasKeyNonce  *uint64  `json:"gasKeyNonce,omitempty"`
	Signed       int64    `json:"signed"`
	// TopUpTo is the gas key a fee-reserve top-up in Calls pays, which
	// isn't one of the user's payments
	TopUpTo string `json:"topUpTo,omitempty"`
	// Route B: until when the relayer's quote held, the head the intent
	// was handed over at and the policy price then (decimal wei; empty in
	// records kept before it was), and whether anyone may submit it (open)
	QuoteValidUntil uint64 `json:"quoteValidUntil,omitempty"`
	SubmittedHead   uint64 `json:"submittedHead,omitempty"`
	SubmittedPrice  string `json:"submittedPrice,omitempty"`
	Open            bool   `json:"open,omitempty"`
	// QueueIDs are the queued payments (pqQueued.ID) the variant pays. A
	// queue entry a kept record carries is paid by that record, whatever
	// pq.sealed still says: the hand-off from the queue to an intent is
	// written to intents.sealed before anything goes out, and the queue's
	// own save may come later or never (a lock, a crash, a full disk)
	QueueIDs []string `json:"queueIds,omitempty"`
	// Refused is set on a variant a relay service definitely refused (a 4xx
	// answer): it's out of the payment's way (liveVariants), its Raw
	// dropped, but kept so that should the service run it all the same, the
	// chain's Executed event still names a variant the wallet signed, and
	// what it paid isn't paid again
	Refused bool `json:"refused,omitempty"`
	// Failed is set on a Route A variant whose transaction ran and
	// reverted, or another took its gas-key nonce, with its deadline behind
	// the chain's time: it won't go out again (failVariant). Like a refused
	// one it's out of the payment's way, so what's sent next is signed at
	// this nonce and only one of the two can ever run; unlike one, its
	// payments count among those not made, and it's shown as failed
	Failed bool `json:"failed,omitempty"`
}

// setAside reports whether v is out of its payment's way: refused by a
// relay service, or failed.
func (v intentVariant) setAside() bool { return v.Refused || v.Failed }

// liveVariants are r's variants but those set aside (refused by a relay
// service, or failed), oldest first.
func liveVariants(r intentRecord) []intentVariant {
	out := make([]intentVariant, 0, len(r.Variants))
	for _, v := range r.Variants {
		if !v.setAside() {
			out = append(out, v)
		}
	}
	return out
}

// failedVariants are r's failed variants, oldest first.
func failedVariants(r intentRecord) []intentVariant {
	var out []intentVariant
	for _, v := range r.Variants {
		if v.Failed && !v.Refused {
			out = append(out, v)
		}
	}
	return out
}

// newestLive is r's newest variant not set aside.
func newestLive(r intentRecord) (intentVariant, bool) {
	for i := len(r.Variants) - 1; i >= 0; i-- {
		if !r.Variants[i].setAside() {
			return r.Variants[i], true
		}
	}
	return intentVariant{}, false
}

// intentRecord is everything signed for one account's nonce. A nonce has
// at most one record that isn't expired: an expired record's nonce was
// never used, so what is signed at it later starts a record of its own
// beside it (openRecord), the expired one staying as it ended.
type intentRecord struct {
	Account  string          `json:"account"`
	Nonce    uint64          `json:"nonce"`
	State    string          `json:"state"`
	Variants []intentVariant `json:"variants"`
	// Winner is the digest of the variant in a block, once one is
	Winner util.Hash `json:"winner,omitempty"`
	Block  uint64    `json:"block,omitempty"`
	// Reorged is set when a reorganisation took the winner's block away,
	// for the user to be told (spec §8.7)
	Reorged bool `json:"reorged,omitempty"`
	// Success is the winner's Executed.success: false for a batch that failed
	Success bool `json:"success,omitempty"`
	// Foreign is set when the intent that used the nonce (Winner) is none
	// the wallet signed here: the same phrase on another computer, or the
	// keys in other hands. None of the variants' payments was made by it
	// (spec §8.5, §8.7)
	Foreign bool `json:"foreign,omitempty"`
}

// maxIntents bounds the intents kept: final ones go first, oldest first.
const maxIntents = 4096

var (
	ErrSeedOwnsPQ    = errors.New("wallet: this recovery phrase owns quantum-safe accounts: it can't be removed while they're in the wallet")
	ErrUnknownPQ     = errors.New("wallet: no such quantum-safe account in this wallet")
	ErrIntentUnknown = errors.New("wallet: no such signed intent")
)

// pqState is the wallet's quantum-safe state in memory: its locks, and
// which phrases own accounts, for the views that can't read sealed files
// under w.mu.
//
// Lock order: pq.opMu → pq.mu → keyMu → mu → sess.mu.
//
//   - opMu runs one operation that signs or sends for the accounts at a
//     time: the engine's pass (PQRefresh), a payment, a speed-up, a
//     cancel, an activation. It is held across the node, the relay
//     services and SLH-DSA signing, so nothing that only reads takes it.
//   - mu guards pq.sealed and intents.sealed, held only to read or change
//     them: never across the node, a relay service or signing. An
//     operation under opMu works on a copy of its account and writes back
//     what it changed (pqCommit), re-checking under mu what it relies on
//     (keepVariant), since names, settings and the queue change meanwhile.
//
// Nothing takes pq.mu (or opMu) while holding keyMu: unlocking, which
// holds keyMu, reads the store only once it has let it go. keyMu is held
// across the node only where a plain transaction is handed over, so that
// no other send takes its nonce meanwhile: Send, Replace, and sendKept
// (an activation's or fee-reserve transfer's), each for up to 30 seconds;
// a signature or an unlock waits that long at most.
type pqState struct {
	opMu sync.Mutex
	mu   sync.Mutex
	// createMu runs one PQCreate at a time, its checks outside mu
	createMu   sync.Mutex
	createEmit atomic.Pointer[func(PQCreateProgress)]
	owners     atomic.Pointer[map[string]bool]
	// legOwners are the phrases whose accounts' ECDSA legs are taken: those
	// that own accounts here, or did before they were removed
	legOwners atomic.Pointer[map[string]bool]
	signed    atomic.Pointer[map[string]bool] // plain accounts that signed a message here
	// relays are the relay services' recent failures, which the engine
	// waits out (pqrelay.go)
	relays relayTries
	// stuck are queued payments that couldn't go out on the last try
	stuck queueStuck
	// typedOwners are phrases typed into a restore, its dry run included,
	// by their fingerprint (seed.go), and whether it found quantum-safe
	// accounts of theirs: imported, their accounts at an ECDSA leg's path
	// are kept (legReserved) when it did, and while none has looked
	typedOwners sync.Map // fingerprint → bool
	// seedOwners is the same for the wallet's own phrases, by their ID, as
	// a restore of the phrase in the wallet (Find accounts) found
	seedOwners sync.Map // seedID → bool
	// held are activations and fee-reserve transfers given up on behind a
	// gap in their paying account's nonces (pqaccount.go, gapHeld)
	held gapHolds
}

func (w *Wallet) pqPath() string      { return filepath.Join(filepath.Dir(w.dir), sealedPQ) }
func (w *Wallet) intentsPath() string { return filepath.Join(filepath.Dir(w.dir), sealedIntents) }

// loadPQLocked reads pq.sealed. The caller holds w.pq.mu.
func (w *Wallet) loadPQLocked() (pqStoreFile, error) {
	// Locked, the store can't be read, even with its file missing: an
	// empty list would read as no accounts
	if err := w.requireOpen(); err != nil {
		return pqStoreFile{}, err
	}
	var f pqStoreFile
	damaged, err := w.readSealedOrRecover(w.pqPath(), sealedPQ, &f)
	if damaged {
		w.noteDamaged("pq")
	}
	if err != nil {
		return pqStoreFile{}, err
	}
	if f.Version == 0 {
		f.Version = pqStoreVersion
	}
	if f.Version != pqStoreVersion {
		return pqStoreFile{}, fmt.Errorf("wallet: quantum-safe accounts from a later version of the app (format %d)", f.Version)
	}
	w.noteOwners(f.Accounts, f.Removed)
	w.noteSigned(f.Exposed)
	return f, nil
}

// savePQLocked writes pq.sealed. The caller holds w.pq.mu.
func (w *Wallet) savePQLocked(f pqStoreFile) error {
	f.Version = pqStoreVersion
	for i := range f.Accounts {
		if err := f.Accounts[i].validate(); err != nil {
			return err
		}
	}
	if err := w.WriteSealed(w.pqPath(), sealedPQ, f); err != nil {
		return err
	}
	w.noteOwners(f.Accounts, f.Removed)
	w.noteSigned(f.Exposed)
	return nil
}

func (w *Wallet) noteOwners(accounts []pqAccount, removed []pqRemoved) {
	owners := make(map[string]bool, len(accounts))
	legs := make(map[string]bool, len(accounts)+len(removed))
	for _, a := range accounts {
		owners[a.SeedID], legs[a.SeedID] = true, true
	}
	for _, r := range removed {
		legs[r.SeedID] = true
	}
	w.pq.owners.Store(&owners)
	w.pq.legOwners.Store(&legs)
}

// ownsPQ reports whether the phrase seedID owns quantum-safe accounts in
// the wallet, as last read; false before the store is first read.
func (w *Wallet) ownsPQ(seedID string) bool {
	if m := w.pq.owners.Load(); m != nil {
		return (*m)[seedID]
	}
	return false
}

// legsTaken reports whether the phrase seedID's Ledger Live accounts at
// the ECDSA legs' paths are kept for its quantum-safe accounts (seed.go,
// legReserved): it owns some here or did before they were removed, a
// restore of it found some, or, where they can be made, none has looked.
// Where they can't be (no deployment on this network), none can be owned.
func (w *Wallet) legsTaken(seedID string) bool {
	if m := w.pq.legOwners.Load(); m != nil && (*m)[seedID] {
		return true
	}
	if owns, ok := w.pq.seedOwners.Load(seedID); ok {
		return owns.(bool)
	}
	return w.PQAvailable()
}

func (a *pqAccount) validate() error {
	switch {
	case !util.IsHexAddress(a.Address), a.SeedID == "", a.ChainID == 0:
		return fmt.Errorf("wallet: incomplete quantum-safe account record %q", a.Address)
	case a.Index >= 1000 || a.Generation >= 1000 || a.Branch > 1:
		return fmt.Errorf("wallet: quantum-safe account %s out of range", a.Address)
	}
	switch a.State {
	case PQCreated, PQDeploying, PQDeployed, PQWatch:
	default:
		return fmt.Errorf("wallet: unknown state %q of %s", a.State, a.Address)
	}
	return nil
}

// pqAccounts lists the quantum-safe accounts.
func (w *Wallet) pqAccounts() ([]pqAccount, error) {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	f, err := w.loadPQLocked()
	return f.Accounts, err
}

// notePQOpened reads the store as the wallet unlocks, which notes the
// phrases that own accounts (ownsPQ) and the plain accounts that signed a
// message here, and records what was replaced as it locked
// (applyReplaced). The caller doesn't hold keyMu.
func (w *Wallet) notePQOpened() {
	if _, err := w.pqAccounts(); err != nil && !errors.Is(err, ErrLocked) {
		logging.Warn("Failed to read the quantum-safe accounts", "err", err)
	}
	// Replacements of activations made as it locked, recorded now
	w.applyReplaced()
}

// maxQueue bounds an account's queue: what is queued goes out in one
// intent, which a block's gas, and a relay service, must take whole
// (about 40,000 gas a payment beside the signature's 1.6 million).
const maxQueue = 32

// cloneAccount is a copy of a that shares nothing with it.
func cloneAccount(a pqAccount) pqAccount {
	a.PQKey = slices.Clone(a.PQKey)
	a.DeployRaw = slices.Clone(a.DeployRaw)
	a.FloatRaw = slices.Clone(a.FloatRaw)
	a.Queue = slices.Clone(a.Queue)
	return a
}

// pqCommit writes back what an operation changed on its copy of account
// id, from before to after, onto the account as the store has it now:
// each field the operation changed takes its new value, the others keep
// what changed meanwhile (a name, a setting, a restore); queue entries it
// took out go, those it added come in, and any added or taken out by
// others stay so. ErrUnknownPQ if the account was removed meanwhile.
func (w *Wallet) pqCommit(id string, before, after pqAccount) error {
	if reflect.DeepEqual(before, after) {
		return nil
	}
	return w.updatePQ(func(s *pqStoreFile) error {
		cur, err := findPQ(s, id)
		if err != nil {
			return err
		}
		mergeAccount(cur, before, after)
		return nil
	})
}

// mergeAccount is pqCommit's merge of one account.
func mergeAccount(cur *pqAccount, before, after pqAccount) {
	cv, bv, av := reflect.ValueOf(cur).Elem(), reflect.ValueOf(before), reflect.ValueOf(after)
	for i := 0; i < cv.NumField(); i++ {
		if cv.Type().Field(i).Name == "Queue" {
			continue
		}
		if !reflect.DeepEqual(bv.Field(i).Interface(), av.Field(i).Interface()) {
			cv.Field(i).Set(av.Field(i))
		}
	}
	has := func(l []pqQueued, id string) bool {
		return slices.ContainsFunc(l, func(q pqQueued) bool { return q.ID == id })
	}
	queue := slices.DeleteFunc(slices.Clone(cur.Queue), func(q pqQueued) bool {
		return has(before.Queue, q.ID) && !has(after.Queue, q.ID)
	})
	for _, q := range after.Queue {
		if !has(before.Queue, q.ID) && !has(queue, q.ID) {
			queue = append(queue, q)
		}
	}
	cur.Queue = queue
}

// keptQueueIDs are the queued payments kept intents carry: paid by them,
// or on their way, wherever pq.sealed's queue still lists them.
//
// A variant a relay service refused carries none, unless it's what ran.
// One of a nonce another intent used (Foreign) still does: its payments
// weren't made, the record says so, and the user sends them again if
// they want to; the wallet doesn't on its own (spec §8.7). So does one a
// cancel won: the user asked for its payments not to be made.
//
// Two kinds carry none, as their payments weren't made and never will be
// (N2, N6): an expired record's, unless it was being cancelled, and, once
// a variant of ours that pays is final, the other variants'. What of them
// pq.sealed's queue still lists (its save after the send was lost) waits
// in the queue again; the rest the record shows as not made
// (unmadeCalls), for the user to send again.
func keptQueueIDs(intents []intentRecord) map[string]bool {
	out := map[string]bool{}
	for _, r := range intents {
		for id := range recordKeptIDs(r) {
			out[id] = true
		}
	}
	return out
}

// recordKeptIDs are the queued payments one kept record carries
// (keptQueueIDs).
func recordKeptIDs(r intentRecord) map[string]bool {
	out := map[string]bool{}
	if r.State == IntentExpired && !cancelling(r) {
		return out
	}
	won, decided := paidBy(r)
	for _, v := range r.Variants {
		if v.Refused && v.Digest != r.Winner {
			continue
		}
		if decided && v.Digest != won.Digest {
			continue
		}
		for _, id := range v.QueueIDs {
			out[id] = true
		}
	}
	return out
}

// cancelling reports whether r's newest live variant is a cancel: the
// user asked for its payments not to be made.
func cancelling(r intentRecord) bool {
	v, ok := newestLive(r)
	return ok && v.Cancel
}

// paidBy is the variant of ours that made r's payments, once that's final
// and it isn't a cancel: decided then, the other variants' payments that
// it doesn't carry weren't made.
func paidBy(r intentRecord) (intentVariant, bool) {
	if r.State != IntentFinal || r.Foreign || r.Winner == (util.Hash{}) {
		return intentVariant{}, false
	}
	for _, v := range r.Variants {
		if v.Digest == r.Winner {
			return v, !v.Cancel
		}
	}
	return intentVariant{}, false
}

// waitingQueue is a's queue less what kept intents carry.
func waitingQueue(a *pqAccount, intents []intentRecord) []pqQueued {
	kept := keptQueueIDs(intents)
	return slices.DeleteFunc(slices.Clone(a.Queue), func(q pqQueued) bool { return kept[q.ID] })
}

// updatePQ changes the store with f, under the lock that orders every
// account's changes, and saves it if f returns no error.
func (w *Wallet) updatePQ(f func(*pqStoreFile) error) error {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	s, err := w.loadPQLocked()
	if err != nil {
		return err
	}
	if err := f(&s); err != nil {
		return err
	}
	return w.savePQLocked(s)
}

// addPQAccount records a new account, refusing a second record of the
// same address or of the same keys' place.
func (w *Wallet) addPQAccount(a pqAccount) error {
	return w.updatePQ(func(s *pqStoreFile) error {
		for _, o := range s.Accounts {
			if strings.EqualFold(o.Address, a.Address) {
				return fmt.Errorf("%w: %s", ErrAccountExists, a.Address)
			}
			if o.SeedID == a.SeedID && o.ChainID == a.ChainID && o.Branch == a.Branch && o.Index == a.Index {
				return fmt.Errorf("wallet: index %d of this phrase already has an account", a.Index)
			}
		}
		s.Accounts = append(s.Accounts, a)
		return nil
	})
}

// --- intents.sealed ---

func (w *Wallet) loadIntentsLocked() ([]intentRecord, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	var list []intentRecord
	damaged, err := w.readSealedOrRecover(w.intentsPath(), sealedIntents, &list)
	if damaged {
		w.noteDamaged("intents")
	}
	return list, err
}

// saveIntentsLocked writes intents.sealed, keeping at most maxIntents:
// every record that isn't final, then the newest final ones.
func (w *Wallet) saveIntentsLocked(list []intentRecord) error {
	if len(list) > maxIntents {
		var open, done []intentRecord
		for _, r := range list {
			if r.State == IntentFinal || r.State == IntentExpired {
				done = append(done, r)
			} else {
				open = append(open, r)
			}
		}
		keep := max(maxIntents-len(open), 0)
		if len(done) > keep {
			done = done[len(done)-keep:]
		}
		list = append(open, done...)
	}
	return w.WriteSealed(w.intentsPath(), sealedIntents, list)
}

// loadIntents reads intents.sealed.
func (w *Wallet) loadIntents() ([]intentRecord, error) {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	return w.loadIntentsLocked()
}

// recordIntent keeps a signed variant of account's nonce, before it goes
// anywhere: a variant the wallet couldn't keep is never broadcast.
func (w *Wallet) recordIntent(account string, nonce uint64, v intentVariant) error {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	return w.recordIntentLocked(account, nonce, v)
}

// keepVariant keeps a signed variant of account's nonce before it goes
// out, as recordIntent does, unless the nonce keeps it already (the same
// intent sent again, a speed-up), which it reports. check, when given,
// runs first under the same lock on the store as it is now: an operation
// that took its copy of the account before signing re-checks there that
// what it signed is still wanted (queueCheck). Its refusal keeps nothing.
func (w *Wallet) keepVariant(account string, nonce uint64, v intentVariant, check func(*pqStoreFile) error) (bool, error) {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	if check != nil {
		s, err := w.loadPQLocked()
		if err != nil {
			return false, err
		}
		if err := check(&s); err != nil {
			return false, err
		}
	}
	kept, err := w.hasVariantLocked(account, nonce, v.Digest)
	if err != nil || kept {
		return kept, err
	}
	return false, w.recordIntentLocked(account, nonce, v)
}

// queueCheck is keepVariant's check for an intent paying the queue
// entries ids of account id: the account is still here, and each entry
// still waits in its queue, none taken out (PQUnqueue) while it was
// signed, but fresh, the payment being asked for now, which isn't kept
// in the queue yet.
func queueCheck(id string, ids []string, fresh string) func(*pqStoreFile) error {
	return func(s *pqStoreFile) error {
		a, err := findPQ(s, id)
		if err != nil {
			return err
		}
		for _, q := range ids {
			if q != fresh && !slices.ContainsFunc(a.Queue, func(e pqQueued) bool { return e.ID == q }) {
				return fmt.Errorf("%w: it was taken out as it was signed", ErrPQUnknownQueue)
			}
		}
		return nil
	}
}

// failVariant marks a Route A variant failed (intentVariant.Failed),
// dropping its Raw: it's never sent again.
func (w *Wallet) failVariant(account string, nonce uint64, digest util.Hash) {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	list, err := w.loadIntentsLocked()
	if err != nil {
		return
	}
	i := openRecord(list, account, nonce)
	if i < 0 {
		return
	}
	for j := range list[i].Variants {
		if v := &list[i].Variants[j]; v.Digest == digest {
			v.Failed, v.Raw = true, nil
		}
	}
	if err := w.saveIntentsLocked(list); err != nil {
		logging.Warn("Failed to note a quantum-safe payment that failed", "err", err)
	}
}

// refuseVariant marks a variant a relay service refused (intentVariant.
// Refused), dropping its Raw: it's never sent again. One known taken
// meanwhile (a transaction named) is left as it is.
func (w *Wallet) refuseVariant(account string, nonce uint64, digest util.Hash) {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	list, err := w.loadIntentsLocked()
	if err != nil {
		return
	}
	for i := range list {
		r := &list[i]
		if !strings.EqualFold(r.Account, account) || r.Nonce != nonce {
			continue
		}
		for j := range r.Variants {
			if v := &r.Variants[j]; v.Digest == digest && v.TxHash == "" {
				v.Refused, v.Raw = true, nil
			}
		}
	}
	if err := w.saveIntentsLocked(list); err != nil {
		logging.Warn("Failed to note an intent a relay service refused", "err", err)
	}
}

// dropVariant forgets a variant that was never broadcast; a record left
// with none goes too.
func (w *Wallet) dropVariant(account string, nonce uint64, digest util.Hash) {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	list, err := w.loadIntentsLocked()
	if err != nil {
		return
	}
	out := list[:0]
	for _, r := range list {
		if strings.EqualFold(r.Account, account) && r.Nonce == nonce {
			r.Variants = slices.DeleteFunc(r.Variants, func(v intentVariant) bool { return v.Digest == digest })
			if len(r.Variants) == 0 {
				continue
			}
		}
		out = append(out, r)
	}
	if err := w.saveIntentsLocked(out); err != nil {
		logging.Warn("Failed to forget an intent the node refused", "err", err)
	}
}

// applyIntentStates writes what the engine learnt of account's nonces
// from the chain (trackIntents): each changed record's state, winner,
// block and flags, onto the record of the same nonce as intents.sealed
// has it now, whose variants (one kept meanwhile among them) stay. A
// final or expired record drops its variants' raw transactions. It
// returns the records changed as they are now kept, in changed's order
// (one no longer kept left out), and all of account's records then: read
// under the same lock as they're written, so what's told of them (a
// payment not made) needs no second read, which the wallet locking in
// between would refuse (R41).
func (w *Wallet) applyIntentStates(account string, changed []intentRecord) (applied, all []intentRecord, err error) {
	if len(changed) == 0 {
		return nil, nil, nil
	}
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	list, err := w.loadIntentsLocked()
	if err != nil {
		return nil, nil, err
	}
	var at []int
	for _, c := range changed {
		i := openRecord(list, account, c.Nonce)
		if i < 0 {
			continue
		}
		r := &list[i]
		r.State, r.Winner, r.Block, r.Success, r.Reorged, r.Foreign = c.State, c.Winner, c.Block, c.Success, c.Reorged, c.Foreign
		if r.State == IntentFinal || r.State == IntentExpired {
			for j := range r.Variants {
				r.Variants[j].Raw = nil
			}
		}
		at = append(at, i)
	}
	if err := w.saveIntentsLocked(list); err != nil {
		return nil, nil, err
	}
	for _, i := range at {
		applied = append(applied, list[i])
	}
	for _, r := range list {
		if strings.EqualFold(r.Account, account) {
			all = append(all, r)
		}
	}
	slices.SortStableFunc(all, func(a, b intentRecord) int { return cmp.Compare(a.Nonce, b.Nonce) })
	return applied, all, nil
}

// recordIntentLocked is recordIntent; the caller holds w.pq.mu.
func (w *Wallet) recordIntentLocked(account string, nonce uint64, v intentVariant) error {
	list, err := w.loadIntentsLocked()
	if err != nil {
		return err
	}
	// An expired record's nonce is unused: a new record starts beside it
	i := openRecord(list, account, nonce)
	if i < 0 {
		list = append(list, intentRecord{Account: account, Nonce: nonce, State: IntentPending})
		i = len(list) - 1
	}
	r := &list[i]
	if r.State == IntentFinal {
		return fmt.Errorf("wallet: nonce %d of %s is already %s", nonce, account, r.State)
	}
	for i, o := range r.Variants {
		if o.Digest == v.Digest {
			// The same intent sent again (a speed-up, an open intent offered
			// to another service): what goes out again from now on is the
			// newest transaction carrying it; those it replaced are kept, as
			// any of them may be the one in a block
			if v.Raw != nil {
				if o.TxHash != "" && o.TxHash != v.TxHash && !slices.Contains(o.PrevTxHashes, o.TxHash) {
					r.Variants[i].PrevTxHashes = append(r.Variants[i].PrevTxHashes, o.TxHash)
				}
				r.Variants[i].Raw, r.Variants[i].TxHash, r.Variants[i].GasKeyNonce = v.Raw, v.TxHash, v.GasKeyNonce
				r.Variants[i].Refused = false
				r.Variants[i].SubmittedHead, r.Variants[i].SubmittedPrice, r.Variants[i].Relayer = v.SubmittedHead, v.SubmittedPrice, v.Relayer
				return w.saveIntentsLocked(list)
			}
			return nil
		}
	}
	r.Variants = append(r.Variants, v)
	return w.saveIntentsLocked(list)
}

// hasVariantLocked reports whether account's nonce already keeps a variant
// with digest: a re-send of it (a speed-up) changes what's kept only once
// the node has taken it. The caller holds w.pq.mu.
func (w *Wallet) hasVariantLocked(account string, nonce uint64, digest util.Hash) (bool, error) {
	list, err := w.loadIntentsLocked()
	if err != nil {
		return false, err
	}
	i := openRecord(list, account, nonce)
	return i >= 0 && slices.ContainsFunc(list[i].Variants, func(v intentVariant) bool { return v.Digest == digest }), nil
}

// openRecord is the index in list of account's record of nonce that isn't
// expired, -1 if there's none: the one record of the nonce that what is
// signed at it goes to, and the chain's word on it (intentRecord).
func openRecord(list []intentRecord, account string, nonce uint64) int {
	for i := len(list) - 1; i >= 0; i-- {
		if r := list[i]; strings.EqualFold(r.Account, account) && r.Nonce == nonce && r.State != IntentExpired {
			return i
		}
	}
	return -1
}

// intentsOf lists account's kept intents, oldest nonce first.
func (w *Wallet) intentsOf(account string) ([]intentRecord, error) {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	return w.intentsOfLocked(account)
}

// intentsOfLocked is intentsOf; the caller holds w.pq.mu.
func (w *Wallet) intentsOfLocked(account string) ([]intentRecord, error) {
	list, err := w.loadIntentsLocked()
	if err != nil {
		return nil, err
	}
	var out []intentRecord
	for _, r := range list {
		if strings.EqualFold(r.Account, account) {
			out = append(out, r)
		}
	}
	// Stable: of a nonce's records, the expired ones come before the one
	// that followed them
	slices.SortStableFunc(out, func(a, b intentRecord) int { return cmp.Compare(a.Nonce, b.Nonce) })
	return out, nil
}

// settleIntent moves account's nonce to state, with the variant digest
// that won (zero for none) at block. A final or expired record drops its
// variants' raw transactions: nothing of it can be sent again.
func (w *Wallet) settleIntent(account string, nonce uint64, state string, winner util.Hash, block uint64) error {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	list, err := w.loadIntentsLocked()
	if err != nil {
		return err
	}
	i := openRecord(list, account, nonce)
	if i < 0 {
		return ErrIntentUnknown
	}
	r := &list[i]
	if winner != (util.Hash{}) && !slices.ContainsFunc(r.Variants, func(v intentVariant) bool { return v.Digest == winner }) {
		return fmt.Errorf("%w: no variant %s of nonce %d", ErrIntentUnknown, winner.Hex(), nonce)
	}
	r.State, r.Winner, r.Block = state, winner, block
	if state == IntentFinal || state == IntentExpired {
		for j := range r.Variants {
			r.Variants[j].Raw = nil
		}
	}
	return w.saveIntentsLocked(list)
}
