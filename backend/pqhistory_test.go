// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"crypto/ecdsa"
	"math/big"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// pqHistoryAll reads a quantum-safe account's whole history.
func pqHistoryAll(t *testing.T, w *Wallet, id string, filter string) []HistoryTx {
	t.Helper()
	var out []HistoryTx
	q := HistoryQuery{Filter: filter}
	for {
		page, err := w.PQHistory(id, q)
		if err != nil {
			t.Fatal(err)
		}
		if !page.Complete {
			t.Fatal("the history isn't complete")
		}
		out = append(out, page.Transactions...)
		if page.Next == "" {
			return out
		}
		q.Cursor = page.Next
	}
}

// funderTx signs a transaction from the test funder at its next nonce.
func funderTx(t *testing.T, n *berlintest.Node, key *ecdsa.PrivateKey, to *util.Address, value *big.Int, gas uint64, data []byte) *types.Transaction {
	t.Helper()
	from := crypto.PubkeyToAddress(key.PublicKey)
	st, _ := n.BC.StateAt(n.Head().Root())
	var tx *types.Transaction
	if to == nil {
		tx = types.NewContractCreation(st.GetNonce(from), value, gas, big.NewInt(1e9), data)
	} else {
		tx = types.NewTransaction(st.GetNonce(from), *to, value, gas, big.NewInt(1e9), data)
	}
	signed, err := types.SignTx(tx, types.LatestSignerForChainID(big.NewInt(2110)), key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

// deployCode deploys runtime code from the funder and returns its address.
func deployCode(t *testing.T, n *berlintest.Node, runtime []byte) util.Address {
	t.Helper()
	// PUSH1 len DUP1 PUSH1 12 PUSH1 0 CODECOPY PUSH1 0 RETURN, then the code
	init := append([]byte{0x60, byte(len(runtime)), 0x80, 0x60, 0x0c, 0x60, 0x00, 0x39, 0x60, 0x00, 0xf3, 0x00}, runtime...)
	_, rs := n.Mine(funderTx(t, n, pqFunder, nil, new(big.Int), 200_000, init))
	if rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("couldn't deploy the test contract")
	}
	return rs[0].ContractAddress
}

// TestPQHistory: a quantum-safe account's history shows its activation
// as paid by the account that sent it (not the factory), LAX received, a
// payment with its fee-reserve top-up and what it cost, a batch that
// failed in its block, and balances with what it knows of; LAX paid with
// no event shows as other incoming (§10.2).
func TestPQHistory(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	account := util.HexToAddress(rec.Address)
	funder := crypto.PubkeyToAddress(pqFunder.PublicKey)

	// LAX sent straight to it
	fund(t, n, rec.Address, lax(2, 1))
	// A payment through the gas key
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)

	// A batch that runs in simulation and fails in its block: the
	// contract stops on an even block number and fails on an odd one, and
	// the simulation runs on the head
	flaky := deployCode(t, n, []byte{0x43, 0x60, 0x01, 0x16, 0x60, 0x08, 0x57, 0x00, 0x5b, 0xfe})
	if n.Head().NumberU64()%2 == 1 {
		n.MineEmpty(1)
	}
	n.MineEmpty(12) // the first payment final, so the next goes at once
	if n.Head().NumberU64()%2 == 1 {
		n.MineEmpty(1)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQSend(v.ID, flaky.Hex(), "5", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)

	items := pqHistoryAll(t, w, v.ID, "")

	// The payee's own history has it too, as received from the account,
	// though the payment came from inside the account's call
	for _, filter := range []string{"", "in", "out"} {
		page, err := w.node.AccountHistory(HistoryQuery{Address: bob.Hex(), Filter: filter})
		if err != nil {
			t.Fatal(err)
		}
		var got *HistoryTx
		for i := range page.Transactions {
			if len(page.Transactions[i].Paid) > 0 {
				got = &page.Transactions[i]
			}
		}
		if filter == "out" {
			if got != nil {
				t.Fatalf("a payment received listed as sent: %+v", got)
			}
			continue
		}
		if got == nil || util.HexToAddress(got.Paid[0].From) != account || got.Paid[0].ValueWei != lax(1, 10).String() {
			t.Fatalf("filter %q: the payee's history: %+v", filter, page.Transactions)
		}
	}

	var activation, received, paid, failed *HistoryTx
	for i := range items {
		it := &items[i]
		if it.PQ == nil {
			t.Fatalf("an item without the account's events: %+v", it)
		}
		switch {
		case len(it.PQ.Executions) == 1 && it.PQ.Executions[0].Success:
			paid = it
		case len(it.PQ.Executions) == 1:
			failed = it
		case len(it.PQ.Received) == 1 && it.PQ.Received[0].ViaFactory:
			activation = it
		case len(it.PQ.Received) == 1:
			received = it
		}
	}
	if activation == nil || util.HexToAddress(activation.PQ.Received[0].From) != funder {
		t.Fatalf("the activation isn't shown as the funder's: %+v", activation)
	}
	if received == nil || received.PQ.Received[0].ValueWei != lax(2, 1).String() {
		t.Fatalf("the LAX sent to it: %+v", received)
	}
	if paid == nil {
		t.Fatal("no payment")
	}
	e := paid.PQ.Executions[0]
	if !e.Direct || !e.Known || !e.FeePaid || util.HexToAddress(e.FeeTo) != util.HexToAddress(rec.GasKey) || e.FeeWei == "0" {
		t.Fatalf("the payment's execution: %+v", e)
	}
	roles := map[string]string{}
	for _, c := range e.Calls {
		roles[c.Role] = c.ValueWei
	}
	if roles["payment"] != lax(1, 10).String() {
		t.Fatalf("the payment's calls: %+v", e.Calls)
	}
	if failed == nil || failed.PQ.Executions[0].Success || failed.PQ.Executions[0].FeeWei == "0" {
		t.Fatalf("the failed batch: %+v", failed)
	}

	// The filters see the account's events
	if out := pqHistoryAll(t, w, v.ID, "out"); len(out) != 2 {
		t.Fatalf("%d outgoing, want the payment and the failed batch", len(out))
	}
	if in := pqHistoryAll(t, w, v.ID, "in"); len(in) != 2 {
		t.Fatalf("%d incoming, want the activation and the LAX sent", len(in))
	}
	if f := pqHistoryAll(t, w, v.ID, "failed"); len(f) != 1 || f[0].Hash != failed.Hash {
		t.Fatalf("failed: %+v", f)
	}

	r, err := w.PQReconcile(v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Complete || r.OtherWei != "0" {
		t.Fatalf("everything known, yet %+v", r)
	}

	// Paid by a contract destroying itself: no event says so. The init
	// code is PUSH20 account SELFDESTRUCT
	init := append(append([]byte{0x73}, account.Bytes()...), 0xff)
	if _, rs := n.Mine(funderTx(t, n, pqFunder, nil, lax(3, 1), 100_000, init)); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("the self-destruct failed")
	}
	if r, err = w.PQReconcile(v.ID); err != nil {
		t.Fatal(err)
	}
	if !r.Complete || r.OtherWei != lax(3, 1).String() {
		t.Fatalf("other incoming: %+v, want 3 LAX", r)
	}
}

// TestPQHistoryWrapped: an intent a front-runner runs through a contract
// of its own still shows, with its calls from the wallet's own record of
// what it signed (§10.2).
func TestPQHistoryWrapped(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	account := util.HexToAddress(rec.Address)
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	// The signed execute, from the gas key's transaction in the pool
	var data []byte
	for _, tx := range poolTxs(n) {
		if tx.Hash().Hex() == res.Hash {
			data = tx.Data()
		}
	}
	if data == nil {
		t.Fatal("the payment isn't in the pool")
	}
	// A contract that forwards its calldata to the account:
	// CALLDATASIZE 0 0 CALLDATACOPY; CALL(GAS, account, 0, 0, size, 0, 0)
	fwd := []byte{0x36, 0x60, 0x00, 0x60, 0x00, 0x37, 0x60, 0x00, 0x60, 0x00, 0x36, 0x60, 0x00, 0x60, 0x00, 0x73}
	fwd = append(append(fwd, account.Bytes()...), 0x5a, 0xf1, 0x50, 0x00)
	wrapper := deployCode(t, n, fwd)
	front, _ := crypto.ToECDSA(crypto.Keccak256([]byte("front-runner")))
	fund(t, n, crypto.PubkeyToAddress(front.PublicKey).Hex(), lax(1, 1))
	if _, rs := n.Mine(funderTx(t, n, front, &wrapper, new(big.Int), 5_000_000, data)); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("the wrapped execute failed")
	}
	var e *HistoryExecution
	for _, it := range pqHistoryAll(t, w, v.ID, "out") {
		if it.PQ != nil && len(it.PQ.Executions) > 0 {
			e = &it.PQ.Executions[0]
		}
	}
	if e == nil {
		t.Fatal("the wrapped execute isn't in the history")
	}
	if e.Direct || !e.Known || !e.Success || util.HexToAddress(e.Submitter) != crypto.PubkeyToAddress(front.PublicKey) {
		t.Fatalf("%+v", e)
	}
	found := false
	for _, c := range e.Calls {
		found = found || (util.HexToAddress(c.To) == bob && c.ValueWei == lax(1, 10).String() && c.Role == "payment")
	}
	if !found {
		t.Fatalf("the calls weren't filled in from the wallet's record: %+v", e.Calls)
	}
}

