// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"errors"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// What runs while the wallet is locked (docs/virtual-sphincsplus-spec.md §21). The
// session forgets every key as the wallet locks, so the background signer
// holds none: it sends again the gas keys' transactions already signed,
// and the activations' and fee-reserve transfers' (from the paying
// account) while nothing else waits at their nonce, which needs no key,
// and tells the app of payments that wait for an unlock to be signed.

// backgroundPoll is how often the background signer looks at the chain
// while the wallet is locked: a block is about ten minutes.
const backgroundPoll = 15 * time.Second

// After a pass that panicked, the engine waits enginePanicPause before
// the next, twice as long after each in a row, up to enginePanicMax: a
// bug that some chain or relay data sets off isn't run into every 15
// seconds, and doesn't take the app down.
const (
	enginePanicPause = time.Minute
	enginePanicMax   = time.Hour
)

// BackgroundEvent is what the background signer, or the accounts' engine,
// tells the app ("pq-background").
type BackgroundEvent struct {
	// "unlockToSend": payments wait for an unlock to be signed;
	// EventPaymentNotMade: payments signed at a nonce won't be made
	Kind    string `json:"kind"`
	Account string `json:"account"` // its id
	// For EventPaymentNotMade: why (NotMadeExpired, NotMadeReplaced,
	// NotMadeFailed), the
	// nonce, and what it would have paid (PQIntentView.NotMade), for the
	// user to send again
	Reason string       `json:"reason,omitempty"`
	Nonce  uint64       `json:"nonce,omitempty"`
	Calls  []PQCallView `json:"calls,omitempty"`
}

// EventPaymentNotMade is the BackgroundEvent of quantum-safe payments that
// won't be made (spec §15): told once, as the engine records it so.
const EventPaymentNotMade = "paymentNotMade"

// Why payments weren't made (BackgroundEvent.Reason).
const (
	// NotMadeExpired: the record expired unmade (N6)
	NotMadeExpired = "expired"
	// NotMadeReplaced: another variant of the nonce, one of the wallet's
	// own that pays (a payment a relay service refused, run all the same),
	// is final without them (N2)
	NotMadeReplaced = "replaced"
	// NotMadeFailed: its transaction didn't run and its deadline is past
	// (intentVariant.Failed): told as it fails, not again as it expires
	NotMadeFailed = "failed"
)

// emitBackground tells the app of e, if anything listens.
func (w *Wallet) emitBackground(e BackgroundEvent) {
	w.bg.mu.Lock()
	emit := w.bg.emit
	w.bg.mu.Unlock()
	if emit != nil {
		emit(e)
	}
}

// background is the background signer's state.
type background struct {
	mu   sync.Mutex
	raws [][]byte // gas-key transactions to send again
	// activations and fee-reserve transfers in flight, sent again as the
	// unlocked engine would (deploymentMissing, followFloat) while nothing
	// else waits at their nonce
	deploys []bgDeploy
	// replaced are replacements of those (Replace) made as the wallet
	// locked, which the store couldn't record: recorded as it unlocks
	// (applyReplaced), and kept out of the view until then
	replaced []replacedTx
	// undoLater are cancels noted ahead that didn't go out, which the
	// store couldn't take back as the wallet locked: taken back as it
	// unlocks (applyReplaced), before replaced (R74)
	undoLater []*cancelAhead
	waiting   []string // accounts with payments waiting to be signed
	told      map[string]bool
	emit      func(BackgroundEvent)
	cancel    context.CancelFunc
	// refresh runs one rebuild at a time
	refresh sync.Mutex
	// secret runs the unlocked engine's pass, which reads the password and
	// derives and signs with the owner phrases' keys: the app's erasing
	// (runtime/secret), which wipes what the pass leaves in memory
	secret func(func())
	// reported is set once a panicking pass has written its crash report
	reported bool
}

// bgDeploy is an activation's signed transaction (pqAccount.DeployRaw), or
// a fee-reserve transfer's (FloatRaw), from the paying account at its
// nonce, with the hash the record follows it by: what's sent again is
// that transaction only.
type bgDeploy struct {
	raw   []byte
	hash  util.Hash
	from  util.Address
	nonce uint64
}

// newBgDeploy is the background signer's copy of raw, the transaction
// followed as hash.
func newBgDeploy(raw []byte, hash string, from util.Address, nonce uint64) bgDeploy {
	return bgDeploy{raw: slices.Clone(raw), hash: util.HexToHash(hash), from: from, nonce: nonce}
}

// replacedTx is a replacement noteActivationReplaced couldn't record.
type replacedTx struct {
	from   util.Address
	nonce  uint64
	kind   string
	signed *types.Transaction
}

// SetSecretRunner sets what runs the engine's passes that use the wallet
// password and keys: the app passes its erasing (secret_erase.go, at the
// repository root), as the bridge runs its secret calls. nil runs them as
// they are.
func (w *Wallet) SetSecretRunner(run func(func())) {
	w.bg.mu.Lock()
	defer w.bg.mu.Unlock()
	w.bg.secret = run
}

