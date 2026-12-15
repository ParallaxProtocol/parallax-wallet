// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

// Route B: relay services (PQ-ACCOUNT-SPEC.md §8.5). When an account's
// gas key can't submit an intent (drained, the fee reserve off, or too
// little in it), a relay service does, paid by the account. The wallet
// asks the configured services for quotes in order, takes the first whose
// price is within the policy's cap, whose fee is within 25% of maxRefund
// and which the account can pay beside the payment, signs the intent to
// pay that service alone, and hands it over. It hands the same payment to
// the next service only on a definite failure, signed again for the same
// nonce; when every service has failed, it signs an open intent anyone may
// submit, and offers it to one service at a time. Nothing a service may
// hold is forgotten: a variant is kept before it's handed over, and stays
// kept (marked refused on a definite no) so the chain's answer is always
// one the wallet knows.

var (
	// ErrPQNoRelayer: the engine found no relay service to take a payment
	// it holds; it stays kept, and is offered again on later passes.
	ErrPQNoRelayer = errors.New("wallet: no relay service could take this payment; it will be tried again")
	// ErrPQNoRelayerNow: a payment or cancel the user asked for found no
	// relay service to take it, so nothing was sent, and nothing is kept to
	// try again.
	ErrPQNoRelayerNow = errors.New("wallet: no relay service could take this payment, so nothing was sent")
	// ErrPQNoRelayerCancel: a cancel the user asked for found no relay
	// service to take it: nothing was sent, and the payment it was to
	// cancel still waits for its block.
	ErrPQNoRelayerCancel = errors.New("wallet: no relay service could take the cancel; the payment still waits for its block")
)

// errRelayUnsure: a relay service may hold a payment it didn't say it
// took (no answer, a timeout, a 5xx, an answer naming another
// transaction). Only a 4xx is a definite no (pq.ErrRelayerRefused): the
// variant stays kept, so the nonce waits for it, and it's handed on from
// there once it has failed for sure (§8.5 step 3). It's ErrPQMayBeOut: a
// payment the user asked for that ends so is a success, shown waiting.
var errRelayUnsure = fmt.Errorf("%w (a relay service may hold it)", ErrPQMayBeOut)

// errRelayUnreachable: no client reaches the relay service now: the app
// set none up, or it won't go out directly (an onion service with Tor off).
var errRelayUnreachable = errors.New("wallet: the relay service can't be reached now")

// relayNoHashGrace is how long a payment handed to a relay service that
// named no transaction (no answer, or a crash as it was handed over) is
// given before it's handed on, at most: less when the quote it was signed
// for ends sooner. About HandoffBlocks blocks.
const relayNoHashGrace = 30 * time.Minute

// relayStatusTimeout bounds a relay service's answer to how a payment is
// doing: the engine asks on each pass, and a slow service holds up the
// rest of it.
const relayStatusTimeout = 10 * time.Second

// After a relay service refuses an account's nonce, or doesn't answer, the
// engine leaves it relayRetryFirst before asking it again for that nonce,
// twice as long after each failure in a row, up to relayRetryMax: a pass
// every 15 seconds would otherwise quote, sign (SLH-DSA) and offer the
// same payment to a service that keeps refusing it. What the user asks
// for (a payment, a cancel) tries every service as it is asked.
const (
	relayRetryFirst = time.Minute
	relayRetryMax   = 30 * time.Minute
)

// relayKey is a relay service's tries at an account's nonce; open for an
// open intent's offers, which are signed apart.
type relayKey struct {
	account string
	nonce   uint64
	relayer string
	open    bool
}

type relayTry struct {
	fails int
	next  time.Time
}

// relayTries is what the engine remembers of the relay services' failures
// (relayKey), in memory: a restart asks them all again.
type relayTries struct {
	mu sync.Mutex
	m  map[relayKey]relayTry
}

// relayDue reports whether a relay service may be asked for k now: always
// for what the user asks, after its wait for the engine.
func (w *Wallet) relayDue(sc *pqSendContext, k relayKey) bool {
	if !sc.engine {
		return true
	}
	t := &w.pq.relays
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.m[k]
	return !ok || !time.Now().Before(r.next)
}

