// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"slices"
	"testing"
)

// TestPQInAccountList: quantum-safe accounts are wallet accounts, known by
// their ID, with their address; they are selected, renamed and ordered as
// any other.
func TestPQInAccountList(t *testing.T) {
	w, _ := newTestWallet(t)
	plain, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	created := testPQAccount("seed-1", 0)
	deployed := testPQAccount("seed-1", 1)
	deployed.State = PQDeployed
	deployed.Name = "Vault"
	for _, a := range []pqAccount{created, deployed} {
		if err := w.addPQAccount(a); err != nil {
			t.Fatal(err)
		}
	}
	find := func(id string) WalletAccount {
		t.Helper()
		info := w.Info()
		i := slices.IndexFunc(info.Accounts, func(a WalletAccount) bool { return a.ID == id })
		if i < 0 {
			t.Fatalf("%s not listed in %+v", id, info.Accounts)
		}
		return info.Accounts[i]
	}

	p := find(plain.Address)
	if p.Kind != KindStandard || p.PQ != nil || p.ID != p.Address {
		t.Fatalf("standard account: %+v", p)
	}
	c := find(pqID(created))
	if c.Kind != KindPQ || c.PQ == nil || c.PQ.State != PQCreated || c.SeedID != "seed-1" || c.FromSeed {
		t.Fatalf("created: %+v", c)
	}
	// Its address from the start (the owner's choice over spec §9.1)
	if c.Address != created.Address {
		t.Fatalf("an account not yet activated: address %q", c.Address)
	}
	d := find(pqID(deployed))
	if d.Address != deployed.Address || d.Name != "Vault" || d.PQ.Index != 1 {
		t.Fatalf("deployed: %+v", d)
	}

	// Selected by its ID, or by its address; told back by its ID
	if err := w.Select(pqID(created)); err != nil {
		t.Fatal(err)
	}
	if got := w.Info().Selected; got != pqID(created) {
		t.Fatalf("selected %q, want %q", got, pqID(created))
	}
	if err := w.Select(deployed.Address); err != nil {
		t.Fatal(err)
	}
	if got := w.Info().Selected; got != pqID(deployed) {
		t.Fatalf("selected by address %q, want its ID", got)
	}
	// By the address of one not activated too
	if err := w.Select(created.Address); err != nil {
		t.Fatal(err)
	}
	if got := w.Info().Selected; got != pqID(created) {
		t.Fatalf("selected by address %q, want its ID", got)
	}

	// Renamed, the name kept with the account
	if err := w.Rename(pqID(created), "  Spending "); err != nil {
		t.Fatal(err)
	}
	if got := find(pqID(created)).Name; got != "Spending" {
		t.Fatalf("renamed to %q", got)
	}
	if err := w.Rename(deployed.Address, ""); err != nil {
		t.Fatal(err)
	}
	if got := find(pqID(deployed)).Name; got != "" {
		t.Fatalf("label not cleared: %q", got)
	}

	// Ordered by its ID, whether given by ID or address
	if err := w.SetOrder([]string{"seed-1"}, []string{deployed.Address, pqID(created), plain.Address, "pq:nope:1:0:9"}); err != nil {
		t.Fatal(err)
	}
	want := []string{pqID(deployed), pqID(created), plain.Address}
	if got := w.Info().AccountOrder; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}

	// Every account says its kind: what the assistant's list leaves out by (M11)
	for _, acc := range w.Info().Accounts {
		if acc.Kind == "" {
			t.Fatalf("an account without a kind: %+v", acc)
		}
	}

	// Locked, none of it
	w.Lock()
	if info := w.Info(); len(info.Accounts) != 0 {
		t.Fatalf("locked: %d accounts listed", len(info.Accounts))
	}
}

// TestPQHistoryAccount: a quantum-safe account's balance and history are
// read by its address, as a standard account's; what of the pool it shows
// as its own waiting is LAX coming to it, not the calls that submit its
// intents.
func TestPQHistoryAccount(t *testing.T) {
	w, _ := newTestWallet(t)
	plain, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	a := testPQAccount("seed-1", 0)
	a.GasKey = "0x9a00000000000000000000000000000000000000"
	if err := w.addPQAccount(a); err != nil {
		t.Fatal(err)
	}
	if addr, pqa, err := w.historyAccount(plain.Address); err != nil || pqa != nil || addr.Hex() != plain.Address {
		t.Fatalf("standard: %s, %v, %v", addr.Hex(), pqa, err)
	}
	addr, pqa, err := w.historyAccount(a.Address)
	if err != nil || pqa == nil || addr.Hex() != a.Address {
		t.Fatalf("quantum-safe: %s, %v, %v", addr.Hex(), pqa, err)
	}
	if _, _, err := w.historyAccount("0x0000000000000000000000000000000000000001"); err == nil {
		t.Fatal("an address not the wallet's")
	}

	other := "0x00000000000000000000000000000000000000Bb"
	pending := []TxView{
		{Hash: "0x1", From: other, To: a.Address, Kind: "transfer"},    // LAX coming in: kept
		{Hash: "0x2", From: a.GasKey, To: a.Address, Kind: "call"},     // an intent submitted: not
		{Hash: "0x3", From: other, To: a.Address, Kind: "call"},        // one through a relay service: not
		{Hash: "0x4", From: a.GasKey, To: a.Address, Kind: "transfer"}, // the gas key's own: not
	}
	got := pqPending(*pqa, pending)
	if len(got) != 1 || got[0].Hash != "0x1" {
		t.Fatalf("pending %+v", got)
	}
}

// TestPhraseAccountsInOrderAdded: a phrase's accounts are listed in the
// order they were added, quantum-safe ones among the standard ones, so a
// new account comes last whatever its kind.
func TestPhraseAccountsInOrderAdded(t *testing.T) {
	w, _ := newTestWallet(t)
	first, err := w.CreateSeedWords("One", ownerPhrase, "", testPassword, true)
	if err != nil {
		t.Fatal(err)
	}
	seedID := first.SeedID
	second, err := w.DeriveAccount(seedID, "Two", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	q := testPQAccount(seedID, 0)
	q.Added = nextAdded()
	if err := w.addPQAccount(q); err != nil {
		t.Fatal(err)
	}
	third, err := w.DeriveAccount(seedID, "Four", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range w.Info().Accounts {
		if a.SeedID == seedID {
			got = append(got, a.ID)
		}
	}
	want := []string{first.ID, second.ID, pqID(q), third.ID}
	if !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}
