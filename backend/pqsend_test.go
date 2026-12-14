// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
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
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(5, 1).String(), testPassword); err != nil {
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
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1000, 1).String(), testPassword); !errors.Is(err, ErrPQNoFunds) {
		t.Fatalf("more than the balance: %v", err)
	}

	floatBefore := balanceOf(t, n, rec.GasKey)
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword)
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

// TestPQQueueMergesAndUnqueues: payments asked for while one waits go out
// together in the next intent; a queued one can be taken out (§8.8).
func TestPQQueueMergesAndUnqueues(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	for _, to := range []util.Address{carol, dave} {
		res, err := w.PQSend(v.ID, to.Hex(), lax(2, 10).String(), testPassword)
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
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	c, err := w.PQCancel(v.ID, sent.Nonce, testPassword)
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
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), testPassword); err != nil || !res.Queued {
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
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword)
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

// TestPQReorg: a reorganisation that takes a payment's block away puts it
// back to waiting, flagged, and it is mined again (§8.7).
func TestPQReorg(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	parent := n.Head()
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword); err != nil {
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
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword); err != nil {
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
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword); err != nil {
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
	if _, err := w.PQSend(v.ID, bob.Hex(), "1", testPassword); !errors.Is(err, ErrPQFeeReserve) {
		t.Fatalf("a send through a drained gas key: %v", err)
	}
}

// TestPQSigningFaultSendsNothing: a fault in signing leaves nothing kept
// and nothing in the pool, and stops signing (§5.1).
func TestPQSigningFaultSendsNothing(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	pq.InjectFault(slhref.Fault{Site: slhref.SiteAuthNode, Layer: 0})
	_, err := w.PQSend(v.ID, bob.Hex(), "1", testPassword)
	if !errors.Is(err, pq.ErrSigningFault) {
		t.Fatalf("PQSend with a fault = %v", err)
	}
	defer pq.ResetFaultLatchForTests()
	if len(poolTxs(n)) != 0 {
		t.Fatal("something went out")
	}
	if in, _ := w.intentsOf(rec.Address); len(in) != 0 {
		t.Fatal("an intent was kept")
	}
	if _, q := intentsOf(t, w, v.ID); len(q) != 0 {
		t.Fatal("the failed payment stayed queued")
	}
	if _, err := w.PQSend(v.ID, bob.Hex(), "1", testPassword); !errors.Is(err, pq.ErrFaultLatched) {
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
