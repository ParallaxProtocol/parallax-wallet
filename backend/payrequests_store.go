// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"errors"
	"math/big"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/payreq"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// The payment requests the wallet made, sealed (payrequests.sealed) with
// what became of each: its payment found on chain and confirmed, or it
// cancelled. Whether a request was paid is decided here, from the
// wallet's own node, never from what anyone says (§9).

const (
	payRequestsVersion = 1
	// maxPayRequests bounds the requests kept: past it, the oldest that
	// are done (paid, cancelled, expired) go first
	maxPayRequests = 500
	// The window a payment's block must fall in (§9.1): from 10 minutes
	// before the request was made (clocks differ) to a day past its
	// expiry, as a payment sent just before it may be mined after (§9.3)
	payEarlySlack = 600
	payLateSlack  = 86400
	// payHistoryPages bounds how far back the account's history is read
	// for a request's payment: requests live a week at most
	payHistoryPages = 20
)

// States of a request the wallet made (§10).
const (
	PayStateOpen      = "open"
	PayStatePaying    = "paying"  // its payment is in the pool
	PayStatePaid      = "paid"    // its payment is in a block
	PayStateSettled   = "settled" // that block is final
	PayStateCancelled = "cancelled"
	PayStateExpired   = "expired"
	PayStateDeclined  = "declined" // its payer said no
)

// How a transfer found matches a request (§9.2, §9.3).
const (
	// PayMatchPossible: it pays the amount to the account within the
	// window, but the request names no payer to check its sender against
	// (or the sender isn't it): it counts once the user confirms it
	PayMatchPossible = "possible"
	// PayMatchLate: as possible, but mined more than a day past expiry
	PayMatchLate = "late"
	// PayMatchPending: as possible, still in the pool
	PayMatchPending = "pending"
)

var (
	ErrPayRequestUnknown  = errors.New("wallet: no such payment request")
	ErrPayRequestClosed   = errors.New("wallet: this payment request is already paid or cancelled")
	ErrPayRequestNoMatch  = errors.New("wallet: that transaction doesn't pay this request")
	ErrPayRequestOpenOnly = errors.New("wallet: only a paid, cancelled or expired request can be removed")
	ErrPayRequestExpired  = errors.New("wallet: this payment request has expired")
	ErrPayRequestMismatch = errors.New("wallet: the payment isn't the recipient and amount the request asks")
)

// PayRequest is a request the wallet made, as kept.
type PayRequest struct {
	ID    string `json:"id"`
	Chain uint64 `json:"chain"`
	// To is the account it asks to be paid to, EIP-55
	To string `json:"to"`
	// Payer is who it asks, when known (a request sent to an inbox, §7.2):
	// a payment from it is matched without asking; empty for a link
	Payer     string `json:"payer,omitempty"`
	AmountWei string `json:"amountWei"`
	Created   uint64 `json:"created"`
	Exp       uint64 `json:"exp"`
	Memo      string `json:"memo"`
	URI       string `json:"uri"`
	Cancelled bool   `json:"cancelled,omitempty"`
	// Paid is the transaction that paid it, confirmed or matched
	Paid *PayMatch `json:"paid,omitempty"`
	// Rejected are transactions the user said don't pay it
	Rejected []string `json:"rejected,omitempty"`
	// PayerInbox is the inbox it was sent to, for a request sent to its
	// payer (§7): the payer's answers come only from there (§7.3)
	PayerInbox string `json:"payerInbox,omitempty"`
	// Declined: the payer said no (§10)
	Declined bool `json:"declined,omitempty"`
	// Claimed is the payer's paid message: a claim, which the chain
	// decides (§9.2)
	Claimed *PayClaim `json:"claimed,omitempty"`
	// PaidSeen: the user has seen it's paid (the Payments page, or the
	// History it opened at): until then it counts on the page's badge
	PaidSeen bool `json:"paidSeen,omitempty"`
}

// payFulfilled tells the app a request it made is paid, in a block.
func (w *Wallet) payFulfilled(r PayRequest) {
	if r.Paid == nil {
		return
	}
	logging.Info("A payment request was paid", "id", r.ID, "tx", r.Paid.Tx)
	w.payChanged(PayEvent{
		Kind: "fulfilled", ID: r.ID, Account: r.To, Tx: r.Paid.Tx, From: r.Paid.From, AmountWei: r.AmountWei,
	})
}

