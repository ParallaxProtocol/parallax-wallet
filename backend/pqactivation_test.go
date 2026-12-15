// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax-wallet/backend/internal/pqfault"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// Activation and fee-reserve lifecycle: the round-3 fixes (N5, L-i to L-q,
// L-z, L-ag).

// floatTransfer is a plain transfer of value from the funder to the
// account's gas key at the funder's next nonce, signed, not sent.
func floatTransfer(t *testing.T, w *Wallet, n *berlintest.Node, value *big.Int) *types.Transaction {
	t.Helper()
	gasKey := util.HexToAddress(pqRecord(t, w).GasKey)
	return funderTx(t, n, pqFunder, &gasKey, value, 21_000, nil)
}

// keepFloatRecord records tx as the account's fee-reserve transfer, as
// PQFundReserve does before it sends, without sending it: one the pool
// lost.
func keepFloatRecord(t *testing.T, w *Wallet, tx *types.Transaction, hash string) {
	t.Helper()
	raw, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	err = w.updatePQ(func(s *pqStoreFile) error {
		a := &s.Accounts[0]
		a.FloatTx, a.FloatFrom, a.FloatNonce, a.FloatRaw = hash, crypto.PubkeyToAddress(pqFunder.PublicKey).Hex(), tx.Nonce(), raw
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestPQReserveUnfundedThenFunded (N5): an activation whose fee reserve's
// transfer didn't run (cancelled here) leaves the account marked unfunded
// in its record, its reserve low and its gas key shown; with no relay
// service it can't send. PQFundReserve, bound to its review, funds it with
// a plain transfer, kept before it goes; once that's final the mark goes,
// and the account sends through its reserve.
func TestPQReserveUnfundedThenFunded(t *testing.T) {
	w, n, acc, view, sent := activating(t)
	a := pqRecord(t, w)
	if a.FloatTx == "" || !strings.EqualFold(a.FloatFrom, acc.Address) || a.FloatNonce != sent.Nonce+1 || len(a.FloatRaw) == 0 || a.ReserveUnfunded {
		t.Fatalf("the activation's fee-reserve transfer isn't kept: %+v", a)
	}
	// The reserve's transfer cancelled from Activity: not sent again
	q, err := w.QuoteReplace(acc.Address, a.FloatTx, ReplaceCancel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Replace(ReplaceRequest{From: acc.Address, Hash: a.FloatTx, Kind: ReplaceCancel, GasPriceWei: q.GasPriceWei, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.FloatRaw != nil || a.FloatTx == "" {
		t.Fatalf("after cancelling the reserve's transfer: %+v", a)
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	a = pqRecord(t, w)
	if a.State != PQDeployed || !a.ReserveUnfunded || a.FloatTx != "" {
		t.Fatalf("after the cancel is final: %+v", a)
	}
	v := onlyPQ(t, w)
	if !v.ReserveUnfunded || !v.FeeReserveLow || !strings.EqualFold(v.GasKey, a.GasKey) || v.FeeReserveWei != "0" {
		t.Fatalf("the view of an unfunded reserve: %+v", v)
	}
	if _, err := w.PQSend(view.ID, bob.Hex(), "1", "", testPassword); !errors.Is(err, ErrPQFeeReserve) {
		t.Fatalf("sending with no reserve and no relay service: %v", err)
	}

	fq, err := w.PQFundReserveQuote(view.ID, acc.Address)
	if err != nil {
		t.Fatal(err)
	}
	entry := pqTestEntry(t)
	price, _ := new(big.Int).SetString(fq.FeeWei, 10)
	price.Div(price, big.NewInt(21_000))
	float, _ := pqFloat(&entry, price)
	total, _ := new(big.Int).SetString(fq.TotalWei, 10)
	if fq.ValueWei != float.String() || fq.ReserveWei != "0" || !fq.Sufficient || !strings.EqualFold(fq.GasKey, a.GasKey) {
		t.Fatalf("quote %+v, want the float %s", fq, float)
	}
	less := new(big.Int).Sub(total, big.NewInt(1)).String()
	if _, err := w.PQFundReserve(view.ID, acc.Address, less, testPassword); !errors.Is(err, ErrPQPriceChanged) {
		t.Fatalf("dearer than reviewed: %v", err)
	}
	if len(poolTxs(n)) != 0 {
		t.Fatal("something was sent for a transfer dearer than reviewed")
	}
	// Kept before it goes out (L-i's order)
	pqBeforeKeptSend = func() {
		if a := pqRecord(t, w); a.FloatTx == "" || len(a.FloatRaw) == 0 || len(poolTxs(n)) != 0 {
			t.Errorf("as it goes out: %+v, %d in the pool", a, len(poolTxs(n)))
		}
	}
	t.Cleanup(func() { pqBeforeKeptSend = nil })
	funded, err := w.PQFundReserve(view.ID, acc.Address, fq.TotalWei, testPassword)
	pqBeforeKeptSend = nil
	if err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.FloatTx != funded.Hash || !a.ReserveUnfunded {
		t.Fatalf("after funding: %+v", a)
	}
	if _, err := w.PQFundReserve(view.ID, acc.Address, "", testPassword); !errors.Is(err, ErrPQReserveFull) || ErrorCode(err) != "pq.err.reserveFull" {
		t.Fatalf("funded twice: %v", err)
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.ReserveUnfunded || a.FloatTx != "" || a.FloatRaw != nil {
		t.Fatalf("after the transfer is final: %+v", a)
	}
	if v := onlyPQ(t, w); v.ReserveUnfunded || v.FeeReserveLow {
		t.Fatalf("the view of a funded reserve: %+v", v)
	}
	if _, err := w.PQSend(view.ID, bob.Hex(), "1", "", testPassword); err != nil {
		t.Fatalf("sending once funded: %v", err)
	}

	// Set aside, it isn't funded
	if err := w.updatePQ(func(s *pqStoreFile) error { s.Accounts[0].Drained = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQFundReserveQuote(view.ID, acc.Address); !errors.Is(err, ErrPQReserveDrained) || ErrorCode(err) != "pq.err.reserveDrained" {
		t.Fatalf("funding a reserve set aside: %v", err)
	}
}

// TestPQFloatSentAgain (N5): a fee-reserve transfer the pool lost is sent
// again, by the engine and by the background signer while locked, as an
// activation is; only the transaction the record follows.
func TestPQFloatSentAgain(t *testing.T) {
	w, n, _, _, _ := activating(t)
	minePool(t, n)
	refreshFinal(t, w, n)

	tx := floatTransfer(t, w, n, lax(1, 1000))
	keepFloatRecord(t, w, tx, tx.Hash().Hex())
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if n.Prl.TxPool().Get(tx.Hash()) == nil {
		t.Fatal("the engine didn't send the transfer again")
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.FloatTx != "" || a.ReserveUnfunded {
		t.Fatalf("after it's final: %+v", a)
	}

	// Another transaction than the one followed isn't sent
	tx = floatTransfer(t, w, n, lax(1, 1000))
	keepFloatRecord(t, w, tx, util.Hash{1}.Hex())
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if n.Prl.TxPool().Get(tx.Hash()) != nil || pqRecord(t, w).FloatRaw != nil {
		t.Fatal("a transaction the record doesn't follow was sent")
	}

	// While locked, by the background signer
	keepFloatRecord(t, w, tx, tx.Hash().Hex())
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	w.Lock()
	w.backgroundTick(context.Background())
	if n.Prl.TxPool().Get(tx.Hash()) == nil {
		t.Fatal("the background signer didn't send the transfer again")
	}
}

// TestPQActivationKeptBeforeSent (L-i): an activation is in the record,
// its raw transactions with it, before anything goes out; another
// transaction of the paying account taking its nonce meanwhile sends
// nothing and takes the record back (ErrPQPayerRaced); a retry then goes.
func TestPQActivationKeptBeforeSent(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	var other *types.Transaction
	pqBeforeKeptSend = func() {
		a := pqRecord(t, w)
		if a.State != PQDeploying || len(a.DeployRaw) == 0 || len(a.FloatRaw) == 0 || len(poolTxs(n)) != 0 {
			t.Errorf("as the activation goes out: %+v, %d in the pool", a, len(poolTxs(n)))
		}
		other = funderTx(t, n, pqFunder, &bob, lax(1, 1000), 21_000, nil)
		if err := n.Prl.TxPool().AddLocal(other); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { pqBeforeKeptSend = nil })
	_, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword)
	pqBeforeKeptSend = nil
	if !errors.Is(err, ErrPQPayerRaced) || ErrorCode(err) != "pq.err.payerRaced" {
		t.Fatalf("its nonce taken as it went: %v", err)
	}
	if a := pqRecord(t, w); a.State != PQCreated || a.DeployTx != "" || a.DeployRaw != nil || a.FloatTx != "" || a.ReserveUnfunded {
		t.Fatalf("the record wasn't taken back: %+v", a)
	}
	if txs := poolTxs(n); len(txs) != 1 || txs[0].Hash() != other.Hash() {
		t.Fatalf("the pool holds %d", len(txs))
	}
	sent, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword)
	if err != nil || sent.Unsure || sent.ReserveUnfunded {
		t.Fatalf("again: %+v, %v", sent, err)
	}
	if len(poolTxs(n)) != 3 {
		t.Fatalf("the pool holds %d", len(poolTxs(n)))
	}
}

// TestPQReplacedWhileLocked (L-j): a cancel of an activation made as the
// wallet locked is taken out of the background signer's view at once and
// kept out of its rebuilds, and recorded as the wallet unlocks; a
// replacement waits for a rebuild under way; and the background signer
// sends only the transaction the record follows.
func TestPQReplacedWhileLocked(t *testing.T) {
	w, n, acc, _ := madeAccount(t)
	tx := signedActivation(t, w, n, acc, 5e9)
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	cancel, err := types.SignTx(types.NewTransaction(tx.Nonce(), util.HexToAddress(acc.Address), new(big.Int), 21_000, big.NewInt(6e9), nil),
		types.LatestSignerForChainID(big.NewInt(2110)), pqFunder)
	if err != nil {
		t.Fatal(err)
	}
	w.Lock()
	w.noteActivationReplaced(util.HexToAddress(acc.Address), tx.Nonce(), ReplaceCancel, cancel)
	w.bg.mu.Lock()
	left, notes := len(w.bg.deploys), len(w.bg.replaced)
	w.bg.mu.Unlock()
	if left != 0 || notes != 1 {
		t.Fatalf("after a cancel while locked: %d to send again, %d notes", left, notes)
	}
	w.backgroundTick(context.Background())
	if n.Prl.TxPool().Get(tx.Hash()) != nil {
		t.Fatal("the cancelled activation was sent again while locked")
	}
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.DeployRaw != nil || a.State != PQDeploying {
		t.Fatalf("the cancel isn't recorded once unlocked: %+v", a)
	}
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	w.bg.mu.Lock()
	left, notes = len(w.bg.deploys), len(w.bg.replaced)
	w.bg.mu.Unlock()
	if left != 0 || notes != 0 {
		t.Fatalf("after the unlock: %d to send again, %d notes", left, notes)
	}

	// A replacement waits for a rebuild under way, whose view is older
	w.bg.refresh.Lock()
	done := make(chan struct{})
	go func() {
		w.noteDeployReplaced(util.HexToAddress(acc.Address), tx.Nonce(), nil)
		close(done)
	}()
	select {
	case <-done:
		w.bg.refresh.Unlock()
		t.Fatal("a replacement didn't wait for the rebuild under way")
	case <-time.After(100 * time.Millisecond):
	}
	w.bg.refresh.Unlock()
	<-done

	// Only what the record follows is sent again
	raw, _ := tx.MarshalBinary()
	sendDeployAgain(context.Background(), clientOf(t, w), bgDeploy{raw: raw, hash: util.Hash{1}, from: util.HexToAddress(acc.Address), nonce: tx.Nonce()})
	if n.Prl.TxPool().Get(tx.Hash()) != nil {
		t.Fatal("an activation the record doesn't follow was sent again")
	}
	sendDeployAgain(context.Background(), clientOf(t, w), bgDeploy{raw: raw, hash: tx.Hash(), from: util.HexToAddress(acc.Address), nonce: tx.Nonce()})
	if n.Prl.TxPool().Get(tx.Hash()) == nil {
		t.Fatal("the activation followed wasn't sent again")
	}
}

// clientOf is a node client for the wallet's node.
func clientOf(t *testing.T, w *Wallet) *client.Client {
	t.Helper()
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	return ec
}

// otherDeployer is a funded key that isn't the wallet's.
func otherDeployer(t *testing.T, n *berlintest.Node) *ecdsa.PrivateKey {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fund(t, n, crypto.PubkeyToAddress(key.PublicKey).Hex(), lax(1, 1))
	return key
}

// deployBy deploys the account of record a from key, with value, in a block.
func deployBy(t *testing.T, w *Wallet, n *berlintest.Node, key *ecdsa.PrivateKey, value *big.Int) {
	t.Helper()
	a := pqRecord(t, w)
	entry := pqTestEntry(t)
	data, err := pq.PackFactory("deployAndFund", entry.Verifier, a.PQKey, util.HexToAddress(a.ECDSASigner), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	if _, rs := n.Mine(funderTx(t, n, key, &entry.Factory, value, 3_000_000, data)); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("deployAndFund failed")
	}
}

// TestPQActivationFundedSomeoneElsesDeploy (L-l): an account someone else
// deployed first, which the activation's transaction then only funded, is
// taken as restore takes it once final: anything signed elsewhere is
// cancelled before a payment.
func TestPQActivationFundedSomeoneElsesDeploy(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	other := otherDeployer(t, n)
	sent, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	deployBy(t, w, n, other, lax(1, 100))
	if rs := minePool(t, n); len(rs) != 2 || rs[0].Status != types.ReceiptStatusSuccessful || rs[0].TxHash.Hex() != sent.Hash {
		t.Fatalf("the activation: %+v", rs)
	}
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.State != PQDeployed || a.Restore != RestoreCancel || a.DeployTx != "" {
		t.Fatalf("an activation that only funded: %+v", a)
	}
}

// TestPQActivationDeployedByAnother (L-ag): an account someone else
// deployed while the activation waits in the pool is followed as theirs:
// not before that's final, and then taken as restore takes it.
func TestPQActivationDeployedByAnother(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	other := otherDeployer(t, n)
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	deployBy(t, w, n, other, lax(1, 100))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQDeploying {
		t.Fatalf("before another's deployment is final: %+v", a)
	}
	n.MineEmpty(int(w.finalDepth()))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQDeployed || a.Restore != RestoreCancel {
		t.Fatalf("once another's deployment is final: %+v", a)
	}
}

// TestPQActivationReverted (L-ag): an activation whose transaction failed
// in a block takes the account back to waiting for one.
func TestPQActivationReverted(t *testing.T) {
	w, n, acc, _ := madeAccount(t)
	a := pqRecord(t, w)
	entry := pqTestEntry(t)
	data, err := pq.PackFactory("deployAndFund", entry.Verifier, a.PQKey, util.HexToAddress(a.ECDSASigner), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	tx := funderTx(t, n, pqFunder, &entry.Factory, lax(2, 100), 100_000, data) // too little gas to deploy
	raw, _ := tx.MarshalBinary()
	if err := w.updatePQ(func(s *pqStoreFile) error {
		r := &s.Accounts[0]
		r.State, r.DeployTx, r.DeployFrom, r.DeployNonce, r.DeployRaw = PQDeploying, tx.Hash().Hex(), acc.Address, tx.Nonce(), raw
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, rs := n.Mine(tx); rs[0].Status == types.ReceiptStatusSuccessful {
		t.Fatal("the activation didn't fail")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQCreated || a.DeployTx != "" || a.DeployRaw != nil {
		t.Fatalf("after a failed activation: %+v", a)
	}
}

// TestPQFillDeployment (L-ag): a record from before the paying account and
// nonce were kept gets them, and the signed transaction, from the pool.
func TestPQFillDeployment(t *testing.T) {
	w, _, acc, _, sent := activating(t)
	if err := w.updatePQ(func(s *pqStoreFile) error {
		r := &s.Accounts[0]
		r.DeployFrom, r.DeployNonce, r.DeployRaw = "", 0, nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	a := pqRecord(t, w)
	if !strings.EqualFold(a.DeployFrom, acc.Address) || a.DeployNonce != sent.Nonce || len(a.DeployRaw) == 0 {
		t.Fatalf("filled: %+v", a)
	}
	tx := new(types.Transaction)
	if err := tx.UnmarshalBinary(a.DeployRaw); err != nil || tx.Hash().Hex() != sent.Hash {
		t.Fatalf("the transaction filled in: %v", err)
	}
}

// TestPQActivationCheckSaid (L-z): an activation whose dry run fails says
// so as an activation's (pq.err.activationCheck), not as a creation's
// "nothing was created"; nothing is sent.
func TestPQActivationCheckSaid(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	activationDryRun = func(context.Context, pq.Caller, *pq.Deployment, pq.AccountKeys, *big.Int, *big.Int, util.Address, *big.Int, time.Time) error {
		return fmt.Errorf("%w: intent 0 reverted", pq.ErrDryRun)
	}
	t.Cleanup(func() { activationDryRun = pq.PreDeployDryRun })
	_, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword)
	if !errors.Is(err, ErrPQActivationCheck) || ErrorCode(err) != "pq.err.activationCheck" {
		t.Fatalf("a failed dry run: %v (%q)", err, ErrorCode(err))
	}
	if len(poolTxs(n)) != 0 || pqRecord(t, w).State != PQCreated {
		t.Fatal("something was sent after a failed dry run")
	}
}

// TestPQCreateKeysDiffer (L-p, crypto): two derivations of a new account's
// keys that disagree make nothing, and stop signing until restart.
func TestPQCreateKeysDiffer(t *testing.T) {
	w, _ := pqWallet(t)
	t.Cleanup(pqfault.Reset)
	calls := 0
	pqCreateDerive = func(seed []byte, chainID uint64, b pq.Branch, i, g uint32) (*pqKeys, error) {
		calls++
		if calls == 2 {
			i++ // as a fault would
		}
		return derivePQKeys(seed, chainID, b, i, g)
	}
	t.Cleanup(func() { pqCreateDerive = derivePQKeys })
	_, err := w.PQCreate(PQCreateRequest{Words: ownerPhrase, Confirmed: true}, testPassword)
	if !errors.Is(err, pq.ErrSigningFault) || ErrorCode(err) != "pq.err.signingFault" || !pq.FaultLatched() {
		t.Fatalf("keys that differ: %v, latched %v", err, pq.FaultLatched())
	}
	if recs, err := w.pqAccounts(); err != nil || len(recs) != 0 {
		t.Fatalf("made %+v, %v", recs, err)
	}
	if len(w.Info().Seeds) != 0 {
		t.Fatal("the phrase was kept")
	}
}

// TestUnderKeyMuLetsGoOnPanic (L-q): keyMu is let go however what holds
// it ends, a panic an engine pass recovers from included.
func TestUnderKeyMuLetsGoOnPanic(t *testing.T) {
	w, _ := newTestWallet(t)
	func() {
		defer func() { _ = recover() }()
		_ = w.underKeyMu(func() error { panic("boom") })
	}()
	if !w.keyMu.TryLock() {
		t.Fatal("keyMu still held after a panic")
	}
	w.keyMu.Unlock()
}

// TestPQRemoveWaitsForActivation (L-m, L-o): an account whose activation
// isn't final can't be removed, and a removal waits for an operation
// under way on the accounts; the removal view says what the address holds.
func TestPQRemoveWaitsForActivation(t *testing.T) {
	w, n, _, view, _ := activating(t)
	r, err := w.PQRemoval(view.ID)
	if err != nil || r.Blocked != "activating" {
		t.Fatalf("removal view while activating: %+v, %v", r, err)
	}
	if err := w.PQRemove(view.ID, testPassword); !errors.Is(err, ErrPQRemoveActivating) || ErrorCode(err) != "pq.err.removeActivating" {
		t.Fatalf("removed while activating: %v", err)
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	r, err = w.PQRemoval(view.ID)
	if err != nil || r.Blocked != "" || r.BalanceWei != lax(2, 100).String() {
		t.Fatalf("removal view once active: %+v, %v", r, err)
	}

	w.pq.opMu.Lock()
	done := make(chan error, 1)
	go func() { done <- w.PQRemove(view.ID, testPassword) }()
	select {
	case err := <-done:
		w.pq.opMu.Unlock()
		t.Fatalf("a removal didn't wait for the operation under way: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	w.pq.opMu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if recs, _ := w.pqAccounts(); len(recs) != 0 {
		t.Fatal("not removed")
	}
}

// TestPQLegsTaken (L-n): a phrase's Ledger Live accounts at the legs'
// paths stay kept once its quantum-safe accounts are removed, while no
// restore has looked where they can be made, and when one found some; a
// restore that found none frees them.
func TestPQLegsTaken(t *testing.T) {
	w, _ := pqWallet(t)
	w.noteOwners(nil, []pqRemoved{{SeedID: "removed", ChainID: 2110}})
	if !w.legsTaken("removed") || w.ownsPQ("removed") {
		t.Fatal("a phrase whose accounts were removed")
	}
	if !w.legsTaken("unknown") {
		t.Fatal("a phrase nothing looked at, where accounts can be made")
	}
	w.noteLegOwner("", "", "none", false)
	w.noteLegOwner("", "", "found", true)
	if w.legsTaken("none") || !w.legsTaken("found") {
		t.Fatal("what a restore found")
	}
	w.SetPQDeployments(&pq.DeploymentList{Version: 1})
	if w.legsTaken("unknown") {
		t.Fatal("a phrase where no account can be made")
	}
}

// Round 4: what's kept to be sent again (R6, R16, R17, R18, R26, R33,
// R35, R37).

// TestBehindGap: a kept transaction behind a gap in its paying account's
// nonces is given up on keptGapBlocks after it was first seen so, and the
// count starts over once the gap closes.
func TestBehindGap(t *testing.T) {
	var gap uint64
	if behindGap(&gap, 5, 5, 100) || gap != 0 {
		t.Fatalf("at its nonce: %d", gap)
	}
	if behindGap(&gap, 4, 5, 100) || gap != 101 {
		t.Fatalf("first seen behind: %d", gap)
	}
	if behindGap(&gap, 4, 5, 100+keptGapBlocks-1) || gap != 101 {
		t.Fatal("given up on early")
	}
	if !behindGap(&gap, 4, 5, 100+keptGapBlocks) {
		t.Fatal("not given up on")
	}
	if behindGap(&gap, 6, 5, 200) || gap != 0 {
		t.Fatal("the gap closed")
	}
	if behindGap(&gap, 0, 5, 0) || gap != 1 || !behindGap(&gap, 0, 5, keptGapBlocks) {
		t.Fatalf("at the chain's start: %d", gap)
	}
}

// TestKeptAt: a kept activation or fee-reserve transfer is found by its
// paying account and nonce; one cancelled (nothing kept to send again)
// or of another account isn't.
func TestKeptAt(t *testing.T) {
	from := util.Address{0xf0}
	deploying := pqAccount{State: PQDeploying, DeployFrom: from.Hex(), DeployNonce: 4, DeployRaw: []byte{1}}
	floating := pqAccount{State: PQDeployed, FloatTx: util.Hash{1}.Hex(), FloatFrom: strings.ToLower(from.Hex()), FloatNonce: 7, FloatRaw: []byte{1}}
	all := []pqAccount{deploying, floating}
	for _, c := range []struct {
		from  util.Address
		nonce uint64
		want  bool
	}{{from, 4, true}, {from, 7, true}, {from, 5, false}, {util.Address{0xf1}, 4, false}} {
		if got := keptAt(all, c.from, c.nonce); got != c.want {
			t.Errorf("%s at %d: %v", c.from.Hex(), c.nonce, got)
		}
	}
	deploying.DeployRaw, floating.FloatRaw = nil, nil
	if keptAt([]pqAccount{deploying, floating}, from, 4) || keptAt([]pqAccount{deploying, floating}, from, 7) {
		t.Error("a cancelled one counted")
	}
	deploying.DeployRaw, deploying.State = []byte{1}, PQCreated
	if keptAt([]pqAccount{deploying}, from, 4) {
		t.Error("an activation given up on counted")
	}
}

// TestPQActivationBehindGap (R16, R51): an activation signed behind a
// plain payment of the paying account that the pool lost (a restart),
// which nothing sends again, waits behind it; given up on keptGapBlocks
// later, the account waits for an activation again. While the given-up
// one is still in the node's pool, where filling the gap would run it,
// the account isn't removed, and its payer pays no second activation nor
// a reserve's funding, each refused for that reason, in its own words
// (R68, R70); once it's out of the pool (here: the gap filled, and it
// ran), they are.
func TestPQActivationBehindGap(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	a := pqRecord(t, w)
	entry := pqTestEntry(t)
	data, err := pq.PackFactory("deployAndFund", entry.Verifier, a.PQKey, util.HexToAddress(a.ECDSASigner), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := n.BC.StateAt(n.Head().Root())
	lost := st.GetNonce(util.HexToAddress(acc.Address)) // the plain payment gone
	tx, err := types.SignTx(types.NewTransaction(lost+1, entry.Factory, lax(2, 100), 3_000_000, big.NewInt(5e9), data),
		types.LatestSignerForChainID(big.NewInt(2110)), pqFunder)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := tx.MarshalBinary()
	if err := w.updatePQ(func(s *pqStoreFile) error {
		r := &s.Accounts[0]
		r.State, r.DeployTx, r.DeployFrom, r.DeployNonce, r.DeployRaw = PQDeploying, tx.Hash().Hex(), acc.Address, tx.Nonce(), raw
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	head := n.Head().NumberU64()
	if a := pqRecord(t, w); a.State != PQDeploying || a.DeployGap != head+1 {
		t.Fatalf("behind the gap: %+v", a)
	}
	if err := w.PQRemove(view.ID, testPassword); !errors.Is(err, ErrPQRemoveActivating) {
		t.Fatalf("removed while it waits: %v", err)
	}
	n.MineEmpty(keptGapBlocks - 1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQDeploying || a.DeployGap != head+1 {
		t.Fatalf("a block before it's given up on: %+v", a)
	}
	n.MineEmpty(1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQCreated || a.DeployTx != "" || a.DeployRaw != nil || a.DeployGap != 0 {
		t.Fatalf("given up on: %+v", a)
	}
	if n.Prl.TxPool().Get(tx.Hash()) == nil {
		t.Fatal("not in the pool's queue, as the test needs")
	}
	if err := w.PQRemove(view.ID, testPassword); !errors.Is(err, ErrPQRemoveHeld) || ErrorCode(err) != "pq.err.removeHeld" {
		t.Fatalf("removed while the given-up activation can still run: %v", err)
	}
	if r, err := w.PQRemoval(view.ID); err != nil || r.Blocked != "held" {
		t.Fatalf("removal view: %+v, %v", r, err)
	}
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword); !errors.Is(err, ErrPQPayerHeld) || ErrorCode(err) != "pq.err.payerHeld" {
		t.Fatalf("activated again from its payer, filling the gap: %v", err)
	}
	if pool := poolTxs(n); len(pool) != 0 {
		t.Fatalf("something was sent: %d", len(pool))
	}
	// The lost payment comes back, the gap filled: the activation runs,
	// out of the pool
	back := funderTx(t, n, pqFunder, &bob, lax(1, 1000), 21_000, nil)
	if back.Nonce() != lost {
		t.Fatalf("the payment back at %d, the gap at %d", back.Nonce(), lost)
	}
	if err := n.Prl.TxPool().AddLocal(back); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		if n.Prl.TxPool().Get(tx.Hash()) == nil {
			break
		}
		minePool(t, n)
		time.Sleep(50 * time.Millisecond) // the pool promotes it as it sees the block
	}
	if n.Prl.TxPool().Get(tx.Hash()) != nil || w.gapHeldFor(view.ID) {
		t.Fatal("still held once it ran")
	}
	if err := w.PQRemove(view.ID, testPassword); err != nil {
		t.Fatalf("removing it then: %v", err)
	}
}

// TestPQFloatBehindGapHeld (R16, R51): a fee-reserve transfer behind a
// lost payment of its paying account is given up on, the reserve
// unfunded; while it's still in the node's pool, its payer doesn't fund
// the reserve again, which filling the gap would make twice (R70), nor
// does another account, as the held one may still run (R71): it's shown
// on its way meanwhile; and the account isn't removed, for that reason
// (R68).
func TestPQFloatBehindGapHeld(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	if err := n.Prl.TxPool().AddLocal(signedActivation(t, w, n, acc, 5e9)); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.State != PQDeployed {
		t.Fatalf("not activated: %+v", a)
	}
	// Another account to pay from, funded before the gap
	other, err := w.ImportPrivateKey("", hex.EncodeToString(crypto.Keccak256([]byte("another payer"))), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	fund(t, n, other.Address, lax(1, 1))
	st, _ := n.BC.StateAt(n.Head().Root())
	lost := st.GetNonce(util.HexToAddress(acc.Address))
	gasKey := util.HexToAddress(pqRecord(t, w).GasKey)
	float, err := types.SignTx(types.NewTransaction(lost+1, gasKey, lax(1, 1000), 21_000, big.NewInt(5e9), nil),
		types.LatestSignerForChainID(big.NewInt(2110)), pqFunder)
	if err != nil {
		t.Fatal(err)
	}
	keepFloatRecord(t, w, float, float.Hash().Hex())
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	n.MineEmpty(keptGapBlocks)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.FloatTx != "" || !a.ReserveUnfunded {
		t.Fatalf("not given up on: %+v", a)
	}
	if n.Prl.TxPool().Get(float.Hash()) == nil {
		t.Fatal("not in the pool's queue, as the test needs")
	}
	// Its payer isn't asked first: the reserve isn't funded again from
	// any account while the held one may run
	if _, err := w.PQFundReserve(view.ID, acc.Address, "", testPassword); !errors.Is(err, ErrPQReserveFull) {
		t.Fatalf("funded again from its payer, filling the gap: %v", err)
	}
	if _, err := w.PQFundReserveQuote(view.ID, other.Address); !errors.Is(err, ErrPQReserveFull) {
		t.Fatalf("quoted from another account: %v", err)
	}
	if _, err := w.PQFundReserve(view.ID, other.Address, "", testPassword); !errors.Is(err, ErrPQReserveFull) {
		t.Fatalf("funded again from another account: %v", err)
	}
	if v := onlyPQ(t, w); !v.ReserveFunding || v.ReserveCancelling || !v.ReserveHeld {
		t.Fatalf("the held transfer isn't shown on its way: %+v", v)
	}
	if err := w.PQRemove(view.ID, testPassword); !errors.Is(err, ErrPQRemoveHeld) || ErrorCode(err) != "pq.err.removeHeld" {
		t.Fatalf("removed while the given-up transfer can still run: %v", err)
	}
	if r, err := w.PQRemoval(view.ID); err != nil || r.Blocked != "held" {
		t.Fatalf("removal view: %+v, %v", r, err)
	}
	// Were the held one another account's, its payer still wouldn't pay
	// this one's reserve: that would fill the gap (R70)
	w.pq.held.mu.Lock()
	for i := range w.pq.held.list {
		w.pq.held.list[i].id = "another account"
	}
	w.pq.held.mu.Unlock()
	if _, err := w.PQFundReserve(view.ID, acc.Address, "", testPassword); !errors.Is(err, ErrPQPayerHeld) || ErrorCode(err) != "pq.err.payerHeld" {
		t.Fatalf("funded from the payer of a held transfer: %v", err)
	}
	if pool := poolTxs(n); len(pool) != 0 {
		t.Fatalf("something was sent: %d", len(pool))
	}
}

// TestPQFloatNotSentToDrained (R17): a fee-reserve transfer the pool lost
// isn't sent again to a gas key set aside, by the engine or the
// background signer, though it's still followed; trusted again, it is.
// One that can't come (nothing kept to send) is given up on.
func TestPQFloatNotSentToDrained(t *testing.T) {
	w, n, _, _, _ := activating(t)
	minePool(t, n)
	refreshFinal(t, w, n)
	tx := floatTransfer(t, w, n, lax(1, 1000))
	keepFloatRecord(t, w, tx, tx.Hash().Hex())
	if err := w.updatePQ(func(s *pqStoreFile) error { s.Accounts[0].Drained = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if n.Prl.TxPool().Get(tx.Hash()) != nil {
		t.Fatal("sent again to a gas key set aside")
	}
	if a := pqRecord(t, w); a.FloatTx != tx.Hash().Hex() || len(a.FloatRaw) == 0 {
		t.Fatalf("no longer followed: %+v", a)
	}
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	w.bg.mu.Lock()
	left := len(w.bg.deploys)
	w.bg.mu.Unlock()
	if left != 0 {
		t.Fatal("the background signer would send it to a gas key set aside")
	}
	if err := w.updatePQ(func(s *pqStoreFile) error { s.Accounts[0].Drained = false; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if n.Prl.TxPool().Get(tx.Hash()) == nil {
		t.Fatal("not sent again once trusted")
	}
	minePool(t, n)
	refreshFinal(t, w, n)

	// Cancelled, its cancel gone from the pool too: given up on
	tx = floatTransfer(t, w, n, lax(1, 1000))
	keepFloatRecord(t, w, tx, tx.Hash().Hex())
	if err := w.updatePQ(func(s *pqStoreFile) error { s.Accounts[0].FloatRaw = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.FloatTx != "" || n.Prl.TxPool().Get(tx.Hash()) != nil {
		t.Fatalf("a transfer that can't come: %+v", a)
	}
}

// TestPQFundWhileKept (R6, R18): a fee-reserve transfer followed, though
// the pool lost it, is shown on its way, and a second isn't signed over
// it (reserveFull); nor is one at the nonce of an activation the paying
// account keeps to send again (payerWaiting).
func TestPQFundWhileKept(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	tx := signedActivation(t, w, n, acc, 5e9)
	if _, err := w.PQFundReserve(view.ID, acc.Address, "", testPassword); !errors.Is(err, ErrPQPayerWaiting) || ErrorCode(err) != "pq.err.payerWaiting" {
		t.Fatalf("funding at the kept activation's nonce: %v", err)
	}
	if len(poolTxs(n)) != 0 {
		t.Fatal("something was sent")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if n.Prl.TxPool().Get(tx.Hash()) == nil {
		t.Fatal("the activation wasn't sent again")
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.State != PQDeployed {
		t.Fatalf("not activated: %+v", a)
	}
	if v := onlyPQ(t, w); v.ReserveFunding || !v.FeeReserveLow {
		t.Fatalf("an activation that brought no reserve: %+v", v)
	}

	float := floatTransfer(t, w, n, lax(1, 1000))
	// Cancelled, the cancel not final (R52): the transfer may still win,
	// so it's on its way still, and none is signed beside it
	keepFloatRecord(t, w, float, float.Hash().Hex())
	if err := w.recordReplaced(crypto.PubkeyToAddress(pqFunder.PublicKey), float.Nonce(), ReplaceCancel, nil); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.FloatTx != float.Hash().Hex() || len(a.FloatRaw) != 0 {
		t.Fatalf("not cancelled: %+v", a)
	}
	// Shown cancelled, not as coming (R67), Fund still withheld
	if v := onlyPQ(t, w); !v.ReserveFunding || !v.ReserveCancelling {
		t.Fatalf("a cancelled transfer that may still win not shown so: %+v", v)
	}
	if _, err := w.PQFundReserve(view.ID, acc.Address, "", testPassword); !errors.Is(err, ErrPQReserveFull) {
		t.Fatalf("funded beside a cancelled one: %v", err)
	}
	if a := pqRecord(t, w); a.FloatTx != float.Hash().Hex() || len(poolTxs(n)) != 0 {
		t.Fatalf("the cancelled one was forgotten: %+v", a)
	}
	keepFloatRecord(t, w, float, float.Hash().Hex()) // kept, and lost by the pool
	if v := onlyPQ(t, w); !v.ReserveFunding || v.ReserveCancelling || v.ReserveHeld {
		t.Fatalf("not shown on its way: %+v", v)
	}
	if _, err := w.PQFundReserveQuote(view.ID, acc.Address); !errors.Is(err, ErrPQReserveFull) {
		t.Fatalf("quoted over one followed: %v", err)
	}
	if _, err := w.PQFundReserve(view.ID, acc.Address, "", testPassword); !errors.Is(err, ErrPQReserveFull) {
		t.Fatalf("funded over one followed: %v", err)
	}
	if a := pqRecord(t, w); a.FloatTx != float.Hash().Hex() || len(poolTxs(n)) != 0 {
		t.Fatalf("the one followed was forgotten: %+v", a)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if v := onlyPQ(t, w); v.ReserveFunding || v.ReserveCancelling {
		t.Fatalf("still on its way once final: %+v", v)
	}
}

// cutKeptSends has sendKept's time run out before it sends anything, as
// though the node had been slow to answer; ran, when set, adds what it
// would send to the pool first, as though it had gone out all the same.
func cutKeptSends(t *testing.T, before func()) {
	t.Helper()
	keptSendContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx, cancel
	}
	pqBeforeKeptSend = before
	t.Cleanup(func() {
		keptSendContext = func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), keptSendTimeout)
		}
		pqBeforeKeptSend = nil
	})
}

// TestPQActivateCutOff (R26): an activation whose send was cut off once
// kept says it may be out (Unsure), not that it failed; what didn't go
// is sent again, and the account is activated once, its reserve funded.
func TestPQActivateCutOff(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	cutKeptSends(t, func() {
		// The activation reached the node; the reserve's transfer didn't
		a := pqRecord(t, w)
		tx := new(types.Transaction)
		if err := tx.UnmarshalBinary(a.DeployRaw); err != nil {
			t.Error(err)
			return
		}
		if err := n.Prl.TxPool().AddLocal(tx); err != nil {
			t.Error(err)
		}
	})
	res, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword)
	if err != nil || !res.Unsure || res.ReserveUnfunded {
		t.Fatalf("cut off: %+v, %v", res, err)
	}
	a := pqRecord(t, w)
	if a.State != PQDeploying || a.DeployTx != res.Hash || len(a.DeployRaw) == 0 || len(a.FloatRaw) == 0 || len(poolTxs(n)) != 1 {
		t.Fatalf("after the cut-off: %+v, %d in the pool", a, len(poolTxs(n)))
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if n.Prl.TxPool().Get(util.HexToHash(a.FloatTx)) == nil {
		t.Fatal("the reserve's transfer wasn't sent again")
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.State != PQDeployed || a.ReserveUnfunded || a.FloatTx != "" {
		t.Fatalf("once final: %+v", a)
	}
	if bal := balanceOf(t, n, a.Address); bal.Cmp(lax(2, 100)) != 0 {
		t.Fatalf("the account holds %s", bal)
	}
}

// TestPQFundReserveCutOff (R26): funding a fee reserve whose send was cut
// off once kept says it may be out; it's shown on its way, sent again,
// and funds the reserve once.
func TestPQFundReserveCutOff(t *testing.T) {
	// Activated with no reserve
	w, n, acc, v := madeAccount(t)
	signedActivation(t, w, n, acc, 5e9)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	rec := pqRecord(t, w)
	from := acc.Address
	q, err := w.PQFundReserveQuote(v.ID, from)
	if err != nil {
		t.Fatal(err)
	}
	before := balanceOf(t, n, rec.GasKey)
	cutKeptSends(t, nil)
	res, err := w.PQFundReserve(v.ID, from, q.TotalWei, testPassword)
	if err != nil || !res.Unsure || res.Hash != "" {
		t.Fatalf("cut off: %+v, %v", res, err)
	}
	if view := onlyPQ(t, w); !view.ReserveFunding {
		t.Fatalf("not shown on its way: %+v", view)
	}
	if _, err := w.PQFundReserve(v.ID, from, "", testPassword); !errors.Is(err, ErrPQReserveFull) {
		t.Fatalf("funded twice: %v", err)
	}
	kept := new(types.Transaction)
	if err := kept.UnmarshalBinary(pqRecord(t, w).FloatRaw); err != nil {
		t.Fatal(err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if pool := poolTxs(n); len(pool) != 1 || pool[0].Hash() != kept.Hash() {
		t.Fatalf("sent again: %d in the pool", len(pool))
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if held, want := balanceOf(t, n, rec.GasKey), new(big.Int).Add(before, kept.Value()); held.Cmp(want) != 0 {
		t.Fatalf("the reserve holds %s, want %s", held, want)
	}
	if view := onlyPQ(t, w); view.ReserveFunding || view.FeeReserveLow {
		t.Fatalf("once final: %+v", view)
	}
}

// TestPQCancelRecordedBeforeSent (R37): a cancel of an activation is in
// the record before it's sent, so a lock just after, and the app quitting
// before the next unlock, don't bring the activation back.
func TestPQCancelRecordedBeforeSent(t *testing.T) {
	w, n, acc, _ := madeAccount(t)
	tx := signedActivation(t, w, n, acc, 5e9)
	if err := n.Prl.TxPool().AddLocal(tx); err != nil {
		t.Fatal(err)
	}
	q, err := w.QuoteReplace(acc.Address, tx.Hash().Hex(), ReplaceCancel)
	if err != nil {
		t.Fatal(err)
	}
	pqAfterReplace = w.Lock
	t.Cleanup(func() { pqAfterReplace = nil })
	if _, err := w.Replace(ReplaceRequest{From: acc.Address, Hash: tx.Hash().Hex(), Kind: ReplaceCancel, GasPriceWei: q.GasPriceWei, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	pqAfterReplace = nil
	// The app quits: what was noted only in memory goes
	w.StopBackground()
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQDeploying || a.DeployRaw != nil {
		t.Fatalf("the cancel isn't in the record: %+v", a)
	}
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	w.bg.mu.Lock()
	left := len(w.bg.deploys)
	w.bg.mu.Unlock()
	if left != 0 {
		t.Fatal("the cancelled activation would be sent again")
	}
}

// TestPQCancelRefusedKeepsActivation (R50): a cancel of an activation, or
// of a fee-reserve transfer, refused before anything went out (a mistyped
// password, a price the pool wouldn't take) leaves what it was to cancel
// kept and sent again, by the engine and the background signer, as
// before; one that goes out stops it.
func TestPQCancelRefusedKeepsActivation(t *testing.T) {
	w, n, acc, _ := madeAccount(t)
	tx := signedActivation(t, w, n, acc, 5e9)
	if err := n.Prl.TxPool().AddLocal(tx); err != nil {
		t.Fatal(err)
	}
	q, err := w.QuoteReplace(acc.Address, tx.Hash().Hex(), ReplaceCancel)
	if err != nil {
		t.Fatal(err)
	}
	bgDeploys := func() int {
		t.Helper()
		if err := w.refreshBackground(); err != nil {
			t.Fatal(err)
		}
		w.bg.mu.Lock()
		defer w.bg.mu.Unlock()
		return len(w.bg.deploys)
	}
	if bgDeploys() != 1 {
		t.Fatal("the activation isn't the background signer's")
	}
	kept := func(what string) {
		t.Helper()
		if a := pqRecord(t, w); a.State != PQDeploying || len(a.DeployRaw) == 0 || a.DeployTx != tx.Hash().Hex() {
			t.Fatalf("%s: the activation isn't kept: %+v", what, a)
		}
		w.bg.mu.Lock()
		left := len(w.bg.deploys)
		w.bg.mu.Unlock()
		if left != 1 {
			t.Fatalf("%s: the background signer no longer sends it again", what)
		}
	}
	req := ReplaceRequest{From: acc.Address, Hash: tx.Hash().Hex(), Kind: ReplaceCancel, GasPriceWei: q.GasPriceWei, Password: "wrong password"}
	if _, err := w.Replace(req); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("a mistyped password: %v", err)
	}
	kept("a mistyped password")
	low := req
	low.GasPriceWei, low.Password = tx.GasPrice().String(), testPassword
	if _, err := w.Replace(low); !errors.Is(err, ErrFeeTooLow) {
		t.Fatalf("a price the pool won't take: %v", err)
	}
	kept("a price the pool won't take")
	if pool := poolTxs(n); len(pool) != 1 || pool[0].Hash() != tx.Hash() {
		t.Fatal("something was sent")
	}

	// The same for a fee-reserve transfer, waiting in the pool: what a
	// cancel noted ahead is taken back
	float, err := types.SignTx(types.NewTransaction(tx.Nonce()+1, util.HexToAddress(pqRecord(t, w).GasKey), lax(1, 1000), 21_000, big.NewInt(5e9), nil),
		types.LatestSignerForChainID(big.NewInt(2110)), pqFunder)
	if err != nil {
		t.Fatal(err)
	}
	keepFloatRecord(t, w, float, float.Hash().Hex())
	if err := n.Prl.TxPool().AddLocal(float); err != nil {
		t.Fatal(err)
	}
	payer := crypto.PubkeyToAddress(pqFunder.PublicKey)
	ahead, err := w.noteCancelAhead(payer, float.Nonce())
	if err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); len(a.FloatRaw) != 0 || len(ahead.kept) != 1 || !ahead.kept[0].float {
		t.Fatalf("not noted ahead: %+v %+v", a, ahead)
	}
	w.undoCancelAhead(ahead)
	if a := pqRecord(t, w); a.FloatTx != float.Hash().Hex() || len(a.FloatRaw) == 0 || len(a.DeployRaw) == 0 {
		t.Fatalf("the transfer not taken back: %+v", a)
	}
	if bgDeploys() != 2 {
		t.Fatal("the background signer doesn't send the transfer again")
	}
	// Not once another transaction took its place in the pool
	if ahead, err = w.noteCancelAhead(payer, float.Nonce()); err != nil {
		t.Fatal(err)
	}
	other, err := types.SignTx(types.NewTransaction(float.Nonce(), payer, new(big.Int), 21_000, big.NewInt(6e9), nil),
		types.LatestSignerForChainID(big.NewInt(2110)), pqFunder)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Prl.TxPool().AddLocal(other); err != nil {
		t.Fatal(err)
	}
	w.undoCancelAhead(ahead)
	if a := pqRecord(t, w); len(a.FloatRaw) != 0 {
		t.Fatalf("taken back over a cancel that took its place: %+v", a)
	}

	req.Password = testPassword
	if _, err := w.Replace(req); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); len(a.DeployRaw) != 0 {
		t.Fatalf("cancelled, still sent again: %+v", a)
	}
	if bgDeploys() != 0 {
		t.Fatal("the cancelled activation would be sent again")
	}
}

// TestPQCancelLockedKeepsActivation (R74): a cancel of an activation
// refused because the wallet locked before it was marked (a device's
// prompt open as the auto-lock came) sends nothing; what it noted ahead
// is put back as the wallet unlocks, and the background signer keeps
// sending the activation meanwhile.
func TestPQCancelLockedKeepsActivation(t *testing.T) {
	w, n, acc, _ := madeAccount(t)
	tx := signedActivation(t, w, n, acc, 5e9)
	if err := n.Prl.TxPool().AddLocal(tx); err != nil {
		t.Fatal(err)
	}
	q, err := w.QuoteReplace(acc.Address, tx.Hash().Hex(), ReplaceCancel)
	if err != nil {
		t.Fatal(err)
	}
	pqAfterReplaceSigned = w.Lock
	t.Cleanup(func() { pqAfterReplaceSigned = nil })
	_, err = w.Replace(ReplaceRequest{From: acc.Address, Hash: tx.Hash().Hex(), Kind: ReplaceCancel, GasPriceWei: q.GasPriceWei, Password: testPassword})
	pqAfterReplaceSigned = nil
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("locked as it signed: %v", err)
	}
	if pool := poolTxs(n); len(pool) != 1 || pool[0].Hash() != tx.Hash() {
		t.Fatal("something was sent")
	}
	w.bg.mu.Lock()
	deploys, later := len(w.bg.deploys), len(w.bg.undoLater)
	w.bg.mu.Unlock()
	if deploys != 1 || later != 1 {
		t.Fatalf("while locked: %d sent again, %d to put back", deploys, later)
	}
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQDeploying || len(a.DeployRaw) == 0 || a.DeployTx != tx.Hash().Hex() {
		t.Fatalf("the activation isn't kept again: %+v", a)
	}
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	w.bg.mu.Lock()
	deploys, later = len(w.bg.deploys), len(w.bg.undoLater)
	w.bg.mu.Unlock()
	if deploys != 1 || later != 0 {
		t.Fatalf("once unlocked: %d sent again, %d to put back", deploys, later)
	}
}

// TestPQCancelCutOffStaysCancelled (R50, R79): a cancel of an activation
// cut off at the node may have gone out: what it noted ahead isn't put
// back, and nothing sends the activation again.
func TestPQCancelCutOffStaysCancelled(t *testing.T) {
	w, n, acc, _ := madeAccount(t)
	tx := signedActivation(t, w, n, acc, 5e9)
	if err := n.Prl.TxPool().AddLocal(tx); err != nil {
		t.Fatal(err)
	}
	q, err := w.QuoteReplace(acc.Address, tx.Hash().Hex(), ReplaceCancel)
	if err != nil {
		t.Fatal(err)
	}
	replaceSendContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx, cancel
	}
	t.Cleanup(func() {
		replaceSendContext = func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 30*time.Second)
		}
	})
	_, err = w.Replace(ReplaceRequest{From: acc.Address, Hash: tx.Hash().Hex(), Kind: ReplaceCancel, GasPriceWei: q.GasPriceWei, Password: testPassword})
	var unsure replaceUnsure
	if !errors.As(err, &unsure) {
		t.Fatalf("cut off at the node: %v", err)
	}
	if a := pqRecord(t, w); a.State != PQDeploying || len(a.DeployRaw) != 0 || a.DeployTx != tx.Hash().Hex() {
		t.Fatalf("put back after a cancel that may be out: %+v", a)
	}
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	w.bg.mu.Lock()
	deploys := len(w.bg.deploys)
	w.bg.mu.Unlock()
	if deploys != 0 {
		t.Fatal("the background signer would send the cancelled activation again")
	}
}

// TestLockForgetsPhraseOwners (R33): what restores found of the phrases,
// a typed phrase's fingerprint among it, is forgotten as the wallet
// locks; their legs count as kept until a restore looks again.
func TestLockForgetsPhraseOwners(t *testing.T) {
	w, _ := pqWallet(t)
	w.noteLegOwner(ownerPhrase, "", "seed-1", false)
	if w.legsTaken("seed-1") {
		t.Fatal("a phrase a restore found none of")
	}
	w.Lock()
	n := 0
	w.pq.typedOwners.Range(func(any, any) bool { n++; return true })
	w.pq.seedOwners.Range(func(any, any) bool { n++; return true })
	if n != 0 {
		t.Fatalf("%d kept after the lock", n)
	}
	if !w.legsTaken("seed-1") {
		t.Fatal("legs freed by what was forgotten")
	}
	// A restore that found its phrase's accounts as the wallet locked
	// notes nothing after the lock
	w.noteLegOwner(ownerPhrase, "", "seed-1", false)
	n = 0
	w.pq.typedOwners.Range(func(any, any) bool { n++; return true })
	w.pq.seedOwners.Range(func(any, any) bool { n++; return true })
	if n != 0 || !w.legsTaken("seed-1") {
		t.Fatalf("%d noted after the lock", n)
	}
}

// TestPQKeptFloatResend: a fee-reserve transfer taken off the record by a
// cancel is handed back to the background signer, should the cancel be
// undone while locked, only when its gas key is still in use (not set
// aside), as followFloat sends one again.
func TestPQKeptFloatResend(t *testing.T) {
	w, n, acc, _ := madeAccount(t)
	signedActivation(t, w, n, acc, 5e9)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	float := floatTransfer(t, w, n, lax(1, 1000))
	funder := crypto.PubkeyToAddress(pqFunder.PublicKey)
	for _, drained := range []bool{false, true} {
		keepFloatRecord(t, w, float, float.Hash().Hex())
		if err := w.updatePQ(func(s *pqStoreFile) error {
			s.Accounts[0].Drained = drained
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		kept, err := w.recordReplacedKept(funder, float.Nonce(), ReplaceCancel, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(kept) != 1 || !kept[0].float || kept[0].resend == drained {
			t.Fatalf("drained=%v: kept %+v", drained, kept)
		}
	}
}