// relayFailed notes that a relay service refused k, or didn't answer.
func (w *Wallet) relayFailed(k relayKey) {
	t := &w.pq.relays
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[relayKey]relayTry{}
	}
	now := time.Now()
	// What has waited out its time long since is of no use: kept small
	if len(t.m) > 1024 {
		for key, r := range t.m {
			if now.Sub(r.next) > relayRetryMax {
				delete(t.m, key)
			}
		}
	}
	r := t.m[k]
	wait := relayRetryFirst
	for i := 0; i < r.fails && wait < relayRetryMax; i++ {
		wait *= 2
	}
	r.fails++
	r.next = now.Add(min(wait, relayRetryMax))
	t.m[k] = r
}

// relayTook forgets k's failures: the service took it.
func (w *Wallet) relayTook(k relayKey) {
	t := &w.pq.relays
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, k)
}

// stopRelaying reports whether a failure ends a hand-over at once, rather
// than going on to the next service: a signing fault, a payment that
// would fail, queued payments taken out as it was signed, or the
// operation over (the wallet locked).
func stopRelaying(sc *pqSendContext, err error) bool {
	return errors.Is(err, pq.ErrSigningFault) || errors.Is(err, pq.ErrFaultLatched) || errors.Is(err, ErrPQSimulation) ||
		errors.Is(err, ErrPQUnknownQueue) || stillOn(sc.ctx) != nil
}

// SetRelayHTTP sets how each relay service is reached for each account
// (lower-case address), so the app can route them through Tor, on
// circuits of their own per service and account: a service can't link an
// account's requests to another's. A nil client leaves the service out
// for now (an onion service while Tor is off). Until it's set, no relay
// service is reached: there's no fallback to a direct connection.
func (w *Wallet) SetRelayHTTP(f func(relayerURL, account string) *http.Client) { w.relayHTTP.Store(&f) }

// relayHTTPForTests reaches relay services when the app set nothing up:
// the tests' own servers. Nil outside tests.
var relayHTTPForTests func(relayerURL, account string) *http.Client

