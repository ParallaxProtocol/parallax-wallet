// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/payreq"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// Payment requests (docs/payment-requests-spec.md): the parallax: URI
// that asks for an amount, made on Receive and read on Send. Delivery to
// an inbox over Nostr, and matching payments on chain, build on these.

// The shortest and longest a request may stay open (§7.2): long enough
// for a block to carry its payment, short enough that it doesn't linger.
const (
	PayRequestMinExpiry = 5 * time.Minute
	PayRequestMaxExpiry = 7 * 24 * time.Hour
)

var (
	ErrPayRequestAccount = errors.New("wallet: this account can't receive payment requests yet")
	ErrPayRequestExpiry  = errors.New("wallet: a request stays open between 5 minutes and 7 days")
)

// Verification of a request's requester (§4.5).
const (
	// PayVerifyNone: the URI names no inbox, so there is nothing to check
	// it against; it is as trustworthy as wherever it came from.
	PayVerifyNone = "none"
	// PayVerifyUnverified: it names an inbox, but no valid announcement
	// for its address names the same one.
	PayVerifyUnverified = "unverified"
	// PayVerifyVerified: the inbox it names is the address's announced one.
	PayVerifyVerified = "verified"
)

// PayURIView is a parallax: URI as the app shows it. Amounts are in wei,
// as everywhere else in the app.
type PayURIView struct {
	// URI is the canonical form of the link, to show as a QR code or copy
	URI     string `json:"uri"`
	Address string `json:"address"` // EIP-55
	ChainID uint64 `json:"chainId"`
	// AmountWei is "" when the link asks for no amount
	AmountWei string `json:"amountWei"`
	// Exp is when the request expires, in Unix seconds; 0 when it has no expiry
	Exp uint64 `json:"exp"`
	ID  string `json:"id"`
	// Memo is made safe to show (§7.4): show it as plain text
	Memo   string   `json:"memo"`
	Inbox  string   `json:"inbox"`
	Relays []string `json:"relays"`
	// Request is set when the link is a request that can be matched (it
	// has an id, so an amount and an expiry); else it is an address, with
	// an amount or a memo perhaps
	Request bool `json:"request"`
	// Expired is set once its expiry has passed: the app shows it, but
	// won't pay it (§9.3)
	Expired bool `json:"expired"`
	// Verification is PayVerifyNone, PayVerifyUnverified or PayVerifyVerified
	Verification string `json:"verification"`
	// Incoming is set when it is a request delivered to one of the
	// wallet's accounts (its id and inbox one it holds): paying it moves
	// that request on (SendRequest.PayFor)
	Incoming bool `json:"incoming"`
}

// PayURIRequest asks for a link that requests a payment to one of the
// wallet's accounts.
type PayURIRequest struct {
	// Account is the address to be paid, one of the wallet's (§2.2: a
	// request is always to the requester's own account)
	Account   string `json:"account"`
	AmountWei string `json:"amountWei"`
	// ExpiresIn is how long the request stays open, in seconds
	ExpiresIn uint64 `json:"expiresIn"`
	Memo      string `json:"memo"`
	// Payer, if set, is who it asks: the request goes to their payment
	// inbox too (§7, §8), which they must have announced, from the
	// account's own, which must be open. Empty for a link alone
	Payer string `json:"payer,omitempty"`
}

// payChainID is the chain requests are for: the one the node runs, or
// will (pqChainID's answer, which isn't about quantum-safe accounts).
func (w *Wallet) payChainID() uint64 { return w.pqChainID() }

// ParsePayURI reads a parallax: URI pasted, scanned or opened, for the
// network the wallet is on. An expired request is read, and marked so.
func (w *Wallet) ParsePayURI(s string) (PayURIView, error) {
	u, err := payreq.Parse(s, w.payChainID())
	if err != nil {
		return PayURIView{}, err
	}
	v := w.payURIView(u, time.Now())
	// One delivered to an inbox here was checked as it came (§7.3): from
	// the inbox its recipient announced, and so its recipient's
	if u.Inbox != "" && w.requireOpen() == nil {
		w.pendMu.Lock()
		f, err := w.loadPayRequests()
		w.pendMu.Unlock()
		if err == nil {
			for _, r := range f.Incoming {
				if r.ID == u.ID && r.Sender == u.Inbox && util.HexToAddress(r.To) == u.Address && r.AmountWei == v.AmountWei {
					v.Incoming, v.Verification = true, PayVerifyVerified
					break
				}
			}
		}
	}
	return v, nil
}

