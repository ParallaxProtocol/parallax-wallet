// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"slices"
	"strings"

	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// Exposure (PQ-ACCOUNT-SPEC.md §10.1): a plain account's public key is out
// once it has sent a transaction, or signed a message here, though it may
// never have sent. The Overview asks an exposed account to move its funds
// to a Virtual SPHINCS+ account; what it signed here is kept in pq.sealed.

// NoteExposed records that addr signed a message here.
func (w *Wallet) NoteExposed(addr util.Address) {
	err := w.updatePQ(func(s *pqStoreFile) error {
		if !slices.ContainsFunc(s.Exposed, func(e string) bool { return strings.EqualFold(e, addr.Hex()) }) {
			s.Exposed = append(s.Exposed, addr.Hex())
		}
		return nil
	})
	if err != nil {
		logging.Warn("Failed to note a signed message's account as exposed", "err", err)
	}
}

// noteSigned notes the plain accounts that signed a message here, for
// the views under w.mu.
func (w *Wallet) noteSigned(list []string) {
	m := make(map[string]bool, len(list))
	for _, a := range list {
		m[strings.ToLower(a)] = true
	}
	w.pq.signed.Store(&m)
}

// signedHere reports whether addr signed a message here.
func (w *Wallet) signedHere(addr string) bool {
	if m := w.pq.signed.Load(); m != nil {
		return (*m)[strings.ToLower(addr)]
	}
	return false
}
