// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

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
//     phrase, its deployment, its deposit addresses and its settings.
//   - intents.sealed: one record per account and nonce, with every
//     signed variant of it and the calls it makes, written before any of
//     them is broadcast (as resubmit.go keeps sends), so the finality
//     rules (spec §8.7) always know every variant that could still run.
//
// A phrase is an account's owner phrase exactly when a record here names
// it; the vault keeps no mark of it.

// Account states.
const (
	PQCreated   = "created"   // keys made and checked; not deployed
	PQDeploying = "deploying" // its deployAndFund sent, not yet final
	PQDeployed  = "deployed"  // deployed, final: its address can be shown
	PQWatch     = "watch"     // keys changed elsewhere: watch-only (spec §6.3)
)

// Deposit address kinds (spec §9.2, §9.3).
const (
	DepositOneTime = "onetime"
	DepositPool    = "pool"
)

// pqDeposit is one deposit address of an account.
type pqDeposit struct {
	J       uint32 `json:"j"`
	Address string `json:"address"`
	Kind    string `json:"kind"`
	Name    string `json:"name,omitempty"`
	Issued  int64  `json:"issued"` // unix seconds
	Funded  bool   `json:"funded"`
}

// pqOutbox is one exchange outbox (spec §8.10): a one-time plain address
// the account's intent pays the amount and one transfer's gas, which then
// pays the exchange with a plain transaction exchanges credit.
type pqOutbox struct {
	K        uint32 `json:"k"`
	Address  string `json:"address"`
	Exchange string `json:"exchange"`          // the only address it may pay; "" to return it to the account (found by restore)
	Amount   string `json:"amount"`            // wei the exchange gets
	Forward  string `json:"forward,omitempty"` // its forwarding transaction
	Created  int64  `json:"created"`
	Done     bool   `json:"done"`
}

// pqSettings are an account's own settings (implementation plan §4.10).
type pqSettings struct {
	FeeReserve       bool `json:"feeReserve"`       // Route A on: the gas key holds a float
	SweepWhileLocked bool `json:"sweepWhileLocked"` // background signer keys kept (§10.4)
	RelaysOnly       bool `json:"relaysOnly"`       // set on a gas-key drain (§8.5)
}

// pqAccount is one quantum-safe account's record.
type pqAccount struct {
	Address       string        `json:"address"`
	Name          string        `json:"name,omitempty"`
	SeedID        string        `json:"seedId"` // the owner phrase
	ChainID       uint64        `json:"chainId"`
	Branch        uint8         `json:"branch"`
	Index         uint32        `json:"index"`      // i (or r)
	Generation    uint32        `json:"generation"` // g
	Factory       string        `json:"factory"`
	Verifier      string        `json:"verifier"`
	PQKey         hexutil.Bytes `json:"pqKey"`
	ECDSASigner   string        `json:"ecdsaSigner"`
	GasKey        string        `json:"gasKey"`
	State         string        `json:"state"`
	DeployTx      string        `json:"deployTx,omitempty"`
	DeployedBlock uint64        `json:"deployedBlock,omitempty"`
	Deposits      []pqDeposit   `json:"deposits,omitempty"`
	Outboxes      []pqOutbox    `json:"outboxes,omitempty"`
	Settings      pqSettings    `json:"settings"`
	Created       int64         `json:"created"`
	// Queue are payments asked for while an intent waits for its block:
	// unsigned, they go out together in the next one (spec §8.8)
	Queue []pqQueued `json:"queue,omitempty"`
	// Drained is set when the gas key changed in a way the wallet didn't
	// make (spec §8.5): its float is no longer topped up
	Drained bool `json:"drained,omitempty"`
	// Restore is set on an account a restore found deployed (spec §6.3
	// step 5): "cancel" until anything pending is cancelled, "waiting"
	// until that cancel, at RestoreNonce, is final
	Restore      string `json:"restore,omitempty"`
	RestoreNonce uint64 `json:"restoreNonce,omitempty"`
}

// pqQueued is one payment waiting for the next intent.
type pqQueued struct {
	ID       string `json:"id"`
	To       string `json:"to"`
	ValueWei string `json:"valueWei"`
	Added    int64  `json:"added"`
}