func (w *Wallet) secretRunner() func(func()) {
	w.bg.mu.Lock()
	defer w.bg.mu.Unlock()
	if w.bg.secret == nil {
		return func(f func()) { f() }
	}
	return w.bg.secret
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
	// Payment requests over Nostr, run while unlocked (payrequests_nostr.go)
	go w.runPay(ctx)
	go func() {
		t := time.NewTicker(backgroundPoll)
		defer t.Stop()
		var pausedUntil time.Time
		pause := enginePanicPause
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if time.Now().Before(pausedUntil) {
					continue
				}
				if w.enginePass(ctx) {
					pausedUntil = time.Now().Add(pause)
					logging.Error("The quantum-safe accounts' engine failed: it pauses", "for", pause)
					pause = min(2*pause, enginePanicMax)
					continue
				}
				pause = enginePanicPause
			}
		}
	}()
}

// enginePass is one poll: while locked, the background signer's; while
// unlocked, the accounts' own engine, whatever page shows, under the
// app's erasing. A panic in it is recovered and reported, and reported
// back (true) for the loop to pause. The erasing takes in the relay
// services' kept-alive connections the pass dials, whose goroutines stay
// under it: measured at about 13 µs more a request over them, on the few
// a pass makes (BenchmarkKeepAliveDialledErasing, secret_erase_test.go).
func (w *Wallet) enginePass(ctx context.Context) (panicked bool) {
	run := func(f func()) { f() }
	pass := func() { w.backgroundTick(ctx) }
	if w.Unlocked() {
		run, pass = w.secretRunner(), w.unlockedTick
	}
	run(func() {
		// Recovered inside the erasing, where the panic's stack still is
		defer func() {
			if r := recover(); r != nil {
				panicked = true
				w.enginePanicked(r, debug.Stack())
			}
		}()
		pass()
	})
	return panicked
}

// enginePanicked logs a pass's panic; the first also writes a crash
// report and tells the app, as RecoverGoroutine would, without the crash.
func (w *Wallet) enginePanicked(r any, stack []byte) {
	logging.Error("The quantum-safe accounts' engine panicked", "err", r)
	w.bg.mu.Lock()
	first := !w.bg.reported
	w.bg.reported = true
	w.bg.mu.Unlock()
	if !first {
		return
	}
	if path := writeCrashReport("pq-engine", r, stack); path != "" && crashAlert != nil {
		crashAlert(path)
	}
}

