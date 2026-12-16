// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/payreq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// A keystore account's inbox: derived from its key, announced by a
// statement its key signs, closed by a later one, and the same key again
// when reopened.
func TestKeystoreInbox(t *testing.T) {
	w, _ := newTestWallet(t)
	acc, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	addr := util.HexToAddress(acc.Address)
	v, err := w.InboxStatus(acc.ID)
	if err != nil || v.State != "none" || v.Kind != InboxKindKeystore || !v.Exposes {
		t.Fatalf("before: %+v %v", v, err)
	}
	if _, err := w.OpenInbox(acc.ID, "wrong password"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong password: %v", err)
	}
	opened, err := w.OpenInbox(acc.ID, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if opened.State != "open" || len(opened.Inbox) != 64 || opened.PoW != DefaultInboxPoW || opened.Exposes {
		t.Fatalf("opened: %+v", opened)
	}

	// The key is the one §5.1 derives from the account's key
	key, rec, err := w.inboxFor(w.payChainID(), addr)
	if err != nil || key == nil {
		t.Fatalf("inboxFor: %v", err)
	}
	if payreq.PublicKeyHex(key) != opened.Inbox {
		t.Fatal("the key kept isn't the inbox shown")
	}
	err = w.underKeyMu(func() error {
		std, err := w.find(acc.Address)
		if err != nil {
			return err
		}
		k, err := w.signingKey(std, testPassword)
		if err != nil {
			return err
		}
		want, err := payreq.InboxKeyFromKey(w.payChainID(), k)
		if err != nil {
			return err
		}
		if payreq.PublicKeyHex(want) != opened.Inbox {
			t.Error("the inbox isn't derived from the account's key")
		}
		if crypto.PubkeyToAddress(k.PublicKey) != addr {
			t.Error("signing key for another account")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Its statement and proof check out as any wallet checks them (§6.4)
	s, err := payreq.ParseStatement(rec.Statement)
	if err != nil || !s.Open || s.Account != addr || s.Inbox != opened.Inbox {
		t.Fatalf("statement %+v %v", s, err)
	}
	var proof payreq.Proof
	if err := json.Unmarshal(rec.Proof, &proof); err != nil {
		t.Fatal(err)
	}
	checker := &payreq.Checker{}
	if err := checker.VerifyProof(context.Background(), s, &proof); err != nil {
		t.Fatalf("proof: %v", err)
	}
	ann, err := payreq.NewAnnouncement(key, s, &proof, rec.PoW, 1)
	if err != nil {
		t.Fatal(err)
	}

	// Closed: a later statement, saying so, the key kept
	closed, err := w.CloseInbox(acc.ID, testPassword)
	if err != nil || closed.State != "closed" || closed.Inbox != "" {
		t.Fatalf("closed: %+v %v", closed, err)
	}
	if k, _, _ := w.inboxFor(w.payChainID(), addr); k != nil {
		t.Fatal("a closed inbox's key is still handed out")
	}
	_, rec2, _ := w.inboxFor(w.payChainID(), addr)
	s2, _ := payreq.ParseStatement(rec2.Statement)
	if s2.Open || s2.Issued <= s.Issued {
		t.Fatalf("closing statement %+v after %+v", s2, s)
	}
	var proof2 payreq.Proof
	_ = json.Unmarshal(rec2.Proof, &proof2)
	closeAnn, err := payreq.NewAnnouncement(key, s2, &proof2, rec2.PoW, 2)
	if err != nil {
		t.Fatal(err)
	}
	// A relay replaying the open one never reopens it (§6.5)
	got, err := checker.Lookup(context.Background(), w.payChainID(), addr, []payreq.Event{ann, closeAnn})
	if err != nil || got != nil {
		t.Fatalf("lookup after close: %+v %v", got, err)
	}

	// Reopened: the same inbox
	again, err := w.OpenInbox(acc.ID, testPassword)
	if err != nil || again.Inbox != opened.Inbox {
		t.Fatalf("reopened %+v, was %s: %v", again, opened.Inbox, err)
	}
}

func TestInboxRefusals(t *testing.T) {
	w, _ := newTestWallet(t)
	acc, err := w.Create("Savings", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.CloseInbox(acc.ID, testPassword); !errors.Is(err, ErrInboxNone) {
		t.Fatalf("close never opened: %v", err)
	}
	const watched = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	if _, err := w.AddWatchOnly("Cold", watched); err != nil {
		t.Fatal(err)
	}
	if _, err := w.OpenInbox(watched, ""); !errors.Is(err, ErrInboxWatchOnly) {
		t.Fatalf("watch-only: %v", err)
	}
	if v, err := w.InboxStatus(watched); err != nil || v.Kind != InboxKindWatch {
		t.Fatalf("watch-only status: %+v %v", v, err)
	}
}
