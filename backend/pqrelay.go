// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

// Route B: relay services (PQ-ACCOUNT-SPEC.md §8.5). When an account's
// gas key can't submit an intent (drained, the fee reserve off, or too
// little in it), a relay service does, paid by the account. The wallet
// asks the configured services for quotes in order, takes the first whose
// price is within the policy's cap and whose fee within 25% of maxRefund,
// signs the intent to pay that service alone, and hands it over. It hands
// the same payment to the next service only on a definite failure, signed
// again for the same nonce; when every service has failed, it signs an
// open intent anyone may submit, and offers it to one service at a time.

var ErrPQNoRelayer = errors.New("wallet: no relay service could take this payment; it will be tried again")

// SetRelayHTTP sets the HTTP client each relay service is reached by, so
// the app can route them through Tor, each on circuits of its own. nil
// restores a plain client with a timeout.
func (w *Wallet) SetRelayHTTP(f func(relayerURL string) *http.Client) { w.relayHTTP.Store(&f) }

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

func (w *Wallet) relayerClient(u string) *pq.RelayerClient {
	if f := w.relayHTTP.Load(); f != nil && *f != nil {
		return &pq.RelayerClient{BaseURL: u, HTTP: (*f)(u)}
	}
	return &pq.RelayerClient{BaseURL: u, HTTP: &http.Client{Timeout: 30 * time.Second}}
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
// intent goes to one of them. The caller holds w.pq.mu.
func (w *Wallet) sendB(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal *big.Int, password string, from int, cancel bool) (*intentVariant, error) {
	urls := w.relayers()
	if len(urls) == 0 {
		return nil, ErrPQFeeReserve
	}
	account := util.HexToAddress(a.Address)
	deadline := time.Unix(int64(sc.headAt), 0)
	// What a relayer is asked to quote for: the intent's gas as one would
	// submit it, paid to an address other than the submitter
	probe, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline.Add(pq.DeadlinePinned),
		route{receiver: util.Address{1}, payee: pq.PayeeEOA})
	if err != nil {
		return nil, err
	}
	for i := max(from, 0); i < len(urls); i++ {
		u := urls[i]
		c := w.relayerClient(u)
		q, err := c.Quote(sc.ctx, pq.QuoteRequest{ChainID: hexutil.Uint64(sc.chainID.Uint64()), Account: account, GasReserved: hexutil.Uint64(probe.g)})
		if err != nil {
			logging.Warn("A relay service didn't quote", "relayer", relayerHost(u), "err", err)
			continue
		}
		if uint64(q.ValidUntil) <= uint64(time.Now().Add(30*time.Second).Unix()) {
			continue
		}
		maxGasPrice, ok := pq.RelayerMaxGasPrice(q.GasPrice.ToInt(), sc.price)
		if !ok {
			logging.Info("A relay service quoted above the fee policy: skipped", "relayer", relayerHost(u))
			continue
		}
		b, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline.Add(pq.DeadlinePinned),
			route{receiver: q.Relayer, payee: pq.PayeeEOA, fee: q.RelayerFee.ToInt(), maxGasPrice: maxGasPrice})
		if err != nil {
			return nil, err
		}
		if !pq.RelayerFeeAllowed(q.RelayerFee.ToInt(), b.in.MaxRefund) {
			logging.Info("A relay service's fee is above 25% of the refund: skipped", "relayer", relayerHost(u))
			continue
		}
		v, err := w.handOver(sc, a, b, password, q.Relayer, u, c, cancel, uint64(q.ValidUntil), false)
		if err != nil {
			if errors.Is(err, pq.ErrSigningFault) || errors.Is(err, pq.ErrFaultLatched) || errors.Is(err, ErrPQSimulation) {
				return nil, err
			}
			logging.Warn("A relay service didn't take a payment", "relayer", relayerHost(u), "err", err)
			continue
		}
		return v, nil
	}
	return w.sendOpen(sc, a, entry, nonce, calls, gasBal, password, cancel, 0)
}

// sendOpen signs an open intent, refundReceiver zero and a 6-hour deadline,
// and offers it to one relay service at a time from index from (§8.5
// strategy step 4): handing it to all at once would make all but one lose
// a race.
func (w *Wallet) sendOpen(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal *big.Int, password string, cancel bool, from int) (*intentVariant, error) {
	urls := w.relayers()
	if from >= len(urls) {
		return nil, ErrPQNoRelayer
	}
	deadline := time.Unix(int64(sc.headAt), 0).Add(pq.DeadlineOpen)
	open := route{payee: pq.PayeeOrigin}
	probe, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline, open)
	if err != nil {
		return nil, err
	}
	// A fee for whoever submits it, well within the 25% cap
	open.fee = new(big.Int).Div(probe.in.MaxRefund, big.NewInt(10))
	b, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline, open)
	if err != nil {
		return nil, err
	}
	data, err := w.signAndCheckAs(sc, a, b, password, pq.OpenSimulationSender)
	if err != nil {
		return nil, err
	}
	for i := from; i < len(urls); i++ {
		v, err := w.offer(sc, a, b, data, urls[i], cancel, 0, true)
		if err == nil {
			logging.Info("Offered an open quantum-safe payment to a relay service", "relayer", relayerHost(urls[i]), "nonce", nonce)
			return v, nil
		}
		logging.Warn("A relay service didn't take an open payment", "relayer", relayerHost(urls[i]), "err", err)
	}
	return nil, ErrPQNoRelayer
}

// handOver signs b for a relayer and offers it.
func (w *Wallet) handOver(sc *pqSendContext, a *pqAccount, b *built, password string, relayer util.Address, u string, c *pq.RelayerClient, cancel bool, validUntil uint64, open bool) (*intentVariant, error) {
	data, err := w.signAndCheckAs(sc, a, b, password, relayer)
	if err != nil {
		return nil, err
	}
	return w.offer(sc, a, b, data, u, cancel, validUntil, open)
}

