// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/payreq"
)

func TestCreatePayURI(t *testing.T) {
	w, _ := newTestWallet(t)
	acc, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	before := time.Now()
	v, err := w.makePayURI(PayURIRequest{
		Account:   strings.ToLower(acc.Address),
		AmountWei: "1500000000000000000",
		ExpiresIn: 86400,
		Memo:      "  Dinner\nsplit ‮ ",
	})
	if err != nil {
		t.Fatalf("CreatePayURI: %v", err)
	}
	if v.Address != acc.Address || v.AmountWei != "1500000000000000000" || !v.Request || v.Expired {
		t.Fatalf("view %+v", v)
	}
	if v.Memo != "Dinner split" {
		t.Fatalf("memo %q not made safe", v.Memo)
	}
	if exp := before.Add(24 * time.Hour).Unix(); int64(v.Exp) < exp || int64(v.Exp) > exp+5 {
		t.Fatalf("exp %d, want about %d", v.Exp, exp)
	}
	if len(v.ID) != 32 || v.Inbox != "" || v.Verification != PayVerifyNone {
		t.Fatalf("id %q inbox %q verification %q", v.ID, v.Inbox, v.Verification)
	}

	// What it made reads back the same, on the same network
	back, err := w.ParsePayURI(v.URI)
	if err != nil {
		t.Fatalf("ParsePayURI(%s): %v", v.URI, err)
	}
	if back.URI != v.URI || back.ID != v.ID || back.Exp != v.Exp || back.Memo != v.Memo {
		t.Fatalf("read back %+v, made %+v", back, v)
	}
	// A second is a new request
	again, _ := w.makePayURI(PayURIRequest{Account: acc.Address, AmountWei: "1", ExpiresIn: 3600})
	if again.ID == v.ID {
		t.Fatal("two requests share an id")
	}
}

func TestCreatePayURIRefuses(t *testing.T) {
	w, _ := newTestWallet(t)
	acc, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	ok := PayURIRequest{Account: acc.Address, AmountWei: "1", ExpiresIn: 3600}
	for name, c := range map[string]struct {
		mod  func(*PayURIRequest)
		want error
	}{
		"other address":  {func(r *PayURIRequest) { r.Account = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed" }, ErrUnknownAccount},
		"zero amount":    {func(r *PayURIRequest) { r.AmountWei = "0" }, ErrBadAmount},
		"not a number":   {func(r *PayURIRequest) { r.AmountWei = "1.5" }, ErrBadAmount},
		"over supply":    {func(r *PayURIRequest) { r.AmountWei = "21000000000000000000000001" }, ErrBadAmount},
		"too short":      {func(r *PayURIRequest) { r.ExpiresIn = 299 }, ErrPayRequestExpiry},
		"too long":       {func(r *PayURIRequest) { r.ExpiresIn = 604801 }, ErrPayRequestExpiry},
		"overflows":      {func(r *PayURIRequest) { r.ExpiresIn = 1 << 62 }, ErrPayRequestExpiry},
		"memo too long":  {func(r *PayURIRequest) { r.Memo = strings.Repeat("é", 281) }, payreq.ErrMemo},
		"longest expiry": {func(r *PayURIRequest) { r.ExpiresIn = 604800 }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := ok
			c.mod(&r)
			if _, err := w.makePayURI(r); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}

	w.Lock()
	if _, err := w.makePayURI(ok); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked: err = %v", err)
	}
}

func TestParsePayURI(t *testing.T) {
	w, _ := newTestWallet(t)
	const addr = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	// Expired: read, and marked so
	v, err := w.ParsePayURI("parallax:" + addr + "?amount=2&exp=1000&id=4f3c2b1a0e9d8c7b6a5f4e3d2c1b0a99&memo=%E2%80%AEhi")
	if err != nil {
		t.Fatal(err)
	}
	if !v.Expired || !v.Request || v.Memo != "hi" || v.AmountWei != "2000000000000000000" {
		t.Fatalf("%+v", v)
	}
	// An inbox this wallet hasn't checked is unverified, never verified
	v, err = w.ParsePayURI("parallax:" + addr + "?amount=2&exp=1000&id=4f3c2b1a0e9d8c7b6a5f4e3d2c1b0a99" +
		"&p=7e7e9c42a91bfef19fa929e5fda1b72e0ebc1a4c1141673e2794234d86addf4e")
	if err != nil || v.Verification != PayVerifyUnverified {
		t.Fatalf("verification %q, err %v", v.Verification, err)
	}
	// A plain address is no request
	v, err = w.ParsePayURI("parallax:" + addr)
	if err != nil || v.Request || v.AmountWei != "" || v.Exp != 0 {
		t.Fatalf("%+v %v", v, err)
	}
	if _, err := w.ParsePayURI("parallax:" + addr + "@2111"); !errors.Is(err, payreq.ErrChain) {
		t.Fatalf("other chain: %v", err)
	}
	if code := ErrorCode(payreq.ErrChain); code != "payreq.err.chain" {
		t.Fatalf("code %q", code)
	}
}