// PayAttention is what waits for the user on the Payments page, for its
// badge: requests to the wallet's accounts not yet answered, and the
// wallet's own requests paid since the page was last seen.
type PayAttention struct {
	Incoming  int `json:"incoming"`
	Fulfilled int `json:"fulfilled"`
}

// PayRequestsAttention counts what waits on the Payments page.
func (w *Wallet) PayRequestsAttention() (PayAttention, error) {
	var a PayAttention
	if err := w.requireOpen(); err != nil {
		return a, err
	}
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return a, err
	}
	now := uint64(time.Now().Unix())
	for _, r := range f.Incoming {
		if r.State == PayInNew && now < r.Exp {
			a.Incoming++
		}
	}
	for _, r := range f.Outgoing {
		if r.Paid != nil && !r.PaidSeen {
			a.Fulfilled++
		}
	}
	return a, nil
}

// SeePayRequests notes the requests paid as seen: the Payments page
// showed them (ids empty: all), or the History was opened at one.
func (w *Wallet) SeePayRequests(ids []string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		return err
	}
	changed := false
	for i := range f.Outgoing {
		r := &f.Outgoing[i]
		if r.Paid != nil && !r.PaidSeen && (len(ids) == 0 || slices.Contains(ids, r.ID)) {
			r.PaidSeen, changed = true, true
		}
	}
	if !changed {
		return nil
	}
	if err := w.savePayRequests(f); err != nil {
		return err
	}
	go w.payChanged(PayEvent{Kind: "changed"})
	return nil
}

// PayClaim is what a payer's paid message says paid a request.
type PayClaim struct {
	Tx   string `json:"tx"`
	From string `json:"from"`
}

// PayMatch is a transfer found paying a request's amount to its account.
type PayMatch struct {
	Tx        string `json:"tx"`
	From      string `json:"from"`
	Block     uint64 `json:"block"`
	Timestamp int64  `json:"timestamp"`
	// Kind is PayMatchPossible, PayMatchLate or PayMatchPending; empty
	// for the payment the request is marked paid by
	Kind string `json:"kind,omitempty"`
}

// PayRequestView is a request the wallet made as the app shows it.
type PayRequestView struct {
	PayRequest
	State string `json:"state"`
	// Candidates are transfers that may be its payment, for the user to
	// confirm or reject, while it isn't paid (§9.2)
	Candidates []PayMatch `json:"candidates"`
	// Duplicates are further transfers matching it once it's paid (§9.4):
	// shown, never hidden, as the funds are received all the same
	Duplicates []PayMatch `json:"duplicates"`
	// Confirmations of its payment's block, once paid
	Confirmations uint64 `json:"confirmations"`
	// Unchecked is set when the chain couldn't be read for it (the node
	// is off or still syncing): what it says is as last known
	Unchecked bool `json:"unchecked"`
	// ClaimNotFound: its payer says it's paid, by a transaction the chain
	// doesn't show paying it (§9.2: "claimed paid, not found")
	ClaimNotFound bool `json:"claimNotFound"`
}

type payRequestsFile struct {
	Version  int          `json:"v"`
	Outgoing []PayRequest `json:"outgoing"`
	// Inboxes are the accounts' payment inboxes, by chain and account
	// (payrequests_inbox.go)
	Inboxes map[string]*inboxRecord `json:"inboxes,omitempty"`
	// Incoming are requests to the wallet's accounts, delivered to their
	// inboxes; Muted the requesters each account drops unread (§11.2)
	Incoming []IncomingRequest   `json:"incoming,omitempty"`
	Muted    map[string][]string `json:"muted,omitempty"`
	// Outbox is what waits to go out to other inboxes (payrequests_nostr.go)
	Outbox []payOut `json:"outbox,omitempty"`
}

