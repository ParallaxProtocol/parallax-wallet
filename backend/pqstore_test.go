// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/wallet/keystore"
)

// ownerPhrase is a valid 24-word phrase: "abandon" ×23, "art".
var ownerPhrase = strings.Repeat("abandon ", 23) + "art"

func testPQAccount(seedID string, i uint32) pqAccount {
	return pqAccount{
		Address: util.BytesToAddress([]byte{0xac, byte(i)}).Hex(), SeedID: seedID, ChainID: 2110,
		Index: i, Factory: "0xfa", Verifier: "0x5e", PQKey: make([]byte, 32), ECDSASigner: "0xec",
		GasKey: "0x9a", State: PQCreated, Created: 1, Settings: pqSettings{FeeReserve: true},
	}
}

func TestPQStore(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	if got, err := w.pqAccounts(); err != nil || len(got) != 0 {
		t.Fatalf("before any: %v, %v", got, err)
	}
	a := testPQAccount("seed-1", 0)
	a.Deposits = []pqDeposit{{J: 0, Address: "0xd0", Kind: DepositPool, Name: "Pool X", Issued: 5}}
	if err := w.addPQAccount(a); err != nil {
		t.Fatal(err)
	}
	got, err := w.pqAccounts()
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], a) {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	// The same address, or the same place under the phrase, isn't added twice
	if err := w.addPQAccount(a); !errors.Is(err, ErrAccountExists) {
		t.Fatalf("same address: %v", err)
	}
	same := testPQAccount("seed-1", 0)
	same.Address = util.Address{0x01}.Hex()
	if err := w.addPQAccount(same); err == nil {
		t.Fatal("same index of the same phrase accepted")
	}
	for name, bad := range map[string]func(*pqAccount){
		"no seed":     func(x *pqAccount) { x.SeedID = "" },
		"bad address": func(x *pqAccount) { x.Address = "0x12" },
		"index 1000":  func(x *pqAccount) { x.Index = 1000 },
		"gen 1000":    func(x *pqAccount) { x.Generation = 1000 },
		"branch 2":    func(x *pqAccount) { x.Branch = 2 },
		"no state":    func(x *pqAccount) { x.State = "" },
	} {
		x := testPQAccount("seed-1", 7)
		bad(&x)
		if err := w.addPQAccount(x); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// Sealed: nothing of it in the clear
	raw, _ := os.ReadFile(w.pqPath())
	if strings.Contains(string(raw), "Pool X") || strings.Contains(string(raw), "seed-1") {
		t.Fatal("pq.sealed is in the clear")
	}
	// Damaged, it falls back on its previous version
	if err := w.addPQAccount(testPQAccount("seed-1", 1)); err != nil {
		t.Fatal(err)
	}
	damage(t, w.pqPath())
	if got, err := w.pqAccounts(); err != nil || len(got) != 1 {
		t.Fatalf("after damage: %d accounts, %v; want the previous version's 1", len(got), err)
	}
	w.Lock()
	if _, err := w.pqAccounts(); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked: %v", err)
	}
}

