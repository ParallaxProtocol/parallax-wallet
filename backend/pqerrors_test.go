// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// The refusals the user can meet, each by its error and code: the gates
// that keep a payment that would fail, or an account not ready, from
// costing anything.

// isErr fails t unless err is want, with code.
func isErr(t *testing.T, what string, err, want error, code string) {
	t.Helper()
	if !errors.Is(err, want) || ErrorCode(err) != code {
		t.Fatalf("%s: %v (code %q), want %v (%q)", what, err, ErrorCode(err), want, code)
	}
}

// TestPQRefusalsBeforeActivation: an account not activated yet sends,
// quotes, speeds up, cancels and trusts its fee reserve with nothing, by
// ErrPQNotDeployed; an amount no intent can carry is more than it holds.
// A make whose number a restore took meanwhile stores nothing
// (ErrPQCreateRaced).
func TestPQRefusalsBeforeActivation(t *testing.T) {
	w, _, _, view := madeAccount(t)
	_, err := w.PQQuote(view.ID, bob.Hex(), "1")
	isErr(t, "PQQuote", err, ErrPQNotDeployed, "pq.err.notDeployed")
	_, err = w.PQSend(view.ID, bob.Hex(), "1", "", testPassword)
	isErr(t, "PQSend", err, ErrPQNotDeployed, "pq.err.notDeployed")
	_, err = w.PQSpeedUp(view.ID, 0, testPassword)
	isErr(t, "PQSpeedUp", err, ErrPQNotDeployed, "pq.err.notDeployed")
	_, err = w.PQCancel(view.ID, 0, "", testPassword)
	isErr(t, "PQCancel", err, ErrPQNotDeployed, "pq.err.notDeployed")
	isErr(t, "PQTrustFeeReserve", w.PQTrustFeeReserve(view.ID), ErrPQNotDeployed, "pq.err.notDeployed")

	// Above 2^128 wei a call: never pq.ErrIntentBounds's English
	huge := new(big.Int).Lsh(big.NewInt(1), 129).String()
	_, err = w.PQQuote(view.ID, bob.Hex(), huge)
	isErr(t, "PQQuote of 2^129 wei", err, ErrPQNoFunds, "pq.err.noFunds")

	// A restore takes the next number while the new account is checked
	first := pqRecord(t, w)
	raced := false
	w.SetPQCreateEmitter(func(p PQCreateProgress) {
		if p.Stage != "dryRun" || raced {
			return
		}
		raced = true
		r := first
		r.Index, r.Address, r.Name = 1, util.Address{0x77}.Hex(), "Restored"
		if err := w.addPQAccount(r); err != nil {
			t.Error(err)
		}
	})
	_, err = w.PQCreate(PQCreateRequest{SeedID: first.SeedID}, testPassword)
	isErr(t, "PQCreate", err, ErrPQCreateRaced, "pq.err.createRaced")
	if !raced {
		t.Fatal("the checks told no dry run")
	}
	if recs, _ := w.pqAccounts(); len(recs) != 2 {
		t.Fatalf("%d accounts: the raced one was stored", len(recs))
	}
}

// revertUnlessOrigin is runtime code that reverts unless the
// transaction's origin is a: it runs when the account calls it alone, and
// fails when the gas key or a relayer submits it.
func revertUnlessOrigin(a util.Address) []byte {
	code := []byte{0x32, 0x73} // ORIGIN PUSH20 a
	code = append(code, a.Bytes()...)
	// EQ PUSH1 31 JUMPI PUSH1 0 PUSH1 0 REVERT JUMPDEST STOP
	return append(code, 0x14, 0x60, 0x1f, 0x57, 0x60, 0x00, 0x60, 0x00, 0xfd, 0x5b, 0x00)
}