// Incoming request states, the payer's side (§10).
const (
	PayInNew       = "new"
	PayInSending   = "sending" // its payment is on its way
	PayInPaid      = "paid"    // paid, and the requester told
	PayInDeclined  = "declined"
	PayInDismissed = "dismissed" // nothing sent: the requester can't tell it from unseen
	PayInCancelled = "cancelled" // by the requester
	PayInExpired   = "expired"
)

// IncomingRequest is a request to one of the wallet's accounts, as
// delivered and checked (§7.3): from the inbox the account it asks to be
// paid to announced, so it is that account's.
type IncomingRequest struct {
	ID    string `json:"id"`
	Chain uint64 `json:"chain"`
	// To is the requester's account, which the payment goes to
	To string `json:"to"`
	// Payer is the wallet's account it asks to pay
	Payer     string   `json:"payer"`
	AmountWei string   `json:"amountWei"`
	Created   uint64   `json:"created"`
	Exp       uint64   `json:"exp"`
	Memo      string   `json:"memo"` // made safe to show (§7.4)
	Relays    []string `json:"relays,omitempty"`
	// Sender is the requester's inbox key, the one the answer goes to
	Sender   string `json:"sender"`
	Received int64  `json:"received"`
	State    string `json:"state"`
	// Tx is the payment sent for it, once paid, from PaidFrom
	Tx       string `json:"tx,omitempty"`
	PaidFrom string `json:"paidFrom,omitempty"`
}

// IncomingView is an incoming request as the app shows it.
type IncomingView struct {
	IncomingRequest
	// URI is the request as a parallax: link, which Send reads to pay it,
	// its recipient and amount locked
	URI string `json:"uri"`
}

// PayIncoming lists the requests to the wallet's accounts, newest first,
// those past their expiry marked so. Each is from the account it asks to
// be paid to (§7.3), so Send can pay it with its recipient locked.
func (w *Wallet) PayIncoming() ([]IncomingView, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return nil, err
	}
	now := uint64(time.Now().Unix())
	out := make([]IncomingView, 0, len(f.Incoming))
	for _, r := range f.Incoming {
		if r.State == PayInNew && now >= r.Exp {
			r.State = PayInExpired
		}
		v := IncomingView{IncomingRequest: r}
		if u, err := incomingURI(r); err == nil {
			v.URI = u
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Received > out[j].Received })
	return out, nil
}

// incomingURI is r as the link Send reads: its recipient, amount, expiry,
// id and memo, and the requester's inbox, which the payer's wallet has
// checked is the recipient's (§7.3).
func incomingURI(r IncomingRequest) (string, error) {
	amount, ok := new(big.Int).SetString(r.AmountWei, 10)
	if !ok {
		return "", ErrBadAmount
	}
	u := &payreq.URI{Address: util.HexToAddress(r.To), ChainID: r.Chain, AmountWei: amount, Exp: r.Exp, ID: r.ID, Memo: r.Memo, Inbox: r.Sender}
	if err := u.Validate(); err != nil {
		return "", err
	}
	return u.String(), nil
}

// PayFor names the incoming request a send pays: its id and the inbox it
// came from, which together are unique (§7.3).
type PayFor struct {
	ID     string `json:"id"`
	Sender string `json:"sender"`
}

// checkPayFor refuses a send for an incoming request that isn't exactly
// what it asks (§11.3: recipient and amount are the request's), or that
// can't be paid any more: answered, cancelled, or past its expiry (§9.3).
// Which of the wallet's accounts pays is the user's: the requester's
// wallet matches the payment by the paid message naming it (§9.2).
func (w *Wallet) checkPayFor(p *PayFor, to util.Address, value *big.Int) error {
	if p == nil {
		return nil
	}
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return err
	}
	for _, r := range f.Incoming {
		if r.ID != p.ID || r.Sender != p.Sender {
			continue
		}
		if r.State != PayInNew {
			return ErrPayRequestClosed
		}
		if uint64(time.Now().Unix()) >= r.Exp {
			return ErrPayRequestExpired
		}
		if util.HexToAddress(r.To) != to || r.AmountWei != value.String() {
			return ErrPayRequestMismatch
		}
		return nil
	}
	return ErrPayRequestUnknown
}