// makePayURI makes the link that asks for AmountWei to be paid to one
// of the wallet's accounts within ExpiresIn, with a fresh request id.
// It names no inbox yet: until the account has announced one (§6), the
// link is a request the payer's wallet can't check is the account's own,
// and shows as such. CreatePayRequest keeps it, to follow its payment.
func (w *Wallet) makePayURI(req PayURIRequest) (PayURIView, error) {
	info := w.Info()
	if info.Locked {
		return PayURIView{}, ErrLocked
	}
	var acc *WalletAccount
	for i := range info.Accounts {
		if strings.EqualFold(info.Accounts[i].Address, strings.TrimSpace(req.Account)) {
			acc = &info.Accounts[i]
			break
		}
	}
	if acc == nil {
		return PayURIView{}, ErrUnknownAccount
	}
	// A quantum-safe account receives once it's activated, as Receive offers it
	if acc.PQ != nil && acc.PQ.State != "deployed" && acc.PQ.State != "watch" {
		return PayURIView{}, ErrPayRequestAccount
	}
	amount, ok := new(big.Int).SetString(req.AmountWei, 10)
	if !ok || amount.Sign() <= 0 || amount.Cmp(payreq.MaxAmountWei) > 0 {
		return PayURIView{}, ErrBadAmount
	}
	life := time.Duration(req.ExpiresIn) * time.Second
	if req.ExpiresIn > uint64(PayRequestMaxExpiry/time.Second) || life < PayRequestMinExpiry || life > PayRequestMaxExpiry {
		return PayURIView{}, ErrPayRequestExpiry
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return PayURIView{}, err
	}
	now := time.Now()
	memo := payreq.SafeMemo(req.Memo)
	if r := []rune(memo); len(r) > payreq.MaxMemo {
		return PayURIView{}, payreq.ErrMemo
	}
	addr, err := parseRecipient(acc.Address)
	if err != nil {
		return PayURIView{}, err
	}
	u := &payreq.URI{
		Address:   addr,
		ChainID:   w.payChainID(),
		AmountWei: amount,
		Exp:       uint64(now.Add(life).Unix()),
		ID:        hex.EncodeToString(id[:]),
		Memo:      memo,
	}
	// Its inbox named, once open, with where it's read: the payer's
	// wallet can then check it's the account's own (§4.5)
	if key, _, err := w.inboxFor(u.ChainID, addr); err == nil && key != nil {
		u.Inbox = payreq.PublicKeyHex(key)
		if relays := w.payRelays(); len(relays) > 0 {
			u.Relays = relays[:min(len(relays), payreq.MaxRelays)]
		}
	}
	if err := u.Validate(); err != nil {
		return PayURIView{}, err
	}
	return w.payURIView(u, now), nil
}

// payURIView is u as the app shows it at now.
func (w *Wallet) payURIView(u *payreq.URI, now time.Time) PayURIView {
	v := PayURIView{
		URI:          u.String(),
		Address:      u.Address.Hex(),
		ChainID:      u.ChainID,
		Exp:          u.Exp,
		ID:           u.ID,
		Memo:         payreq.SafeMemo(u.Memo),
		Inbox:        u.Inbox,
		Relays:       append([]string{}, u.Relays...),
		Request:      u.IsRequest(),
		Expired:      u.Expired(now),
		Verification: PayVerifyNone,
	}
	if u.AmountWei != nil {
		v.AmountWei = u.AmountWei.String()
	}
	// The announcement lookup (§6.4) comes with the Nostr inbox: until
	// then a named inbox is never one this wallet has checked
	if u.Inbox != "" {
		v.Verification = PayVerifyUnverified
	}
	return v
}
