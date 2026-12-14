// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"encoding/hex"
	"errors"
	"math/big"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// moveWallet is a wallet with a quantum-safe account made, not activated,
// and plain accounts to move: each funded with lax LAX, those exposed
// having sent a transaction first.
func moveWallet(t *testing.T, funds map[string]int64, exposed ...string) (*Wallet, *berlintest.Node, string, map[string]util.Address) {
	t.Helper()
	if testing.Short() {
		t.Skip("signs SLH-DSA intents")
	}
	w, n := pqWallet(t)
	w.pq.mu.Lock()
	w.keyMu.Lock()
	seedID, err := w.storeOwnerSeed(ownerPhrase, "", testPassword, true)
	w.keyMu.Unlock()
	w.pq.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	view, err := w.PQCreate(PQCreateRequest{SeedID: seedID, Name: "Vault"}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	addrs := map[string]util.Address{}
	for name, amount := range funds {
		key := mustKey("move " + name)
		acc, err := w.ImportPrivateKey(name, hex.EncodeToString(crypto.FromECDSA(key)), testPassword)
		if err != nil {
			t.Fatal(err)
		}
		addrs[name] = util.HexToAddress(acc.Address)
		fund(t, n, acc.Address, lax(amount, 1))
	}
	for _, name := range exposed {
		key := mustKey("move " + name)
		if _, rs := n.Mine(funderTx(t, n, key, &bob, big.NewInt(1), 21_000, nil)); rs[0].Status != types.ReceiptStatusSuccessful {
			t.Fatal("couldn't expose")
		}
	}
	return w, n, view.ID, addrs
}

func moveRefresh(t *testing.T, w *Wallet) {
	t.Helper()
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
}

func sourceStates(t *testing.T, w *Wallet) map[string]string {
	t.Helper()
	v, err := w.PQMoveStatus()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{"stage": v.Stage}
	for _, s := range v.Sources {
		out[strings.ToLower(s.Address)] = s.State
	}
	return out
}

func holds(w *Wallet) int {
	w.sess.mu.Lock()
	defer w.sess.mu.Unlock()
	return w.sess.holds
}

// TestPQMoveExposedFirst: the plan lists an exposed account first, with
// a token approval it gave; the move activates the account from it with a
// small amount, moves the rest once the deployed account passed its check,
// keeps the wallet from locking itself meanwhile, goes on after a restart,
// and retires the sources once all of it is final (§10.1, §7.3, W4).
func TestPQMoveExposedFirst(t *testing.T) {
	w, n, id, addrs := moveWallet(t, map[string]int64{"A": 10, "B": 3, "C": 2}, "A")
	a, b, c := addrs["A"], addrs["B"], addrs["C"]

	// A approved a spender of a token: that stays behind
	approve := []byte{0x60, 0x24, 0x35, 0x60, 0x00, 0x52, 0x60, 0x04, 0x35, 0x33, 0x7f}
	approve = append(approve, topicApproval.Bytes()...)
	approve = append(approve, 0x60, 0x20, 0x60, 0x00, 0xa3, 0x00)
	token := deployCode(t, n, approve)
	if _, rs := n.Mine(funderTx(t, n, mustKey("move A"), &token, new(big.Int), 100_000, transferData(carol, 7))); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("approve failed")
	}

	plan, err := w.PQMovePlan(id)
	if err != nil {
		t.Fatal(err)
	}
	var order []util.Address
	for _, s := range plan.Sources {
		if s.BalanceWei != "0" {
			order = append(order, util.HexToAddress(s.Address))
		}
	}
	if len(order) < 3 || order[0] != a || !plan.Sources[0].Exposed || order[1] != b || order[2] != c {
		t.Fatalf("plan order: %v", order)
	}
	sb := plan.Sources[0].StaysBehind
	if len(sb) != 1 || sb[0].Kind != "approval" || util.HexToAddress(sb[0].Contract) != token || util.HexToAddress(sb[0].Other) != carol {
		t.Fatalf("stays behind: %+v", sb)
	}

	if _, err := w.PQMove(id, []string{c.Hex(), a.Hex(), b.Hex()}, testPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQMove(id, []string{b.Hex()}, testPassword); !errors.Is(err, ErrPQMoving) {
		t.Fatalf("a second move at once: %v", err)
	}
	if holds(w) != 1 {
		t.Fatal("the move doesn't hold off the auto-lock")
	}
	// The activation, small, from A alone (with the fee reserve's float)
	txs := poolTxs(n)
	recs, _ := w.pqAccounts()
	for _, tx := range txs {
		if from, _ := types.Sender(types.LatestSignerForChainID(big.NewInt(2110)), tx); from != a {
			t.Fatalf("activation round sent from %s", from.Hex())
		}
		// 1% of the about 15 LAX moving
		if *tx.To() == pqFactory && (tx.Value().Cmp(lax(14, 100)) < 0 || tx.Value().Cmp(lax(15, 100)) > 0) {
			t.Fatalf("activated with %s, not a small amount", tx.Value())
		}
	}
	if recs[0].State != PQDeploying {
		t.Fatalf("account %s", recs[0].State)
	}
	minePool(t, n)

	// "Restarted": a new wallet on the same files goes on
	w2 := reopenPQWallet(t, w)
	moveRefresh(t, w2)
	if len(poolTxs(n)) != 3 {
		t.Fatalf("%d transfers after the check, want A's rest, B and C", len(poolTxs(n)))
	}
	minePool(t, n)
	moveRefresh(t, w2)
	if st := sourceStates(t, w2); st["stage"] != MoveFinalizing {
		t.Fatalf("%+v", st)
	}
	n.MineEmpty(12)
	moveRefresh(t, w2)
	moveRefresh(t, w2)
	st := sourceStates(t, w2)
	if st["stage"] != MoveDone {
		t.Fatalf("%+v", st)
	}
	if holds(w2) != 0 {
		t.Fatal("the hold outlived the move")
	}
	acct := balanceOf(t, n, recs[0].Address)
	if acct.Cmp(lax(149, 10)) < 0 {
		t.Fatalf("the account holds %s of 15 LAX", acct)
	}
	for name, addr := range addrs {
		if bal := balanceOf(t, n, addr.Hex()); bal.Cmp(lax(1, 100)) > 0 {
			t.Errorf("%s still holds %s", name, bal)
		}
		if w2.accountView(addr.Hex()).RetiredInto != id {
			t.Errorf("%s isn't retired", name)
		}
	}
}

// reopenPQWallet opens the wallet's files again, as after a restart.
func reopenPQWallet(t *testing.T, w *Wallet) *Wallet {
	t.Helper()
	w2, err := NewWallet(filepath.Dir(w.dir), w.node)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w2.Lock)
	if err := w2.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	w2.ready = w.ready
	w2.SetPQDeployments(w.pqList.Load())
	w.releaseMoveHold()
	w.Lock()
	return w2
}