func TestIntentStore(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	acct := "0xAcc"
	pay := intentVariant{Digest: util.Hash{1}, Route: "A", Deadline: 100, Raw: []byte{0xf8, 1}, Calls: []intentCall{{Target: "0xb0b", Value: "5"}}}
	cancel := intentVariant{Digest: util.Hash{2}, Route: "A", Deadline: 100, Cancel: true, Raw: []byte{0xf8, 2}}
	if err := w.recordIntent(acct, 3, pay); err != nil {
		t.Fatal(err)
	}
	if err := w.recordIntent(acct, 3, pay); err != nil {
		t.Fatal(err) // the same digest is kept once
	}
	if err := w.recordIntent(acct, 3, cancel); err != nil {
		t.Fatal(err)
	}
	if err := w.recordIntent(acct, 2, pay); err != nil {
		t.Fatal(err)
	}
	list, err := w.intentsOf("0xacc")
	if err != nil || len(list) != 2 || list[0].Nonce != 2 || list[1].Nonce != 3 || len(list[1].Variants) != 2 {
		t.Fatalf("intents = %+v, %v", list, err)
	}
	// Mined, then final: the winner is named and nothing is left to send again
	if err := w.settleIntent(acct, 3, IntentMined, util.Hash{2}, 50); err != nil {
		t.Fatal(err)
	}
	if err := w.settleIntent(acct, 3, IntentFinal, util.Hash{9}, 50); !errors.Is(err, ErrIntentUnknown) {
		t.Fatalf("an unknown winner: %v", err)
	}
	if err := w.settleIntent(acct, 3, IntentFinal, util.Hash{2}, 50); err != nil {
		t.Fatal(err)
	}
	list, _ = w.intentsOf(acct)
	for _, v := range list[1].Variants {
		if v.Raw != nil {
			t.Fatal("a final nonce kept a transaction to send again")
		}
	}
	if list[1].Winner != (util.Hash{2}) || list[1].State != IntentFinal {
		t.Fatalf("settled = %+v", list[1])
	}
	// Nothing more is signed for a final nonce
	if err := w.recordIntent(acct, 3, intentVariant{Digest: util.Hash{3}}); err == nil {
		t.Fatal("a variant added to a final nonce")
	}
	if err := w.settleIntent(acct, 99, IntentFinal, util.Hash{}, 0); !errors.Is(err, ErrIntentUnknown) {
		t.Fatalf("unknown nonce: %v", err)
	}
	// Locked, nothing is kept, so nothing may be sent
	w.Lock()
	if err := w.recordIntent(acct, 4, pay); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked: %v", err)
	}
}

// TestIntentStoreBound: past the bound, final records go first and every
// open one stays.
func TestIntentStoreBound(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	var list []intentRecord
	for i := range maxIntents + 10 {
		state := IntentFinal
		if i%1000 == 0 {
			state = IntentPending
		}
		list = append(list, intentRecord{Account: "0xa", Nonce: uint64(i), State: state, Variants: []intentVariant{{Digest: util.Hash{byte(i)}}}})
	}
	w.pq.mu.Lock()
	err := w.saveIntentsLocked(list)
	w.pq.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := w.intentsOf("0xa")
	if len(got) != maxIntents {
		t.Fatalf("kept %d", len(got))
	}
	open := 0
	for _, r := range got {
		if r.State == IntentPending {
			open++
		}
	}
	if open != 5 {
		t.Fatalf("kept %d open records of 5", open)
	}
	if got[len(got)-1].Nonce != uint64(maxIntents+9) {
		t.Fatal("the newest final record went")
	}
}

// TestOwnerPhrase: an owner phrase has 24 words, makes no plain account,
// shows as quantum-safe once an account names it, and can't be removed
// while one does (implementation plan §5.2).
func TestOwnerPhrase(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	before := len(w.Info().Accounts)
	selected := w.Info().Selected
	store := func(m string) (string, error) {
		w.pq.mu.Lock()
		defer w.pq.mu.Unlock()
		w.keyMu.Lock()
		defer w.keyMu.Unlock()
		return w.storeOwnerSeed(m, "", testPassword, true)
	}
	if _, err := store(devPhrase); !errors.Is(err, ErrOwnerSeedLength) {
		t.Fatalf("12 words: %v", err)
	}
	if _, err := store(strings.Repeat("abandon ", 24)); err == nil {
		t.Fatal("bad checksum accepted")
	}
	id, err := store(ownerPhrase)
	if err != nil {
		t.Fatal(err)
	}
	info := w.Info()
	if len(info.Accounts) != before || info.Selected != selected {
		t.Fatalf("an owner phrase made a plain account or moved the selection: %d accounts, selected %s", len(info.Accounts), info.Selected)
	}
	if _, err := store(ownerPhrase); !errors.Is(err, ErrSeedExists) {
		t.Fatalf("stored twice: %v", err)
	}
	seedInfo := func() SeedInfo {
		for _, s := range w.Info().Seeds {
			if s.ID == id {
				return s
			}
		}
		t.Fatal("phrase not listed")
		return SeedInfo{}
	}
	if s := seedInfo(); s.QuantumSafe || s.Accounts != 0 {
		t.Fatalf("before any account: %+v", s)
	}
	if err := w.addPQAccount(testPQAccount(id, 0)); err != nil {
		t.Fatal(err)
	}
	if !seedInfo().QuantumSafe {
		t.Fatal("not shown as an owner phrase")
	}
	if err := w.RemoveSeed(id, testPassword); !errors.Is(err, ErrSeedOwnsPQ) {
		t.Fatalf("RemoveSeed of an owner phrase = %v", err)
	}
	// It survives a lock and unlock: the owners are read again
	w.Lock()
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if !seedInfo().QuantumSafe {
		t.Fatal("forgotten after unlocking")
	}
}

