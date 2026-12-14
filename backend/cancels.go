// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"path/filepath"
	"strings"

	"github.com/ParallaxProtocol/parallax/v2/logging"
)

// The cancels the wallet sent, by transaction hash, sealed (cancels.sealed)
// so the activity can call each one a cancel (B9). Telling them by their
// look, a 0-LAX send to the account itself, also called cancels the
// user's own such sends, which aren't.

// maxCancels bounds the cancels kept: the oldest go first.
const maxCancels = 1024

func (w *Wallet) cancelsPath() string { return filepath.Join(filepath.Dir(w.dir), sealedCancels) }

// markCancel records hash as a cancel the wallet sends. It is written
// before the cancel goes out, so a cancel is never sent unmarked.
func (w *Wallet) markCancel(hash string) error {
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	var list []string
	damaged, err := w.readSealedOrRecover(w.cancelsPath(), sealedCancels, &list)
	if damaged {
		w.noteDamaged("cancels")
	}
	if err != nil {
		return err
	}
	hash = strings.ToLower(hash)
	for _, h := range list {
		if h == hash {
			return nil
		}
	}
	list = append(list, hash)
	if len(list) > maxCancels {
		list = list[len(list)-maxCancels:]
	}
	return w.WriteSealed(w.cancelsPath(), sealedCancels, list)
}

// cancels is the set of cancels the wallet sent; empty if it can't be read.
func (w *Wallet) cancels() map[string]bool {
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	var list []string
	damaged, err := w.readSealedOrRecover(w.cancelsPath(), sealedCancels, &list)
	if damaged {
		w.noteDamaged("cancels")
	}
	if err != nil {
		logging.Warn("Failed to read the cancels sent", "err", err)
	}
	set := make(map[string]bool, len(list))
	for _, h := range list {
		set[h] = true
	}
	return set
}

// flagCancels marks the cancels among a view's transactions.
func flagCancels(set map[string]bool, view *AddressView) {
	if len(set) == 0 {
		return
	}
	for i := range view.Pending {
		view.Pending[i].Cancel = set[strings.ToLower(view.Pending[i].Hash)]
	}
	flagHistory(set, view.Transactions)
}

func flagHistory(set map[string]bool, txs []HistoryTx) {
	for i := range txs {
		if txs[i].Hash != "" {
			txs[i].Cancel = set[strings.ToLower(txs[i].Hash)]
		}
	}
}
