// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// Removing a quantum-safe account takes it from this computer, as a
// phrase's standard account is: its phrase brings it back (Find accounts,
// or an import of the phrase), with whatever its address holds, activated
// or not. What the wallet alone knows of it goes with it, so it isn't
// removed while a payment of its waits for its block or in its queue, nor
// while its activation is on its way. Its number under the phrase is kept,
// so a new account never takes it, and whether it was used, so the gap
// rule still counts it as restore would see it.

var (
	ErrPQRemovePending = errors.New("wallet: a payment from this account isn't in a block yet: wait for it, or cancel it, before removing the account")
	// ErrPQRemoveActivating: its activation was sent and isn't final yet:
	// what follows it (and sends it again) would go with the account
	ErrPQRemoveActivating = errors.New("wallet: this account's activation isn't final yet: wait for it before removing the account")
	// ErrPQRemoveHeld: its activation or fee-reserve transfer was given up
	// on behind a gap in the paying account's nonces and is still in this
	// computer's node, where it may yet run (gapHolds, R68): removed, the
	// account would be activated or funded out of sight
	ErrPQRemoveHeld = errors.New("wallet: an activation or fee-reserve transfer of this account still waits in this computer's node behind an earlier transaction of the paying account's, and may yet run: wait until it has run or is gone, at the latest when the app restarts, before removing the account")
)

// pqRemoved is a removed account's place under its phrase.
type pqRemoved struct {
	SeedID  string `json:"seedId"`
	ChainID uint64 `json:"chainId"`
	Branch  uint8  `json:"branch"`
	Index   uint32 `json:"index"`
	// Used: it had been activated, or was on its way (pqUsed)
	Used bool `json:"used"`
}

// PQRemovalView is what removing an account would leave behind, for the
// dialog to say before it's asked.
type PQRemovalView struct {
	// Blocked is why it can't be removed now: "pending" (a payment not in
	// a block yet, or queued), "activating" (its activation not final
	// yet), "held" (its activation or fee-reserve transfer given up on
	// behind a gap, still in this computer's node: ErrPQRemoveHeld); "" if
	// it can
	Blocked string `json:"blocked,omitempty"`
	// BalanceWei is what its address holds, and FeeReserveWei what its fee
	// reserve does: out of sight once it's removed, until its phrase brings
	// it back; "" when the node can't tell. The app doesn't suggest
	// removing an account whose address holds anything (spec §7.5)
	BalanceWei    string `json:"balanceWei"`
	FeeReserveWei string `json:"feeReserveWei"`
}

// pqRemovalBlock is why account a can't be removed now, "" if it can: a
// payment below used, the account's nonce at the head (haveUsed), is in a
// block though the engine may not have said so yet. The caller holds
// w.pq.mu.
func (w *Wallet) pqRemovalBlock(store *pqStoreFile, a *pqAccount, used uint64, haveUsed bool) (string, error) {
	if a.State == PQDeploying {
		return "activating", nil
	}
	// Given up on behind a gap, still in the node's pool (gapHolds): it
	// would activate or fund the account out of sight (R68)
	if w.gapHeldFor(pqID(*a)) {
		return "held", nil
	}
	if len(a.Queue) > 0 {
		return "pending", nil
	}
	intents, err := w.intentsOfLocked(a.Address)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(intents, func(r intentRecord) bool {
		// Only what relay services refused waits for nothing
		return r.State == IntentPending && len(liveVariants(r)) > 0 && !(haveUsed && r.Nonce < used)
	}) {
		return "pending", nil
	}
	return "", nil
}

// PQRemoval says whether an account can be removed now, and what its fee
// reserve holds.
func (w *Wallet) PQRemoval(id string) (PQRemovalView, error) {
	if err := w.requireOpen(); err != nil {
		return PQRemovalView{}, err
	}
	used, haveUsed := w.pqNonceAtHead(id)
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	if err != nil {
		w.pq.mu.Unlock()
		return PQRemovalView{}, err
	}
	a, err := findPQ(&store, id)
	if err != nil {
		w.pq.mu.Unlock()
		return PQRemovalView{}, err
	}
	blocked, err := w.pqRemovalBlock(&store, a, used, haveUsed)
	address, gasKey := a.Address, a.GasKey
	w.pq.mu.Unlock()
	if err != nil {
		return PQRemovalView{}, err
	}
	v := PQRemovalView{Blocked: blocked}
	if ec, _, _, done, err := w.pqNode(); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if b, err := ec.BalanceAt(ctx, util.HexToAddress(address), nil); err == nil {
			v.BalanceWei = b.String()
		}
		if b, err := ec.BalanceAt(ctx, util.HexToAddress(gasKey), nil); err == nil {
			v.FeeReserveWei = b.String()
		}
		cancel()
		done()
	}
	return v, nil
}

// PQRemove takes a quantum-safe account from this computer once the
// password opens its phrase, which can bring it back. It runs under
// w.pq.opMu, as what signs or sends for the accounts does: no payment,
// activation or engine pass is half way through with it.
func (w *Wallet) PQRemove(id, password string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	if len(password) > maxPasswordLen {
		return ErrWrongPassword
	}
	w.pq.opMu.Lock()
	defer w.pq.opMu.Unlock()
	used, haveUsed := w.pqNonceAtHead(id)
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return err
	}
	a, err := findPQ(&store, id)
	if err != nil {
		return err
	}
	switch blocked, err := w.pqRemovalBlock(&store, a, used, haveUsed); {
	case err != nil:
		return err
	case blocked == "activating":
		return ErrPQRemoveActivating
	case blocked == "held":
		return ErrPQRemoveHeld
	case blocked != "":
		return ErrPQRemovePending
	}
	// The password proves the user holds the phrase that brings it back
	err = w.underKeyMu(func() error {
		seed, err := w.ownerSeed(a.SeedID, password)
		if err == nil {
			seed.Destroy()
		}
		return err
	})
	if err != nil {
		return err
	}

	address := a.Address
	store.Removed = append(store.Removed, pqRemoved{SeedID: a.SeedID, ChainID: a.ChainID, Branch: a.Branch, Index: a.Index, Used: pqUsed(*a)})
	store.Accounts = slices.DeleteFunc(store.Accounts, func(x pqAccount) bool { return pqID(x) == id })
	if err := w.savePQLocked(store); err != nil {
		return err
	}
	logging.Info("Removed a quantum-safe account", "address", address)

	w.mu.Lock()
	if w.meta.Selected == id || strings.EqualFold(w.meta.Selected, address) {
		w.meta.Selected = ""
	}
	w.meta.AccountOrder = slices.DeleteFunc(w.meta.AccountOrder, func(x string) bool { return x == id })
	if err := w.saveMeta(); err != nil {
		logging.Warn("Failed to save the wallet's labels", "err", err)
	}
	w.mu.Unlock()
	go w.BackgroundRefresh()
	return nil
}

// removedFor is the removed accounts of a phrase on a chain and branch, as
// records the index and gap rules read (PQCreate).
func removedFor(store *pqStoreFile, seedID string, chainID uint64, branch uint8) []pqAccount {
	var out []pqAccount
	for _, r := range store.Removed {
		if r.SeedID == seedID && r.ChainID == chainID && r.Branch == branch {
			state := PQCreated
			if r.Used {
				state = PQDeployed
			}
			out = append(out, pqAccount{SeedID: r.SeedID, ChainID: r.ChainID, Branch: r.Branch, Index: r.Index, State: state})
		}
	}
	return out
}
