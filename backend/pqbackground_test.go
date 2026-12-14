// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"sync"
	"testing"
	"time"
)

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

// TestBackgroundWaitsForUnlock: while locked, a payment the gas key
// signed is sent again, and one queued behind it, which needs a new
// signature, waits for an unlock: the app hears of it once.
func TestBackgroundWaitsForUnlock(t *testing.T) {
	w, _, v, _ := deployedPQ(t)
	var evs bgEvents
	w.SetBackgroundEmitter(evs.add)
	// A payment through the gas key, waiting for its block: sent again while locked
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 100).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	if len(w.bg.watched) != 0 || len(w.bg.raws) != 1 || len(w.bg.waiting) != 0 {
		t.Fatalf("watched %d, raws %d, waiting %d", len(w.bg.watched), len(w.bg.raws), len(w.bg.waiting))
	}
	// Another behind it: queued, unsigned
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 100).String(), testPassword); err != nil || !res.Queued {
		t.Fatalf("second payment %+v, %v", res, err)
	}
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	w.Lock()
	w.backgroundTick(context.Background())
	w.backgroundTick(context.Background())
	if k := evs.kinds(); k["unlockToSend"] != 1 {
		t.Fatalf("events: %+v", evs.evs)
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