// markPaySent moves an incoming request on once its payment is out (or
// queued, with no hash yet): the paid message goes to the requester with
// the hash, naming the account that paid (§7.2).
func (w *Wallet) markPaySent(p *PayFor, tx string, from util.Address) {
	if p == nil {
		return
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		logging.Warn("Failed to note a request's payment", "err", err)
		return
	}
	for i := range f.Incoming {
		r := &f.Incoming[i]
		if r.ID == p.ID && r.Sender == p.Sender && r.State == PayInNew {
			r.State, r.Tx, r.PaidFrom = PayInSending, tx, from.Hex()
			// The requester told which transaction, from which account: a
			// claim its wallet checks on chain (§9.2). A payment queued,
			// with no hash yet, is found by its amount instead
			if tx != "" {
				m := &payreq.Message{Type: payreq.MsgPaid, ID: r.ID, Chain: r.Chain, Tx: strings.ToLower(tx), From: from.Hex()}
				// Sent until a day past its expiry, as a late payment still matches (§9.3)
				if err := w.queueMessage(&f, util.HexToAddress(r.Payer), r.Sender, util.HexToAddress(r.To), r.Relays, m, int64(r.Exp)+payLateSlack, 0); err != nil {
					logging.Warn("Failed to queue a paid message", "err", err)
				}
			}
			if err := w.savePayRequests(f); err != nil {
				logging.Warn("Failed to note a request's payment", "err", err)
			}
			w.kickPay()
			return
		}
	}
}

// DismissPayRequest puts an incoming request away without answering it:
// the requester can't tell it from one never seen (§10).
func (w *Wallet) DismissPayRequest(id, sender string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		return err
	}
	for i := range f.Incoming {
		r := &f.Incoming[i]
		if r.ID == id && r.Sender == sender {
			if r.State != PayInNew {
				return ErrPayRequestClosed
			}
			r.State = PayInDismissed
			return w.savePayRequests(f)
		}
	}
	return ErrPayRequestUnknown
}

// MutePaySender drops what the requester asks account from now on, and
// what it asked already that wasn't answered (§11.2).
func (w *Wallet) MutePaySender(account, requester string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	acc, err := parseRecipient(account)
	if err != nil {
		return err
	}
	who, err := parseRecipient(requester)
	if err != nil {
		return err
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		return err
	}
	if f.Muted == nil {
		f.Muted = map[string][]string{}
	}
	key := acc.Hex()
	for _, m := range f.Muted[key] {
		if m == who.Hex() {
			return nil
		}
	}
	f.Muted[key] = append(f.Muted[key], who.Hex())
	keep := f.Incoming[:0]
	for _, r := range f.Incoming {
		if r.Payer == key && r.To == who.Hex() && r.State == PayInNew {
			continue
		}
		keep = append(keep, r)
	}
	f.Incoming = keep
	return w.savePayRequests(f)
}

func (w *Wallet) payRequestsPath() string {
	return filepath.Join(filepath.Dir(w.dir), sealedPayReqs)
}

// loadPayRequests reads the sealed requests; under w.pendMu.
func (w *Wallet) loadPayRequests() (payRequestsFile, error) {
	var f payRequestsFile
	damaged, err := w.readSealedOrRecover(w.payRequestsPath(), sealedPayReqs, &f)
	if damaged {
		w.noteDamaged("payrequests")
	}
	return f, err
}

// savePayRequests writes them back, the oldest done ones dropped past
// maxPayRequests; under w.pendMu.
func (w *Wallet) savePayRequests(f payRequestsFile) error {
	f.Version = payRequestsVersion
	if n := len(f.Outgoing) - maxPayRequests; n > 0 {
		now := uint64(time.Now().Unix())
		keep := f.Outgoing[:0]
		for _, r := range f.Outgoing {
			if n > 0 && (r.Paid != nil || r.Cancelled || now >= r.Exp+payLateSlack) {
				n--
				continue
			}
			keep = append(keep, r)
		}
		f.Outgoing = keep
	}
	return w.WriteSealed(w.payRequestsPath(), sealedPayReqs, f)
}