// relayers are the relay services configured, in order.
func (w *Wallet) relayers() []string {
	if w.node == nil || w.node.cfg == nil {
		return nil
	}
	var out []string
	for _, r := range w.node.cfg.Get().PQRelayers {
		if u, err := pq.NormalizeRelayerURL(r); err == nil && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

// relayerClient reaches relay service u for account, or errRelayUnreachable.
func (w *Wallet) relayerClient(u, account string) (*pq.RelayerClient, error) {
	f := relayHTTPForTests
	if p := w.relayHTTP.Load(); p != nil && *p != nil {
		f = *p
	}
	if f == nil {
		return nil, errRelayUnreachable
	}
	hc := f(u, strings.ToLower(account))
	if hc == nil {
		return nil, errRelayUnreachable
	}
	return &pq.RelayerClient{BaseURL: u, HTTP: hc}, nil
}

// relayerHost names a relay service in the log without its path.
func relayerHost(u string) string {
	if p, err := url.Parse(u); err == nil {
		return p.Host
	}
	return u
}

// sendB signs calls at nonce for the relay services from index from on,
// and hands them to the first that takes them; with none left, an open
// intent goes to one of them. q is what the intent carries of the queue.
// A service whose fee the account can't pay beside the payments, or above
// what the user reviewed (sc.maxFee), is passed over for the next. One
// that may hold the payment without saying so (errRelayUnsure) leaves it
// kept and waiting: it's what's returned when no other service takes it.
// The caller holds w.pq.opMu; the engine skips services that refused this
// nonce lately (relayDue).
func (w *Wallet) sendB(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal *big.Int, password string, from int, cancel bool, q queued) (*intentVariant, error) {
	v, err := w.sendRelayed(sc, a, entry, nonce, calls, gasBal, password, from, cancel, q)
	// Asked for by the user, nothing is kept to try again; a cancel says
	// the payment it was to cancel still waits
	if errors.Is(err, ErrPQNoRelayer) && !sc.engine {
		err = ErrPQNoRelayerNow
		if cancel {
			err = ErrPQNoRelayerCancel
		}
	}
	return v, err
}

func (w *Wallet) sendRelayed(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal *big.Int, password string, from int, cancel bool, q queued) (*intentVariant, error) {
	urls := w.relayers()
	if len(urls) == 0 {
		return nil, ErrPQFeeReserve
	}
	account := util.HexToAddress(a.Address)
	bal, err := sc.ec.BalanceAt(sc.ctx, account, nil)
	if err != nil {
		return nil, err
	}
	total := callsTotal(calls)
	deadline := time.Unix(int64(sc.headAt), 0)
	// What a relayer is asked to quote for: the intent's gas as one would
	// submit it, paid to an address other than the submitter
	probe, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline.Add(pq.DeadlinePinned),
		route{receiver: util.Address{1}, payee: pq.PayeeEOA})
	if err != nil {
		return nil, err
	}
	// A variant a service may hold (errRelayUnsure) is kept, and may run:
	// once there's one, the hand-over ends in it whatever else fails, so
	// the user, told the payment failed, doesn't send it again (N1)
	var unsure *intentVariant
	stop := func(err error) (*intentVariant, error) {
		if unsure != nil {
			logging.Warn("A payment a relay service may hold stays kept", "nonce", nonce, "err", err)
			return unsure, nil
		}
		return nil, err
	}
	for i := max(from, 0); i < len(urls); i++ {
		u := urls[i]
		key := relayKey{account: strings.ToLower(a.Address), nonce: nonce, relayer: u}
		if !w.relayDue(sc, key) {
			continue
		}
		c, err := w.relayerClient(u, a.Address)
		if err != nil {
			logging.Info("A relay service can't be reached now: skipped", "relayer", relayerHost(u), "err", err)
			continue
		}
		quote, err := c.Quote(sc.ctx, pq.QuoteRequest{ChainID: hexutil.Uint64(sc.chainID.Uint64()), Account: account, GasReserved: hexutil.Uint64(probe.g)})
		if err != nil {
			if err := stillOn(sc.ctx); err != nil {
				return stop(err)
			}
			logging.Warn("A relay service didn't quote", "relayer", relayerHost(u), "err", err)
			w.relayFailed(key)
			continue
		}
		if uint64(quote.ValidUntil) <= uint64(time.Now().Add(30*time.Second).Unix()) {
			w.relayFailed(key)
			continue
		}
		maxGasPrice, ok := pq.RelayerMaxGasPrice(quote.GasPrice.ToInt(), sc.price)
		if !ok {
			logging.Info("A relay service quoted above the fee policy: skipped", "relayer", relayerHost(u))
			w.relayFailed(key)
			continue
		}
		b, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline.Add(pq.DeadlinePinned),
			route{receiver: quote.Relayer, payee: pq.PayeeEOA, fee: quote.RelayerFee.ToInt(), maxGasPrice: maxGasPrice})
		if errors.Is(err, ErrPQSimulation) {
			// The same payment ran at no fee (the probe): what fails is the
			// fee, which the account can't keep in reserve beside it
			logging.Info("A relay service's fee is more than the account can pay beside the payment: skipped", "relayer", relayerHost(u))
			w.relayFailed(key)
			continue
		}
		if err != nil {
			return stop(err)
		}
		b.queued = q
		if !pq.RelayerFeeAllowed(quote.RelayerFee.ToInt(), b.in.MaxRefund) {
			logging.Info("A relay service's fee is above 25% of the refund: skipped", "relayer", relayerHost(u))
			w.relayFailed(key)
			continue
		}
		if bal.Cmp(new(big.Int).Add(total, b.cost())) < 0 {
			logging.Info("A relay service's fee is more than the account can pay beside the payment: skipped", "relayer", relayerHost(u))
			w.relayFailed(key)
			continue
		}
		if feeAbove(b, sc.maxFee) {
			// Dearer than what the user reviewed: not this service's fault
			logging.Info("A relay service's fee is above what was reviewed: skipped", "relayer", relayerHost(u))
			continue
		}
		// Not before now: the quote may hold for days, and the hand-off
		// waits on it (handOff)
		validUntil := min(uint64(quote.ValidUntil), uint64(time.Now().Add(relayNoHashGrace).Unix()))
		v, err := w.handOver(sc, a, b, password, quote.Relayer, u, c, cancel, validUntil, false)
		if err != nil {
			if errors.Is(err, errRelayUnsure) && unsure == nil {
				unsure = v
			}
			if stopRelaying(sc, err) {
				return stop(err)
			}
			logging.Warn("A relay service didn't take a payment", "relayer", relayerHost(u), "err", err)
			w.relayFailed(key)
			continue
		}
		w.relayTook(key)
		return v, nil
	}
	if unsure != nil {
		// Kept and waiting: handed on once it has failed for sure
		return unsure, nil
	}
	return w.sendOpen(sc, a, entry, nonce, calls, gasBal, bal, password, cancel, 0, q)
}

