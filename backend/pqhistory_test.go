// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"crypto/ecdsa"
	"encoding/csv"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
	"github.com/ParallaxProtocol/parallax/v2/validation/rawdb"
	"github.com/ParallaxProtocol/parallax/v2/validation/state"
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
// no event shows as other incoming (§19.2).
func TestPQHistory(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	account := util.HexToAddress(rec.Address)
	funder := crypto.PubkeyToAddress(pqFunder.PublicKey)

	// LAX sent straight to it
	fund(t, n, rec.Address, lax(2, 1))
	// A payment through the gas key
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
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
	if _, err := w.PQSend(v.ID, flaky.Hex(), "5", "", testPassword); err != nil {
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

	// Paid through the factory once the account exists: a deposit from
	// whoever sent it, not another activation (L18)
	data, err := pq.PackFactory("deployAndFund", util.HexToAddress(rec.Verifier), rec.PQKey, util.HexToAddress(rec.ECDSASigner), new(big.Int))
	if err != nil {
		t.Fatal(err)
	}
	if _, rs := n.Mine(funderTx(t, n, pqFunder, &pqFactory, lax(1, 1), 300_000, data)); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("the deposit through the factory failed")
	}
	activations, deposits := 0, 0
	for _, it := range pqHistoryAll(t, w, v.ID, "") {
		for _, r := range it.PQ.Received {
			switch {
			case r.ViaFactory:
				activations++
			case util.HexToAddress(r.From) == funder && r.ValueWei == lax(1, 1).String():
				deposits++
			}
		}
	}
	if activations != 1 || deposits != 1 {
		t.Fatalf("%d activations and %d deposits from the funder, want one each", activations, deposits)
	}
	if r, err = w.PQReconcile(v.ID); err != nil || !r.Complete || r.OtherWei != lax(3, 1).String() {
		t.Fatalf("after the deposit: %+v, %v", r, err)
	}

	// The export has the payment as History has it: what it paid bob, a
	// fee-reserve top-up in its fee (M10)
	row := exportRow(t, w, v.Address, paid.Hash)
	if row[2] != "Sent" || row[7] != "0.1" {
		t.Fatalf("the payment exported as %q", row)
	}
}

// exportRow is the row of transaction hash in an account's CSV export.
func exportRow(t *testing.T, w *Wallet, address, hash string) []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.csv")
	if _, err := w.ExportHistory(HistoryQuery{Address: address}, path, nil, nil); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r[10] == hash {
			return r
		}
	}
	t.Fatalf("%s isn't in the export", hash)
	return nil
}

// TestPQHistoryWrapped: an intent a front-runner runs through a contract
// of its own still shows, with its calls from the wallet's own record of
// what it signed (§19.2).
func TestPQHistoryWrapped(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	account := util.HexToAddress(rec.Address)
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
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
	var wrapped string
	for _, it := range pqHistoryAll(t, w, v.ID, "out") {
		if it.PQ != nil && len(it.PQ.Executions) > 0 {
			wrapped = it.Hash
		}
	}
	// The export too (M10)
	if row := exportRow(t, w, v.Address, wrapped); row[2] != "Sent" || row[7] != "0.1" {
		t.Fatalf("the wrapped payment exported as %q", row)
	}

	// The same execute again, now its nonce is used: it reverts, and the
	// account ran and paid nothing in it (L14)
	_, rs := n.Mine(funderTx(t, n, front, &account, new(big.Int), 5_000_000, data))
	if rs[0].Status != types.ReceiptStatusFailed {
		t.Fatal("a used nonce's execute didn't revert")
	}
	for _, it := range pqHistoryAll(t, w, v.ID, "") {
		if it.Hash == rs[0].TxHash.Hex() {
			t.Fatalf("a reverted submission is in the account's history: %+v", it)
		}
	}
	if f := pqHistoryAll(t, w, v.ID, "failed"); len(f) != 0 {
		t.Fatalf("failed: %+v", f)
	}
}

