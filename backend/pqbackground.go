// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// What runs while the wallet is locked (PQ-ACCOUNT-SPEC.md §10.4). The
// session forgets every key as the wallet locks, so the background signer
// holds none: it sends again the gas keys' transactions already signed,
// which needs no key, and tells the app what waits for an unlock (payments
// to sign, LAX that reached a retired account, a move paused).

// backgroundPoll is how often the background signer looks at the chain
// while the wallet is locked: a block is about ten minutes.
const backgroundPoll = 15 * time.Second

// BackgroundEvent is what the background signer tells the app.
type BackgroundEvent struct {
	// "unlockToMove": LAX that reached a retired account waits for an
	// unlock to move; "unlockToSend": payments wait for an unlock to be
	// signed; "unlockToFinishMove": a move waits for an unlock
	Kind     string `json:"kind"`
	Account  string `json:"account"` // its id
	ValueWei string `json:"valueWei,omitempty"`
	// Address is the retired account LAX reached ("retired")
	Address string `json:"address,omitempty"`
}

// bgWatched is an address whose LAX waits for an unlock to move into account id.
type bgWatched struct {
	id    string
	addrs []util.Address
}

// background is the background signer's state.
type background struct {
	mu      sync.Mutex
	watched []bgWatched
	raws    [][]byte // gas-key transactions to send again
	waiting []string // accounts with payments waiting to be signed
	moving  string   // the account a move into is paused while locked
	told    map[string]bool
	emit    func(BackgroundEvent)
	cancel  context.CancelFunc
	// refresh runs one rebuild at a time
	refresh sync.Mutex
}

// SetBackgroundEmitter registers what hears of the background signer.
func (w *Wallet) SetBackgroundEmitter(emit func(BackgroundEvent)) {
	w.bg.mu.Lock()
	defer w.bg.mu.Unlock()
	w.bg.emit = emit
}

// StartBackground runs the background signer until StopBackground: while
// the wallet is locked, it sends again and tells on each poll.
func (w *Wallet) StartBackground() {
	ctx, cancel := context.WithCancel(context.Background())
	w.bg.mu.Lock()
	if w.bg.cancel != nil {
		w.bg.cancel()
	}
	w.bg.cancel = cancel
	w.bg.mu.Unlock()
	go func() {
		t := time.NewTicker(backgroundPoll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if !w.Unlocked() {
					w.backgroundTick(ctx)
					continue
				}
				// Unlocked: the accounts' own engine, whatever page shows
				w.unlockedTick()
			}
		}
	}()
}

// StopBackground stops the background signer.
func (w *Wallet) StopBackground() {
	w.bg.mu.Lock()
	defer w.bg.mu.Unlock()
	if w.bg.cancel != nil {
		w.bg.cancel()
		w.bg.cancel = nil
	}
	w.bg.watched, w.bg.raws, w.bg.waiting = nil, nil, nil
}

// unlockedTick runs the quantum-safe accounts' engine while the wallet
// is unlocked (PQRefresh: activations, intents followed, sent
// again or handed off), with no one at the page that asks for it. It
// isn't activity: the auto-lock comes as it would.
func (w *Wallet) unlockedTick() {
	if !w.hasPQ() {
		return
	}
	err := w.withPasswordQuiet(func(password string) error { return w.PQRefresh(password) })
	if err != nil && !errors.Is(err, ErrLocked) && !errors.Is(err, ErrNodeStopped) && !errors.Is(err, ErrNodeSyncing) {
		logging.Debug("The quantum-safe accounts' engine", "err", err)
	}
}

// hasPQ reports whether the wallet has any quantum-safe account, without
// reading the store when it's known to have none.
func (w *Wallet) hasPQ() bool {
	accounts, err := w.pqAccounts()
	return err == nil && len(accounts) > 0
}

// BackgroundRefresh rebuilds the background signer's view while the
// wallet is unlocked: as it unlocks, and after what changes it (a payment,
// a move).
func (w *Wallet) BackgroundRefresh() {
	err := w.withPasswordQuiet(func(string) error { return w.refreshBackground() })
	if err != nil && !errors.Is(err, ErrLocked) {
		logging.Warn("Failed to prepare the quantum-safe background signer", "err", err)
	}
}