// TestPQSimulationRefuses: a payment that would fail isn't sent, and
// costs nothing (ErrPQSimulation, §11.3 step 6): not when the unsigned
// batch reverts, nor when the signed intent fails as its submitter would
// run it, through the fee reserve or a relay service. Nothing is kept,
// the fee reserve's nonce and balance don't move, and a relay service
// isn't handed it, nor is the next one asked. The account pays as usual
// after.
func TestPQSimulationRefuses(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	account, gasKey := util.HexToAddress(rec.Address), util.HexToAddress(rec.GasKey)
	reverts := deployCode(t, n, []byte{0x60, 0x00, 0x60, 0x00, 0xfd}) // REVERT
	onlyAlone := deployCode(t, n, revertUnlessOrigin(account))

	st, _ := n.BC.StateAt(n.Head().Root())
	gasNonce, gasBal, bal := st.GetNonce(gasKey), st.GetBalance(gasKey), st.GetBalance(account)
	unchanged := func(what string) {
		t.Helper()
		st, _ := n.BC.StateAt(n.Head().Root())
		if st.GetNonce(gasKey) != gasNonce || st.GetBalance(gasKey).Cmp(gasBal) != 0 || st.GetBalance(account).Cmp(bal) != 0 {
			t.Fatalf("%s: the fee reserve or the account moved", what)
		}
		if len(poolTxs(n)) != 0 {
			t.Fatalf("%s: %d transactions sent", what, len(poolTxs(n)))
		}
		if in, q := intentsOf(t, w, v.ID); len(in) != 0 || len(q) != 0 {
			t.Fatalf("%s: kept %d intents, %d queued", what, len(in), len(q))
		}
	}

	_, err := w.PQSend(v.ID, reverts.Hex(), "1", "", testPassword)
	isErr(t, "a reverting payee", err, ErrPQSimulation, "pq.err.simulation")
	unchanged("a reverting payee")
	_, err = w.PQSend(v.ID, onlyAlone.Hex(), "1", "", testPassword)
	isErr(t, "failing as the fee reserve sends it", err, ErrPQSimulation, "pq.err.simulation")
	unchanged("failing as the fee reserve sends it")

	// Through relay services: the first quotes, then nothing goes out, and
	// the second isn't asked
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Settings.FeeReserve = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r1, r2 := newFakeRelayer(t, n, "first"), newFakeRelayer(t, n, "second")
	url1, quotes1, submits1 := countingRelayer(t, r1)
	url2, quotes2, submits2 := countingRelayer(t, r2)
	w.node.cfg.cfg.PQRelayers = []string{url1, url2}
	st, _ = n.BC.StateAt(n.Head().Root())
	bal = st.GetBalance(account)
	_, err = w.PQSend(v.ID, reverts.Hex(), "1", "", testPassword)
	isErr(t, "a reverting payee, relayed", err, ErrPQSimulation, "pq.err.simulation")
	if quotes1.Load()+quotes2.Load()+submits1.Load()+submits2.Load() != 0 {
		t.Fatal("a relay service was asked for a payment that fails unsigned")
	}
	_, err = w.PQSend(v.ID, onlyAlone.Hex(), "1", "", testPassword)
	isErr(t, "failing as a relayer sends it", err, ErrPQSimulation, "pq.err.simulation")
	if quotes1.Load() != 1 || submits1.Load() != 0 || quotes2.Load() != 0 || submits2.Load() != 0 {
		t.Fatalf("first: %d quotes, %d submits; second: %d quotes, %d submits",
			quotes1.Load(), submits1.Load(), quotes2.Load(), submits2.Load())
	}
	unchanged("failing as a relayer sends it")

	// Nothing was taken: the account's next payment goes out at its nonce
	w.node.cfg.cfg.PQRelayers = nil
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Settings.FeeReserve = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || sent.Queued || sent.Nonce != 0 {
		t.Fatalf("after the refusals: %+v, %v", sent, err)
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid")
	}
}

// TestPQOpenIntentHandedOn: an open intent a relay service took and never
// sent goes, as it was signed, to the next service once it has failed
// for sure (HandoffBlocks unseen); one that answers with another
// transaction's hash is passed over (errRelayedTxMismatch), and the one
// after sends it. The payment is made once (§12.3 steps 3 and 4).
func TestPQOpenIntentHandedOn(t *testing.T) {
	w, n, v, rec := relayedPQ(t)
	hole := newFakeRelayer(t, n, "hole")
	liar := newFakeRelayer(t, n, "liar")
	good := newFakeRelayer(t, n, "good")
	for _, r := range []*fakeRelayer{hole, liar, good} {
		r.noQuote = true
	}
	hole.set("blackhole")
	known := funderTx(t, n, pqFunder, &carol, big.NewInt(1), 21_000, nil)
	n.Mine(known)
	liar.lie = known.Hash()
	liar.set("liar")
	useRelayers(w, hole, liar, good)

	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if len(hole.taken()) != 1 || len(liar.taken()) != 0 || len(good.taken()) != 0 {
		t.Fatalf("offered to hole %d, liar %d, good %d", len(hole.taken()), len(liar.taken()), len(good.taken()))
	}
	open := hole.taken()[0]
	if open.Intent.RefundReceiver != (util.Address{}) {
		t.Fatal("not an open intent")
	}

	// Too soon: still the first service's
	n.MineEmpty(pq.HandoffBlocks - 1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(liar.taken())+len(good.taken()) != 0 {
		t.Fatal("handed on before it failed for sure")
	}
	n.MineEmpty(1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(liar.taken()) != 1 || len(good.taken()) != 1 {
		t.Fatalf("handed to liar %d, good %d", len(liar.taken()), len(good.taken()))
	}
	// The same signed intent, nothing signed again
	for _, got := range []pq.SignedIntent{liar.taken()[0], good.taken()[0]} {
		if got.Intent.Deadline.Cmp(open.Intent.Deadline) != 0 || got.Intent.Nonce.Cmp(open.Intent.Nonce) != 0 ||
			!bytes.Equal(got.PQSig, open.PQSig) {
			t.Fatal("handed on signed again")
		}
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid exactly once")
	}

	// What the liar named, checked as a relayed transaction: not this
	// payment's; one this node doesn't know proves nothing
	sc, done, err := w.newPQSendContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	err = w.checkRelayedTx(sc, util.HexToAddress(rec.Address), known.Hash(), []byte{1})
	if !errors.Is(err, errRelayedTxMismatch) {
		t.Fatalf("another transaction's hash: %v", err)
	}
	if err := w.checkRelayedTx(sc, util.HexToAddress(rec.Address), util.Hash{0x01}, []byte{1}); err != nil {
		t.Fatalf("an unknown hash: %v", err)
	}
}
