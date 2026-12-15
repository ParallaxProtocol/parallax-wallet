// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import "github.com/ParallaxProtocol/parallax-wallet/backend/pq"

// finalDepth is how deep a block must be before the wallet counts what's
// in it final (docs/virtual-sphincsplus-spec.md §15): the user's setting (Settings ›
// General, GUIConfig.Confirmations), pq.DefaultConfirmations until set.
// One pool mines most blocks and could replace recent ones with a chain
// that spends differently: more is safer. A reorg alone loses nothing of
// the wallet's: the node puts what the dropped blocks held back in its
// pool, and its peers have it too.
func (w *Wallet) finalDepth() uint64 {
	if w.node != nil && w.node.cfg != nil {
		if n := w.node.cfg.Get().Confirmations; n >= pq.MinConfirmations && n <= pq.MaxConfirmations {
			return uint64(n)
		}
	}
	return pq.DefaultConfirmations
}