// StopBackground stops the background signer.
func (w *Wallet) StopBackground() {
	w.bg.mu.Lock()
	defer w.bg.mu.Unlock()
	if w.bg.cancel != nil {
		w.bg.cancel()
		w.bg.cancel = nil
	}
	w.bg.raws, w.bg.deploys, w.bg.waiting = nil, nil, nil
	w.bg.replaced = nil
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
// wallet is unlocked: as it unlocks, and after what changes it (a
// payment, an engine pass, a removal). It reads no password: the view
// holds none.
func (w *Wallet) BackgroundRefresh() {
	defer func() {
		if r := recover(); r != nil {
			w.enginePanicked(r, debug.Stack())
		}
	}()
	if !w.Unlocked() {
		return
	}
	if err := w.refreshBackground(); err != nil && !errors.Is(err, ErrLocked) {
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
	var raws [][]byte
	var deploys []bgDeploy
	var waiting []string
	for _, a := range accounts {
		id := pqID(a)
		// An activation's transaction, the paying account's, signed, and its
		// fee reserve's transfer: one cancelled (Replace) keeps none, and
		// isn't sent again; nor is a transfer to a gas key set aside or
		// off, as the engine wouldn't (followFloat)
		if a.State == PQDeploying && len(a.DeployRaw) > 0 && a.DeployFrom != "" {
			deploys = append(deploys, newBgDeploy(a.DeployRaw, a.DeployTx, util.HexToAddress(a.DeployFrom), a.DeployNonce))
		}
		if len(a.FloatRaw) > 0 && a.FloatFrom != "" && !a.Drained && a.Settings.FeeReserve {
			deploys = append(deploys, newBgDeploy(a.FloatRaw, a.FloatTx, util.HexToAddress(a.FloatFrom), a.FloatNonce))
		}
		intents, err := w.intentsOf(a.Address)
		if err != nil {
			return err
		}
		for _, r := range intents {
			// Only what relay services refused: nothing waits
			v, ok := newestLive(r)
			if r.State != IntentPending || !ok {
				continue
			}
			if v.Route == "A" && v.Raw != nil {
				raws = append(raws, append([]byte(nil), v.Raw...))
			} else {
				// Through a relay service: a hand-off needs a new signature
				waiting = append(waiting, id)
			}
		}
		if len(waitingQueue(&a, intents)) > 0 && !slices.Contains(waiting, id) {
			waiting = append(waiting, id)
		}
	}

	w.bg.mu.Lock()
	// A replacement not recorded yet: nothing of that nonce is sent again
	deploys = slices.DeleteFunc(deploys, func(d bgDeploy) bool {
		return slices.ContainsFunc(w.bg.replaced, func(r replacedTx) bool { return r.from == d.from && r.nonce == d.nonce })
	})
	w.bg.raws, w.bg.deploys, w.bg.waiting = raws, deploys, waiting
	w.bg.mu.Unlock()
	return nil
}

// replacedLater notes a replacement of the paying account from's
// transaction at nonce that the store can't record now (the wallet
// locked): the background signer forgets what it would send at that
// nonce at once, and the record follows as the wallet unlocks
// (applyReplaced). A speed-up isn't sent again meanwhile either.
func (w *Wallet) replacedLater(from util.Address, nonce uint64, kind string, signed *types.Transaction) {
	w.noteDeployReplaced(from, nonce, nil)
	w.bg.mu.Lock()
	w.bg.replaced = append(w.bg.replaced, replacedTx{from: from, nonce: nonce, kind: kind, signed: signed})
	w.bg.mu.Unlock()
}

// applyReplaced records the replacements made as the wallet locked
// (replacedLater), once it's unlocked; first, it takes back the cancels
// noted ahead that didn't go out (undoCancelAhead), each only where the
// pool still holds what it was to cancel, so a replacement made since
// isn't undone. The caller holds no lock.
func (w *Wallet) applyReplaced() {
	w.bg.mu.Lock()
	notes, undos := w.bg.replaced, w.bg.undoLater
	w.bg.replaced, w.bg.undoLater = nil, nil
	w.bg.mu.Unlock()
	for _, u := range undos {
		w.undoCancelAhead(u)
	}
	for _, r := range notes {
		w.noteActivationReplaced(r.from, r.nonce, r.kind, r.signed)
	}
}

// noteDeployReplaced brings the background signer's activations up to
// date with a replacement of the paying account's transaction at nonce
// (noteActivationReplaced), at once, whether or not the wallet is still
// unlocked: after a speed-up the faster one is what's sent again; after a
// cancel nothing is, so a cancel gone from the pool while locked doesn't
// bring the cancelled activation back. It waits for a rebuild of the view
// under way (refreshBackground), which read the store before the
// replacement was recorded, so that its view doesn't overwrite this.
func (w *Wallet) noteDeployReplaced(from util.Address, nonce uint64, raw []byte) {
	w.bg.refresh.Lock()
	defer w.bg.refresh.Unlock()
	w.bg.mu.Lock()
	defer w.bg.mu.Unlock()
	w.bg.deploys = slices.DeleteFunc(slices.Clone(w.bg.deploys), func(d bgDeploy) bool { return d.from == from && d.nonce == nonce })
	if raw != nil {
		var hash util.Hash
		if tx := new(types.Transaction); tx.UnmarshalBinary(raw) == nil {
			hash = tx.Hash()
		}
		w.bg.deploys = append(w.bg.deploys, bgDeploy{raw: slices.Clone(raw), hash: hash, from: from, nonce: nonce})
	}
}

// backgroundTick is one poll while locked: the gas keys' transactions
// sent again, and the app told of what waits for an unlock.
func (w *Wallet) backgroundTick(ctx context.Context) {
	w.bg.mu.Lock()
	raws, deploys, waiting := w.bg.raws, w.bg.deploys, w.bg.waiting
	w.bg.mu.Unlock()
	if len(raws) == 0 && len(deploys) == 0 && len(waiting) == 0 {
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
	for _, d := range deploys {
		sendDeployAgain(ctx, ec, d)
	}
	for _, id := range waiting {
		tell("send:"+id, BackgroundEvent{Kind: "unlockToSend", Account: id})
	}
}

// sendDeployAgain sends an activation's transaction again while locked,
// as the unlocked engine does (deploymentMissing): only while its nonce is
// unused and nothing waits at it in the pool, so it never pushes out
// another payment of the paying account's, nor comes back once its nonce
// went to another transaction. What became of it otherwise is the
// unlocked engine's to work out.
func sendDeployAgain(ctx context.Context, ec *client.Client, d bgDeploy) {
	used, err := ec.NonceAt(ctx, d.from, nil)
	if err != nil || used > d.nonce {
		return
	}
	pending, err := ec.PendingNonceAt(ctx, d.from)
	if err != nil || pending > d.nonce {
		return
	}
	tx := new(types.Transaction)
	if tx.UnmarshalBinary(d.raw) != nil || tx.Nonce() != d.nonce || tx.Hash() != d.hash {
		return
	}
	if err := ec.SendTransaction(ctx, tx); err != nil {
		logging.Debug("Couldn't send a quantum-safe account's activation again", "err", err)
		return
	}
	logging.Info("Sent a quantum-safe account's activation again while locked", "from", d.from, "nonce", d.nonce)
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
