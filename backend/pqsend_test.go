// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax-wallet/backend/internal/pqfault"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq/slhref"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// deployedPQ is a wallet with one activated quantum-safe account holding
// funds, its fee reserve funded.
func deployedPQ(t *testing.T) (*Wallet, *berlintest.Node, PQAccountView, pqAccount) {
	t.Helper()
	if testing.Short() {
		t.Skip("signs SLH-DSA intents")
	}
	w, n := pqWallet(t)
	acc, err := w.ImportPrivateKey("", hex.EncodeToString(crypto.FromECDSA(pqFunder)), testPassword)
	if err != nil {
		t.Fatal(err)
	}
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
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(5, 1).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	n.MineEmpty(11)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	recs, _ := w.pqAccounts()
	if recs[0].State != PQDeployed {
		t.Fatalf("not deployed: %s", recs[0].State)
	}
	return w, n, onlyPQ(t, w), recs[0]
}

func intentsOf(t *testing.T, w *Wallet, id string) ([]PQIntentView, []PQQueuedView) {
	t.Helper()
	in, q, err := w.PQIntents(id)
	if err != nil {
		t.Fatal(err)
	}
	return in, q
}

func poolTxs(n *berlintest.Node) []*types.Transaction {
	var out []*types.Transaction
	for _, l := range n.Prl.TxPool().Pending(false) {
		out = append(out, l...)
	}
	return out
}

var (
	bob   = util.Address{0xb0, 0xb0}
	carol = util.Address{0xca, 0x01}
	dave  = util.Address{0xda, 0x7e}
)

// TestPQSendThroughGasKey: a payment goes out through the gas key, pays
// its recipient, keeps the fee reserve level, and is final 12 deep (§8.4,
// §8.5, §8.7).
func TestPQSendThroughGasKey(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	q, err := w.PQQuote(v.ID, bob.Hex(), lax(1, 10).String())
	if err != nil {
		t.Fatal(err)
	}
	maxFee, _ := new(big.Int).SetString(q.MaxFeeWei, 10)
	if !q.Sufficient || q.Queued || maxFee.Cmp(lax(1, 100)) > 0 || maxFee.Sign() <= 0 {
		t.Fatalf("quote %+v", q)
	}
	t.Logf("a one-call payment: up to %s wei, usually %s", q.MaxFeeWei, q.TypicalFeeWei)
	if _, err := w.PQQuote(v.ID, bob.Hex(), lax(1000, 1).String()); err != nil {
		t.Fatal(err)
	} else if q2, _ := w.PQQuote(v.ID, bob.Hex(), lax(1000, 1).String()); q2.Sufficient {
		t.Fatal("1000 LAX quoted as affordable")
	}
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1000, 1).String(), "", testPassword); !errors.Is(err, ErrPQNoFunds) {
		t.Fatalf("more than the balance: %v", err)
	}

	floatBefore := balanceOf(t, n, rec.GasKey)
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || res.Queued || res.Nonce != 0 {
		t.Fatalf("PQSend = %+v, %v", res, err)
	}
	pool := poolTxs(n)
	if len(pool) != 1 || pool[0].Hash().Hex() != res.Hash || *pool[0].To() != util.HexToAddress(rec.Address) {
		t.Fatal("the gas key's transaction isn't what waits")
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentPending || len(in[0].Calls) != 1 {
		t.Fatalf("intents %+v", in)
	}
	minePool(t, n)
	// In a block, it leaves Pending at once, before the engine records it
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentMined || in[0].CanSpeedUp {
		t.Fatalf("intents once mined %+v", in)
	}
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ := intentsOf(t, w, v.ID)
	if in[0].State != IntentMined || !in[0].Success || in[0].Confirmations != 1 {
		t.Fatalf("after its block: %+v", in[0])
	}
	n.MineEmpty(11)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); in[0].State != IntentFinal {
		t.Fatalf("12 deep: %s", in[0].State)
	}
	if balanceOf(t, n, rec.GasKey).Cmp(floatBefore) < 0 {
		t.Fatal("the fee reserve shrank")
	}
}

