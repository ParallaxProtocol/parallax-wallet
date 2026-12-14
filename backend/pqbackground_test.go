// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/awnumar/memguard"
)

// TestBackgroundSignerRefuses: the background signer signs a deposit's
// value to its own account, and nothing else: not to another address, not
// with data, not a transaction moving nothing (§10.4).
func TestBackgroundSignerRefuses(t *testing.T) {
	key, _ := crypto.GenerateKey()
	d := bgDeposit{addr: crypto.PubkeyToAddress(key.PublicKey), key: memguard.NewBufferFromBytes(crypto.FromECDSA(key))}
	defer d.key.Destroy()
	own := util.Address{0xac}
	a := &bgAccount{id: "x", account: own, deposits: []bgDeposit{d}}
	chain := big.NewInt(2110)
	for name, tx := range map[string]*types.Transaction{
		"to another address": types.NewTransaction(0, util.Address{0xee}, big.NewInt(5), 21_000, big.NewInt(1), nil),
		"with data":          types.NewTransaction(0, own, big.NewInt(5), 60_000, big.NewInt(1), []byte{1}),
		"moving nothing":     types.NewTransaction(0, own, new(big.Int), 21_000, big.NewInt(1), nil),
		"a contract":         types.NewContractCreation(0, big.NewInt(5), 60_000, big.NewInt(1), []byte{0}),
	} {
		if _, err := a.signSweep(d, tx, chain); !errors.Is(err, ErrBackgroundRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	signed, err := a.signSweep(d, types.NewTransaction(0, own, big.NewInt(5), 21_000, big.NewInt(1), nil), chain)
	if err != nil {
		t.Fatal(err)
	}
	if from, _ := types.Sender(types.LatestSignerForChainID(chain), signed); from != d.addr {
		t.Fatalf("signed by %s", from.Hex())
	}
}

// bgEvents records what the background signer tells the app.
type bgEvents struct {
	mu  sync.Mutex
	evs []BackgroundEvent
}

func (b *bgEvents) add(e BackgroundEvent) { b.mu.Lock(); b.evs = append(b.evs, e); b.mu.Unlock() }
func (b *bgEvents) kinds() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]int{}
	for _, e := range b.evs {
		out[e.Kind]++
	}
	return out
}

// TestBackgroundSweepWhileLocked: an account's first pool address turns on
// moving deposits while locked, and keeping the app running; locked, a
// pool's payment moves into the account by the background signer alone.
// A deposit of an account without it waits, and the app is told once.
func TestBackgroundSweepWhileLocked(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	var evs bgEvents
	w.SetBackgroundEmitter(evs.add)

	pool, err := w.PQDepositAddress(v.ID, DepositPool, "Pool", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	recs, _ := w.pqAccounts()
	if !recs[0].Settings.SweepWhileLocked {
		t.Fatal("a pool address didn't turn on moving deposits while locked")
	}
	if k := w.node.cfg.Get().KeepRunning; k == nil || !*k {
		t.Fatal("a pool address didn't turn on keeping the app running")
	}
	if err := w.refreshBackground(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(w.bg.accounts) != 1 || len(w.bg.accounts[0].deposits) != 1 || w.bg.accounts[0].account != util.HexToAddress(rec.Address) {
		t.Fatalf("keyring: %+v", w.bg.accounts)
	}

	fund(t, n, pool.Address, lax(1, 1))
	before := balanceOf(t, n, rec.Address)
	w.Lock()
	if w.Unlocked() {
		t.Fatal("still unlocked")
	}
	w.backgroundTick(context.Background())
	if len(poolTxs(n)) != 1 {
		t.Fatalf("%d transactions sent while locked", len(poolTxs(n)))
	}
	minePool(t, n)
	gained := new(big.Int).Sub(balanceOf(t, n, rec.Address), before)
	if gained.Cmp(lax(99, 100)) < 0 {
		t.Fatalf("the account gained %s", gained)
	}
	if evs.kinds()["swept"] != 1 {
		t.Fatalf("events: %+v", evs.evs)
	}
	// Nothing left to move: nothing sent
	w.backgroundTick(context.Background())
	if len(poolTxs(n)) != 0 {
		t.Fatal("swept an empty deposit")
	}
}

// TestBackgroundWaitsForUnlock: with the setting off, a deposit's LAX and
// a payment waiting for a relay service's hand-off wait for an unlock;
// the app hears of each once. Turning the setting on derives the keys,
// and off destroys them.
func TestBackgroundWaitsForUnlock(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	var evs bgEvents
	w.SetBackgroundEmitter(evs.add)
	dep, err := w.PQDepositAddress(v.ID, DepositOneTime, "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	// A payment through the gas key, waiting for its block: sent again while locked
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 100).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	if err := w.refreshBackground(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(w.bg.accounts) != 0 || len(w.bg.watched) != 1 || len(w.bg.raws) != 1 {
		t.Fatalf("accounts %d, watched %d, raws %d", len(w.bg.accounts), len(w.bg.watched), len(w.bg.raws))
	}
	fund(t, n, dep.Address, lax(1, 2))
	w.Lock()
	w.backgroundTick(context.Background())
	w.backgroundTick(context.Background())
	if k := evs.kinds(); k["unlockToMove"] != 1 || k["swept"] != 0 {
		t.Fatalf("events: %+v", evs.evs)
	}
	// The deposit is still there; the payment went out again
	if balanceOf(t, n, dep.Address).Sign() == 0 {
		t.Fatal("a deposit moved without the setting")
	}

	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if err := w.PQSetBackground(v.ID, true, testPassword); err != nil {
		t.Fatal(err)
	}
	if len(w.bg.accounts) != 1 {
		t.Fatal("the setting on gave no keys")
	}
	key := w.bg.accounts[0].deposits[0].key
	if err := w.PQSetBackground(v.ID, false, testPassword); err != nil {
		t.Fatal(err)
	}
	if len(w.bg.accounts) != 0 || key.IsAlive() {
		t.Fatal("the setting off left its keys")
	}
}

// TestEngineDoesntHoldOffAutoLock: the background engine reads the
// password without it counting as activity, so the wallet still locks
// itself when left idle, however often the engine runs.
func TestEngineDoesntHoldOffAutoLock(t *testing.T) {
	w, _ := newTestWallet(t)
	w.SetAutoLock(300 * time.Millisecond)
	w.Touch()
	deadline := time.Now().Add(3 * time.Second)
	for w.Unlocked() && time.Now().Before(deadline) {
		_ = w.withPasswordQuiet(func(string) error { return nil })
		w.unlockedTick()
		time.Sleep(20 * time.Millisecond)
	}
	if w.Unlocked() {
		t.Fatal("the engine kept the wallet unlocked")
	}
	// What the user does still counts
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	for range 30 {
		_ = w.WithPassword(func(string) error { return nil })
		time.Sleep(20 * time.Millisecond)
	}
	if !w.Unlocked() {
		t.Fatal("the user's activity didn't put the auto-lock off")
	}
}