// refreshBackground rebuilds what the background signer looks at: what
// the gas keys may need sent again, and the accounts with payments that
// wait for a signature.
func (w *Wallet) refreshBackground() error {
	w.bg.refresh.Lock()
	defer w.bg.refresh.Unlock()
	accounts, err := w.pqAccounts()
	if err != nil {
		return err
	}
	var watched []bgWatched
	var raws [][]byte
	var waiting []string
	for _, a := range accounts {
		id := pqID(a)
		intents, err := w.intentsOf(a.Address)
		if err != nil {
			return err
		}
		for _, r := range intents {
			if r.State != IntentPending || len(r.Variants) == 0 {
				continue
			}
			if v := r.Variants[len(r.Variants)-1]; v.Route == "A" && v.Raw != nil {
				raws = append(raws, append([]byte(nil), v.Raw...))
			} else {
				// Through a relay service: a hand-off needs a new signature
				waiting = append(waiting, id)
			}
		}
		if len(a.Queue) > 0 {
			waiting = append(waiting, id)
		}
	}

	// Retired accounts: what reaches them waits for an unlock, to be moved;
	// a move in progress waits for one too
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	w.pq.mu.Unlock()
	if err != nil {
		return err
	}
	for _, r := range store.Retired {
		watched = append(watched, bgWatched{id: r.Into, addrs: []util.Address{util.HexToAddress(r.Address)}})
	}
	moving := ""
	if m := store.Migration; m != nil && m.Stage != MoveDone {
		moving = m.Into
	}

	w.bg.mu.Lock()
	w.bg.watched, w.bg.raws, w.bg.waiting, w.bg.moving = watched, raws, waiting, moving
	w.bg.mu.Unlock()
	return nil
}

// backgroundTick is one poll while locked: the gas keys' transactions
// sent again, and the app told of what waits for an unlock.
func (w *Wallet) backgroundTick(ctx context.Context) {
	w.bg.mu.Lock()
	watched, raws, waiting, moving := w.bg.watched, w.bg.raws, w.bg.waiting, w.bg.moving
	w.bg.mu.Unlock()
	if len(watched) == 0 && len(raws) == 0 && len(waiting) == 0 && moving == "" {
		return
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tell := w.tell

	for _, raw := range raws {
		tx := new(types.Transaction)
		if tx.UnmarshalBinary(raw) == nil {
			_ = ec.SendTransaction(ctx, tx) // already known, or replaced: either is fine
		}
	}
	for _, wa := range watched {
		for _, addr := range wa.addrs {
			bal, err := ec.BalanceAt(ctx, addr, nil)
			if err != nil || bal.Sign() == 0 {
				continue
			}
			tell("move:"+addr.Hex()+":"+bal.String(), BackgroundEvent{Kind: "unlockToMove", Account: wa.id, ValueWei: bal.String()})
		}
	}
	for _, id := range waiting {
		tell("send:"+id, BackgroundEvent{Kind: "unlockToSend", Account: id})
	}
	// Locked mid-move: it pauses until the next unlock (W4)
	if moving != "" {
		tell("move:"+moving, BackgroundEvent{Kind: "unlockToFinishMove", Account: moving})
	}
}

// tell tells the app of e once for key.
func (w *Wallet) tell(key string, e BackgroundEvent) {
	w.bg.mu.Lock()
	if w.bg.told == nil {
		w.bg.told = map[string]bool{}
	}
	first := !w.bg.told[key]
	w.bg.told[key] = true
	emit := w.bg.emit
	w.bg.mu.Unlock()
	if first && emit != nil {
		emit(e)
	}
}

// ResetTold lets what was told before be told again: as the wallet
// unlocks, what still waits is news to whoever unlocked it.
func (w *Wallet) ResetTold() {
	w.bg.mu.Lock()
	w.bg.told = nil
	w.bg.mu.Unlock()
}
