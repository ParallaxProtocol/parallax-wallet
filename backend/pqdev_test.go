// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"testing"
)

// The end-to-end tests' seams refuse outside a development build (and
// without PARALLAX_DEV), and ask nothing of the wallet then.
func TestDevPQSeamsRefusedOutsideDev(t *testing.T) {
	t.Setenv("PARALLAX_DEV", "")
	w := &Wallet{}
	if err := w.DevPQCutOffNext(); !errors.Is(err, errDevOnly) {
		t.Fatalf("cut-off: %v", err)
	}
	if devCutOffNext.Load() {
		t.Fatal("a refused cut-off was set")
	}
	if _, err := w.DevPQNotMade("x", bob.Hex(), "1"); !errors.Is(err, errDevOnly) {
		t.Fatalf("not made: %v", err)
	}
}

// TestDevPQSeams: a payment kept as expired shows as not made by a record
// of its own, told as the engine tells it, its nonce left for the next
// payment, whose record goes beside it; a payment cut off as it goes out
// is unsure, kept, and sent again by the engine (R42).
func TestDevPQSeams(t *testing.T) {
	t.Setenv("PARALLAX_DEV", "1")
	w, n, v, _ := deployedPQ(t)
	events := make(chan BackgroundEvent, 4)
	w.SetBackgroundEmitter(func(e BackgroundEvent) { events <- e })
	nonce, err := w.DevPQNotMade(v.ID, bob.Hex(), lax(1, 10).String())
	if err != nil {
		t.Fatal(err)
	}
	if e := <-events; e.Kind != EventPaymentNotMade || e.Reason != NotMadeExpired || e.Account != v.ID ||
		e.Nonce != nonce || len(e.Calls) != 1 || e.Calls[0].To != bob.Hex() {
		t.Fatalf("told %+v", e)
	}
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].State != IntentExpired || in[0].Nonce != nonce || len(in[0].NotMade) != 1 || in[0].Record == "" {
		t.Fatalf("kept %+v", in)
	}
	expired := in[0].Record

	if err := w.DevPQCutOffNext(); err != nil {
		t.Fatal(err)
	}
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Unsure || res.Nonce != nonce || len(poolTxs(n)) != 0 || devCutOffNext.Load() {
		t.Fatalf("cut off: %+v, pool %d", res, len(poolTxs(n)))
	}
	// The engine sends what's kept again: in a block once, at that nonce
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(poolTxs(n)) != 1 {
		t.Fatalf("not sent again: pool %d", len(poolTxs(n)))
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	in, _ = intentsOf(t, w, v.ID)
	if len(in) != 2 || in[0].Nonce != nonce || in[0].State != IntentFinal || !in[0].Success ||
		in[1].Record != expired || in[1].State != IntentExpired || len(in[1].NotMade) != 1 {
		t.Fatalf("after: %+v", in)
	}
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatalf("paid bob %s", balanceOf(t, n, bob.Hex()))
	}
}