// TestPQMoveAllUnexposed: with no source exposed, the first activates the
// account with all it holds and the other moves in the same round: each
// key sends in one broadcast only (§7.3).
func TestPQMoveAllUnexposed(t *testing.T) {
	w, n, id, addrs := moveWallet(t, map[string]int64{"B": 3, "C": 2})
	if _, err := w.PQMove(id, []string{addrs["B"].Hex(), addrs["C"].Hex()}, testPassword); err != nil {
		t.Fatal(err)
	}
	signer := types.LatestSignerForChainID(big.NewInt(2110))
	per := map[util.Address]int{}
	for _, tx := range poolTxs(n) {
		from, _ := types.Sender(signer, tx)
		per[from]++
	}
	// B: the activation and the float; C: its whole balance, to the address
	if per[addrs["B"]] != 2 || per[addrs["C"]] != 1 || len(per) != 2 {
		t.Fatalf("one round: %v", per)
	}
	minePool(t, n)
	moveRefresh(t, w)
	// Only what the activation's fee margin left, from B, whose key is out now
	for _, tx := range poolTxs(n) {
		if from, _ := types.Sender(signer, tx); from != addrs["B"] || tx.Value().Cmp(lax(1, 100)) > 0 {
			t.Fatalf("a second send of %s from %s", tx.Value(), from.Hex())
		}
	}
	minePool(t, n)
	n.MineEmpty(12)
	moveRefresh(t, w)
	moveRefresh(t, w)
	if st := sourceStates(t, w); st["stage"] != MoveDone {
		t.Fatalf("%+v", st)
	}
	recs, _ := w.pqAccounts()
	if recs[0].State != PQDeployed || balanceOf(t, n, recs[0].Address).Cmp(lax(49, 10)) < 0 {
		t.Fatalf("account %s holds %s", recs[0].State, balanceOf(t, n, recs[0].Address))
	}
}

// TestPQRetiredLaterDeposit: LAX that reaches a retired account later is
// told of once, and moves into the account it was moved into.
func TestPQRetiredLaterDeposit(t *testing.T) {
	w, n, id, addrs := moveWallet(t, map[string]int64{"B": 3})
	var evs bgEvents
	w.SetBackgroundEmitter(evs.add)
	if _, err := w.PQMove(id, []string{addrs["B"].Hex()}, testPassword); err != nil {
		t.Fatal(err)
	}
	moveUntilDone(t, w, n)
	if _, err := w.PQMoveRetired(addrs["B"].Hex(), testPassword); !errors.Is(err, ErrPQRetiredEmpty) {
		t.Fatalf("an empty retired account: %v", err)
	}
	fund(t, n, addrs["B"].Hex(), lax(1, 1))
	moveRefresh(t, w)
	moveRefresh(t, w)
	if evs.kinds()["retired"] != 1 {
		t.Fatalf("events: %+v", evs.evs)
	}
	recs, _ := w.pqAccounts()
	before := balanceOf(t, n, recs[0].Address)
	if _, err := w.PQMoveRetired(addrs["B"].Hex(), testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if got := new(big.Int).Sub(balanceOf(t, n, recs[0].Address), before); got.Cmp(lax(99, 100)) < 0 {
		t.Fatalf("moved %s", got)
	}
	if _, err := w.PQMoveRetired(bob.Hex(), testPassword); !errors.Is(err, ErrPQNotRetired) {
		t.Fatalf("not retired: %v", err)
	}
}

// moveUntilDone mines and refreshes until the move is done.
func moveUntilDone(t *testing.T, w *Wallet, n *berlintest.Node) {
	t.Helper()
	for range 6 {
		minePool(t, n)
		n.MineEmpty(12)
		moveRefresh(t, w)
		if sourceStates(t, w)["stage"] == MoveDone {
			return
		}
	}
	t.Fatalf("the move never ended: %+v", sourceStates(t, w))
}

// TestPQSignedMessageExposes: an account that only signed a message here
// counts as exposed: its public key is out.
func TestPQSignedMessageExposes(t *testing.T) {
	w, _, id, addrs := moveWallet(t, map[string]int64{"B": 1})
	plan, err := w.PQMovePlan(id)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Sources[0].Exposed {
		t.Fatal("exposed before anything")
	}
	if _, err := w.SignMessage(addrs["B"].Hex(), "hello", testPassword); err != nil {
		t.Fatal(err)
	}
	if plan, _ = w.PQMovePlan(id); !plan.Sources[0].Exposed {
		t.Fatal("a signed message didn't expose it")
	}
}
