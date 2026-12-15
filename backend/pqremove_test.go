// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"slices"
	"testing"
)

// TestPQRemove: an account isn't removed while a payment of its waits
// for a block; then, with the password, it goes from the wallet, its
// number stays taken for the next account made, and a restore brings it
// back.
func TestPQRemove(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	if err := w.Select(v.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 100).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if r, err := w.PQRemoval(v.ID); err != nil || r.Blocked != "pending" || r.FeeReserveWei == "" {
		t.Fatalf("removal while pending: %+v, %v", r, err)
	}
	if err := w.PQRemove(v.ID, testPassword); !errors.Is(err, ErrPQRemovePending) {
		t.Fatalf("removed while pending: %v", err)
	}
	minePool(t, n)
	if r, err := w.PQRemoval(v.ID); err != nil || r.Blocked != "" {
		t.Fatalf("removal once mined: %+v, %v", r, err)
	}
	if err := w.PQRemove(v.ID, "wrong password"); err == nil {
		t.Fatal("removed with a wrong password")
	}
	if err := w.PQRemove(v.ID, testPassword); err != nil {
		t.Fatal(err)
	}
	info := w.Info()
	if slices.ContainsFunc(info.Accounts, func(a WalletAccount) bool { return a.ID == v.ID }) || info.Selected == v.ID {
		t.Fatalf("still listed or selected: %+v", info)
	}

	// The phrase's next account doesn't take its number
	next, err := w.PQCreate(PQCreateRequest{SeedID: rec.SeedID}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if next.Index != 1 {
		t.Fatalf("the next account took index %d", next.Index)
	}

	// Its phrase brings it back, and it's no longer a removed one
	if _, err := w.PQRestore(PQRestoreRequest{SeedID: rec.SeedID}, testPassword); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(w.Info().Accounts, func(a WalletAccount) bool { return a.ID == v.ID }) {
		t.Fatal("not restored")
	}
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	w.pq.mu.Unlock()
	if err != nil || len(store.Removed) != 0 {
		t.Fatalf("removed after restore: %+v, %v", store.Removed, err)
	}
}
