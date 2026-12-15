package backend

import (
	"strings"
)

// The kinds of wallet account (WalletAccount.Kind).
const (
	// KindStandard is an account of one secp256k1 key: a key file's, a
	// phrase's, a hardware wallet's or a watch-only one
	KindStandard = "standard"
	// KindPQ is a quantum-safe account (pqaccount.go)
	KindPQ = "pq"
)

// WalletPQ is what the account list tells of a quantum-safe account
// (WalletAccount.PQ): enough to show it and route to what it can do.
// Its balance, history and payments are read with the PQ* methods.
type WalletPQ struct {
	// State is "created", "deploying", "deployed" or "watch" (pqaccount.go)
	State string `json:"state"`
	// Index is its place under its phrase (i), as "Account N" names it
	Index uint32 `json:"index"`
	// Restore is "cancel" or "waiting" on a restored account that can't
	// send yet (pqrestore.go)
	Restore string `json:"restore,omitempty"`
}

// pqWalletAccountLocked is a quantum-safe account as the account list
// shows it: by its pqID, which the PQ* methods take, and its address,
// shown and copyable from its creation (spec §9.1, D21), with the
// 21,000-gas notice while it isn't activated; Send and Receive open once
// its activation is final. The caller holds w.mu.
func (w *Wallet) pqWalletAccountLocked(a pqAccount) WalletAccount {
	return WalletAccount{
		ID:      pqID(a),
		Kind:    KindPQ,
		Address: a.Address,
		Name:    a.Name,
		// Made after its phrase was written down and typed back, or
		// restored from it: the phrase is its backup
		BackedUp: w.meta.Seeds[a.SeedID].Confirmed,
		SeedID:   a.SeedID,
		PQ:       &WalletPQ{State: a.State, Index: a.Index, Restore: a.Restore},
	}
}

// pqListIfOpen lists the quantum-safe accounts for the account list:
// none while the wallet is locked or the store can't be read, which is
// logged by the store. Not under w.mu (pqMu → mu).
func (w *Wallet) pqListIfOpen() []pqAccount {
	if !w.opened() {
		return nil
	}
	list, err := w.pqAccounts()
	if err != nil {
		return nil
	}
	return list
}

// pqByKey finds a quantum-safe account by what the app knows it by: its
// ID, or its address.
func pqByKey(list []pqAccount, key string) (pqAccount, bool) {
	key = strings.TrimSpace(key)
	for _, a := range list {
		if pqID(a) == key {
			return a, true
		}
		if strings.EqualFold(a.Address, key) {
			return a, true
		}
	}
	return pqAccount{}, false
}

// renamePQ labels a quantum-safe account; an empty name clears the label.
func (w *Wallet) renamePQ(id, name string) error {
	return w.updatePQ(func(s *pqStoreFile) error {
		a, err := findPQ(s, id)
		if err != nil {
			return err
		}
		a.Name = name
		return nil
	})
}