// TestPQSendAtCustomPrice: a payment can be priced and sent at a gas
// price chosen on the Send page, never below the policy price; one queued
// at a price takes the batch it goes out in to it.
func TestPQSendAtCustomPrice(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	auto, err := w.PQQuote(v.ID, bob.Hex(), lax(1, 10).String())
	if err != nil {
		t.Fatal(err)
	}
	policy, _ := new(big.Int).SetString(auto.SuggestedPriceWei, 10)
	if auto.GasPriceWei != auto.SuggestedPriceWei || auto.GasLimit == 0 || auto.ToContract || auto.ToSelf {
		t.Fatalf("auto quote %+v", auto)
	}
	if want := new(big.Int).Mul(policy, new(big.Int).SetUint64(auto.GasLimit)).String(); auto.FeeWei != want {
		t.Fatalf("fee %s, want gas × price %s", auto.FeeWei, want)
	}
	below := new(big.Int).Sub(policy, big.NewInt(1)).String()
	if _, err := w.PQQuoteAt(v.ID, bob.Hex(), lax(1, 10).String(), below); !errors.Is(err, ErrFeeTooLow) {
		t.Fatalf("below the policy price: %v", err)
	}
	// Above what the fee reserve holds, with no relay service: how high it can go
	if q, err := w.PQQuoteAt(v.ID, bob.Hex(), lax(1, 10).String(), new(big.Int).Mul(policy, big.NewInt(3)).String()); err != nil || !q.NoRoute || mustWei(q.ReserveMaxPriceWei).Cmp(policy) < 0 {
		t.Fatalf("above the fee reserve: %+v, %v", q, err)
	}
	higher := new(big.Int).Div(new(big.Int).Mul(policy, big.NewInt(11)), big.NewInt(10))
	q, err := w.PQQuoteAt(v.ID, bob.Hex(), lax(1, 10).String(), higher.String())
	if err != nil || q.NoRoute || q.GasPriceWei != higher.String() || q.SuggestedPriceWei != policy.String() {
		t.Fatalf("custom quote %+v, %v", q, err)
	}
	if mustWei(q.MaxFeeWei).Cmp(mustWei(auto.MaxFeeWei)) <= 0 {
		t.Fatal("a higher price isn't dearer")
	}
	if self, _ := w.PQQuote(v.ID, rec.Address, "1"); !self.ToSelf {
		t.Fatal("a payment to itself isn't told")
	}
	res, err := w.PQSendAt(v.ID, bob.Hex(), lax(1, 10).String(), q.MaxFeeWei, higher.String(), testPassword)
	if err != nil || res.Queued {
		t.Fatalf("PQSendAt = %+v, %v", res, err)
	}
	if pool := poolTxs(n); len(pool) != 1 || pool[0].GasPrice().Cmp(higher) != 0 {
		t.Fatal("the gas key's transaction isn't at the chosen price")
	}
	// Queued at a higher price still: the batch goes out at it
	higherStill := new(big.Int).Div(new(big.Int).Mul(policy, big.NewInt(12)), big.NewInt(10))
	res, err = w.PQSendAt(v.ID, carol.Hex(), lax(1, 10).String(), "", higherStill.String(), testPassword)
	if err != nil || !res.Queued {
		t.Fatalf("queued at a price: %+v, %v", res, err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if pool := poolTxs(n); len(pool) != 1 || pool[0].GasPrice().Cmp(higherStill) != 0 {
		t.Fatal("the queued payment didn't go out at its price")
	}
}

func mustWei(s string) *big.Int {
	v, _ := new(big.Int).SetString(s, 10)
	return v
}

// TestPQQueueMergesAndUnqueues: payments asked for while one waits go out
// together in the next intent; a queued one can be taken out (§8.8).
func TestPQQueueMergesAndUnqueues(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	for _, to := range []util.Address{carol, dave} {
		res, err := w.PQSend(v.ID, to.Hex(), lax(2, 10).String(), "", testPassword)
		if err != nil || !res.Queued {
			t.Fatalf("while one waits: %+v, %v", res, err)
		}
	}
	if q, _ := w.PQQuote(v.ID, bob.Hex(), "1"); !q.Queued {
		t.Fatal("quote doesn't say it would queue")
	}
	_, queue := intentsOf(t, w, v.ID)
	if len(queue) != 2 {
		t.Fatalf("queue %+v", queue)
	}
	if err := w.PQUnqueue(v.ID, queue[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := w.PQUnqueue(v.ID, queue[1].ID); !errors.Is(err, ErrPQUnknownQueue) {
		t.Fatalf("unqueued twice: %v", err)
	}
	if len(poolTxs(n)) != 1 {
		t.Fatal("a queued payment went out while one waits")
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil { // mined: the queue goes out
		t.Fatal(err)
	}
	in, queue := intentsOf(t, w, v.ID)
	if len(queue) != 0 || len(in) != 2 || in[0].Nonce != 1 || in[0].State != IntentPending {
		t.Fatalf("after the first's block: %+v, queue %+v", in, queue)
	}
	minePool(t, n)
	if balanceOf(t, n, carol.Hex()).Cmp(lax(2, 10)) != 0 || balanceOf(t, n, dave.Hex()).Sign() != 0 {
		t.Fatal("the queue paid the wrong ones")
	}
}

// TestPQCancel: a cancel replaces the waiting gas-key transaction at its
// nonce; the payment never happens; nothing new goes out until the cancel
// is final (§8.6, §8.7, §8.9).
func TestPQCancel(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	c, err := w.PQCancel(v.ID, sent.Nonce, "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	pool := poolTxs(n)
	if len(pool) != 1 || pool[0].Hash().Hex() != c.Hash {
		t.Fatal("the cancel didn't replace the payment in the pool")
	}
	if in, _ := intentsOf(t, w, v.ID); !in[0].Cancelling {
		t.Fatal("not shown as cancelling")
	}
	// Held back until the cancel is final
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("a send after a cancel: %+v, %v", res, err)
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Sign() != 0 {
		t.Fatal("the cancelled payment went through")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, queue := intentsOf(t, w, v.ID)
	if !in[0].Cancel || in[0].State != IntentMined || len(queue) != 1 {
		t.Fatalf("after the cancel's block: %+v, queue %d", in[0], len(queue))
	}
	// One block short of the confirmations set: the queue still waits
	n.MineEmpty(int(w.finalDepth()) - 2)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(poolTxs(n)) != 0 {
		t.Fatal("the queue went out before the cancel was final")
	}
	n.MineEmpty(1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(poolTxs(n)) != 1 {
		t.Fatal("the queue didn't go out once the cancel was final")
	}
	minePool(t, n)
	if balanceOf(t, n, carol.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("carol wasn't paid")
	}
}

// TestPQSpeedUp: a speed-up resends the same intent from the gas key at
// the same nonce and a higher price, never above what it was signed for.
func TestPQSpeedUp(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	before := poolTxs(n)[0]
	fast, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	after := poolTxs(n)
	if len(after) != 1 || after[0].Hash().Hex() != fast.Hash || after[0].Nonce() != before.Nonce() ||
		after[0].GasPrice().Cmp(before.GasPrice()) <= 0 || string(after[0].Data()) != string(before.Data()) {
		t.Fatal("the speed-up isn't the same intent at a higher price")
	}
	// 1.1, then 1.21: within the 1.25 signed; 1.331 isn't
	faster, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].CanSpeedUp || in[0].TxHash != faster.Hash {
		t.Fatalf("after two speed-ups: %+v", in)
	}
	if _, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword); !errors.Is(err, ErrPQBumpTooHigh) {
		t.Fatalf("speed-up above the cap: %v", err)
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid")
	}
	// Once the wallet sees it in a block, there's nothing to speed up
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword); !errors.Is(err, ErrPQNotWaiting) {
		t.Fatalf("speed-up of a mined payment: %v", err)
	}
}

// TestPQSpeedUpAfterFaultLatch (R54): once a signing fault latched, a
// speed-up of a gas-key payment signs no new transaction with the gas key,
// though it reuses the intent signed before: refused as signing is
// (pq.err.signingFault), the pool as it was.
func TestPQSpeedUpAfterFaultLatch(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	t.Cleanup(pqfault.Reset)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	before := poolTxs(n)
	if len(before) != 1 || before[0].Hash().Hex() != sent.Hash {
		t.Fatalf("pool %v", before)
	}
	if err := pq.ReportFault(); !errors.Is(err, pq.ErrSigningFault) {
		t.Fatal(err)
	}
	_, err = w.PQSpeedUp(v.ID, sent.Nonce, testPassword)
	if !errors.Is(err, pq.ErrFaultLatched) || ErrorCode(err) != "pq.err.signingFault" {
		t.Fatalf("speed-up after the latch: %v (%s)", err, ErrorCode(err))
	}
	if after := poolTxs(n); len(after) != 1 || after[0].Hash() != before[0].Hash() {
		t.Fatal("a new gas-key transaction after the latch")
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].TxHash != sent.Hash {
		t.Fatalf("intents after the latch: %+v", in)
	}
}

// TestPQSendAfterFaultLatch (R82): once a signing fault latched, a payment
// asked for while another waits isn't queued (it would wait for a signing
// that can't come), nor is a cancel or a speed-up tried: each is refused
// as signing is (pq.err.signingFault), and nothing changes.
func TestPQSendAfterFaultLatch(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	t.Cleanup(pqfault.Reset)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := pq.ReportFault(); !errors.Is(err, pq.ErrSigningFault) {
		t.Fatal(err)
	}
	_, err = w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword)
	isErr(t, "queued after the latch", err, pq.ErrFaultLatched, "pq.err.signingFault")
	_, err = w.PQCancel(v.ID, sent.Nonce, "", testPassword)
	isErr(t, "cancelled after the latch", err, pq.ErrFaultLatched, "pq.err.signingFault")
	_, err = w.PQSpeedUp(v.ID, sent.Nonce, testPassword)
	isErr(t, "sped up after the latch", err, pq.ErrFaultLatched, "pq.err.signingFault")
	if in, q := intentsOf(t, w, v.ID); len(in) != 1 || in[0].TxHash != sent.Hash || in[0].Cancelling || len(q) != 0 {
		t.Fatalf("intents %+v, queue %+v", in, q)
	}
	if pool := poolTxs(n); len(pool) != 1 || pool[0].Hash().Hex() != sent.Hash {
		t.Fatalf("pool %v", pool)
	}
}

// TestPQGasKeySignatureChecked (R81): the fee reserve's transaction is
// signed twice and recovered to the gas key: two signatures that differ,
// or one that isn't the gas key's, is a fault: it latches, nothing is
// kept or sent, and the payment is refused as signing is.
func TestPQGasKeySignatureChecked(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	t.Cleanup(pqfault.Reset)
	t.Cleanup(func() { gasKeySign = types.SignTx })
	other, _ := crypto.ToECDSA(crypto.Keccak256([]byte("not the gas key")))
	for _, tc := range []struct {
		name string
		sign func(calls int, tx *types.Transaction, s types.Signer, k *ecdsa.PrivateKey) (*types.Transaction, error)
	}{
		{"the second differs", func(calls int, tx *types.Transaction, s types.Signer, k *ecdsa.PrivateKey) (*types.Transaction, error) {
			if calls == 2 {
				k = other
			}
			return types.SignTx(tx, s, k)
		}},
		{"another key's", func(_ int, tx *types.Transaction, s types.Signer, _ *ecdsa.PrivateKey) (*types.Transaction, error) {
			return types.SignTx(tx, s, other)
		}},
	} {
		pqfault.Reset()
		calls := 0
		gasKeySign = func(tx *types.Transaction, s types.Signer, k *ecdsa.PrivateKey) (*types.Transaction, error) {
			calls++
			return tc.sign(calls, tx, s, k)
		}
		_, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
		isErr(t, tc.name, err, pq.ErrSigningFault, "pq.err.signingFault")
		if !pq.FaultLatched() {
			t.Fatalf("%s: not latched", tc.name)
		}
		if in, q := intentsOf(t, w, v.ID); len(in) != 0 || len(q) != 0 || len(poolTxs(n)) != 0 {
			t.Fatalf("%s: kept or sent: %+v %+v", tc.name, in, q)
		}
	}
	// Signed right, it goes
	pqfault.Reset()
	gasKeySign = types.SignTx
	if res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil || res.Hash == "" {
		t.Fatalf("signed right: %+v, %v", res, err)
	}
}

// TestPQReorg: a reorganisation that takes a payment's block away puts it
// back to waiting, flagged, and it is mined again (§8.7).
func TestPQReorg(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	parent := n.Head()
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); in[0].State != IntentMined {
		t.Fatal("not mined")
	}
	// A longer fork without it
	b := parent
	for i := range 3 {
		var err error
		if b, _, err = n.Build(berlintest.Block{Parent: b, Extra: []byte{byte(i), 'f'}}); err != nil {
			t.Fatal(err)
		}
	}
	if n.Head().Hash() != b.Hash() {
		t.Fatal("the fork isn't canonical")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ := intentsOf(t, w, v.ID)
	if in[0].State != IntentPending || !in[0].Reorged {
		t.Fatalf("after the reorg: %+v", in[0])
	}
	if len(poolTxs(n)) != 1 {
		t.Fatal("not waiting in the pool again")
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); in[0].State != IntentMined || balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("not mined again on the new chain")
	}
}

// TestPQExpiry: a payment no block took is expired only once the median
// time past, 12 deep, is past its deadline; it can't run after (§8.7).
func TestPQExpiry(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	deadline := n.Head().Time() + uint64(pq.DeadlinePinned.Seconds())
	// Empty blocks a day on: the head's clock is past the deadline...
	for i := range 3 {
		if _, _, err := n.Build(berlintest.Block{Time: deadline + 600*uint64(i+1)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); in[0].State != IntentPending {
		t.Fatal("expired by the head's clock alone")
	}
	// ...and once the median time past 12 deep is too, it's expired
	n.MineEmpty(18)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); in[0].State != IntentExpired {
		t.Fatalf("not expired: %s", in[0].State)
	}
	rs := minePool(t, n)
	if len(rs) == 1 && rs[0].Status == types.ReceiptStatusSuccessful {
		if found, ok := executedIn(rs[0]); found && ok {
			t.Fatal("an expired intent ran")
		}
	}
	if balanceOf(t, n, bob.Hex()).Sign() != 0 {
		t.Fatal("an expired payment paid")
	}
}

// TestPQDeadlineFromTheLaterClock: a payment's deadline is d from now,
// by the computer's clock or the head's time, whichever is later: after a
// chain idle for longer than d, the head's time alone would put it in the
// past, and its transaction would revert as it ran.
func TestPQDeadlineFromTheLaterClock(t *testing.T) {
	defer func(c func() time.Time) { pqClock = c }(pqClock)
	sc := &pqSendContext{headAt: 1_000_000}
	now := time.Unix(1_000_000+2*86400, 0)
	pqClock = func() time.Time { return now }
	if got := sc.deadlineIn(pq.DeadlinePinned); !got.Equal(now.Add(pq.DeadlinePinned)) {
		t.Fatalf("an idle chain's deadline %v, want from now %v", got, now.Add(pq.DeadlinePinned))
	}
	pqClock = func() time.Time { return time.Unix(1_000_000-600, 0) }
	if got := sc.deadlineIn(pq.DeadlinePinned); !got.Equal(time.Unix(1_000_000, 0).Add(pq.DeadlinePinned)) {
		t.Fatalf("a clock behind the head: %v", got)
	}
}

// TestPQFailedSentAgainAtItsNonce: a payment whose transaction ran past its
// deadline and reverted is shown as failed, not as waiting, and isn't sent
// again by itself; sent again by the user, it's signed at the same nonce,
// so only one of the two can ever run, and once it's final nothing is
// shown as not made.
func TestPQFailedSentAgainAtItsNonce(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	events := notMadeEvents(w)
	sent := failedPayment(t, w, n, v.ID)
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].State != IntentFailedView || in[0].Nonce != sent.Nonce || len(in[0].Calls) != 1 ||
		in[0].Calls[0].To != bob.Hex() || in[0].TxHash == "" || in[0].CanSpeedUp ||
		len(in[0].NotMade) != 1 || in[0].NotMade[0].ID == "" {
		t.Fatalf("not shown as failed: %+v", in)
	}
	if told := events(); len(told) != 1 || told[0].Reason != NotMadeFailed || told[0].Nonce != sent.Nonce ||
		len(told[0].Calls) != 1 || told[0].Calls[0].ID != in[0].NotMade[0].ID {
		t.Fatalf("told %+v", told)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(poolTxs(n)) != 0 {
		t.Fatal("a failed payment was sent again by itself")
	}
	if q, err := w.PQQuote(v.ID, bob.Hex(), lax(1, 10).String()); err != nil || q.Queued || q.Blocked || q.RefusedMayRun {
		t.Fatalf("a failed payment holds the next back: %+v, %v", q, err)
	}
	again, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || again.Queued || again.Nonce != sent.Nonce {
		t.Fatalf("sent again: %+v, %v (failed at nonce %d)", again, err, sent.Nonce)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentPending || in[0].TxHash != again.Hash {
		t.Fatalf("sent again, shown: %+v", in)
	}
	minePool(t, n)
	n.MineEmpty(11)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ = intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].State != IntentFinal || !in[0].Success || len(in[0].NotMade) != 0 {
		t.Fatalf("once final: %+v", in)
	}
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid exactly once")
	}
}

// failedPayment sends 0.1 LAX to bob from the account, then mines a block
// past its deadline and its transaction, which reverts, and lets the
// engine see it.
func failedPayment(t *testing.T, w *Wallet, n *berlintest.Node, id string) PQSendResult {
	t.Helper()
	sent, err := w.PQSend(id, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	deadline := n.Head().Time() + uint64(pq.DeadlinePinned.Seconds())
	if _, _, err := n.Build(berlintest.Block{Time: deadline + 600}); err != nil {
		t.Fatal(err)
	}
	if rs := minePool(t, n); len(rs) != 1 || rs[0].Status != types.ReceiptStatusFailed {
		t.Fatal("its transaction didn't revert")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	return sent
}

// TestPQFailedExpires: a failed payment not sent again expires as any
// unused nonce does, listed as not made under the same name it was listed
// by as failed, and isn't told of a second time.
func TestPQFailedExpires(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	events := notMadeEvents(w)
	failedPayment(t, w, n, v.ID)
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 1 || len(in[0].NotMade) != 1 {
		t.Fatalf("failed: %+v", in)
	}
	id := in[0].NotMade[0].ID
	if told := events(); len(told) != 1 {
		t.Fatalf("told %+v", told)
	}
	n.MineEmpty(18)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ = intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].State != IntentExpired || len(in[0].NotMade) != 1 || in[0].NotMade[0].ID != id {
		t.Fatalf("expired: %+v (failed listed %s)", in, id)
	}
	if told := events(); len(told) != 0 {
		t.Fatalf("told again: %+v", told)
	}
}

// TestPQSendAfterExpiry: an expired payment's nonce was never used, so
// the next payment is signed at it, in a record of its own beside the
// expired one, which stays as it ended; the new one is followed, sped up,
// cancelled and mined as any other. Before, the expired record refused it,
// and the account could never send again.
func TestPQSendAfterExpiry(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	deadline := n.Head().Time() + uint64(pq.DeadlinePinned.Seconds())
	for i := range 3 {
		if _, _, err := n.Build(berlintest.Block{Time: deadline + 600*uint64(i+1)}); err != nil {
			t.Fatal(err)
		}
	}
	n.MineEmpty(18)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentExpired || in[0].Nonce != 0 {
		t.Fatalf("not expired: %+v", in)
	}
	minePool(t, n) // the expired transaction, reverting if anything

	// The next payment: at the same, unused, nonce
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(2, 10).String(), "", testPassword)
	if err != nil {
		t.Fatalf("a payment after an expired one: %v", err)
	}
	if sent.Queued || sent.Nonce != 0 {
		t.Fatalf("sent = %+v, want nonce 0 sent", sent)
	}
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 2 || in[0].State != IntentPending || in[1].State != IntentExpired || in[0].Nonce != 0 || in[1].Nonce != 0 {
		t.Fatalf("records = %+v, want the new one pending beside the expired one", in)
	}
	// Speed-up and cancel find the waiting one, not the expired one
	if _, err := w.PQSpeedUp(v.ID, 0, testPassword); err != nil {
		t.Fatalf("speeding up the payment after an expired one: %v", err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ = intentsOf(t, w, v.ID)
	if len(in) != 2 || in[0].State != IntentMined || !in[0].Success || in[1].State != IntentExpired {
		t.Fatalf("after its block: %+v", in)
	}
	if balanceOf(t, n, bob.Hex()).Cmp(lax(2, 10)) != 0 {
		t.Fatalf("bob holds %s, want only the second payment", balanceOf(t, n, bob.Hex()))
	}
	n.MineEmpty(int(w.finalDepth()))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ = intentsOf(t, w, v.ID); in[0].State != IntentFinal || in[1].State != IntentExpired {
		t.Fatalf("once final: %+v", in)
	}
	// A final nonce still takes nothing more
	if err := w.recordIntent(v.Address, 0, intentVariant{Digest: util.Hash{7}}); err == nil {
		t.Fatal("a variant added to a final nonce")
	}
}

// TestRestoreCancelAfterExpiry: a restored account whose cancel expired
// cancels again at the same nonce, and that cancel's own record is what
// its wait follows, not the expired one.
func TestRestoreCancelAfterExpiry(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	acct := "0xAcc"
	if err := w.recordIntent(acct, 4, intentVariant{Digest: util.Hash{1}, Route: "A", Deadline: 10, Cancel: true}); err != nil {
		t.Fatal(err)
	}
	if err := w.settleIntent(acct, 4, IntentExpired, util.Hash{}, 0); err != nil {
		t.Fatal(err)
	}
	a := &pqAccount{Address: acct, Restore: RestoreWaiting, RestoreNonce: 4}
	if err := w.restoreBlock(a); !errors.Is(err, ErrPQRestorePending) || a.Restore != RestoreCancel {
		t.Fatalf("an expired cancel: %v, %q", err, a.Restore)
	}
	// Cancelled again, at the same nonce
	if err := w.recordIntent(acct, 4, intentVariant{Digest: util.Hash{2}, Route: "A", Deadline: 99, Cancel: true}); err != nil {
		t.Fatalf("a cancel at an expired record's nonce: %v", err)
	}
	a.Restore = RestoreWaiting
	if err := w.restoreBlock(a); !errors.Is(err, ErrPQRestoreWaiting) || a.Restore != RestoreWaiting {
		t.Fatalf("waiting on the new cancel: %v, %q", err, a.Restore)
	}
	if err := w.settleIntent(acct, 4, IntentFinal, util.Hash{2}, 9); err != nil {
		t.Fatal(err)
	}
	if err := w.restoreBlock(a); err != nil || a.Restore != "" {
		t.Fatalf("the new cancel final: %v, %q", err, a.Restore)
	}
	list, _ := w.intentsOf(acct)
	if len(list) != 2 || list[0].State != IntentExpired || list[1].State != IntentFinal || list[1].Winner != (util.Hash{2}) {
		t.Fatalf("records = %+v", list)
	}
}

func executedIn(r *types.Receipt) (found, success bool) {
	ev := pq.AccountABI.Events["Executed"]
	for _, l := range r.Logs {
		if len(l.Topics) > 0 && l.Topics[0] == ev.ID {
			vals, _ := ev.Inputs.NonIndexed().Unpack(l.Data)
			return true, vals[1].(bool)
		}
	}
	return false, false
}

// TestPQGasKeyDrain: the gas key sending what the wallet didn't sign
// stops Route A for the account (§8.5).
func TestPQGasKeyDrain(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	// Someone with the gas key's key empties it
	seed, _ := pq.SeedFromMnemonic(ownerPhrase, "")
	p, _ := pq.GasKeyPath(2110, pq.Own, 0)
	gk, _ := pq.DeriveECDSA(seed, p)
	st, _ := n.BC.StateAt(n.Head().Root())
	nonce := st.GetNonce(util.HexToAddress(rec.GasKey))
	bal := st.GetBalance(util.HexToAddress(rec.GasKey))
	drain, _ := types.SignTx(types.NewTransaction(nonce, util.Address{0xee}, new(big.Int).Sub(bal, big.NewInt(21_000e9)), 21_000, big.NewInt(1e9), nil), types.LatestSignerForChainID(big.NewInt(2110)), gk)
	n.Mine(drain)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	recs, _ := w.pqAccounts()
	if !recs[0].Drained {
		t.Fatal("the drain wasn't noticed")
	}
	if _, err := w.PQSend(v.ID, bob.Hex(), "1", "", testPassword); !errors.Is(err, ErrPQFeeReserve) {
		t.Fatalf("a send through a drained gas key: %v", err)
	}
}

// TestPQSigningFaultSendsNothing: a fault in signing leaves nothing kept
// and nothing in the pool, and stops signing (§5.1).
func TestPQSigningFaultSendsNothing(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	pqfault.Inject(slhref.Fault{Site: slhref.SiteAuthNode, Layer: 0})
	defer pqfault.Reset()
	_, err := w.PQSend(v.ID, bob.Hex(), "1", "", testPassword)
	if !errors.Is(err, pq.ErrSigningFault) {
		t.Fatalf("PQSend with a fault = %v", err)
	}
	if len(poolTxs(n)) != 0 {
		t.Fatal("something went out")
	}
	if in, _ := w.intentsOf(rec.Address); len(in) != 0 {
		t.Fatal("an intent was kept")
	}
	if _, q := intentsOf(t, w, v.ID); len(q) != 0 {
		t.Fatal("the failed payment stayed queued")
	}
	if _, err := w.PQSend(v.ID, bob.Hex(), "1", "", testPassword); !errors.Is(err, pq.ErrFaultLatched) {
		t.Fatalf("signing after a fault: %v", err)
	}
	if !strings.Contains(ErrorCode(pq.ErrSigningFault), "signingFault") {
		t.Fatal("the fault has no code to say it by")
	}
}

// TestQuoteToOwnPQAccount: a plain send to one of the wallet's own
// quantum-safe accounts gets a contract's gas, deployed or not (§9.1),
// without the review's warning of a contract: it's the user's own.
func TestQuoteToOwnPQAccount(t *testing.T) {
	w, _ := pqWallet(t)
	acc, err := w.ImportPrivateKey("", hex.EncodeToString(crypto.FromECDSA(pqFunder)), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	a := testPQAccount("seed-q", 0)
	a.ChainID, a.Address = 2110, util.Address{0x9e, 0x01}.Hex()
	if err := w.addPQAccount(a); err != nil {
		t.Fatal(err)
	}
	q, err := w.Quote(acc.Address, a.Address, "1", "")
	if err != nil {
		t.Fatal(err)
	}
	if q.GasLimit < pqReceiveGas || q.ToContract {
		t.Fatalf("quote to an undeployed own account: %d gas, contract %v", q.GasLimit, q.ToContract)
	}
	if q, _ := w.Quote(acc.Address, util.Address{0x9e, 0x02}.Hex(), "1", ""); q.GasLimit != 21_000 {
		t.Fatalf("a stranger's address got %d gas", q.GasLimit)
	}
}

// gasKeyTx signs a transaction from the test account's gas key, as
// someone else holding its key would.
func gasKeyTx(t *testing.T, nonce uint64, to util.Address, value *big.Int, price *big.Int) *types.Transaction {
	t.Helper()
	seed, _ := pq.SeedFromMnemonic(ownerPhrase, "")
	p, _ := pq.GasKeyPath(2110, pq.Own, 0)
	gk, err := pq.DeriveECDSA(seed, p)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := types.SignTx(types.NewTransaction(nonce, to, value, 21_000, price, nil), types.LatestSignerForChainID(big.NewInt(2110)), gk)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

// TestPQSpeedUpAfterItsBlock: a speed-up of a payment already in a block,
// before the engine has seen it, is refused by the node as nonce too low;
// the payment stays kept and is followed to its block, not forgotten.
func TestPQSpeedUpAfterItsBlock(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if _, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword); !errors.Is(err, ErrPQNotWaiting) {
		t.Fatalf("speed-up of a mined payment: %v", err)
	}
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].TxHash != sent.Hash || len(in[0].Calls) != 1 {
		t.Fatalf("the refused speed-up changed what's kept: %+v", in)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentMined || !in[0].Success || in[0].Calls[0].To != bob.Hex() {
		t.Fatalf("after its block: %+v", in)
	}
}

// TestPQSpeedUpGasKeyShort: a gas key holding the payment's cost but not a
// faster one's isn't offered a speed-up, and one asked anyway is refused
// before anything is sent: the payment waits as it was.
func TestPQSpeedUpGasKeyShort(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	// The payment's gas, as sendQueue will price it
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := w.pqEntry(&rec)
	if err != nil {
		t.Fatal(err)
	}
	b, err := w.build(sc, &rec, &entry, 0, []pq.Call{{Target: bob, Value: lax(1, 10)}}, new(big.Int), time.Unix(int64(sc.headAt), 0).Add(pq.DeadlinePinned), routeA(&rec))
	done()
	if err != nil {
		t.Fatal(err)
	}
	// The gas key left with 5% over the payment's cost: a 10% bump is out
	leave := new(big.Int).Mul(sc.price, new(big.Int).SetUint64(b.g*105/100))
	st, _ := n.BC.StateAt(n.Head().Root())
	gasKey := util.HexToAddress(rec.GasKey)
	spend := new(big.Int).Sub(st.GetBalance(gasKey), new(big.Int).Add(leave, big.NewInt(21_000e9)))
	n.Mine(gasKeyTx(t, st.GetNonce(gasKey), util.Address{0xee}, spend, big.NewInt(1e9)))
	if balanceOf(t, n, rec.GasKey).Cmp(leave) != 0 {
		t.Fatal("the gas key wasn't left with what the test needs")
	}

	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if pool := poolTxs(n); len(pool) != 1 || pool[0].Hash().Hex() != sent.Hash {
		t.Fatal("not sent through the gas key")
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].CanSpeedUp || !in[0].BumpReserve {
		t.Fatalf("a speed-up the gas key can't pay is offered, or not said why: %+v", in)
	}
	if _, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword); !errors.Is(err, ErrPQBumpReserve) {
		t.Fatalf("speed-up the gas key can't pay: %v", err)
	}
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].State != IntentPending || in[0].TxHash != sent.Hash {
		t.Fatalf("the refused speed-up changed what's kept: %+v", in)
	}
	if pool := poolTxs(n); len(pool) != 1 || pool[0].Hash().Hex() != sent.Hash {
		t.Fatal("the payment's transaction isn't what waits")
	}
	// Nothing new signed at its nonce while it waits
	if res, err := w.PQSend(v.ID, carol.Hex(), "1", "", testPassword); err != nil || !res.Queued {
		t.Fatalf("a send while it waits: %+v, %v", res, err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid")
	}
	if in, _ := intentsOf(t, w, v.ID); in[len(in)-1].Nonce != 0 || in[len(in)-1].State != IntentMined || in[len(in)-1].Calls[0].To != bob.Hex() {
		t.Fatalf("after its block: %+v", in)
	}
}

// TestPQGasNonceTakenOver: another transaction from the gas key at the
// nonce of a payment's waiting transaction leaves the payment unmade.
// A cancel doesn't reuse the taken nonce; the engine marks the gas key
// drained and hands the payment to a relay service, not waiting for its
// deadline (§8.5).
func TestPQGasNonceTakenOver(t *testing.T) {
	takeOver := func(t *testing.T, n *berlintest.Node, rec pqAccount) uint64 {
		t.Helper()
		pool := poolTxs(n)
		if len(pool) != 1 {
			t.Fatal("no payment waits")
		}
		k := pool[0].Nonce()
		gasKey := util.HexToAddress(rec.GasKey)
		n.Mine(gasKeyTx(t, k, gasKey, new(big.Int), new(big.Int).Mul(pool[0].GasPrice(), big.NewInt(2))))
		st, _ := n.BC.StateAt(n.Head().Root())
		if st.GetNonce(gasKey) != k+1 {
			t.Fatal("the gas key's nonce wasn't taken over")
		}
		// The pool drops the payment's transaction once it sees the block
		for deadline := time.Now().Add(5 * time.Second); len(poolTxs(n)) != 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the payment's transaction is still in the pool")
			}
		}
		return k
	}

	t.Run("cancel", func(t *testing.T) {
		w, n, v, rec := deployedPQ(t)
		sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
		if err != nil {
			t.Fatal(err)
		}
		k := takeOver(t, n, rec)
		if _, err := w.PQCancel(v.ID, sent.Nonce, "", testPassword); err != nil {
			t.Fatalf("cancel after the gas-key nonce was taken: %v", err)
		}
		if pool := poolTxs(n); len(pool) != 1 || pool[0].Nonce() != k+1 {
			t.Fatal("the cancel didn't go at the gas key's next nonce")
		}
		minePool(t, n)
		if err := w.PQRefresh(testPassword); err != nil {
			t.Fatal(err)
		}
		if in, _ := intentsOf(t, w, v.ID); !in[0].Cancel || in[0].State != IntentMined || balanceOf(t, n, bob.Hex()).Sign() != 0 {
			t.Fatalf("the cancel didn't win: %+v", in[0])
		}
	})

	t.Run("handed to a relay service", func(t *testing.T) {
		w, n, v, rec := deployedPQ(t)
		r := newFakeRelayer(t, n, "r")
		useRelayers(w, r)
		if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
			t.Fatal(err)
		}
		takeOver(t, n, rec)
		if err := w.PQRefresh(testPassword); err != nil {
			t.Fatal(err)
		}
		recs, _ := w.pqAccounts()
		if !recs[0].Drained {
			t.Fatal("the gas key's taken nonce wasn't noticed")
		}
		got := r.taken()
		if len(got) != 1 || got[0].Intent.Nonce.Sign() != 0 || len(got[0].Intent.Calls) != 1 || got[0].Intent.Calls[0].Target != bob {
			t.Fatalf("not handed to the relay service at the same nonce: %+v", got)
		}
		minePool(t, n)
		if err := w.PQRefresh(testPassword); err != nil {
			t.Fatal(err)
		}
		if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
			t.Fatal("bob wasn't paid")
		}
		if in, _ := intentsOf(t, w, v.ID); in[0].State != IntentMined || !in[0].Success {
			t.Fatalf("after the relayed block: %+v", in[0])
		}
	})
}

// TestQuantumSafeAddresses: an activated quantum-safe account is told by
// its code, anyone's, for the Send page's badge; a key's address, another
// contract and what isn't an address are not. Its code is a known
// account's, not a contract the review warns of.
func TestQuantumSafeAddresses(t *testing.T) {
	w, n, _, rec := deployedPQ(t)
	funder := crypto.PubkeyToAddress(pqFunder.PublicKey)
	got := w.node.QuantumSafeAddresses([]string{strings.ToLower(rec.Address), funder.Hex(), pqFactory.Hex(), "junk"})
	if len(got) != 1 || got[0] != util.HexToAddress(rec.Address).Hex() {
		t.Fatalf("quantum-safe addresses: %v", got)
	}
	st, err := n.BC.StateAt(n.Head().Root())
	if err != nil {
		t.Fatal(err)
	}
	chainID := n.Prl.BlockChain().Config().ChainID
	if !w.node.isPQAccountCode(st.GetCode(util.HexToAddress(rec.Address)), chainID) {
		t.Fatal("the account's code isn't told for a quantum-safe account's")
	}
	if w.node.isPQAccountCode(st.GetCode(pqFactory), chainID) {
		t.Fatal("the factory's code is told for an account's")
	}
}