// sendOpen signs an open intent, refundReceiver zero and a deadline long
// enough to be handed through every service (pq.OpenDeadline), and offers
// it to one relay service at a time from index from (§8.5 strategy step
// 4): handing it to all at once would make all but one lose a race. The
// engine signs none while every service refused it lately.
func (w *Wallet) sendOpen(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal, bal *big.Int, password string, cancel bool, from int, q queued) (*intentVariant, error) {
	urls := w.relayers()
	var due []string
	for _, u := range urls[min(max(from, 0), len(urls)):] {
		if _, err := w.relayerClient(u, a.Address); err != nil {
			continue // can't be reached now: nothing is signed for it
		}
		if w.relayDue(sc, relayKey{account: strings.ToLower(a.Address), nonce: nonce, relayer: u, open: true}) {
			due = append(due, u)
		}
	}
	if len(due) == 0 {
		return nil, ErrPQNoRelayer
	}
	deadline := time.Unix(int64(sc.headAt), 0).Add(pq.OpenDeadline(len(urls)))
	open := route{payee: pq.PayeeOrigin}
	probe, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline, open)
	if err != nil {
		return nil, err
	}
	// A fee for whoever submits it, well within the 25% cap
	open.fee = new(big.Int).Div(probe.in.MaxRefund, big.NewInt(10))
	b, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline, open)
	if errors.Is(err, ErrPQSimulation) {
		// It ran at no fee: the fee is what the account can't keep
		return nil, fmt.Errorf("%w: %v", ErrPQNoFunds, err)
	}
	if err != nil {
		return nil, err
	}
	b.queued = q
	if bal.Cmp(new(big.Int).Add(callsTotal(calls), b.cost())) < 0 {
		return nil, ErrPQNoFunds
	}
	if feeAbove(b, sc.maxFee) {
		return nil, ErrPQPriceChanged
	}
	data, err := w.signAndCheckAs(sc, a, b, password, pq.OpenSimulationSender)
	if err != nil {
		return nil, err
	}
	var unsure *intentVariant
	for _, u := range due {
		key := relayKey{account: strings.ToLower(a.Address), nonce: nonce, relayer: u, open: true}
		c, err := w.relayerClient(u, a.Address)
		if err != nil {
			logging.Info("A relay service can't be reached now: skipped", "relayer", relayerHost(u), "err", err)
			continue
		}
		v, err := w.offer(sc, a, b, data, u, c, cancel, 0, true)
		if err == nil {
			w.relayTook(key)
			logging.Info("Offered an open quantum-safe payment to a relay service", "relayer", relayerHost(u), "nonce", nonce)
			return v, nil
		}
		if errors.Is(err, errRelayUnsure) && unsure == nil {
			unsure = v
		}
		if stopRelaying(sc, err) {
			if unsure != nil {
				// Kept, and it may run: not an error to the user (N1)
				logging.Warn("An open payment a relay service may hold stays kept", "nonce", nonce, "err", err)
				return unsure, nil
			}
			return nil, err
		}
		w.relayFailed(key)
		logging.Warn("A relay service didn't take an open payment", "relayer", relayerHost(u), "err", err)
	}
	if unsure != nil {
		return unsure, nil
	}
	return nil, ErrPQNoRelayer
}