// updatePayRequest runs fn on the request id and saves what it changed.
func (w *Wallet) updatePayRequest(id string, fn func(r *PayRequest) error) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		return err
	}
	for i := range f.Outgoing {
		if f.Outgoing[i].ID == id {
			if err := fn(&f.Outgoing[i]); err != nil {
				return err
			}
			return w.savePayRequests(f)
		}
	}
	return ErrPayRequestUnknown
}

// CreatePayRequest makes a request for a payment to one of the wallet's
// accounts, as its parallax: link (makePayURI), and keeps it, to follow
// its payment.
func (w *Wallet) CreatePayRequest(req PayURIRequest) (PayRequestView, error) {
	var payer util.Address
	if strings.TrimSpace(req.Payer) != "" {
		var err error
		if payer, err = parseRecipient(req.Payer); err != nil {
			return PayRequestView{}, err
		}
	}
	v, err := w.makePayURI(req)
	if err != nil {
		return PayRequestView{}, err
	}
	// To the payer's inbox: from the account's, to the one the payer's
	// address announced (§6.4); with neither, it can only be a link
	var payerInbox string
	pow := 0
	if payer != (util.Address{}) {
		if v.Inbox == "" {
			return PayRequestView{}, ErrPayOwnInbox
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if payerInbox, pow, err = w.lookupInbox(ctx, v.Address, payer); err != nil {
			return PayRequestView{}, err
		}
		if payerInbox == "" {
			return PayRequestView{}, ErrPayNoPayerInbox
		}
	}
	r := PayRequest{
		ID:        v.ID,
		Chain:     v.ChainID,
		To:        v.Address,
		AmountWei: v.AmountWei,
		Created:   uint64(time.Now().Unix()),
		Exp:       v.Exp,
		Memo:      v.Memo,
		URI:       v.URI,
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		return PayRequestView{}, err
	}
	if payerInbox != "" {
		r.Payer, r.PayerInbox = payer.Hex(), payerInbox
		m := &payreq.Message{
			Type: payreq.MsgRequest, ID: r.ID, Chain: r.Chain, To: r.To, Payer: r.Payer,
			AmountWei: r.AmountWei, Created: r.Created, Exp: r.Exp, Memo: r.Memo, Relays: v.Relays,
		}
		if err := w.queueMessage(&f, util.HexToAddress(r.To), payerInbox, payer, nil, m, int64(r.Exp), pow); err != nil {
			return PayRequestView{}, err
		}
	}
	f.Outgoing = append(f.Outgoing, r)
	if err := w.savePayRequests(f); err != nil {
		return PayRequestView{}, err
	}
	w.kickPay()
	return payRequestState(r, nil, 0, w.finalDepth(), time.Now(), true), nil
}

// CancelPayRequest stops following a request: a payment to it is no
// longer looked for. The link may still be paid by whoever holds it; the
// funds arrive as any payment does.
func (w *Wallet) CancelPayRequest(id string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		return err
	}
	for i := range f.Outgoing {
		r := &f.Outgoing[i]
		if r.ID != id {
			continue
		}
		if r.Paid != nil || r.Cancelled {
			return ErrPayRequestClosed
		}
		r.Cancelled = true
		// Sent to its payer: told, so it leaves their inbox (§10)
		if r.PayerInbox != "" && uint64(time.Now().Unix()) < r.Exp {
			m := &payreq.Message{Type: payreq.MsgCancel, ID: r.ID, Chain: r.Chain}
			if err := w.queueMessage(&f, util.HexToAddress(r.To), r.PayerInbox, util.HexToAddress(r.Payer), nil, m, int64(r.Exp), 0); err != nil {
				return err
			}
		}
		if err := w.savePayRequests(f); err != nil {
			return err
		}
		w.kickPay()
		return nil
	}
	return ErrPayRequestUnknown
}

// DeclinePayRequest answers an incoming request no: the requester is
// told, which is the only answer they get (§10).
func (w *Wallet) DeclinePayRequest(id, sender string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		return err
	}
	for i := range f.Incoming {
		r := &f.Incoming[i]
		if r.ID != id || r.Sender != sender {
			continue
		}
		if r.State != PayInNew {
			return ErrPayRequestClosed
		}
		r.State = PayInDeclined
		m := &payreq.Message{Type: payreq.MsgDecline, ID: r.ID, Chain: r.Chain}
		if err := w.queueMessage(&f, util.HexToAddress(r.Payer), r.Sender, util.HexToAddress(r.To), r.Relays, m, int64(r.Exp), 0); err != nil {
			return err
		}
		if err := w.savePayRequests(f); err != nil {
			return err
		}
		w.kickPay()
		return nil
	}
	return ErrPayRequestUnknown
}