// TestVaultFieldsSurvive: every field of the vault and of each phrase in
// it is carried by a password change and by the upgrade from format 1,
// which rebuild the vault field by field. A field added later fails here
// until both carry it (implementation plan §5.2).
func TestVaultFieldsSurvive(t *testing.T) {
	known := map[string]bool{"Version": true, "Key": true, "Check": true, "LogPublic": true, "LogPrivate": true, "Seeds": true}
	for _, f := range reflect.VisibleFields(reflect.TypeOf(vaultFile{})) {
		if !known[f.Name] {
			t.Errorf("vaultFile.%s: check ChangePassword and upgradeVault carry it, then list it here", f.Name)
		}
	}
	seedKnown := map[string]bool{"ID": true, "Entropy": true, "Passphrase": true, "Fingerprint": true}
	for _, f := range reflect.VisibleFields(reflect.TypeOf(vaultSeed{})) {
		if !seedKnown[f.Name] {
			t.Errorf("vaultSeed.%s: check ChangePassword and upgradeVault carry it, then list it here", f.Name)
		}
	}

	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	w.pq.mu.Lock()
	w.keyMu.Lock()
	id, err := w.storeOwnerSeed(ownerPhrase, "a passphrase", testPassword, true)
	w.keyMu.Unlock()
	w.pq.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := w.loadVault()
	const newPassword = "another long password"
	if err := w.ChangePassword(testPassword, newPassword); err != nil {
		t.Fatal(err)
	}
	after, _ := w.loadVault()
	if after.Version != before.Version || string(after.LogPublic) != string(before.LogPublic) || string(after.LogPrivate) != string(before.LogPrivate) {
		t.Fatal("version or log keys changed")
	}
	k1, _ := decrypt(*before.Key, testPassword)
	k2, _ := decrypt(*after.Key, newPassword)
	if string(k1) != string(k2) || len(k1) == 0 {
		t.Fatal("the wallet key changed")
	}
	if len(after.Seeds) != len(before.Seeds) {
		t.Fatal("phrases lost")
	}
	for i := range before.Seeds {
		b, a := before.Seeds[i], after.Seeds[i]
		if a.ID != b.ID || a.Fingerprint != b.Fingerprint || (a.Passphrase == nil) != (b.Passphrase == nil) {
			t.Fatalf("phrase %s changed: %+v", b.ID, a)
		}
		e1, p1, err1 := openSeed(b, testPassword)
		e2, p2, err2 := openSeed(a, newPassword)
		if err1 != nil || err2 != nil || string(e1) != string(e2) || string(p1) != string(p2) {
			t.Fatalf("phrase %s's secrets changed: %v %v", b.ID, err1, err2)
		}
	}
	if !strings.Contains(fmt.Sprint(after.Seeds), id) {
		t.Fatal("the owner phrase was lost")
	}
	_ = keystore.CryptoJSON{}
}

// TestPQFilesMoveAndWipe: the quantum-safe stores go with the wallet when
// it moves, and with it when it's wiped.
func TestPQFilesMoveAndWipe(t *testing.T) {
	w, dir := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	if err := w.addPQAccount(testPQAccount("seed-1", 0)); err != nil {
		t.Fatal(err)
	}
	if err := w.recordIntent("0xa", 0, intentVariant{Digest: util.Hash{1}}); err != nil {
		t.Fatal(err)
	}
	dest, err := w.CopyTo(filepath.Join(t.TempDir(), "wallet"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{sealedPQ, sealedIntents} {
		if _, err := os.Stat(filepath.Join(dest, n)); err != nil {
			t.Errorf("%s didn't move: %v", n, err)
		}
	}
	if err := w.Wipe(testPassword); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{sealedPQ, sealedIntents, sealedPQ + ".1", sealedIntents + ".1"} {
		if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Errorf("%s left after the wipe", n)
		}
	}
}