// TestPQActivity: the app hears of LAX a quantum-safe account received and
// of a payment it sent, in their block, and of the payment again once it's
// final 12 deep; once each.
func TestPQActivity(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	start := n.Head().NumberU64()
	fund(t, n, v.Address, lax(2, 1))
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	head := n.Head().NumberU64()
	kinds := func(evs []WalletPQEvent) map[string]WalletPQEvent {
		out := map[string]WalletPQEvent{}
		for _, e := range evs {
			if _, dup := out[e.Kind]; dup {
				t.Fatalf("%s told twice: %+v", e.Kind, evs)
			}
			if e.Account != v.ID {
				t.Fatalf("for account %q", e.Account)
			}
			out[e.Kind] = e
		}
		return out
	}
	got := kinds(w.PQActivity(start, head))
	if r := got["received"]; r.ValueWei != lax(2, 1).String() {
		t.Fatalf("received: %+v", got)
	}
	if s := got["sent"]; s.ValueWei != lax(1, 10).String() || util.HexToAddress(s.Other) != bob {
		t.Fatalf("sent: %+v", got)
	}
	if _, ok := got["final"]; ok {
		t.Fatal("final in its own block")
	}
	// One block short of the confirmations set: nothing more to tell
	n.MineEmpty(int(w.finalDepth()) - 2)
	if evs := w.PQActivity(head, n.Head().NumberU64()); len(evs) != 0 {
		t.Fatalf("one short of final: %+v", evs)
	}
	before := n.Head().NumberU64()
	n.MineEmpty(1)
	got = kinds(w.PQActivity(before, n.Head().NumberU64()))
	if f, ok := got["final"]; !ok || len(got) != 1 || f.ValueWei != lax(1, 10).String() {
		t.Fatalf("final: %+v", got)
	}
}

// TestPaidFromPQActivity: a payment from a quantum-safe account to one of
// the wallet's standard accounts is told as a transfer to it, though it
// came from inside the account's call: the app notifies of it as received.
func TestPaidFromPQActivity(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	plain, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	head := n.Head().NumberU64()
	if _, err := w.PQSend(v.ID, plain.Address, lax(1, 10).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	txs, _, err := w.WalletActivity(head)
	if err != nil {
		t.Fatal(err)
	}
	for _, tx := range txs {
		if tx.To == plain.Address && util.HexToAddress(tx.From) == util.HexToAddress(rec.Address) && tx.ValueWei == lax(1, 10).String() {
			return
		}
	}
	t.Fatalf("the payment to %s isn't in the activity: %+v", plain.Address, txs)
}