// TestPQActivity: the app hears of LAX a quantum-safe account received and
// of a payment it sent, in their block, and of the payment again once it's
// final 12 deep; once each.
func TestPQActivity(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	start := n.Head().NumberU64()
	fund(t, n, v.Address, lax(2, 1))
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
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

	// The confirmations needed changed between two reads: a payment told
	// final isn't told again when more are needed, and one that had too
	// few when fewer are needed isn't skipped (L16)
	confirmations := func(c int) {
		w.node.cfg.mu.Lock()
		w.node.cfg.cfg.Confirmations = c
		w.node.cfg.mu.Unlock()
	}
	t.Cleanup(func() { confirmations(0) })
	step := func(blocks int) []WalletPQEvent {
		from := n.Head().NumberU64()
		n.MineEmpty(blocks)
		return w.PQActivity(from, n.Head().NumberU64())
	}
	confirmations(10)
	for range 10 {
		if evs := step(1); len(evs) != 0 {
			t.Fatalf("told again once more confirmations are needed: %+v", evs)
		}
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	from := n.Head().NumberU64()
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 5).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	n.MineEmpty(3)
	if got := kinds(w.PQActivity(from, n.Head().NumberU64())); len(got) != 1 || got["sent"].ValueWei != lax(1, 5).String() {
		t.Fatalf("the second payment: %+v", got)
	}
	// 4 deep, 10 needed; then 3 needed, and a block more
	confirmations(3)
	got = kinds(step(1))
	if f, ok := got["final"]; !ok || len(got) != 1 || f.ValueWei != lax(1, 5).String() {
		t.Fatalf("final once fewer are needed: %+v", got)
	}
	if evs := step(3); len(evs) != 0 {
		t.Fatalf("told again: %+v", evs)
	}
}