// pqStoreFile is pq.sealed.
type pqStoreFile struct {
	Version  int         `json:"version"`
	Accounts []pqAccount `json:"accounts"`
	// Migration is the move of plain accounts' LAX into a quantum-safe
	// account in progress, or the last one (pqmigrate.go)
	Migration *pqMigration `json:"migration,omitempty"`
	// Retired are the plain accounts moved into quantum-safe ones
	Retired []pqRetired `json:"retired,omitempty"`
	// Exposed are plain accounts that signed a message here: their public
	// keys are out though they may never have sent
	Exposed []string `json:"exposed,omitempty"`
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
	Raw         hexutil.Bytes `json:"raw,omitempty"`
	TxHash      string        `json:"txHash,omitempty"`
	GasKeyNonce *uint64       `json:"gasKeyNonce,omitempty"`
	Signed      int64         `json:"signed"`
	// TopUpTo is the gas key a fee-reserve top-up in Calls pays, which
	// isn't one of the user's payments
	TopUpTo string `json:"topUpTo,omitempty"`
	// Route B: until when the relayer's quote held, the head the intent
	// was handed over at, and whether anyone may submit it (open)
	QuoteValidUntil uint64 `json:"quoteValidUntil,omitempty"`
	SubmittedHead   uint64 `json:"submittedHead,omitempty"`
	Open            bool   `json:"open,omitempty"`
}

// intentRecord is everything signed for one account's nonce.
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
}

// maxIntents bounds the intents kept: final ones go first, oldest first.
const maxIntents = 4096

var (
	ErrSeedOwnsPQ    = errors.New("wallet: this recovery phrase owns quantum-safe accounts: it can't be removed while they're in the wallet")
	ErrUnknownPQ     = errors.New("wallet: no such quantum-safe account in this wallet")
	ErrIntentUnknown = errors.New("wallet: no such signed intent")
)

// pqState is the wallet's quantum-safe state in memory: the lock that
// orders every account's changes (pqMu → keyMu → mu → sess.mu), and which
// phrases own accounts, for the views that can't read sealed files under
// w.mu.
type pqState struct {
	mu      sync.Mutex
	owners  atomic.Pointer[map[string]bool]
	retired atomic.Pointer[map[string]string] // address → the account it moved into
	signed  atomic.Pointer[map[string]bool]   // plain accounts that signed a message here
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
	w.noteOwners(f.Accounts)
	w.noteRetired(f.Retired)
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
	w.noteOwners(f.Accounts)
	w.noteRetired(f.Retired)
	w.noteSigned(f.Exposed)
	return nil
}

func (w *Wallet) noteOwners(accounts []pqAccount) {
	owners := make(map[string]bool, len(accounts))
	for _, a := range accounts {
		owners[a.SeedID] = true
	}
	w.pq.owners.Store(&owners)
}

// ownsPQ reports whether the phrase seedID owns quantum-safe accounts, as
// last read; false before the store is first read.
func (w *Wallet) ownsPQ(seedID string) bool {
	if m := w.pq.owners.Load(); m != nil {
		return (*m)[seedID]
	}
	return false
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

// recordIntent keeps a signed variant of account's nonce, before it goes
// anywhere: a variant the wallet couldn't keep is never broadcast.
func (w *Wallet) recordIntent(account string, nonce uint64, v intentVariant) error {
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	return w.recordIntentLocked(account, nonce, v)
}

// recordIntentLocked is recordIntent; the caller holds w.pq.mu.
func (w *Wallet) recordIntentLocked(account string, nonce uint64, v intentVariant) error {
	list, err := w.loadIntentsLocked()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(r intentRecord) bool {
		return strings.EqualFold(r.Account, account) && r.Nonce == nonce
	})
	if i < 0 {
		list = append(list, intentRecord{Account: account, Nonce: nonce, State: IntentPending})
		i = len(list) - 1
	}
	r := &list[i]
	if r.State == IntentFinal || r.State == IntentExpired {
		return fmt.Errorf("wallet: nonce %d of %s is already %s", nonce, account, r.State)
	}
	for i, o := range r.Variants {
		if o.Digest == v.Digest {
			// The same intent sent again (a speed-up): what goes out again
			// from now on is the newest transaction carrying it
			if v.Raw != nil {
				r.Variants[i].Raw, r.Variants[i].TxHash, r.Variants[i].GasKeyNonce = v.Raw, v.TxHash, v.GasKeyNonce
				r.Variants[i].SubmittedHead, r.Variants[i].Relayer = v.SubmittedHead, v.Relayer
				return w.saveIntentsLocked(list)
			}
			return nil
		}
	}
	r.Variants = append(r.Variants, v)
	return w.saveIntentsLocked(list)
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
	slices.SortFunc(out, func(a, b intentRecord) int { return cmp.Compare(a.Nonce, b.Nonce) })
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
	i := slices.IndexFunc(list, func(r intentRecord) bool {
		return strings.EqualFold(r.Account, account) && r.Nonce == nonce
	})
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
