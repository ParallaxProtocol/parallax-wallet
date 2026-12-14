// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/awnumar/memguard"
)

// What runs while the wallet is locked (PQ-ACCOUNT-SPEC.md §10.4). The
// session forgets every key as the wallet locks; a deposit can't wait for
// the next unlock to move into its account when it comes from a mining
// pool, paying every few hours. So an account may keep its deposit keys in
// a keyring of their own, in memguard's memory, for as long as the app
// runs ("Move deposits while locked", on by default once it has a pool
// address). While locked, the background signer signs with them only a
// sweep of a deposit's whole balance, less its fee, to its own deployed
// account's fixed address: nothing else. It also sends again the gas
// key's transactions already signed, which needs no key at all.
//
// Whatever needs a new SLH-DSA signature, or the first sweep (which
// deploys the account, after its dry run), waits for an unlock; the app is
// told, to say so. The keyring is built while unlocked, from the phrase,
// and never takes keyMu once built.

// backgroundPoll is how often the background signer looks at the chain
// while the wallet is locked: a block is about ten minutes.
const backgroundPoll = 15 * time.Second

// ErrBackgroundRefused is the background signer refusing a transaction
// that isn't a deposit's sweep to its own account.
var ErrBackgroundRefused = errors.New("wallet: the background signer only moves a deposit into its own account")

// BackgroundEvent is what the background signer tells the app.
type BackgroundEvent struct {
	// "swept": a deposit moved into its account; "unlockToMove": a deposit
	// waits for an unlock to move; "unlockToSend": payments wait for an
	// unlock to be signed
	Kind     string `json:"kind"`
	Account  string `json:"account"` // its id
	ValueWei string `json:"valueWei,omitempty"`
	// Address is the retired account LAX reached ("retired")
	Address string `json:"address,omitempty"`
}

// bgDeposit is a deposit address and its key.
type bgDeposit struct {
	addr util.Address
	key  *memguard.LockedBuffer // the private key's 32 bytes
}

// bgAccount is an account whose deposits move while locked.
type bgAccount struct {
	id       string
	account  util.Address // where its deposits may go, and nowhere else
	deposits []bgDeposit
	outboxes []bgOutbox
}

// bgOutbox is an outbox waiting to pay its exchange, and its key.
type bgOutbox struct {
	rec pqOutbox
	key *memguard.LockedBuffer
}

// bgWatched is an account whose deposits wait for an unlock.
type bgWatched struct {
	id    string
	addrs []util.Address
}

