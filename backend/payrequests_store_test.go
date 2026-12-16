// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"testing"
	"time"
)

const (
	reqTo    = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	reqPayer = "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359"
	reqOther = "0xdbF03B407c01E7cD3CBea99509d93f8DDDC8C6FB"
)

func testRequest() PayRequest {
	return PayRequest{ID: "r1", To: reqTo, AmountWei: "1000", Created: 10_000, Exp: 20_000}
}

func TestTransfersTo(t *testing.T) {
	direct := HistoryTx{Hash: "0xa", Kind: "transfer", From: reqPayer, To: reqTo, ValueWei: "1000", Block: 5, Timestamp: 11_000}
	if got := transfersTo(direct, reqTo); len(got) != 1 || got[0].from != reqPayer || got[0].valueWei != "1000" {
		t.Fatalf("direct: %+v", got)
	}
	failed := direct
	failed.Failed = true
	if got := transfersTo(failed, reqTo); len(got) != 0 {
		t.Fatalf("a failed transfer paid: %+v", got)
	}
	// A quantum-safe payer's execute: the relayer sends the transaction,
	// the account pays from inside it (§9.1)
	internal := HistoryTx{Hash: "0xb", Kind: "call", From: reqOther, To: reqPayer, ValueWei: "0",
		Paid: []HistoryReceived{{From: reqPayer, ValueWei: "1000"}}}
	if got := transfersTo(internal, reqTo); len(got) != 1 || got[0].from != reqPayer {
		t.Fatalf("internal: %+v", got)
	}
	// Paid into a quantum-safe account: its Received event names the sender
	received := HistoryTx{Hash: "0xc", Kind: "call", From: reqOther, To: reqTo,
		PQ: &HistoryPQ{Received: []HistoryReceived{{From: reqPayer, ValueWei: "1000"}}}}
	if got := transfersTo(received, reqTo); len(got) != 1 || got[0].from != reqPayer {
		t.Fatalf("received: %+v", got)
	}
	// Sent by the account itself, to another: nothing reached it
	out := HistoryTx{Hash: "0xd", Kind: "transfer", From: reqTo, To: reqOther, ValueWei: "1000"}
	if got := transfersTo(out, reqTo); len(got) != 0 {
		t.Fatalf("outgoing: %+v", got)
	}
}

func TestMatchesFor(t *testing.T) {
	r := testRequest()
	now := time.Unix(15_000, 0)
	found := []payTransfer{
		{tx: "0x01", from: reqPayer, valueWei: "1000", block: 1, timestamp: 9_500},           // early slack: in
		{tx: "0x02", from: reqPayer, valueWei: "1000", block: 2, timestamp: 9_000},           // too early
		{tx: "0x03", from: reqPayer, valueWei: "999", block: 3, timestamp: 12_000},           // wrong amount
		{tx: "0x04", from: reqOther, valueWei: "1000", block: 4, timestamp: 20_000 + 86_400}, // last second of the window
		{tx: "0x05", from: reqOther, valueWei: "1000", block: 5, timestamp: 20_000 + 86_401}, // late
		{tx: "0x06", from: reqOther, valueWei: "1000", pending: true},
		{tx: "0x07", from: reqOther, valueWei: "1000", block: 7, timestamp: 12_000}, // rejected below
		{tx: "0x08", from: reqOther, valueWei: "1000", block: 8, timestamp: 12_000}, // another request's
	}
	r.Rejected = []string{"0x07"}
	claimed := map[string]string{"0x08": "other"}
	got := map[string]string{}
	for _, m := range matchesFor(r, found, claimed, now) {
		got[m.Tx] = m.Kind
	}
	want := map[string]string{
		"0x01": PayMatchPossible,
		"0x04": PayMatchPossible,
		"0x05": PayMatchLate,
		"0x06": PayMatchPending,
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}
	// Past the last day a payment may land, the pool is no longer looked at
	if ms := matchesFor(r, found[5:6], nil, time.Unix(20_000+86_400, 0)); len(ms) != 0 {
		t.Fatalf("pool match after the window: %+v", ms)
	}
}

