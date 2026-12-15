// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

// Package pqfault is package pq's signing-fault state: the latch that
// stops all signing after a fault, and a fault for tests to inject into the
// next SLH-DSA signature. It is kept out of pq's API, so nothing that
// imports pq (the wallet, the reference relayer, an offline signer) can
// clear a latch or inject a fault. Being internal, only packages under
// backend can import it, and pq's TestFaultHooksOnlyInTests fails if any
// file but pq's signer and tests does.
package pqfault

import (
	"sync/atomic"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq/slhref"
)

// Latched is set by a signing fault and stays set until the process ends:
// a fault may come from the machine, not the key, so no key signs again.
var Latched atomic.Bool

var injected atomic.Pointer[slhref.Fault]

// Take returns and clears the injected fault, if any. pq's signer calls it
// once per SLH-DSA signature.
func Take() (slhref.Fault, bool) {
	if f := injected.Swap(nil); f != nil {
		return *f, true
	}
	return slhref.Fault{}, false
}

// Inject makes the next SLH-DSA signature's second computation fault at f,
// so a test can see the countermeasure catch it. Tests only.
func Inject(f slhref.Fault) { injected.Store(&f) }

// Reset clears the latch and any injected fault, as a restart would. Tests
// only: a real fault lasts until the process ends.
func Reset() {
	Latched.Store(false)
	injected.Store(nil)
}