// RemovePayRequest takes a request that is done (paid, cancelled or past
// its expiry) off the list.
func (w *Wallet) RemovePayRequest(id string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	f, err := w.loadPayRequests()
	if err != nil {
		return err
	}
	now := uint64(time.Now().Unix())
	for i, r := range f.Outgoing {
		if r.ID != id {
			continue
		}
		if r.Paid == nil && !r.Cancelled && now < r.Exp {
			return ErrPayRequestOpenOnly
		}
		f.Outgoing = append(f.Outgoing[:i], f.Outgoing[i+1:]...)
		return w.savePayRequests(f)
	}
	return ErrPayRequestUnknown
}

// ConfirmPayRequestPayment marks the request paid by tx, a candidate the
// user recognises as its payment (§9.2): found again on chain now, not
// taken on the app's word, and not already the payment of another.
func (w *Wallet) ConfirmPayRequestPayment(id, tx string) error {
	views, err := w.PayRequests("")
	if err != nil {
		return err
	}
	var match *PayMatch
	for _, v := range views {
		if v.ID != id {
			continue
		}
		for _, c := range v.Candidates {
			if strings.EqualFold(c.Tx, tx) && c.Kind != PayMatchPending {
				c := c
				match = &c
			}
		}
	}
	if match == nil {
		return ErrPayRequestNoMatch
	}
	match.Kind = ""
	var paid PayRequest
	err = w.updatePayRequest(id, func(r *PayRequest) error {
		if r.Paid != nil || r.Cancelled {
			return ErrPayRequestClosed
		}
		// Confirmed by the user here: nothing new to tell them of it
		r.Paid, r.PaidSeen = match, true
		paid = *r
		return nil
	})
	if err == nil {
		w.payChanged(PayEvent{Kind: "changed", ID: paid.ID, Account: paid.To})
	}
	return err
}

// RejectPayRequestPayment sets tx aside as not the request's payment: it
// is no longer offered for it.
func (w *Wallet) RejectPayRequestPayment(id, tx string) error {
	tx = strings.ToLower(strings.TrimSpace(tx))
	return w.updatePayRequest(id, func(r *PayRequest) error {
		for _, h := range r.Rejected {
			if h == tx {
				return nil
			}
		}
		r.Rejected = append(r.Rejected, tx)
		return nil
	})
}

