// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/payreq"
	"github.com/ParallaxProtocol/parallax-wallet/backend/payreq/relaytest"
)

// eventually polls cond until it holds, or fails the test.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Two wallets, one relay: each opens its account's inbox and announces it;
// a request goes from one to the other's inbox, checked as it arrives
// (§7.3); the payer declines it and the requester hears; a second request
// is cancelled and leaves the payer's inbox.
func TestPayRequestOverNostr(t *testing.T) {
	relay := relaytest.New(t)
	payRelaysForTests = []string{relay.URL}
	t.Cleanup(func() { payRelaysForTests = nil })
	dial := func(string) payreq.DialFunc { return relay.Dial }

	alice, _ := newTestWallet(t)
	bob, _ := newTestWallet(t)
	accA, err := alice.Create("Alice", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	accB, err := bob.Create("Bob", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan PayEvent, 16)
	for _, w := range []*Wallet{alice, bob} {
		w.SetPayDeps(PayDeps{Dial: dial, LookupDial: dial, Changed: func(e PayEvent) { events <- e }})
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		alice.stopPools()
		bob.stopPools()
	})

	// Without the requester's inbox open, a request can't go to an inbox
	if _, err := alice.CreatePayRequest(PayURIRequest{Account: accA.Address, AmountWei: "1000", ExpiresIn: 3600, Payer: accB.Address}); err != ErrPayOwnInbox {
		t.Fatalf("no own inbox: %v", err)
	}
	for _, x := range []struct {
		w  *Wallet
		id string
	}{{alice, accA.ID}, {bob, accB.ID}} {
		if _, err := x.w.OpenInbox(x.id, testPassword); err != nil {
			t.Fatal(err)
		}
		x.w.payPass(ctx)
	}
	if n := len(relay.Events()); n != 2 {
		t.Fatalf("%d announcements on the relay, want 2", n)
	}
	if v, _ := bob.InboxStatus(accB.ID); v.Published == 0 {
		t.Fatal("announcement not noted as published")
	}

	// The link names the requester's inbox and relay now (§4.5)
	req, err := alice.CreatePayRequest(PayURIRequest{
		Account: accA.Address, AmountWei: "1000", ExpiresIn: 3600, Memo: "lunch", Payer: accB.Address,
	})
	if err != nil {
		t.Fatal(err)
	}
	u, err := payreq.Parse(req.URI, payreq.MainnetChainID)
	if err != nil || u.Inbox == "" || len(u.Relays) != 1 {
		t.Fatalf("uri %s: %+v %v", req.URI, u, err)
	}
	alice.payPass(ctx) // the outbox: mined, wrapped, published

	var in []IncomingView
	eventually(t, "the request reaches the payer", func() bool {
		in, _ = bob.PayIncoming()
		return len(in) == 1
	})
	got := in[0]
	if got.ID != req.ID || got.To != accA.Address || got.Payer != accB.Address || got.AmountWei != "1000" || got.Memo != "lunch" || got.State != PayInNew {
		t.Fatalf("incoming %+v", got)
	}
	// Send reads it as a request delivered here: verified, and payable as one
	pv, err := bob.ParsePayURI(got.URI)
	if err != nil || !pv.Incoming || pv.Verification != PayVerifyVerified {
		t.Fatalf("payer's view of it: %+v %v", pv, err)
	}

	// Declined: the requester hears, from the inbox it was sent to only
	if err := bob.DeclinePayRequest(got.ID, got.Sender); err != nil {
		t.Fatal(err)
	}
	bob.payPass(ctx)
	eventually(t, "the requester hears the decline", func() bool {
		list, _ := alice.PayRequests(accA.Address)
		return len(list) == 1 && list[0].State == PayStateDeclined
	})

	// Cancelled: it leaves the payer's inbox
	second, err := alice.CreatePayRequest(PayURIRequest{
		Account: accA.Address, AmountWei: "2000", ExpiresIn: 3600, Payer: accB.Address,
	})
	if err != nil {
		t.Fatal(err)
	}
	alice.payPass(ctx)
	eventually(t, "the second request arrives", func() bool {
		in, _ = bob.PayIncoming()
		return len(in) == 2
	})
	if err := alice.CancelPayRequest(second.ID); err != nil {
		t.Fatal(err)
	}
	alice.payPass(ctx)
	eventually(t, "the cancel reaches the payer", func() bool {
		in, _ = bob.PayIncoming()
		for _, r := range in {
			if r.ID == second.ID {
				return r.State == PayInCancelled
			}
		}
		return false
	})

	// The app heard of each
	kinds := map[string]bool{}
	for len(events) > 0 {
		kinds[(<-events).Kind] = true
	}
	for _, k := range []string{"request", "declined", "cancelled"} {
		if !kinds[k] {
			t.Errorf("no %q event", k)
		}
	}
}

// Settings shows the default relays the backend uses while none are set.
func TestPayDefaultRelaysShown(t *testing.T) {
	src, err := os.ReadFile("../frontend/src/pages/Settings/PayRequests.tsx")
	if err != nil {
		t.Fatal(err)
	}
	want := `PAY_DEFAULT_RELAYS = ["` + strings.Join(payDefaultRelays, `", "`) + `"]`
	if !strings.Contains(string(src), want) {
		t.Fatalf("Settings' default relays aren't %v", payDefaultRelays)
	}
	for _, r := range payDefaultRelays {
		if !payreq.ValidRelay(r) {
			t.Fatalf("default relay %s isn't valid", r)
		}
	}
}