// offer keeps a signed intent, then submits it to a relay service: kept
// first, so nothing goes out unrecorded. A refusal forgets it again.
func (w *Wallet) offer(sc *pqSendContext, a *pqAccount, b *built, data []byte, u string, cancel bool, validUntil uint64, open bool) (*intentVariant, error) {
	account := util.HexToAddress(a.Address)
	nonce := b.in.Nonce.Uint64()
	v := intentVariant{
		Digest: b.in.Digest(sc.chainID, account), Route: "B", Relayer: u, Deadline: b.in.Deadline.Uint64(), Cancel: cancel,
		Calls: intentCalls(b.in.Calls), Raw: data, Signed: time.Now().Unix(), TopUpTo: a.GasKey,
		QuoteValidUntil: validUntil, Open: open,
	}
	if open {
		v.Route = "open"
	}
	kept, err := w.hasVariantLocked(a.Address, nonce, v.Digest)
	if err != nil {
		return nil, err
	}
	if !kept {
		if err := w.recordIntentLocked(a.Address, nonce, v); err != nil {
			return nil, err
		}
	}
	hash, err := w.relayerClient(u).Submit(sc.ctx, pq.SubmitRequest{ChainID: hexutil.Uint64(sc.chainID.Uint64()), To: account, Data: data})
	if err == nil {
		err = w.checkRelayedTx(sc, account, hash, data)
	}
	if err != nil {
		if !kept {
			w.dropVariantLocked(a.Address, nonce, v.Digest)
		}
		return nil, err
	}
	v.TxHash, v.SubmittedHead = hash.Hex(), sc.head
	if err := w.recordIntentLocked(a.Address, nonce, v); err != nil {
		logging.Error("Failed to keep a relayed payment's transaction", "err", err)
	}
	return &v, nil
}

// errRelayedTxMismatch: the transaction a relay service named doesn't
// carry the payment it was given.
var errRelayedTxMismatch = errors.New("wallet: the relay service's transaction isn't this payment")

// checkRelayedTx checks the transaction a relay service says carries a
// payment, when this node knows it: sent to the account with the signed
// intent as its input. Not known yet proves nothing (a relayer may send
// straight to a pool); a known one that is something else is a definite
// failure of that service (§8.5 step 3).
func (w *Wallet) checkRelayedTx(sc *pqSendContext, account util.Address, hash util.Hash, data []byte) error {
	tx, _, err := sc.ec.TransactionByHash(sc.ctx, hash)
	if err != nil || tx == nil {
		return nil
	}
	if to := tx.To(); to == nil || *to != account || !bytes.Equal(tx.Data(), data) {
		return fmt.Errorf("%w: %s", errRelayedTxMismatch, hash.Hex())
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
// service (§8.5 strategy step 3): the service reported it dropped, its
// quote expired with no transaction, or 3 blocks passed with neither the
// transaction mined nor known to this node. A relayer may send straight
// to a pool, so not seeing it in this node's pool sooner proves nothing.
// The caller holds w.pq.mu.
func (w *Wallet) handOff(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, r *intentRecord, v intentVariant, password string) error {
	failed := false
	switch {
	case v.TxHash == "":
		failed = v.QuoteValidUntil != 0 && uint64(time.Now().Unix()) > v.QuoteValidUntil
	default:
		hash := util.HexToHash(v.TxHash)
		if err := w.checkRelayedTx(sc, util.HexToAddress(a.Address), hash, v.Raw); err != nil {
			// A transaction, but not this payment's: the service's answer
			// was false, and nothing it says of it can be trusted
			logging.Warn("A relay service named a transaction that isn't the payment's", "relayer", relayerHost(v.Relayer), "err", err)
			failed = true
		} else if st, err := w.relayerClient(v.Relayer).Status(sc.ctx, hash); err == nil && st.State == pq.RelayDropped {
			failed = true
		} else if sc.head >= v.SubmittedHead+pq.HandoffBlocks {
			if _, _, err := sc.ec.TransactionByHash(sc.ctx, hash); err != nil {
				failed = true
			}
		}
	}
	if !failed {
		return nil
	}
	urls := w.relayers()
	next := slices.Index(urls, v.Relayer) + 1
	logging.Info("A relay service failed a quantum-safe payment: handing it on", "relayer", relayerHost(v.Relayer), "nonce", r.Nonce)
	if v.Open {
		// The same open intent, to the next service: it pays whoever
		// submits it, so nothing is signed again
		for i := next; i < len(urls); i++ {
			if _, err := w.offerSigned(sc, a, v, urls[i]); err == nil {
				return nil
			}
		}
		return ErrPQNoRelayer
	}
	gasBal, err := sc.ec.BalanceAt(sc.ctx, util.HexToAddress(a.GasKey), nil)
	if err != nil {
		return err
	}
	_, err = w.sendB(sc, a, entry, r.Nonce, userCalls(v), gasBal, password, next, v.Cancel)
	return err
}

// offerSigned hands an already signed open intent to another service.
func (w *Wallet) offerSigned(sc *pqSendContext, a *pqAccount, v intentVariant, u string) (*intentVariant, error) {
	account := util.HexToAddress(a.Address)
	hash, err := w.relayerClient(u).Submit(sc.ctx, pq.SubmitRequest{ChainID: hexutil.Uint64(sc.chainID.Uint64()), To: account, Data: v.Raw})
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
	v.Relayer, v.TxHash, v.SubmittedHead = u, hash.Hex(), sc.head
	if err := w.recordIntentLocked(a.Address, si.Intent.Nonce.Uint64(), v); err != nil {
		return nil, err
	}
	return &v, nil
}