// handOver signs b for a relayer and offers it.
func (w *Wallet) handOver(sc *pqSendContext, a *pqAccount, b *built, password string, relayer util.Address, u string, c *pq.RelayerClient, cancel bool, validUntil uint64, open bool) (*intentVariant, error) {
	data, err := w.signAndCheckAs(sc, a, b, password, relayer)
	if err != nil {
		return nil, err
	}
	return w.offer(sc, a, b, data, u, c, cancel, validUntil, open)
}

// offer keeps a signed intent, then submits it to a relay service through
// c: kept first, so nothing goes out unrecorded, and never forgotten once
// the service may have it. A definite refusal (a 4xx) marks it refused:
// out of the payment's way, still known should the service run it all
// the same. Any other failure leaves it kept and waiting, with
// errRelayUnsure and the variant: the service may hold it (§8.5 step 3).
func (w *Wallet) offer(sc *pqSendContext, a *pqAccount, b *built, data []byte, u string, c *pq.RelayerClient, cancel bool, validUntil uint64, open bool) (*intentVariant, error) {
	account := util.HexToAddress(a.Address)
	nonce := b.in.Nonce.Uint64()
	v := intentVariant{
		Digest: b.in.Digest(sc.chainID, account), Route: "B", Relayer: u, Deadline: b.in.Deadline.Uint64(), Cancel: cancel,
		Calls: intentCalls(b.in.Calls), Raw: data, Signed: time.Now().Unix(), TopUpTo: a.GasKey,
		QuoteValidUntil: validUntil, Open: open, QueueIDs: b.queueIDs,
	}
	if open {
		v.Route = "open"
	}
	kept, err := w.keepVariant(a.Address, nonce, v, b.check)
	if err != nil {
		return nil, err
	}
	hash, err := c.Submit(sc.ctx, pq.SubmitRequest{ChainID: hexutil.Uint64(sc.chainID.Uint64()), To: account, Data: data})
	if err == nil {
		err = w.checkRelayedTx(sc, account, hash, data)
	}
	if err != nil {
		if errors.Is(err, pq.ErrRelayerRefused) {
			// A variant kept before (an open intent offered again) is live
			// with another service: only one new here is marked
			if !kept {
				w.refuseVariant(a.Address, nonce, v.Digest)
			}
			return nil, err
		}
		// No answer, cut off (the wallet locked, the time up), or one not
		// to trust: the service may hold it. Kept and live, so the nonce
		// waits for it, and handed on once it has failed for sure
		if rerr := w.recordIntent(a.Address, nonce, v); rerr != nil {
			logging.Error("Failed to keep a payment a relay service may hold", "nonce", nonce, "err", rerr)
		}
		return &v, fmt.Errorf("%w: %w", errRelayUnsure, err)
	}
	v.TxHash, v.SubmittedHead, v.SubmittedPrice = hash.Hex(), sc.head, sc.price.String()
	if err := w.recordIntent(a.Address, nonce, v); err != nil {
		logging.Error("Failed to keep a relayed payment's transaction", "err", err)
	}
	return &v, nil
}

// errRelayedTxMismatch: the transaction a relay service named doesn't
// carry the payment it was given.
var errRelayedTxMismatch = errors.New("wallet: the relay service's transaction isn't this payment")

// checkRelayedTx checks the transaction a relay service says carries a
// payment, when this node knows it: sent to the account with the signed
// intent as its input, and the gas it reserves (G), less of which the
// account refuses (InsufficientGas). Not known yet proves nothing (a
// relayer may send straight to a pool); a known one that is something
// else is a definite failure of that service (§8.5 step 3).
func (w *Wallet) checkRelayedTx(sc *pqSendContext, account util.Address, hash util.Hash, data []byte) error {
	tx, _, err := sc.ec.TransactionByHash(sc.ctx, hash)
	if err != nil || tx == nil {
		return nil
	}
	if to := tx.To(); to == nil || *to != account || !bytes.Equal(tx.Data(), data) {
		return fmt.Errorf("%w: %s", errRelayedTxMismatch, hash.Hex())
	}
	if si, err := pq.UnpackExecute(data); err == nil {
		if g, err := pq.GasFromIntent(&si.Intent); err == nil && tx.Gas() < g {
			return fmt.Errorf("%w: %s carries %d gas of the %d reserved", errRelayedTxMismatch, hash.Hex(), tx.Gas(), g)
		}
	}
	return nil
}