func TestPayRequestState(t *testing.T) {
	r := testRequest()
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	if v := payRequestState(r, nil, 0, 6, at(15_000), false); v.State != PayStateOpen {
		t.Fatalf("open: %s", v.State)
	}
	if v := payRequestState(r, nil, 0, 6, at(20_000), false); v.State != PayStateExpired {
		t.Fatalf("expired: %s", v.State)
	}
	pend := []PayMatch{{Tx: "0x6", Kind: PayMatchPending}}
	if v := payRequestState(r, pend, 0, 6, at(15_000), false); v.State != PayStatePaying || len(v.Candidates) != 1 {
		t.Fatalf("paying: %+v", v)
	}
	paid := r
	paid.Paid = &PayMatch{Tx: "0x1", Block: 100}
	dup := []PayMatch{{Tx: "0x1", Kind: PayMatchPossible}, {Tx: "0x9", Kind: PayMatchPossible}}
	v := payRequestState(paid, dup, 104, 6, at(15_000), false)
	if v.State != PayStatePaid || v.Confirmations != 5 || len(v.Duplicates) != 1 || v.Duplicates[0].Tx != "0x9" || len(v.Candidates) != 0 {
		t.Fatalf("paid: %+v", v)
	}
	if v := payRequestState(paid, nil, 105, 6, at(15_000), false); v.State != PayStateSettled {
		t.Fatalf("settled: %s", v.State)
	}
	cancelled := r
	cancelled.Cancelled = true
	if v := payRequestState(cancelled, pend, 0, 6, at(15_000), false); v.State != PayStateCancelled || len(v.Candidates) != 0 {
		t.Fatalf("cancelled: %+v", v)
	}
}

// Requests are kept sealed, read back with the node off (unchecked), and
// cancelled and removed as their state allows.
func TestPayRequestStore(t *testing.T) {
	w, _ := newTestWallet(t)
	acc, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	a, err := w.CreatePayRequest(PayURIRequest{Account: acc.Address, AmountWei: "1000", ExpiresIn: 3600, Memo: "rent"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := w.CreatePayRequest(PayURIRequest{Account: acc.Address, AmountWei: "2000", ExpiresIn: 3600})
	if err != nil {
		t.Fatal(err)
	}
	list, err := w.PayRequests(acc.Address)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].State != PayStateOpen || !list[0].Unchecked {
		t.Fatalf("list %+v", list)
	}
	if other, _ := w.PayRequests(reqOther); len(other) != 0 {
		t.Fatalf("another account's: %+v", other)
	}

	// An open request can't be removed, only cancelled first
	if err := w.RemovePayRequest(a.ID); !errors.Is(err, ErrPayRequestOpenOnly) {
		t.Fatalf("remove open: %v", err)
	}
	if err := w.CancelPayRequest(a.ID); err != nil {
		t.Fatal(err)
	}
	if err := w.CancelPayRequest(a.ID); !errors.Is(err, ErrPayRequestClosed) {
		t.Fatalf("cancel twice: %v", err)
	}
	if err := w.RemovePayRequest(a.ID); err != nil {
		t.Fatal(err)
	}
	if err := w.CancelPayRequest("nope"); !errors.Is(err, ErrPayRequestUnknown) {
		t.Fatalf("unknown: %v", err)
	}
	// Confirming a payment the chain doesn't show is refused
	if err := w.ConfirmPayRequestPayment(b.ID, "0x01"); !errors.Is(err, ErrPayRequestNoMatch) {
		t.Fatalf("confirm unseen: %v", err)
	}
	if err := w.RejectPayRequestPayment(b.ID, "0xAB"); err != nil {
		t.Fatal(err)
	}
	list, _ = w.PayRequests("")
	if len(list) != 1 || list[0].ID != b.ID || len(list[0].Rejected) != 1 || list[0].Rejected[0] != "0xab" {
		t.Fatalf("after: %+v", list)
	}

	w.Lock()
	if _, err := w.PayRequests(""); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked: %v", err)
	}
}