// PayRequests lists the requests the wallet made, newest first: those to
// account, or all with "". Each is checked against the chain as it's
// read (§9): the account's incoming transfers, and its pool, are searched
// for its amount. A request that names its payer is marked paid by a
// mined transfer from it without asking; any other is offered to the
// user to confirm.
func (w *Wallet) PayRequests(account string) ([]PayRequestView, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	w.pendMu.Lock()
	f, err := w.loadPayRequests()
	w.pendMu.Unlock()
	if err != nil {
		return nil, err
	}
	byTo := map[string][]PayRequest{}
	for _, r := range f.Outgoing {
		if account != "" && !strings.EqualFold(r.To, account) {
			continue
		}
		key := strings.ToLower(r.To)
		byTo[key] = append(byTo[key], r)
	}
	now := time.Now()
	depth := w.finalDepth()
	views := []PayRequestView{}
	var newlyPaid []PayRequest
	for _, reqs := range byTo {
		found, head, err := w.incomingTransfers(reqs[0].To, reqs)
		unchecked := err != nil
		if unchecked && !errors.Is(err, ErrNodeStopped) && !errors.Is(err, ErrNodeSyncing) {
			logging.Debug("Failed to read the payments to a request's account", "err", err)
		}
		// A payment is the payment of one request only (§9.1): the oldest
		// request it could pay claims it, those already marked first
		claimed := map[string]string{}
		for _, r := range reqs {
			if r.Paid != nil {
				claimed[strings.ToLower(r.Paid.Tx)] = r.ID
			}
		}
		sort.SliceStable(reqs, func(i, j int) bool { return reqs[i].Created < reqs[j].Created })
		for _, r := range reqs {
			mine := matchesFor(r, found, claimed, now)
			v := payRequestState(r, mine, head, depth, now, unchecked)
			// From the payer it names, in its window, mined: paid, no asking (§9.2)
			if r.Paid == nil && !r.Cancelled && (r.Payer != "" || r.Claimed != nil) {
				for _, c := range mine {
					// From the payer it was sent to, or from the account the
					// payer's paid message names, by that transaction (§9.2)
					fromPayer := r.Payer != "" && strings.EqualFold(c.From, r.Payer)
					byClaim := r.Claimed != nil && strings.EqualFold(c.Tx, r.Claimed.Tx) && strings.EqualFold(c.From, r.Claimed.From)
					if c.Kind == PayMatchPossible && (fromPayer || byClaim) {
						c.Kind = ""
						r.Paid = &c
						claimed[strings.ToLower(c.Tx)] = r.ID
						newlyPaid = append(newlyPaid, r)
						v = payRequestState(r, matchesFor(r, found, claimed, now), head, depth, now, unchecked)
						break
					}
				}
			}
			views = append(views, v)
		}
	}
	if len(newlyPaid) > 0 {
		// Kept, and told, once: a read running beside this one finds it paid
		var told []PayRequest
		w.pendMu.Lock()
		if f, err := w.loadPayRequests(); err == nil {
			for _, p := range newlyPaid {
				for i := range f.Outgoing {
					if f.Outgoing[i].ID == p.ID && f.Outgoing[i].Paid == nil {
						f.Outgoing[i].Paid = p.Paid
						told = append(told, f.Outgoing[i])
					}
				}
			}
			if err := w.savePayRequests(f); err != nil {
				logging.Warn("Failed to keep a request's payment", "err", err)
				told = nil
			}
		}
		w.pendMu.Unlock()
		for _, r := range told {
			w.payFulfilled(r)
		}
	}
	sort.SliceStable(views, func(i, j int) bool { return views[i].Created > views[j].Created })
	return views, nil
}

// incomingTransfers reads what was paid to account, in blocks back to the
// earliest any of reqs could be paid in, and in the pool: a direct
// transfer, LAX a quantum-safe account paid it from inside its call
// (HistoryTx.Paid), or what a quantum-safe account received (its
// Received events). One per transaction, the first the history gives.
func (w *Wallet) incomingTransfers(account string, reqs []PayRequest) ([]payTransfer, uint64, error) {
	oldest := reqs[0].Created
	for _, r := range reqs {
		if r.Created < oldest {
			oldest = r.Created
		}
	}
	since := int64(oldest) - payEarlySlack
	if w.node == nil {
		return nil, 0, ErrNodeStopped
	}
	view, err := w.Summary(account)
	if err != nil {
		return nil, 0, err
	}
	var out []payTransfer
	seen := map[string]bool{}
	add := func(t payTransfer) {
		k := strings.ToLower(t.tx)
		if t.tx == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, t)
	}
	for _, p := range view.Pending {
		if p.Kind == "transfer" && strings.EqualFold(p.To, account) {
			add(payTransfer{tx: p.Hash, from: p.From, valueWei: p.ValueWei, pending: true})
		}
	}
	cursor := ""
	for page := 0; page < payHistoryPages; page++ {
		hp, err := w.History(HistoryQuery{Address: account, Filter: "in", Cursor: cursor})
		if err != nil {
			return nil, 0, err
		}
		older := false
		for _, tx := range hp.Transactions {
			if tx.Timestamp < since {
				older = true
				break
			}
			for _, t := range transfersTo(tx, account) {
				add(t)
			}
		}
		if older || hp.Next == "" {
			break
		}
		cursor = hp.Next
	}
	return out, view.HeadBlock, nil
}

// payTransfer is LAX that reached an account in one transaction.
type payTransfer struct {
	tx        string
	from      string
	valueWei  string
	block     uint64
	timestamp int64
	pending   bool
}