// userCalls are a variant's payments as calls, its fee-reserve top-up
// left out: a fresh one is worked out when it's signed again.
func userCalls(v intentVariant) []pq.Call {
	var out []pq.Call
	for _, c := range v.Calls {
		if v.TopUpTo != "" && strings.EqualFold(c.Target, v.TopUpTo) {
			continue
		}
		value, _ := new(big.Int).SetString(c.Value, 10)
		out = append(out, pq.Call{Target: util.HexToAddress(c.Target), Value: value, Data: c.Data})
	}
	return out
}

// handOff hands a relayed payment that failed for sure to the next relay
// service (§8.5 strategy step 3): the service reported it dropped; its
// transaction is in a block that left the nonce unused (it reverted:
// too little gas, say), which nothing runs again; it named no transaction
// and its quote is over, or relayNoHashGrace has passed; or 3 blocks
// passed with its transaction neither mined nor known to this node, or
// known and waiting where it won't run (relayTxStuck). A relayer may send
// straight to a pool, so not seeing it in this node's pool sooner proves
// nothing. An open intent goes round every other service. The caller
// holds w.pq.opMu.
func (w *Wallet) handOff(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, r *intentRecord, v intentVariant, password string) error {
	account := util.HexToAddress(a.Address)
	failed := false
	switch {
	case v.TxHash == "":
		limit := uint64(v.Signed) + uint64(relayNoHashGrace/time.Second)
		if v.QuoteValidUntil != 0 {
			limit = min(limit, v.QuoteValidUntil)
		}
		failed = uint64(time.Now().Unix()) > limit
	default:
		hash := util.HexToHash(v.TxHash)
		if err := w.checkRelayedTx(sc, account, hash, v.Raw); err != nil {
			// A transaction, but not this payment's: the service's answer
			// was false, and nothing it says of it can be trusted
			logging.Warn("A relay service named a transaction that isn't the payment's", "relayer", relayerHost(v.Relayer), "err", err)
			failed = true
		} else if rc, err := sc.ec.TransactionReceipt(sc.ctx, hash); err == nil && rc != nil {
			// In a block: the nonce used there, or the transaction reverted
			// (the account undoes its nonce's bump) and is spent for good
			if used, err := sc.accountNonce(account, rc.BlockNumber); err == nil && used <= r.Nonce {
				logging.Warn("A relay service's transaction for a payment reverted", "relayer", relayerHost(v.Relayer), "nonce", r.Nonce, "hash", v.TxHash)
				failed = true
			}
		} else if st, err := w.relayStatus(sc, a.Address, v.Relayer, hash); err == nil && st.State == pq.RelayDropped {
			failed = true
		} else if sc.head >= v.SubmittedHead+pq.HandoffBlocks {
			// Neither mined nor known; or known and waiting where it won't
			// run: a service naming the exact transaction could otherwise
			// hold the payment until its deadline (L-d)
			tx, pending, err := sc.ec.TransactionByHash(sc.ctx, hash)
			switch {
			case err != nil:
				failed = true
			case pending:
				senderNonce := func() (uint64, bool) {
					from, err := types.Sender(types.LatestSignerForChainID(sc.chainID), tx)
					if err != nil {
						return 0, false
					}
					n, err := sc.ec.NonceAt(sc.ctx, from, nil)
					return n, err == nil
				}
				if why := relayTxStuck(v, tx, sc.head, sc.price, senderNonce); why != "" {
					logging.Warn("A relay service's transaction for a payment won't run: "+why, "relayer", relayerHost(v.Relayer), "nonce", r.Nonce, "price", tx.GasPrice(), "submittedPrice", v.SubmittedPrice)
					failed = true
				}
			}
		}
	}
	if !failed {
		return nil
	}
	urls := w.relayers()
	cur := slices.Index(urls, v.Relayer)
	logging.Info("A relay service failed a quantum-safe payment: handing it on", "relayer", relayerHost(v.Relayer), "nonce", r.Nonce)
	if v.Open {
		// The same open intent, to each other service in turn, round from
		// the next: it pays whoever submits it, so nothing is signed again
		for k := 1; k <= len(urls); k++ {
			u := urls[((cur+k)%len(urls)+len(urls))%len(urls)]
			if u == v.Relayer {
				continue
			}
			key := relayKey{account: strings.ToLower(a.Address), nonce: r.Nonce, relayer: u, open: true}
			if !w.relayDue(sc, key) {
				continue
			}
			if _, err := w.offerSigned(sc, a, v, u); err == nil {
				w.relayTook(key)
				return nil
			}
			w.relayFailed(key)
		}
		return ErrPQNoRelayer
	}
	gasBal, err := sc.ec.BalanceAt(sc.ctx, util.HexToAddress(a.GasKey), nil)
	if err != nil {
		return err
	}
	_, err = w.sendB(sc, a, entry, r.Nonce, userCalls(v), gasBal, password, cur+1, v.Cancel, queued{queueIDs: v.QueueIDs})
	return err
}