// background is the background signer's state.
type background struct {
	mu       sync.Mutex
	accounts []*bgAccount
	watched  []bgWatched
	raws     [][]byte // gas-key transactions to send again
	waiting  []string // accounts with payments waiting to be signed
	moving   string   // the account a move into is paused while locked
	told     map[string]bool
	emit     func(BackgroundEvent)
	cancel   context.CancelFunc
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
// the wallet is locked, it sweeps and sends again on each poll.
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

// StopBackground stops the background signer and destroys its keys.
func (w *Wallet) StopBackground() {
	w.bg.mu.Lock()
	defer w.bg.mu.Unlock()
	if w.bg.cancel != nil {
		w.bg.cancel()
		w.bg.cancel = nil
	}
	for _, a := range w.bg.accounts {
		for _, d := range a.deposits {
			d.key.Destroy()
		}
		for _, o := range a.outboxes {
			o.key.Destroy()
		}
	}
	w.bg.accounts, w.bg.watched, w.bg.raws, w.bg.waiting = nil, nil, nil, nil
}

// unlockedTick runs the quantum-safe accounts' engine while the wallet
// is unlocked (PQRefresh: activations, sweeps, intents followed, sent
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
// wallet is unlocked: as it unlocks, and after what changes it (a deposit
// address, a payment, the setting).
func (w *Wallet) BackgroundRefresh() {
	err := w.withPasswordQuiet(func(password string) error { return w.refreshBackground(password) })
	if err != nil && !errors.Is(err, ErrLocked) {
		logging.Warn("Failed to prepare the quantum-safe background signer", "err", err)
	}
}

// refreshBackground rebuilds the keyring: the keys of every deployed
// account's deposits that move while locked (kept from before where they
// were, derived where new), the addresses of those that wait, and what
// the gas keys may need sent again.
func (w *Wallet) refreshBackground(password string) error {
	w.bg.refresh.Lock()
	defer w.bg.refresh.Unlock()
	accounts, err := w.pqAccounts()
	if err != nil {
		return err
	}
	w.bg.mu.Lock()
	old := map[util.Address]*memguard.LockedBuffer{}
	for _, a := range w.bg.accounts {
		for _, d := range a.deposits {
			old[d.addr] = d.key
		}
	}
	w.bg.mu.Unlock()

	var keep []*bgAccount
	var watched []bgWatched
	var raws [][]byte
	var waiting []string
	used := map[util.Address]bool{}
	var fresh []*memguard.LockedBuffer // derived now: destroyed if this fails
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
		openOutbox := false
		for _, o := range a.Outboxes {
			openOutbox = openOutbox || !o.Done
		}
		if openOutbox && (a.State != PQDeployed || !a.Settings.SweepWhileLocked) {
			waiting = append(waiting, id) // an exchange's payment waits for an unlock
		}
		if len(a.Deposits) == 0 && !openOutbox {
			continue
		}
		if a.State != PQDeployed || !a.Settings.SweepWhileLocked {
			wa := bgWatched{id: id}
			for _, d := range a.Deposits {
				wa.addrs = append(wa.addrs, util.HexToAddress(d.Address))
			}
			watched = append(watched, wa)
			continue
		}
		ba := &bgAccount{id: id, account: util.HexToAddress(a.Address)}
		var missing []pqDeposit
		for _, d := range a.Deposits {
			addr := util.HexToAddress(d.Address)
			if k := old[addr]; k != nil {
				ba.deposits = append(ba.deposits, bgDeposit{addr: addr, key: k})
				used[addr] = true
			} else {
				missing = append(missing, d)
			}
		}
		var outs []pqOutbox
		for _, o := range a.Outboxes {
			if !o.Done && pq.Branch(a.Branch) == pq.Own {
				outs = append(outs, o)
			}
		}
		if len(missing) > 0 || len(outs) > 0 {
			err := w.withSeed(a.SeedID, password, func(seed []byte) error {
				// Outboxes' keys are only ever held while one waits: derived each time
				for _, o := range outs {
					p, err := pq.OutboxPath(a.ChainID, a.Index, o.K)
					if err != nil {
						return err
					}
					k, err := pq.DeriveECDSA(seed, p)
					if err != nil {
						return err
					}
					buf := memguard.NewBufferFromBytes(crypto.FromECDSA(k))
					zeroPrivateKey(k)
					if buf.Size() != 32 {
						buf.Destroy()
						return errors.New("wallet: no protected memory for the background keys")
					}
					buf.Freeze()
					fresh = append(fresh, buf)
					ba.outboxes = append(ba.outboxes, bgOutbox{rec: o, key: buf})
				}
				for _, d := range missing {
					p, err := pq.DepositPath(a.ChainID, pq.Branch(a.Branch), a.Index, d.J)
					if err != nil {
						return err
					}
					k, err := pq.DeriveECDSA(seed, p)
					if err != nil {
						return err
					}
					if crypto.PubkeyToAddress(k.PublicKey) != util.HexToAddress(d.Address) {
						zeroPrivateKey(k)
						return errors.New("wallet: a deposit key doesn't match its address")
					}
					buf := memguard.NewBufferFromBytes(crypto.FromECDSA(k))
					zeroPrivateKey(k)
					if buf.Size() != 32 {
						buf.Destroy()
						return errors.New("wallet: no protected memory for the background keys")
					}
					buf.Freeze()
					fresh = append(fresh, buf)
					ba.deposits = append(ba.deposits, bgDeposit{addr: util.HexToAddress(d.Address), key: buf})
				}
				return nil
			})
			if err != nil {
				for _, k := range fresh {
					k.Destroy()
				}
				return err
			}
		}
		keep = append(keep, ba)
	}

	// Retired accounts: what reaches them waits for an unlock, to be moved;
	// a move in progress waits for one too
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	w.pq.mu.Unlock()
	if err != nil {
		for _, k := range fresh {
			k.Destroy()
		}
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
	for addr, k := range old {
		if !used[addr] {
			k.Destroy()
		}
	}
	for _, a := range w.bg.accounts {
		for _, o := range a.outboxes {
			o.key.Destroy()
		}
	}
	w.bg.accounts, w.bg.watched, w.bg.raws, w.bg.waiting, w.bg.moving = keep, watched, raws, waiting, moving
	w.bg.mu.Unlock()
	return nil
}

// signSweep is the background signer: it signs tx with deposit d's key
// only if tx moves value, and nothing else, to d's own account.
func (a *bgAccount) signSweep(d bgDeposit, tx *types.Transaction, chainID *big.Int) (*types.Transaction, error) {
	if tx.To() == nil || *tx.To() != a.account || len(tx.Data()) != 0 || tx.Value().Sign() <= 0 {
		return nil, ErrBackgroundRefused
	}
	key, err := crypto.ToECDSA(d.key.Bytes())
	if err != nil {
		return nil, err
	}
	defer zeroPrivateKey(key)
	return types.SignTx(tx, types.LatestSignerForChainID(chainID), key)
}

// backgroundTick is one poll while locked: each deposit with enough in it
// swept, the gas keys' transactions sent again, and the app told of what
// waits for an unlock.
func (w *Wallet) backgroundTick(ctx context.Context) {
	w.bg.mu.Lock()
	accounts, watched, raws, waiting, moving := w.bg.accounts, w.bg.watched, w.bg.raws, w.bg.waiting, w.bg.moving
	emit := w.bg.emit
	w.bg.mu.Unlock()
	if len(accounts) == 0 && len(watched) == 0 && len(raws) == 0 && len(waiting) == 0 && moving == "" {
		return
	}
	ec, _, chainID, done, err := w.pqNode()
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
	price, err := w.pqPrice(ctx, ec)
	if err != nil {
		return
	}
	for _, a := range accounts {
		for _, o := range a.outboxes {
			if err := w.backgroundForward(ctx, ec, chainID, price, a, o); err != nil {
				logging.Warn("A background outbox payment failed", "err", err)
			}
		}
		for _, d := range a.deposits {
			if v, err := w.backgroundSweep(ctx, ec, chainID, price, a, d); err != nil {
				logging.Warn("A background sweep failed", "err", err)
			} else if v != nil {
				if emit != nil {
					emit(BackgroundEvent{Kind: "swept", Account: a.id, ValueWei: v.String()})
				}
			}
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

// backgroundSweep moves deposit d's balance, less its fee, into its
// account once it's worth 50 times that fee (spec §9.2), as the unlocked
// sweep does; nil when there's nothing to move yet.
func (w *Wallet) backgroundSweep(ctx context.Context, ec interface {
	BalanceAt(context.Context, util.Address, *big.Int) (*big.Int, error)
	NonceAt(context.Context, util.Address, *big.Int) (uint64, error)
	PendingNonceAt(context.Context, util.Address) (uint64, error)
	EstimateGas(context.Context, parallax.CallMsg) (uint64, error)
	SendTransaction(context.Context, *types.Transaction) error
}, chainID, price *big.Int, a *bgAccount, d bgDeposit) (*big.Int, error) {
	bal, err := ec.BalanceAt(ctx, d.addr, nil)
	if err != nil || bal.Sign() == 0 {
		return nil, err
	}
	nonce, err := ec.NonceAt(ctx, d.addr, nil)
	if err != nil {
		return nil, err
	}
	// A sweep already sent and not yet in a block: wait for it
	if pn, err := ec.PendingNonceAt(ctx, d.addr); err != nil || pn != nonce {
		return nil, err
	}
	gas, err := ec.EstimateGas(ctx, parallax.CallMsg{From: d.addr, To: &a.account, Value: big.NewInt(1)})
	if err != nil {
		return nil, err
	}
	gas += gas / 10
	fee := new(big.Int).Mul(price, new(big.Int).SetUint64(gas))
	if bal.Cmp(new(big.Int).Mul(fee, big.NewInt(sweepFeeMultiple))) < 0 {
		return nil, nil
	}
	value := new(big.Int).Sub(bal, fee)
	signed, err := a.signSweep(d, types.NewTransaction(nonce, a.account, value, gas, price, nil), chainID)
	if err != nil {
		return nil, err
	}
	if err := ec.SendTransaction(ctx, signed); err != nil {
		return nil, err
	}
	logging.Info("Moved a deposit into its quantum-safe account in the background")
	return value, nil
}

// backgroundForward pays an outbox's exchange while locked, once the
// account's payment is in: the same rule as unlocked, by signOutbox.
func (w *Wallet) backgroundForward(ctx context.Context, ec *client.Client, chainID, price *big.Int, a *bgAccount, o bgOutbox) error {
	addr := util.HexToAddress(o.rec.Address)
	bal, err := ec.BalanceAt(ctx, addr, nil)
	if err != nil {
		return err
	}
	nonce, err := ec.NonceAt(ctx, addr, nil)
	if err != nil || nonce > 0 {
		return err // paid on already
	}
	if pn, err := ec.PendingNonceAt(ctx, addr); err != nil || pn != nonce {
		return err
	}
	to, value, ok := outboxPayment(&o.rec, &pqAccount{Address: a.account.Hex()}, bal, price)
	if !ok {
		return nil
	}
	key, err := crypto.ToECDSA(o.key.Bytes())
	if err != nil {
		return err
	}
	defer zeroPrivateKey(key)
	signed, err := signOutbox(&o.rec, &pqAccount{Address: a.account.Hex()}, key, types.NewTransaction(nonce, to, value, outboxGas(&o.rec), price, nil), chainID)
	if err != nil {
		return err
	}
	return ec.SendTransaction(ctx, signed)
}

// PQSetBackground turns on or off moving an account's deposits while the
// wallet is locked.
func (w *Wallet) PQSetBackground(id string, on bool, password string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	err := w.updatePQ(func(s *pqStoreFile) error {
		a, err := findPQ(s, id)
		if err != nil {
			return err
		}
		a.Settings.SweepWhileLocked = on
		return nil
	})
	if err != nil {
		return err
	}
	return w.refreshBackground(password)
}

// keepRunningForPool turns on keeping the app running in the background
// the first time an account gets a mining pool's address, unless the user
// has chosen (spec §11, D18).
func (w *Wallet) keepRunningForPool() {
	if w.node == nil || w.node.cfg == nil {
		return
	}
	cfg := w.node.cfg.Get()
	if cfg.KeepRunning != nil {
		return
	}
	on := true
	cfg.KeepRunning = &on
	if err := w.node.cfg.Save(cfg); err != nil {
		logging.Warn("Failed to keep the app running for a pool address", "err", err)
	}
}