// Requests to the wallet's accounts: listed newest first, expired marked,
// dismissed unanswered, and a muted requester's unanswered ones dropped.
func TestIncomingRequests(t *testing.T) {
	w, _ := newTestWallet(t)
	acc, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	now := uint64(time.Now().Unix())
	in := func(id, to string, exp uint64, received int64) IncomingRequest {
		return IncomingRequest{ID: id, Chain: 2110, To: to, Payer: acc.Address, AmountWei: "1000",
			Created: now - 60, Exp: exp, Sender: "7e7e9c42a91bfef19fa929e5fda1b72e0ebc1a4c1141673e2794234d86addf4e",
			Received: received, State: PayInNew}
	}
	w.pendMu.Lock()
	f, _ := w.loadPayRequests()
	f.Incoming = []IncomingRequest{
		in("4f3c2b1a0e9d8c7b6a5f4e3d2c1b0a01", reqTo, now+3600, 1),
		in("4f3c2b1a0e9d8c7b6a5f4e3d2c1b0a02", reqTo, now-1, 2),
		in("4f3c2b1a0e9d8c7b6a5f4e3d2c1b0a03", reqOther, now+3600, 3),
	}
	if err := w.savePayRequests(f); err != nil {
		t.Fatal(err)
	}
	w.pendMu.Unlock()

	list, err := w.PayIncoming()
	if err != nil || len(list) != 3 {
		t.Fatalf("list %+v %v", list, err)
	}
	if list[0].To != reqOther || list[1].State != PayInExpired || list[2].State != PayInNew {
		t.Fatalf("order or states: %+v", list)
	}
	// Send reads it back as the request it is, its requester's inbox named
	u, err := w.ParsePayURI(list[2].URI)
	if err != nil || u.Address != reqTo || u.AmountWei != "1000" || !u.Request || u.Inbox == "" {
		t.Fatalf("uri %q: %+v %v", list[2].URI, u, err)
	}

	if err := w.DismissPayRequest(list[2].ID, list[2].Sender); err != nil {
		t.Fatal(err)
	}
	if err := w.DismissPayRequest(list[2].ID, list[2].Sender); !errors.Is(err, ErrPayRequestClosed) {
		t.Fatalf("dismiss twice: %v", err)
	}
	if err := w.MutePaySender(acc.Address, reqOther); err != nil {
		t.Fatal(err)
	}
	list, _ = w.PayIncoming()
	if len(list) != 2 || list[0].State != PayInExpired || list[1].State != PayInDismissed {
		t.Fatalf("after: %+v", list)
	}
}

// The Payments badge: requests to answer, and the wallet's own paid since
// last seen; seeing them clears the latter.
func TestPayAttention(t *testing.T) {
	w, _ := newTestWallet(t)
	acc, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	now := uint64(time.Now().Unix())
	w.pendMu.Lock()
	f, _ := w.loadPayRequests()
	f.Incoming = []IncomingRequest{
		{ID: "a", To: reqTo, Payer: acc.Address, Exp: now + 60, State: PayInNew},
		{ID: "b", To: reqTo, Payer: acc.Address, Exp: now - 1, State: PayInNew}, // expired
		{ID: "c", To: reqTo, Payer: acc.Address, Exp: now + 60, State: PayInDeclined},
	}
	f.Outgoing = []PayRequest{
		{ID: "x", To: acc.Address, Paid: &PayMatch{Tx: "0x1"}},
		{ID: "y", To: acc.Address, Paid: &PayMatch{Tx: "0x2"}, PaidSeen: true},
		{ID: "z", To: acc.Address},
	}
	if err := w.savePayRequests(f); err != nil {
		t.Fatal(err)
	}
	w.pendMu.Unlock()
	a, err := w.PayRequestsAttention()
	if err != nil || a.Incoming != 1 || a.Fulfilled != 1 {
		t.Fatalf("attention %+v %v", a, err)
	}
	if err := w.SeePayRequests(nil); err != nil {
		t.Fatal(err)
	}
	if a, _ := w.PayRequestsAttention(); a.Fulfilled != 0 || a.Incoming != 1 {
		t.Fatalf("after seen %+v", a)
	}
}