// relayStaleBlocks is how many blocks after it was handed over a relayed
// payment's transaction may wait, known to this node, before it's handed
// on whatever its price and sender (relayTxStuck): a backstop for what
// keeps a transaction out of blocks that the other rules don't see.
const relayStaleBlocks = 4 * pq.HandoffBlocks

// relayTxStuck says why a relayed payment's transaction, known to this
// node and waiting HandoffBlocks or more after it was handed over at
// v.SubmittedHead, won't run, or "" when it may yet:
//   - it pays less than the policy price as it was handed over
//     (v.SubmittedPrice; today's, policy, for a variant kept before that
//     was recorded), which blocks didn't take then. A price that rose
//     since isn't the service's doing, and doesn't hand an honest one on
//     (R15);
//   - its sender hasn't used the nonces before it (senderNonce, the
//     sender's nonce at the latest block): it waits behind a gap, or
//     behind the sender's own transaction that doesn't run, however well
//     it's priced (R14);
//   - or relayStaleBlocks have passed.
func relayTxStuck(v intentVariant, tx *types.Transaction, head uint64, policy *big.Int, senderNonce func() (uint64, bool)) string {
	floor := policy
	if p, ok := new(big.Int).SetString(v.SubmittedPrice, 10); ok && p.Sign() > 0 {
		floor = p
	}
	switch {
	case tx.GasPrice().Cmp(floor) < 0:
		return "it pays below the price blocks took as it was handed over"
	case head >= v.SubmittedHead+relayStaleBlocks:
		return "it has waited too many blocks"
	}
	if n, ok := senderNonce(); ok && n < tx.Nonce() {
		return "it waits behind a transaction of its sender's that isn't in a block"
	}
	return ""
}

// relayStatus asks a relay service how account's payment it took is
// doing, for at most relayStatusTimeout.
func (w *Wallet) relayStatus(sc *pqSendContext, account, u string, hash util.Hash) (*pq.Status, error) {
	c, err := w.relayerClient(u, account)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(sc.ctx, relayStatusTimeout)
	defer cancel()
	return c.Status(ctx, hash)
}

// offerSigned hands an already signed open intent to another service.
func (w *Wallet) offerSigned(sc *pqSendContext, a *pqAccount, v intentVariant, u string) (*intentVariant, error) {
	account := util.HexToAddress(a.Address)
	c, err := w.relayerClient(u, a.Address)
	if err != nil {
		return nil, err
	}
	hash, err := c.Submit(sc.ctx, pq.SubmitRequest{ChainID: hexutil.Uint64(sc.chainID.Uint64()), To: account, Data: v.Raw})
	if err != nil {
		return nil, err
	}
	if err := w.checkRelayedTx(sc, account, hash, v.Raw); err != nil {
		return nil, err
	}
	si, err := pq.UnpackExecute(v.Raw)
	if err != nil {
		return nil, fmt.Errorf("wallet: a kept open intent doesn't decode: %w", err)
	}
	v.Relayer, v.TxHash, v.SubmittedHead, v.SubmittedPrice = u, hash.Hex(), sc.head, sc.price.String()
	if err := w.recordIntent(a.Address, si.Intent.Nonce.Uint64(), v); err != nil {
		return nil, err
	}
	return &v, nil
}
