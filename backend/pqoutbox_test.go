// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

var exchangeAddr = util.HexToAddress("0x00000000000000000000000000000000000ec4a9")

// TestPQOutbox: a payment marked for an exchange goes to a new outbox with
// the amount and its transfer's gas; once that's in, the outbox pays the
// exchange exactly the amount with a plain transaction, and is done. The
// payment shows as the exchange's (§8.10).
func TestPQOutbox(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	q, err := w.PQQuoteTo(v.ID, exchangeAddr.Hex(), lax(1, 1).String(), true)
	if err != nil {
		t.Fatal(err)
	}
	if q.ForwardFeeWei == "" || q.Exchange != "" {
		t.Fatalf("quote: %+v", q)
	}
	if _, err := w.PQSendTo(v.ID, exchangeAddr.Hex(), lax(1, 1).String(), true, testPassword); err != nil {
		t.Fatal(err)
	}
	recs, _ := w.pqAccounts()
	if len(recs[0].Outboxes) != 1 {
		t.Fatalf("outboxes: %+v", recs[0].Outboxes)
	}
	o := recs[0].Outboxes[0]
	seed := phraseSeed(ownerPhrase)
	p, _ := pq.OutboxPath(2110, rec.Index, 0)
	k, _ := pq.DeriveECDSA(seed, p)
	if util.HexToAddress(o.Address) != crypto.PubkeyToAddress(k.PublicKey) || util.HexToAddress(o.Exchange) != exchangeAddr || o.Amount != lax(1, 1).String() {
		t.Fatalf("outbox %+v", o)
	}
	// Shown as the exchange's payment
	intents, _ := intentsOf(t, w, v.ID)
	if len(intents) != 1 || len(intents[0].Calls) != 1 || !intents[0].Calls[0].Exchange || util.HexToAddress(intents[0].Calls[0].To) != exchangeAddr {
		t.Fatalf("intents: %+v", intents)
	}
	minePool(t, n)
	if bal := balanceOf(t, n, o.Address); bal.Cmp(lax(1, 1)) <= 0 {
		t.Fatalf("the outbox got %s", bal)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	txs := poolTxs(n)
	if len(txs) != 1 || *txs[0].To() != exchangeAddr || txs[0].Value().Cmp(lax(1, 1)) != 0 || len(txs[0].Data()) != 0 {
		t.Fatalf("the forward: %+v", txs)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	recs, _ = w.pqAccounts()
	if !recs[0].Outboxes[0].Done || balanceOf(t, n, exchangeAddr.Hex()).Cmp(lax(1, 1)) != 0 {
		t.Fatalf("done %v, the exchange has %s", recs[0].Outboxes[0].Done, balanceOf(t, n, exchangeAddr.Hex()))
	}
	// Nothing more to send
	if err := w.PQRefresh(testPassword); err != nil || len(poolTxs(n)) != 0 {
		t.Fatalf("sent again: %v, %d", err, len(poolTxs(n)))
	}
}

// TestOutboxSignsOnlyItsExchange: an outbox's key signs a payment to its
// exchange only; one restore found with no exchange, only back to its
// account.
func TestOutboxSignsOnlyItsExchange(t *testing.T) {
	key, _ := crypto.GenerateKey()
	a := &pqAccount{Address: util.Address{0xac}.Hex()}
	o := &pqOutbox{Exchange: exchangeAddr.Hex(), Amount: "5"}
	chain := big.NewInt(2110)
	if _, err := signOutbox(o, a, key, types.NewTransaction(0, util.Address{0xee}, big.NewInt(5), 21_000, big.NewInt(1), nil), chain); !errors.Is(err, ErrBackgroundRefused) {
		t.Fatalf("to another address: %v", err)
	}
	if _, err := signOutbox(o, a, key, types.NewTransaction(0, exchangeAddr, big.NewInt(5), 60_000, big.NewInt(1), []byte{1}), chain); !errors.Is(err, ErrBackgroundRefused) {
		t.Fatalf("with data: %v", err)
	}
	if _, err := signOutbox(o, a, key, types.NewTransaction(0, exchangeAddr, big.NewInt(5), 21_000, big.NewInt(1), nil), chain); err != nil {
		t.Fatal(err)
	}
	back := &pqOutbox{Amount: "0"}
	if _, err := signOutbox(back, a, key, types.NewTransaction(0, exchangeAddr, big.NewInt(5), 21_000, big.NewInt(1), nil), chain); !errors.Is(err, ErrBackgroundRefused) {
		t.Fatalf("a found outbox to an exchange: %v", err)
	}
	if _, err := signOutbox(back, a, key, types.NewTransaction(0, util.Address{0xac}, big.NewInt(5), 21_000, big.NewInt(1), nil), chain); err != nil {
		t.Fatalf("a found outbox back to its account: %v", err)
	}

	// What an outbox sends: the amount once it holds it, less only if gas rose past what it kept
	price := big.NewInt(1)
	if _, _, ok := outboxPayment(o, a, big.NewInt(4), price); ok {
		t.Fatal("paid on before the account's payment was in")
	}
	to, v, ok := outboxPayment(&pqOutbox{Exchange: exchangeAddr.Hex(), Amount: "100"}, a, big.NewInt(100+2*forwardGas), price)
	if !ok || to != exchangeAddr || v.Int64() != 100 {
		t.Fatalf("%v %v %v", to, v, ok)
	}
	// Funded at price 1, the price now 3: the exchange gets all there is after the gas
	funded := int64(100_000 + 2*forwardGas)
	if _, v, ok = outboxPayment(&pqOutbox{Exchange: exchangeAddr.Hex(), Amount: "100000"}, a, big.NewInt(funded), big.NewInt(3)); !ok || v.Int64() != funded-3*forwardGas {
		t.Fatalf("gas rose: %v %v", v, ok)
	}
}

// TestPQOutboxRestored: restore finds an outbox still holding LAX and
// sends it back to its account.
func TestPQOutboxRestored(t *testing.T) {
	w, n, entries := restoreChain(t)
	seed := phraseSeed(ownerPhrase)
	acc := deployAt(t, n, entries[0], keysOf(t, seed, pq.Own, 0, 0), lax(1, 1))
	p, _ := pq.OutboxPath(2110, 0, 2)
	k, _ := pq.DeriveECDSA(seed, p)
	fund(t, n, crypto.PubkeyToAddress(k.PublicKey).Hex(), lax(1, 2))
	if _, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase}, testPassword); err != nil {
		t.Fatal(err)
	}
	recs, _ := w.pqAccounts()
	if len(recs[0].Outboxes) != 3 || recs[0].Outboxes[2].Done || !recs[0].Outboxes[0].Done {
		t.Fatalf("outboxes: %+v", recs[0].Outboxes)
	}
	before := balanceOf(t, n, acc.Hex())
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if got := new(big.Int).Sub(balanceOf(t, n, acc.Hex()), before); got.Cmp(lax(49, 100)) < 0 {
		t.Fatalf("returned %s", got)
	}
}

// TestPQOutboxWhileLocked: with deposits moving while locked, an outbox
// pays its exchange with the wallet locked, and is marked done once it
// unlocks again.
func TestPQOutboxWhileLocked(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if err := w.PQSetBackground(v.ID, true, testPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQSendTo(v.ID, exchangeAddr.Hex(), lax(1, 1).String(), true, testPassword); err != nil {
		t.Fatal(err)
	}
	if err := w.refreshBackground(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	w.Lock()
	w.backgroundTick(context.Background())
	txs := poolTxs(n)
	if len(txs) != 1 || *txs[0].To() != exchangeAddr || txs[0].Value().Cmp(lax(1, 1)) != 0 {
		t.Fatalf("the forward while locked: %+v", txs)
	}
	minePool(t, n)
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	recs, _ := w.pqAccounts()
	if !recs[0].Outboxes[0].Done || len(poolTxs(n)) != 0 {
		t.Fatalf("done %v, %d sent again", recs[0].Outboxes[0].Done, len(poolTxs(n)))
	}
}
