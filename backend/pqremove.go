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
// or an import of the phrase). What the wallet alone knows of it goes with
// it, so it isn't removed while a payment of its waits for its block or in
// its queue, nor while a move into it is under way. Its number under the
// phrase is kept, so a new account never takes it, and whether it was
// used, so the gap rule still counts it as restore would see it.

var (
	ErrPQRemovePending = errors.New("wallet: a payment from this account isn't in a block yet: wait for it, or cancel it, before removing the account")
	ErrPQRemoveMoving  = errors.New("wallet: a move into this account is under way: let it finish before removing the account")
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
	// a block yet, or queued), "moving" (a move into it); "" if it can
	Blocked string `json:"blocked,omitempty"`
	// FeeReserveWei is what its fee reserve holds, out of sight once it's
	// removed until it's brought back; "" when the node can't tell
	FeeReserveWei string `json:"feeReserveWei"`
	// Retired is how many plain accounts were upgraded into it: they lose
	// their Retired mark
	Retired int `json:"retired"`
}

// pqRemovalBlock is why account a can't be removed now, "" if it can: a
// payment below used, the account's nonce at the head (haveUsed), is in a
// block though the engine may not have said so yet. The caller holds
// w.pq.mu.
func (w *Wallet) pqRemovalBlock(store *pqStoreFile, a *pqAccount, used uint64, haveUsed bool) (string, error) {
	if m := store.Migration; m != nil && m.Stage != MoveDone && m.Into == pqID(*a) {
		return "moving", nil
	}
	if len(a.Queue) > 0 {
		return "pending", nil
	}
	intents, err := w.intentsOfLocked(a.Address)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(intents, func(r intentRecord) bool {
		return r.State == IntentPending && !(haveUsed && r.Nonce < used)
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
	gasKey := a.GasKey
	retired := 0
	for _, r := range store.Retired {
		if r.Into == id {
			retired++
		}
	}
	w.pq.mu.Unlock()
	if err != nil {
		return PQRemovalView{}, err
	}
	v := PQRemovalView{Blocked: blocked, Retired: retired}
	if ec, _, _, done, err := w.pqNode(); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if b, err := ec.BalanceAt(ctx, util.HexToAddress(gasKey), nil); err == nil {
			v.FeeReserveWei = b.String()
		}
		cancel()
		done()
	}
	return v, nil
}

// PQRemove takes a quantum-safe account from this computer once the
// password opens its phrase, which can bring it back.
func (w *Wallet) PQRemove(id, password string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	if len(password) > maxPasswordLen {
		return ErrWrongPassword
	}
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
	case blocked == "moving":
		return ErrPQRemoveMoving
	case blocked != "":
		return ErrPQRemovePending
	}
	// The password proves the user holds the phrase that brings it back
	w.keyMu.Lock()
	seed, err := w.ownerSeed(a.SeedID, password)
	w.keyMu.Unlock()
	if err != nil {
		return err
	}
	seed.Destroy()

	address := a.Address
	store.Removed = append(store.Removed, pqRemoved{SeedID: a.SeedID, ChainID: a.ChainID, Branch: a.Branch, Index: a.Index, Used: pqUsed(*a)})
	store.Accounts = slices.DeleteFunc(store.Accounts, func(x pqAccount) bool { return pqID(x) == id })
	// Plain accounts retired into it are plain accounts again
	store.Retired = slices.DeleteFunc(store.Retired, func(r pqRetired) bool { return r.Into == id })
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
