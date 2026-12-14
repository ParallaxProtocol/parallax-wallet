// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"fmt"
	"testing"
)

func TestCancelsKept(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	if len(w.cancels()) != 0 {
		t.Fatal("cancels before any")
	}
	if err := w.markCancel("0xABCDEF"); err != nil {
		t.Fatal(err)
	}
	if err := w.markCancel("0xabcdef"); err != nil {
		t.Fatal(err)
	}
	set := w.cancels()
	if len(set) != 1 || !set["0xabcdef"] {
		t.Fatalf("cancels = %v", set)
	}
	view := AddressView{
		Pending:     []TxView{{Hash: "0xABCDEF"}, {Hash: "0x01"}},
		HistoryPage: HistoryPage{Transactions: []HistoryTx{{Hash: "0xabcdef"}, {Hash: ""}, {Hash: "0x02"}}},
	}
	flagCancels(set, &view)
	if !view.Pending[0].Cancel || view.Pending[1].Cancel || !view.Transactions[0].Cancel || view.Transactions[1].Cancel || view.Transactions[2].Cancel {
		t.Fatalf("flagged %+v", view)
	}
	// Bounded: the oldest go
	for i := range maxCancels {
		if err := w.markCancel(fmt.Sprintf("0x%x", i+1000)); err != nil {
			t.Fatal(err)
		}
	}
	if set := w.cancels(); len(set) != maxCancels || set["0xabcdef"] {
		t.Fatalf("kept %d, the oldest still there: %v", len(set), set["0xabcdef"])
	}
	// Locked, a cancel can't be recorded, so it must not go out
	w.Lock()
	if err := w.markCancel("0x99"); !errors.Is(err, ErrLocked) {
		t.Fatalf("markCancel while locked = %v", err)
	}
}