// TestPaidFromPQActivity: a payment from a quantum-safe account to a
// standard account is told as a transfer to it, though it came from
// inside the account's call: received, by a wallet that holds the
// standard account only. The wallet that holds both is told once, as the
// quantum-safe account's payment, sent (not a second time as sent by the
// standard account's transfer list).
func TestPaidFromPQActivity(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	plain, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	// Another wallet on the same node, with an account of its own
	other, _ := newTestWallet(t)
	other.node, other.ready = w.node, w.ready
	theirs, err := other.Create("Theirs", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	head := n.Head().NumberU64()
	if _, err := w.PQSend(v.ID, plain.Address, lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	n.MineEmpty(int(w.finalDepth()))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQSend(v.ID, theirs.Address, lax(1, 20).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)

	txs, _, err := w.WalletActivity(head)
	if err != nil {
		t.Fatal(err)
	}
	for _, tx := range txs {
		if util.HexToAddress(tx.From) == util.HexToAddress(rec.Address) {
			t.Fatalf("the quantum-safe account's payment told as a standard transfer too: %+v", tx)
		}
	}
	sent := 0
	for _, e := range w.PQActivity(head, n.Head().NumberU64()) {
		if e.Kind == "sent" && util.HexToAddress(e.Other) == util.HexToAddress(plain.Address) && e.ValueWei == lax(1, 10).String() {
			sent++
		}
	}
	if sent != 1 {
		t.Fatalf("the payment to the wallet's own account told %d times as sent", sent)
	}

	txs, _, err = other.WalletActivity(head)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tx := range txs {
		found = found || (tx.To == theirs.Address && util.HexToAddress(tx.From) == util.HexToAddress(rec.Address) && tx.ValueWei == lax(1, 20).String())
	}
	if !found {
		t.Fatalf("the payment to %s isn't in the other wallet's activity: %+v", theirs.Address, txs)
	}
}

// fakeExecuted is runtime code that, called with anything, emits an
// Executed(nonce, digest, true, "") as an account would: what anyone can
// deploy to fake a payment (docs/virtual-sphincsplus-spec.md §19.1).
func fakeExecuted(t *testing.T, nonce int64, digest [32]byte) []byte {
	t.Helper()
	data := mustPack(t, evExecuted.Inputs.NonIndexed(), digest, true, []byte{})
	if len(data) != 0x80 {
		t.Fatalf("Executed's data is %d bytes", len(data))
	}
	// CODECOPY(0, 79, 128); LOG2(0, 128, Executed, nonce); STOP; the data
	code := []byte{0x60, 0x80, 0x60, 79, 0x60, 0x00, 0x39, 0x7f}
	code = append(code, util.BigToHash(big.NewInt(nonce)).Bytes()...)
	code = append(code, 0x7f)
	code = append(code, evExecuted.ID.Bytes()...)
	code = append(code, 0x60, 0x80, 0x60, 0x00, 0xa2, 0x00)
	if len(code) != 79 {
		t.Fatalf("the code before its data is %d bytes", len(code))
	}
	return append(code, data...)
}

// TestFakeExecutedPayment: a contract that isn't a genuine quantum-safe
// account, emitting an Executed for an intent that pays an address, pays
// it nothing: the payee's history, its index entries and the wallet's
// notifications don't show it (H5).
func TestFakeExecutedPayment(t *testing.T) {
	w, n := pqWallet(t)
	victim, err := w.Create("Victim", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	payee := util.HexToAddress(victim.Address)
	// Its address is known before it's deployed: the funder's next nonce
	funder := crypto.PubkeyToAddress(pqFunder.PublicKey)
	st, _ := n.BC.StateAt(n.Head().Root())
	fake := crypto.CreateAddress(funder, st.GetNonce(funder))
	in := testIntent(0, pq.Call{Target: payee, Value: lax(1000, 1)})
	if got := deployCode(t, n, fakeExecuted(t, 0, in.Digest(chain2110, fake))); got != fake {
		t.Fatalf("deployed at %s, not %s", got.Hex(), fake.Hex())
	}
	head := n.Head().NumberU64()
	data, err := pq.PackExecute(in, make([]byte, 16), make([]byte, 65))
	if err != nil {
		t.Fatal(err)
	}
	block, rs := n.Mine(funderTx(t, n, pqFunder, &fake, new(big.Int), 200_000, data))
	if rs[0].Status != types.ReceiptStatusSuccessful || len(rs[0].Logs) != 1 {
		t.Fatalf("the fake execute: %+v", rs[0])
	}

	// What a genuine account's would be, the digest and nonce matching
	// the input, but for the code
	tx := block.Transactions()[0]
	codes := w.node.accountCodes(n.BC)
	if acct, calls := executedCalls(tx, rs[0].Logs, &pqAccountCheck{codes: map[util.Hash]bool{crypto.Keccak256Hash(fakeExecuted(t, 0, in.Digest(chain2110, fake))): true}, chainID: chain2110, bc: n.BC, seen: map[util.Address]bool{}}); acct != fake || len(calls) != 1 {
		t.Fatalf("with its code listed, the fake isn't read as a payment: %s %+v", acct.Hex(), calls)
	}
	for _, lenient := range []bool{false, true} {
		if acct, calls := executedCalls(tx, rs[0].Logs, newPQAccountCheck(n.BC, codes, lenient)); calls != nil {
			t.Fatalf("lenient %v: a fake account's Executed read as paying %+v from %s", lenient, calls, acct.Hex())
		}
		for _, e := range blockEntries(block, types.LatestSignerForChainID(chain2110), rs, newPQAccountCheck(n.BC, codes, lenient)) {
			if e.addr == payee {
				t.Fatalf("lenient %v: the payee has an index entry: %+v", lenient, e)
			}
		}
	}

	page, err := w.History(HistoryQuery{Address: victim.Address})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range page.Transactions {
		if len(it.Paid) > 0 || it.PQ != nil {
			t.Fatalf("the fake payment is in the payee's history: %+v", it)
		}
	}
	txs, _, err := w.WalletActivity(head)
	if err != nil {
		t.Fatal(err)
	}
	for _, tx := range txs {
		if tx.To == victim.Address {
			t.Fatalf("the fake payment is told: %+v", tx)
		}
	}
	// Nor does the fake's own history read its events as an account's
	if page, err := w.node.AccountHistory(HistoryQuery{Address: fake.Hex()}); err != nil {
		t.Fatal(err)
	} else {
		for _, it := range page.Transactions {
			if it.PQ != nil {
				t.Fatalf("the fake's events read as an account's: %+v", it.PQ)
			}
		}
	}
}

// looseTokenCode is a token that lets anyone move anyone's: called with
// transferFrom(from, to, amount) (any selector), it emits Transfer(from,
// to, amount) and returns true. An approved spender's pull looks the same.
func looseTokenCode() []byte {
	code := []byte{0x60, 0x44, 0x35, 0x60, 0x00, 0x52, 0x60, 0x24, 0x35, 0x60, 0x04, 0x35, 0x7f}
	code = append(code, topicTransfer.Bytes()...)
	return append(code, 0x60, 0x20, 0x60, 0x00, 0xa3, 0x60, 0x01, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xf3)
}

// transferFromData is transferFrom(from, to, amount)'s calldata.
func transferFromData(from, to util.Address, amount int64) []byte {
	d := append([]byte{}, selTransferFrom...)
	d = append(d, util.LeftPadBytes(from.Bytes(), 32)...)
	d = append(d, util.LeftPadBytes(to.Bytes(), 32)...)
	return append(d, util.LeftPadBytes(big.NewInt(amount).Bytes(), 32)...)
}

// runIntent has the account of keys run calls at nonce, signed as the
// wallet signs them, submitted by the funder through to (the account
// itself, or a contract of a relay service's that forwards the call).
func runIntent(t *testing.T, n *berlintest.Node, e pq.Deployment, account, to util.Address, nonce uint64, keys *pqKeys, calls []pq.Call) util.Hash {
	t.Helper()
	chain := big.NewInt(2110)
	in := &pq.Intent{
		Calls: calls, Nonce: new(big.Int).SetUint64(nonce), Deadline: big.NewInt(time.Now().Add(time.Hour).Unix()),
		CallsGas: big.NewInt(200_000), BaseGas: new(big.Int),
		MaxGasPrice: big.NewInt(2e9), MaxRefund: new(big.Int), RelayerFee: new(big.Int),
	}
	l, err := pq.ExecuteCalldataLen(in, true)
	if err != nil {
		t.Fatal(err)
	}
	in.BaseGas.SetUint64(pq.BaseGas(l, pq.PayeeOrigin))
	gas, err := pq.TotalGas(in.CallsGas.Uint64(), e.VerifyGasBound, in.BaseGas.Uint64(), 0, calls)
	if err != nil {
		t.Fatal(err)
	}
	if in.MaxRefund, err = pq.MaxRefund(in.MaxGasPrice, gas, nil); err != nil {
		t.Fatal(err)
	}
	pqSig, ecSig, err := keys.SignIntent(in, chain, account)
	if err != nil {
		t.Fatal(err)
	}
	exec, err := pq.PackExecute(in, pqSig, ecSig)
	if err != nil {
		t.Fatal(err)
	}
	_, rs := n.Mine(funderTx(t, n, pqFunder, &to, new(big.Int), gas+100_000, exec))
	if found, ok := executedIn(rs[0]); rs[0].Status != types.ReceiptStatusSuccessful || !found || !ok {
		t.Fatal("the intent didn't run")
	}
	return rs[0].TxHash
}

// forwarderCode is a contract's runtime that calls account with its own
// calldata, as a relay service's contract would, then, with then set,
// then.transferFrom(from, to, amount): a front-runner's wrapper that
// moves a spam token out of the account in the same transaction.
func forwarderCode(account util.Address, then *util.Address, from, to util.Address) []byte {
	// CALLDATACOPY(0, 0, size); CALL(gas, account, 0, 0, size, 0, 0); POP
	code := []byte{0x36, 0x60, 0x00, 0x60, 0x00, 0x37, 0x60, 0x00, 0x60, 0x00, 0x36, 0x60, 0x00, 0x60, 0x00, 0x73}
	code = append(append(code, account.Bytes()...), 0x5a, 0xf1, 0x50)
	if then == nil {
		return append(code, 0x00)
	}
	data := transferFromData(from, to, 100)
	// CODECOPY(0, off, len(data)); CALL(gas, then, 0, 0, len(data), 0, 0); POP; STOP; data
	const tail = 7 + 11 + 20 + 4
	off := len(code) + tail
	code = append(code, 0x60, byte(len(data)), 0x61, byte(off>>8), byte(off), 0x60, 0x00, 0x39)
	code = append(code, 0x60, 0x00, 0x60, 0x00, 0x60, byte(len(data)), 0x60, 0x00, 0x60, 0x00, 0x73)
	code = append(append(code, then.Bytes()...), 0x5a, 0xf1, 0x50, 0x00)
	return append(code, data...)
}

// TestPQUsedToken: a token a quantum-safe account used through an intent
// sent to it directly, as its gas key and relay services send them, is
// one it used: a spender's pull out of it shows, and what comes in of it
// isn't marked unverified; a token it never used stays screened (N4). One
// it used only through an intent another contract's call ran isn't: a
// front-runner that wraps the intent and has a spam token move "out of"
// the account in the same transaction doesn't get it past the screen,
// there or after (R2).
func TestPQUsedToken(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	account := util.HexToAddress(rec.Address)
	entry, err := w.pqEntry(&rec)
	if err != nil {
		t.Fatal(err)
	}
	used := deployCode(t, n, looseTokenCode())
	unused := deployCode(t, n, looseTokenCode())
	wrappedOnly := deployCode(t, n, looseTokenCode())
	spam := deployCode(t, n, looseTokenCode())
	lookalike := util.Address{0xb0, 0x01}
	if code := forwarderCode(account, &spam, account, lookalike); len(code) != 16+20+4+7+11+20+4+100 {
		t.Fatalf("the wrapper's code is %d bytes", len(code))
	}
	relay := deployCode(t, n, forwarderCode(account, nil, util.Address{}, util.Address{}))
	spammer := deployCode(t, n, forwarderCode(account, &spam, account, lookalike))

	// The account approves a solver, as far as the token is concerned:
	// here, moving 5 to bob, in an intent sent to it directly
	keys := keysOf(t, phraseSeed(ownerPhrase), pq.Branch(rec.Branch), rec.Index, rec.Generation)
	runIntent(t, n, entry, account, account, 0, keys, []pq.Call{{Target: used, Value: new(big.Int), Data: transferFromData(account, bob, 5)}})
	// Another of its tokens, only ever in an intent a contract ran
	runIntent(t, n, entry, account, relay, 1, keys, []pq.Call{{Target: wrappedOnly, Value: new(big.Int), Data: transferFromData(account, bob, 5)}})
	// A front-runner wraps an intent of its, and moves spam "out of" it
	wrappedHash := runIntent(t, n, entry, account, spammer, 2, keys, []pq.Call{{Target: used, Value: new(big.Int), Data: transferFromData(account, bob, 5)}})

	// The solver pulls from the account, and someone pays it, of each
	solver := util.Address{0x50, 0x1e}
	type moved struct{ pulled, paid string }
	moves := map[util.Address]*moved{}
	for _, token := range []util.Address{used, unused, wrappedOnly, spam} {
		m := &moved{}
		moves[token] = m
		for _, tc := range []struct {
			from, to util.Address
			hash     *string
		}{{account, solver, &m.pulled}, {solver, account, &m.paid}} {
			_, rs := n.Mine(funderTx(t, n, pqFunder, &token, new(big.Int), 100_000, transferFromData(tc.from, tc.to, 100)))
			if rs[0].Status != types.ReceiptStatusSuccessful {
				t.Fatal("the token transfer failed")
			}
			*tc.hash = rs[0].TxHash.Hex()
		}
	}

	// The index has followed the chain, as it does while the app runs
	catchUp(t, w.node.historyIndex())
	byHash := map[string]HistoryTx{}
	for _, it := range pqHistoryAll(t, w, v.ID, "") {
		byHash[it.Hash] = it
	}
	one := func(hash string) *HistoryToken {
		it, ok := byHash[hash]
		if !ok {
			return nil
		}
		if len(it.Tokens) != 1 {
			t.Fatalf("%s: tokens %+v", hash, it.Tokens)
		}
		return &it.Tokens[0]
	}
	if tk := one(moves[used].pulled); tk == nil || tk.Unverified || util.HexToAddress(tk.From) != account {
		t.Fatalf("a spender's pull out of the account, of a token it used: %+v", tk)
	}
	if tk := one(moves[used].paid); tk == nil || tk.Unverified {
		t.Fatalf("a token it used, paid to it: %+v", tk)
	}
	for name, token := range map[string]util.Address{"never used": unused, "used only wrapped": wrappedOnly, "a wrapper's spam": spam} {
		if tk := one(moves[token].pulled); tk != nil {
			t.Fatalf("a pull of a token %s shows: %+v", name, tk)
		}
		if tk := one(moves[token].paid); tk == nil || !tk.Unverified {
			t.Fatalf("a token %s, paid to it: %+v", name, tk)
		}
	}
	// In the wrapped transaction itself, the intent ran but the spam
	// Transfer isn't the account's
	it, ok := byHash[wrappedHash.Hex()]
	if !ok || it.PQ == nil || len(it.PQ.Executions) != 1 || !it.PQ.Executions[0].Success || it.PQ.Executions[0].Direct {
		t.Fatalf("the wrapped intent's item: %+v", it)
	}
	for _, tk := range it.Tokens {
		if util.HexToAddress(tk.Token) == spam {
			t.Fatalf("the wrapper's spam Transfer shows: %+v", tk)
		}
	}
	idx := w.node.historyIndex()
	if idx.usedToken(account, spam, knownAccounts(account)) || idx.usedToken(account, wrappedOnly, knownAccounts(account)) {
		t.Fatal("a token used only in a wrapped intent is indexed as used")
	}
	if !idx.usedToken(account, used, knownAccounts(account)) {
		t.Fatal("a token used in a direct intent isn't indexed as used")
	}
}

// TestPQUsedTokenSnapSync (R65): blocks indexed while the head is behind
// them, as a snap sync has it (its head still the genesis block, whose
// state holds no account), can't tell the account for genuine: its token
// isn't counted as used, nor is it taken for not genuine; each such block
// is marked, left while the head is still behind it, and indexed again
// once the head's state is past it, the token counted then.
func TestPQUsedTokenSnapSync(t *testing.T) {
	w, n, _, rec := deployedPQ(t)
	account := util.HexToAddress(rec.Address)
	entry, err := w.pqEntry(&rec)
	if err != nil {
		t.Fatal(err)
	}
	used := deployCode(t, n, looseTokenCode())
	keys := keysOf(t, phraseSeed(ownerPhrase), pq.Branch(rec.Branch), rec.Index, rec.Generation)
	runIntent(t, n, entry, account, account, 0, keys, []pq.Call{{Target: used, Value: new(big.Int), Data: transferFromData(account, bob, 5)}})
	rc := n.Head().NumberU64() // the intent's block

	genesis := n.BC.Genesis()
	accountCheckHead = func(*validation.BlockChain) *types.Block { return genesis }
	t.Cleanup(func() { accountCheckHead = func(bc *validation.BlockChain) *types.Block { return bc.CurrentBlock() } })
	idx := w.node.historyIndex()
	catchUp(t, idx)
	marked := func() bool { ok, _ := idx.db.Has(histBareKey(rc)); return ok }
	if !marked() {
		t.Fatal("the intent's block isn't marked")
	}
	if idx.usedToken(account, used, knownAccounts(account)) {
		t.Fatal("used, though the index couldn't tell the account for genuine")
	}
	// The head still behind: left as it is
	if _, err := idx.step(); err != nil {
		t.Fatal(err)
	}
	if !marked() {
		t.Fatal("the mark went with the head still behind")
	}

	// The sync done
	accountCheckHead = func(bc *validation.BlockChain) *types.Block { return bc.CurrentBlock() }
	if _, err := idx.step(); err != nil {
		t.Fatal(err)
	}
	if marked() {
		t.Fatal("still marked once the head is past it")
	}
	if !idx.usedToken(account, used, knownAccounts(account)) {
		t.Fatal("the token isn't counted as used once the block is indexed again")
	}
}

// TestPQUnsureRepairGivesUp (I1): a block whose account can't be told for
// genuine though the head's state is past it (that state damaged, missing
// the account's nodes) stays marked, and repair looks at it again only
// until historyRepairWait has passed; then it's left alone until the app
// runs again, which indexes it once the state is whole.
func TestPQUnsureRepairGivesUp(t *testing.T) {
	w, n, _, rec := deployedPQ(t)
	account := util.HexToAddress(rec.Address)
	entry, err := w.pqEntry(&rec)
	if err != nil {
		t.Fatal(err)
	}
	used := deployCode(t, n, looseTokenCode())
	keys := keysOf(t, phraseSeed(ownerPhrase), pq.Branch(rec.Branch), rec.Index, rec.Generation)
	runIntent(t, n, entry, account, account, 0, keys, []pq.Call{{Target: used, Value: new(big.Int), Data: transferFromData(account, bob, 5)}})
	rc := n.Head().NumberU64()

	// The head's state with its root alone: every account read fails
	accountCheckState = func(bc *validation.BlockChain, root util.Hash) (*state.StateDB, error) {
		blob, err := bc.StateCache().TrieDB().Node(root)
		if err != nil {
			return nil, err
		}
		db := rawdb.NewMemoryDatabase()
		if err := db.Put(root[:], blob); err != nil {
			return nil, err
		}
		return state.New(root, state.NewDatabase(db), nil)
	}
	whole := func(bc *validation.BlockChain, root util.Hash) (*state.StateDB, error) { return bc.StateAt(root) }
	t.Cleanup(func() { accountCheckState = whole })
	now := time.Unix(1_000_000, 0)
	wait, clock := historyRepairWait, historyNow
	historyRepairWait, historyNow = time.Hour, func() time.Time { return now }
	t.Cleanup(func() { historyRepairWait, historyNow = wait, clock })

	idx := w.node.historyIndex()
	catchUp(t, idx)
	marked := func() bool { ok, _ := idx.db.Has(histBareKey(rc)); return ok }
	if !marked() {
		t.Fatal("the intent's block isn't marked")
	}
	if _, err := idx.step(); err != nil {
		t.Fatal(err)
	}
	if look, ok := idx.repairLooks[rc]; !marked() || !ok || look.gaveUp {
		t.Fatalf("looked at again: marked %v, look %+v", marked(), look)
	}
	now = now.Add(time.Hour)
	if _, err := idx.step(); err != nil {
		t.Fatal(err)
	}
	if !marked() || !idx.repairLooks[rc].gaveUp {
		t.Fatalf("not given up on: %+v", idx.repairLooks[rc])
	}
	// Whole again, it's left alone in this run
	accountCheckState = whole
	if _, err := idx.step(); err != nil {
		t.Fatal(err)
	}
	if !marked() {
		t.Fatal("indexed again in the run that gave up on it")
	}
	// The next run
	idx.repairLooks = nil
	if _, err := idx.step(); err != nil {
		t.Fatal(err)
	}
	if marked() {
		t.Fatal("still marked once the state is whole, in the next run")
	}
	if !idx.usedToken(account, used, knownAccounts(account)) {
		t.Fatal("the token isn't counted as used once the block is indexed again")
	}
}

// TestPQAccountCheckFreshStateAfterError: a state read error sticks to the
// StateDB, so the next block of a repair pass reads a fresh one instead of
// being left unsure by an earlier block's damage.
func TestPQAccountCheckFreshStateAfterError(t *testing.T) {
	_, n, _, rec := deployedPQ(t)
	root := n.Head().Root()
	blob, err := n.Prl.BlockChain().StateCache().TrieDB().Node(root)
	if err != nil {
		t.Fatal(err)
	}
	db := rawdb.NewMemoryDatabase()
	if err := db.Put(root[:], blob); err != nil {
		t.Fatal(err)
	}
	st, err := state.New(root, state.NewDatabase(db), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.GetCodeHash(util.HexToAddress(rec.Address)) // its node is missing: the error sticks
	if st.Error() == nil {
		t.Fatal("no read error to start from")
	}
	c := &pqAccountCheck{st: st, opened: true, seen: map[util.Address]bool{}}
	c.forBlock(1)
	if c.st != nil || c.opened {
		t.Fatal("the errored state is kept for the next block")
	}
	good, err := n.Prl.BlockChain().StateAt(root)
	if err != nil {
		t.Fatal(err)
	}
	c = &pqAccountCheck{st: good, opened: true, seen: map[util.Address]bool{}}
	c.forBlock(2)
	if c.st != good || !c.opened {
		t.Fatal("a sound state is read again")
	}
}