// transfersTo is what tx paid account: the transfer itself, or what it
// paid from inside a quantum-safe account's call, or what a quantum-safe
// account says it received. A failed transaction paid nothing.
func transfersTo(tx HistoryTx, account string) []payTransfer {
	if tx.Failed || tx.Hash == "" {
		return nil
	}
	var out []payTransfer
	at := func(from, value string) {
		out = append(out, payTransfer{tx: tx.Hash, from: from, valueWei: value, block: tx.Block, timestamp: tx.Timestamp})
	}
	if tx.Kind == "transfer" && strings.EqualFold(tx.To, account) {
		at(tx.From, tx.ValueWei)
	}
	for _, p := range tx.Paid {
		at(p.From, p.ValueWei)
	}
	if tx.PQ != nil {
		for _, r := range tx.PQ.Received {
			at(r.From, r.ValueWei)
		}
	}
	return out
}

// matchesFor are the transfers that pay r exactly (§9.1), but those the
// user rejected and those claimed by another request.
func matchesFor(r PayRequest, found []payTransfer, claimed map[string]string, now time.Time) []PayMatch {
	want, ok := new(big.Int).SetString(r.AmountWei, 10)
	if !ok {
		return nil
	}
	rejected := map[string]bool{}
	for _, h := range r.Rejected {
		rejected[strings.ToLower(h)] = true
	}
	var out []PayMatch
	for _, t := range found {
		k := strings.ToLower(t.tx)
		if rejected[k] || (claimed[k] != "" && claimed[k] != r.ID) {
			continue
		}
		v, ok := new(big.Int).SetString(t.valueWei, 10)
		if !ok || v.Cmp(want) != 0 {
			continue
		}
		m := PayMatch{Tx: t.tx, From: t.from, Block: t.block, Timestamp: t.timestamp}
		switch {
		case t.pending:
			// The pool: only while the request may still be paid
			if uint64(now.Unix()) >= r.Exp+payLateSlack {
				continue
			}
			m.Kind = PayMatchPending
		case t.timestamp < int64(r.Created)-payEarlySlack:
			continue
		case t.timestamp > int64(r.Exp)+payLateSlack:
			m.Kind = PayMatchLate
		default:
			m.Kind = PayMatchPossible
		}
		out = append(out, m)
	}
	return out
}

// payRequestState is r as the app shows it, with the transfers found
// matching it, at the chain's head and now.
func payRequestState(r PayRequest, matches []PayMatch, head, depth uint64, now time.Time, unchecked bool) PayRequestView {
	v := PayRequestView{PayRequest: r, Candidates: []PayMatch{}, Duplicates: []PayMatch{}, Unchecked: unchecked}
	if v.Rejected == nil {
		v.Rejected = []string{}
	}
	switch {
	case r.Paid != nil:
		v.State = PayStatePaid
		if head >= r.Paid.Block && r.Paid.Block > 0 {
			v.Confirmations = head - r.Paid.Block + 1
			if v.Confirmations >= depth {
				v.State = PayStateSettled
			}
		}
		for _, m := range matches {
			if !strings.EqualFold(m.Tx, r.Paid.Tx) {
				v.Duplicates = append(v.Duplicates, m)
			}
		}
		return v
	case r.Cancelled:
		v.State = PayStateCancelled
		return v
	}
	v.Candidates = append(v.Candidates, matches...)
	pending := false
	for _, m := range matches {
		pending = pending || m.Kind == PayMatchPending
		if r.Claimed != nil && strings.EqualFold(m.Tx, r.Claimed.Tx) {
			pending = true
		}
	}
	v.ClaimNotFound = r.Claimed != nil && !unchecked && !slices.ContainsFunc(matches, func(m PayMatch) bool {
		return strings.EqualFold(m.Tx, r.Claimed.Tx)
	})
	switch {
	case pending:
		v.State = PayStatePaying
	case r.Declined:
		v.State = PayStateDeclined
	case uint64(now.Unix()) >= r.Exp:
		v.State = PayStateExpired
	default:
		v.State = PayStateOpen
	}
	return v
}
