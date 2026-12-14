// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	parallax "github.com/ParallaxProtocol/parallax/v2"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// Sending from quantum-safe accounts through their own gas key, Route A
// (PQ-ACCOUNT-SPEC.md §8.4–§8.9; implementation plan §4.6, M4).
//
// A payment is an intent: signed by both legs, simulated in full, kept
// (intents.sealed) and only then submitted by the account's gas key, which
// the account pays back. One intent is in flight at a time (§8.8): what is
// asked for while one waits for its block is queued, unsigned, and goes
// out together in the next. The chain is the source of truth: PQRefresh
// follows each nonce to final, finalDepth deep, through reorganisations
// and expiry by median time past (§8.7).

var (
	ErrPQBlocked      = errors.New("wallet: this account can't send until its cancel is final")
	ErrPQFeeReserve   = errors.New("wallet: the account's fee reserve is too low to send through it, and no relay service is set up")
	ErrPQNoFunds      = errors.New("wallet: the account doesn't hold enough to pay this and its fee")
	ErrPQNotWaiting   = errors.New("wallet: that payment isn't waiting for a block any more")
	ErrPQBumpTooHigh  = errors.New("wallet: a higher fee would be above the limit this payment was signed with")
	ErrPQBumpReserve  = errors.New("wallet: the account's fee reserve can't pay a higher fee for this payment")
	ErrPQSimulation   = errors.New("wallet: this payment would fail, so it wasn't sent; nothing was spent")
	ErrPQUnknownQueue = errors.New("wallet: no such queued payment")
)

// Fixed parts of an intent (§8.4).
const (
	callsGasMargin = 120 // percent over the estimate
	// priceBump is the pool's least raise for a replacement, in percent
	pqPriceBump = 10
)

// nodeFeeCap is the node's fee cap in effect (§3: RPCTxFeeCap), nil for none.
func (w *Wallet) nodeFeeCap() *big.Int {
	prl := w.node.Parallax()
	if prl == nil {
		return nil
	}
	lax := prl.APIBackend.RPCTxFeeCap()
	if lax <= 0 {
		return nil
	}
	f := new(big.Float).Mul(big.NewFloat(lax), new(big.Float).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)))
	out, _ := f.Int(nil)
	return out
}

// pqSendContext is what every send step needs, read once.
type pqSendContext struct {
	ctx     context.Context
	ec      *client.Client
	caller  pq.Caller
	rpc     pq.RPCCaller // eth_estimateGas on the latest block
	chainID *big.Int
	price   *big.Int
	head    uint64
	headAt  uint64 // the head's timestamp
	feeCap  *big.Int
}

func (w *Wallet) newPQSendContext(ctx context.Context) (*pqSendContext, func(), error) {
	ec, caller, chainID, done, err := w.pqNode()
	if err != nil {
		return nil, nil, err
	}
	sc := &pqSendContext{ctx: ctx, ec: ec, caller: caller, chainID: chainID, feeCap: w.nodeFeeCap()}
	sc.rpc, _ = caller.(pq.RPCCaller)
	if sc.price, err = w.pqPrice(ctx, ec); err != nil {
		done()
		return nil, nil, err
	}
	h, err := ec.HeaderByNumber(ctx, nil)
	if err != nil {
		done()
		return nil, nil, err
	}
	sc.head, sc.headAt = h.Number.Uint64(), h.Time
	return sc, done, nil
}

// pqNonceAtHead is a deployed account's nonce() at the head, and whether
// it could be read: not for an account not deployed, nor without the node.
func (w *Wallet) pqNonceAtHead(id string) (uint64, bool) {
	a, err := w.pqAccountByID(id)
	if err != nil || a.State != PQDeployed {
		return 0, false
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return 0, false
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sc := &pqSendContext{ctx: ctx, ec: ec}
	n, err := sc.accountNonce(util.HexToAddress(a.Address), nil)
	return n, err == nil
}

// pqGasBalance is a deployed account's gas-key balance at the head, nil
// when it couldn't be read.
func (w *Wallet) pqGasBalance(id string) *big.Int {
	a, err := w.pqAccountByID(id)
	if err != nil || a.State != PQDeployed || a.GasKey == "" {
		return nil
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return nil
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bal, err := ec.BalanceAt(ctx, util.HexToAddress(a.GasKey), nil)
	if err != nil {
		return nil
	}
	return bal
}

// accountNonce is the account's nonce() at a block (nil for the latest).
func (sc *pqSendContext) accountNonce(account util.Address, block *big.Int) (uint64, error) {
	ret, err := sc.ec.CallContract(sc.ctx, parallax.CallMsg{To: &account, Data: pq.AccountABI.Methods["nonce"].ID}, block)
	if err != nil {
		return 0, err
	}
	if len(ret) != 32 {
		return 0, fmt.Errorf("wallet: unreadable nonce from %s", account.Hex())
	}
	n := new(big.Int).SetBytes(ret)
	if !n.IsUint64() {
		return 0, fmt.Errorf("wallet: nonce out of range at %s", account.Hex())
	}
	return n.Uint64(), nil
}

// route is who submits an intent and is paid for it: the gas key (Route
// A), a relayer at its quoted fee and capped price (Route B), or whoever
// submits (an open intent, refundReceiver zero).
type route struct {
	receiver    util.Address
	payee       pq.Payee
	fee         *big.Int
	maxGasPrice *big.Int // nil: 1.25 × the policy price
}

// routeA is the account's own gas key: it submits, it's paid, at no fee.
func routeA(a *pqAccount) route {
	return route{receiver: util.HexToAddress(a.GasKey), payee: pq.PayeeOrigin}
}

// built is a priced, unsigned intent and what Route A submits it with.
type built struct {
	in      *pq.Intent
	g       uint64
	upfront *big.Int // maxGasPrice × G: what the gas key must hold
	topUp   *big.Int // the float top-up call's value, if one is in the batch
}

// build prices an intent of calls at nonce (§8.4): callsGas estimated by
// running executeBatch as the account, twice so the reserve is in, G, and
// maxRefund at 1.25 times the policy price. A top-up of the gas key's
// float goes in the batch when it's below F (§8.5).
func (w *Wallet) build(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal *big.Int, deadline time.Time, rt route) (*built, error) {
	account := util.HexToAddress(a.Address)
	gasKey := util.HexToAddress(a.GasKey)
	maxGasPrice := pq.IntentMaxGasPrice(sc.price, nil)
	if rt.maxGasPrice != nil {
		maxGasPrice = new(big.Int).Set(rt.maxGasPrice)
	}
	fee := new(big.Int)
	if rt.fee != nil {
		fee.Set(rt.fee)
	}
	var topUp *big.Int
	if len(calls) > 0 && a.Settings.FeeReserve && !a.Drained {
		f, err := pqFloat(entry, sc.price)
		if err != nil {
			return nil, err
		}
		if gasBal.Cmp(f) < 0 {
			topUp = new(big.Int).Sub(f, gasBal)
			calls = append(slices.Clone(calls), pq.Call{Target: gasKey, Value: topUp})
		}
	}
	in := &pq.Intent{
		Calls: calls, Nonce: new(big.Int).SetUint64(nonce), Deadline: big.NewInt(deadline.Unix()),
		CallsGas: new(big.Int), BaseGas: new(big.Int), MaxGasPrice: maxGasPrice, MaxRefund: new(big.Int),
		RelayerFee: fee, RefundReceiver: rt.receiver,
	}
	l, err := pq.ExecuteCalldataLen(in, util.HexToAddress(a.ECDSASigner) != (util.Address{}))
	if err != nil {
		return nil, err
	}
	in.BaseGas.SetUint64(pq.BaseGas(l, rt.payee))
	var g uint64
	estimate := func(reserve *big.Int) (uint64, error) {
		if len(calls) == 0 {
			return 0, nil
		}
		data, err := pq.PackExecuteBatch(calls, reserve)
		if err != nil {
			return 0, err
		}
		gas, err := sc.rpc.EstimateGas(sc.ctx, pq.CallMsg{From: account, To: account, Data: data})
		if err != nil {
			if _, cerr := sc.caller.Call(sc.ctx, pq.CallMsg{From: account, To: account, Data: data}, nil); cerr != nil {
				return 0, fmt.Errorf("%w: %s", ErrPQSimulation, errorDetail(cerr))
			}
			return 0, fmt.Errorf("%w: %v", ErrPQSimulation, err)
		}
		return gas * callsGasMargin / 100, nil
	}
	reserve := new(big.Int)
	for pass := 0; pass < 2; pass++ {
		cg, err := estimate(reserve)
		if err != nil {
			return nil, err
		}
		in.CallsGas.SetUint64(cg)
		if g, err = pq.TotalGas(cg, entry.VerifyGasBound, in.BaseGas.Uint64(), 0, calls); err != nil {
			return nil, err
		}
		if in.MaxRefund, err = pq.MaxRefund(maxGasPrice, g, sc.feeCap); err != nil {
			return nil, err
		}
		reserve = in.Reserve()
	}
	if err := in.Validate(); err != nil {
		return nil, err
	}
	return &built{in: in, g: g, upfront: new(big.Int).Mul(maxGasPrice, new(big.Int).SetUint64(g)), topUp: topUp}, nil
}

// signAndCheck signs b with the account's keys and checks the signed
// intent runs (§8.4 step 6): eth_estimateGas within G and success from
// eth_call, from the gas key. A verifier refusal is retried with a fresh
// randomizer, then with the deadline a second later, which changes the
// digest (§7.3); other failures stop it.
func (w *Wallet) signAndCheck(sc *pqSendContext, a *pqAccount, b *built, password string) ([]byte, error) {
	return w.signAndCheckAs(sc, a, b, password, util.HexToAddress(a.GasKey))
}

// signAndCheckAs is signAndCheck with the intent submitted by submitter:
// the gas key, or a relayer, whose balance the simulation can't rely on
// and gives by override (eth_call only: eth_estimateGas takes none).
func (w *Wallet) signAndCheckAs(sc *pqSendContext, a *pqAccount, b *built, password string, submitter util.Address) ([]byte, error) {
	account := util.HexToAddress(a.Address)
	gasKey := submitter
	relayed := submitter != util.HexToAddress(a.GasKey)
	var data []byte
	err := w.withSeed(a.SeedID, password, func(seed []byte) error {
		k, err := derivePQKeys(seed, a.ChainID, pq.Branch(a.Branch), a.Index, a.Generation)
		if err != nil {
			return err
		}
		defer k.wipe()
		for attempt := 0; attempt < 3; attempt++ {
			if attempt == 2 {
				b.in.Deadline = new(big.Int).Add(b.in.Deadline, big.NewInt(1))
			}
			pqSig, ec, err := k.SignIntent(b.in, sc.chainID, account)
			if err != nil {
				return err
			}
			if data, err = pq.PackExecute(b.in, pqSig, ec); err != nil {
				return err
			}
			if relayed {
				// As the relayer will: at its price, its balance given
				ret, err := sc.caller.Call(sc.ctx, pq.CallMsg{From: gasKey, To: account, Data: data, Gas: b.g, GasPrice: b.in.MaxGasPrice},
					map[util.Address]pq.Override{gasKey: {Balance: new(big.Int).Exp(big.NewInt(10), big.NewInt(21), nil)}})
				if err != nil {
					if strings.Contains(errorDetail(err), "BadPqSig") {
						logging.Warn("The verifier refused a signature: signing again", "attempt", attempt+1)
						continue
					}
					return fmt.Errorf("%w: %s", ErrPQSimulation, errorDetail(err))
				}
				if ok, _, err := pq.UnpackExecuteResult(ret); err != nil || !ok {
					return ErrPQSimulation
				}
				return nil
			}
			msg := parallax.CallMsg{From: gasKey, To: &account, Data: data, GasPrice: sc.price}
			gas, err := sc.rpc.EstimateGas(sc.ctx, pq.CallMsg{From: gasKey, To: account, Data: data, GasPrice: sc.price})
			if err != nil {
				if strings.Contains(err.Error(), "BadPqSig") || strings.Contains(err.Error(), "execution reverted") {
					// eth_estimateGas doesn't name the error: eth_call does
					if _, cerr := sc.caller.Call(sc.ctx, pq.CallMsg{From: gasKey, To: account, Data: data, Gas: b.g, GasPrice: sc.price}, nil); cerr != nil && strings.Contains(errorDetail(cerr), "BadPqSig") {
						logging.Warn("The verifier refused a signature: signing again", "attempt", attempt+1)
						continue
					}
				}
				// Named from eth_call, which carries the revert's data
				_, cerr := sc.caller.Call(sc.ctx, pq.CallMsg{From: gasKey, To: account, Data: data, Gas: b.g, GasPrice: sc.price}, nil)
				if cerr != nil {
					return fmt.Errorf("%w: %s", ErrPQSimulation, errorDetail(cerr))
				}
				return fmt.Errorf("%w: %v", ErrPQSimulation, err)
			}
			if gas > b.g {
				return fmt.Errorf("%w: it would use %d gas, above the %d reserved", ErrPQSimulation, gas, b.g)
			}
			msg.Gas = b.g
			ret, err := sc.ec.CallContract(sc.ctx, msg, nil)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrPQSimulation, err)
			}
			ok, _, err := pq.UnpackExecuteResult(ret)
			if err != nil || !ok {
				return ErrPQSimulation
			}
			return nil
		}
		return fmt.Errorf("%w: the verifier refused three signatures", ErrPQSimulation)
	})
	return data, err
}

// errorDetail is an RPC error with its revert data's name, when it has one.
func errorDetail(err error) string {
	type dataError interface{ ErrorData() any }
	var de dataError
	if errors.As(err, &de) {
		if s, ok := de.ErrorData().(string); ok {
			if b, derr := hex.DecodeString(strings.TrimPrefix(s, "0x")); derr == nil {
				return pq.RevertName(b)
			}
		}
	}
	return err.Error()
}

// submitA keeps a signed intent, then sends it from the gas key at
// gasNonce and gasPrice: kept first, so it is never out unrecorded.
func (w *Wallet) submitA(sc *pqSendContext, a *pqAccount, b *built, data []byte, gasNonce uint64, gasPrice *big.Int, cancel bool, password string) (*types.Transaction, error) {
	account := util.HexToAddress(a.Address)
	var signed *types.Transaction
	err := w.withSeed(a.SeedID, password, func(seed []byte) error {
		p, err := pq.GasKeyPath(a.ChainID, pq.Branch(a.Branch), a.Index)
		if err != nil {
			return err
		}
		key, err := pq.DeriveECDSA(seed, p)
		if err != nil {
			return err
		}
		defer zeroPrivateKey(key)
		signed, err = types.SignTx(types.NewTransaction(gasNonce, account, new(big.Int), b.g, gasPrice, data), types.LatestSignerForChainID(sc.chainID), key)
		return err
	})
	if err != nil {
		return nil, err
	}
	raw, err := signed.MarshalBinary()
	if err != nil {
		return nil, err
	}
	gn := gasNonce
	v := intentVariant{
		Digest: b.in.Digest(sc.chainID, account), Route: "A", Deadline: b.in.Deadline.Uint64(), Cancel: cancel,
		Calls: intentCalls(b.in.Calls), Raw: raw, TxHash: signed.Hash().Hex(), GasKeyNonce: &gn, Signed: time.Now().Unix(),
		TopUpTo: a.GasKey,
	}
	nonce := b.in.Nonce.Uint64()
	// The same intent sent again (a speed-up) is kept already, and its
	// transaction may still be in the pool: what's kept changes only once
	// the node takes the new one, so a refusal leaves the payment tracked
	resend, err := w.hasVariantLocked(a.Address, nonce, v.Digest)
	if err != nil {
		return nil, err
	}
	if !resend {
		if err := w.recordIntentLocked(a.Address, nonce, v); err != nil {
			return nil, err
		}
	}
	if err := sc.ec.SendTransaction(sc.ctx, signed); err != nil {
		if !resend {
			// Never broadcast: the variant goes again, so nothing waits on it
			w.dropVariantLocked(a.Address, nonce, v.Digest)
		}
		return nil, fmt.Errorf("wallet: the node refused the transaction: %w", err)
	}
	if resend {
		if err := w.recordIntentLocked(a.Address, nonce, v); err != nil {
			// The intent is kept and followed by its digest all the same
			logging.Error("Failed to keep a payment's faster transaction", "nonce", nonce, "err", err)
		}
	}
	return signed, nil
}

// nonceTooLow reports whether the node refused a transaction because its
// nonce is used already: what it was to replace is in a block, or another
// transaction took its place.
func nonceTooLow(err error) bool {
	return err != nil && strings.Contains(err.Error(), "nonce too low")
}

func intentCalls(calls []pq.Call) []intentCall {
	out := make([]intentCall, len(calls))
	for i, c := range calls {
		out[i] = intentCall{Target: c.Target.Hex(), Value: c.Value.String(), Data: c.Data}
	}
	return out
}

// dropVariantLocked forgets a variant that was never broadcast; a record
// left with none goes too. The caller holds w.pq.mu.
func (w *Wallet) dropVariantLocked(account string, nonce uint64, digest util.Hash) {
	list, err := w.loadIntentsLocked()
	if err != nil {
		return
	}
	out := list[:0]
	for _, r := range list {
		if strings.EqualFold(r.Account, account) && r.Nonce == nonce {
			r.Variants = slices.DeleteFunc(r.Variants, func(v intentVariant) bool { return v.Digest == digest })
			if len(r.Variants) == 0 {
				continue
			}
		}
		out = append(out, r)
	}
	if err := w.saveIntentsLocked(out); err != nil {
		logging.Warn("Failed to forget an intent the node refused", "err", err)
	}
}

// PQQuoteView is what a payment would cost, for the Send screen
// (implementation plan §4.6): the most it can cost and what it usually
// does, any fee-reserve top-up it carries, the most that can be sent, and
// whether it would go out now or wait in the queue.
type PQQuoteView struct {
	MaxFeeWei     string `json:"maxFeeWei"`
	TypicalFeeWei string `json:"typicalFeeWei"`
	TopUpWei      string `json:"topUpWei,omitempty"`
	MaxValueWei   string `json:"maxValueWei"`
	BalanceWei    string `json:"balanceWei"`
	Sufficient    bool   `json:"sufficient"`
	Queued        bool   `json:"queued"`
	Blocked       bool   `json:"blocked"`
}

// routeAPossible reports whether the gas key can submit an intent
// reserving g gas: it isn't drained, the fee reserve is on, and it holds
// the up-front cost at the price it would pay.
func routeAPossible(a *pqAccount, gasBal, price *big.Int, g uint64) bool {
	return !a.Drained && a.Settings.FeeReserve && gasBal.Cmp(new(big.Int).Mul(price, new(big.Int).SetUint64(g))) >= 0
}

// pqReady loads a deployed account for sending. The caller holds w.pq.mu.
func (w *Wallet) pqReady(id string) (pqStoreFile, *pqAccount, pq.Deployment, error) {
	store, err := w.loadPQLocked()
	if err != nil {
		return store, nil, pq.Deployment{}, err
	}
	a, err := findPQ(&store, id)
	if err != nil {
		return store, nil, pq.Deployment{}, err
	}
	if a.State != PQDeployed {
		return store, nil, pq.Deployment{}, ErrPQNotDeployed
	}
	entry, err := w.pqEntry(a)
	return store, a, entry, err
}

// sendState says whether an account has an intent waiting for its block,
// and whether new ones are held back by a nonce whose variants pay
// differently (a cancel, a merge) until it's final (§8.7: no conflicting
// re-send before finality). A hand-off to another relayer pays the same,
// so it holds nothing back.
func sendState(intents []intentRecord) (waiting, blocked bool) {
	for _, r := range intents {
		switch r.State {
		case IntentPending:
			waiting = true
			blocked = blocked || variantsDiffer(r)
		case IntentMined:
			blocked = blocked || variantsDiffer(r)
		}
	}
	return
}

// variantsDiffer reports whether a nonce's variants make different
// payments, the fee reserve's top-ups aside.
func variantsDiffer(r intentRecord) bool {
	key := func(v intentVariant) string {
		var b strings.Builder
		if v.Cancel {
			b.WriteString("cancel|")
		}
		for _, c := range v.Calls {
			if v.TopUpTo != "" && strings.EqualFold(c.Target, v.TopUpTo) {
				continue
			}
			fmt.Fprintf(&b, "%s:%s:%x|", strings.ToLower(c.Target), c.Value, c.Data)
		}
		return b.String()
	}
	for _, v := range r.Variants[min(1, len(r.Variants)):] {
		if key(v) != key(r.Variants[0]) {
			return true
		}
	}
	return false
}

func parseCall(to, valueWei string) (pq.Call, error) {
	recipient, err := parseRecipient(to)
	if err != nil {
		return pq.Call{}, err
	}
	value, err := parseWei(valueWei, ErrBadAmount)
	if err != nil {
		return pq.Call{}, err
	}
	return pq.Call{Target: recipient, Value: value}, nil
}

// PQQuote prices a payment of valueWei to to from a quantum-safe account.
func (w *Wallet) PQQuote(id, to, valueWei string) (PQQuoteView, error) {
	if err := w.requireOpen(); err != nil {
		return PQQuoteView{}, err
	}
	call, err := parseCall(to, valueWei)
	if err != nil {
		return PQQuoteView{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		return PQQuoteView{}, err
	}
	defer done()
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	_, a, entry, err := w.pqReady(id)
	if err != nil {
		return PQQuoteView{}, err
	}
	if err := w.restoreBlock(a); err != nil {
		return PQQuoteView{}, err
	}
	intents, err := w.intentsOfLocked(a.Address)
	if err != nil {
		return PQQuoteView{}, err
	}
	waiting, blocked := sendState(intents)
	account := util.HexToAddress(a.Address)
	bal, err := sc.ec.BalanceAt(ctx, account, nil)
	if err != nil {
		return PQQuoteView{}, err
	}
	gasBal, err := sc.ec.BalanceAt(ctx, util.HexToAddress(a.GasKey), nil)
	if err != nil {
		return PQQuoteView{}, err
	}
	nonce, err := sc.accountNonce(account, nil)
	if err != nil {
		return PQQuoteView{}, err
	}
	// Priced with a value the account can hold, so the estimate runs even
	// for an amount above the balance
	probe := call
	probe.Value = new(big.Int)
	b, err := w.build(sc, a, &entry, nonce, []pq.Call{probe}, gasBal, time.Unix(int64(sc.headAt), 0).Add(pq.DeadlinePinned), routeA(a))
	if err != nil {
		return PQQuoteView{}, err
	}
	typical := new(big.Int).Mul(sc.price, new(big.Int).SetUint64(b.g*6/10)) // §8.4: about 60% of G is used
	q := PQQuoteView{
		MaxFeeWei: b.in.MaxRefund.String(), TypicalFeeWei: typical.String(), BalanceWei: bal.String(),
		Queued: waiting, Blocked: blocked,
	}
	spend := new(big.Int).Set(b.in.Reserve())
	if b.topUp != nil {
		q.TopUpWei = b.topUp.String()
		spend.Add(spend, b.topUp)
	}
	max := new(big.Int).Sub(bal, spend)
	if max.Sign() < 0 {
		max.SetInt64(0)
	}
	q.MaxValueWei = max.String()
	q.Sufficient = call.Value.Cmp(max) <= 0
	return q, nil
}

// PQSendResult says where a payment went: out in an intent at Nonce, or
// into the queue for the next one.
type PQSendResult struct {
	Queued bool   `json:"queued"`
	Nonce  uint64 `json:"nonce"`
	Hash   string `json:"hash,omitempty"`
}

// PQSend pays valueWei to to from a quantum-safe account: at once when
// nothing of it waits for a block, with whatever is queued; queued
// otherwise, to go out with the next intent (§8.8).
func (w *Wallet) PQSend(id, to, valueWei, password string) (PQSendResult, error) {
	if err := w.requireOpen(); err != nil {
		return PQSendResult{}, err
	}
	call, err := parseCall(to, valueWei)
	if err != nil {
		return PQSendResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		return PQSendResult{}, err
	}
	defer done()
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, a, entry, err := w.pqReady(id)
	if err != nil {
		return PQSendResult{}, err
	}
	if err := w.restoreBlock(a); err != nil {
		return PQSendResult{}, err
	}
	intents, err := w.intentsOfLocked(a.Address)
	if err != nil {
		return PQSendResult{}, err
	}
	var qid [8]byte
	_, _ = rand.Read(qid[:])
	a.Queue = append(a.Queue, pqQueued{ID: hex.EncodeToString(qid[:]), To: call.Target.Hex(), ValueWei: call.Value.String(), Added: time.Now().Unix()})
	if waiting, blocked := sendState(intents); waiting || blocked {
		if err := w.savePQLocked(store); err != nil {
			return PQSendResult{}, err
		}
		return PQSendResult{Queued: true}, nil
	}
	res, err := w.sendQueue(sc, a, &entry, password)
	if err != nil {
		return PQSendResult{}, err // the queue is left as it was: nothing saved
	}
	if err := w.savePQLocked(store); err != nil {
		logging.Error("Failed to save the quantum-safe account after a send", "err", err)
	}
	return res, nil
}

// sendQueue signs everything queued for a into one intent at the
// account's next nonce and submits it through the gas key. The queue is
// emptied on success. The caller holds w.pq.mu and saves the store.
func (w *Wallet) sendQueue(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, password string) (PQSendResult, error) {
	if len(a.Queue) == 0 {
		return PQSendResult{}, nil
	}
	account := util.HexToAddress(a.Address)
	gasKey := util.HexToAddress(a.GasKey)
	calls := make([]pq.Call, len(a.Queue))
	total := new(big.Int)
	for i, q := range a.Queue {
		v, _ := new(big.Int).SetString(q.ValueWei, 10)
		calls[i] = pq.Call{Target: util.HexToAddress(q.To), Value: v}
		total.Add(total, v)
	}
	nonce, err := sc.accountNonce(account, nil)
	if err != nil {
		return PQSendResult{}, err
	}
	gasBal, err := sc.ec.BalanceAt(sc.ctx, gasKey, nil)
	if err != nil {
		return PQSendResult{}, err
	}
	bal, err := sc.ec.BalanceAt(sc.ctx, account, nil)
	if err != nil {
		return PQSendResult{}, err
	}
	// Before pricing: a batch the account can't pay fails its estimate
	if bal.Cmp(total) < 0 {
		return PQSendResult{}, ErrPQNoFunds
	}
	b, err := w.build(sc, a, entry, nonce, calls, gasBal, time.Unix(int64(sc.headAt), 0).Add(pq.DeadlinePinned), routeA(a))
	if err != nil {
		return PQSendResult{}, err
	}
	need := new(big.Int).Add(total, b.in.Reserve())
	if b.topUp != nil {
		need.Add(need, b.topUp)
	}
	if bal.Cmp(need) < 0 {
		return PQSendResult{}, ErrPQNoFunds
	}
	// Route A needs the gas key to hold the transaction's up-front cost;
	// otherwise the relay services take it, carrying the same top-up
	// (§8.5)
	if !routeAPossible(a, gasBal, sc.price, b.g) {
		v, err := w.sendB(sc, a, entry, nonce, calls, gasBal, password, 0, false)
		if err != nil {
			return PQSendResult{}, err
		}
		a.Queue = nil
		logging.Info("Sent a quantum-safe payment through a relay service", "nonce", nonce, "calls", len(calls))
		return PQSendResult{Nonce: nonce, Hash: v.TxHash}, nil
	}
	data, err := w.signAndCheck(sc, a, b, password)
	if err != nil {
		return PQSendResult{}, err
	}
	gasNonce, err := sc.ec.PendingNonceAt(sc.ctx, gasKey)
	if err != nil {
		return PQSendResult{}, err
	}
	tx, err := w.submitA(sc, a, b, data, gasNonce, sc.price, false, password)
	if err != nil {
		return PQSendResult{}, err
	}
	a.Queue = nil
	logging.Info("Sent a quantum-safe payment", "nonce", nonce, "calls", len(calls), "hash", tx.Hash())
	return PQSendResult{Nonce: nonce, Hash: tx.Hash().Hex()}, nil
}

// PQUnqueue takes a queued payment out: it was never signed, so it is
// gone at once (implementation plan §4.6).
func (w *Wallet) PQUnqueue(id, queueID string) error {
	return w.updatePQ(func(s *pqStoreFile) error {
		a, err := findPQ(s, id)
		if err != nil {
			return err
		}
		n := len(a.Queue)
		a.Queue = slices.DeleteFunc(a.Queue, func(q pqQueued) bool { return q.ID == queueID })
		if len(a.Queue) == n {
			return ErrPQUnknownQueue
		}
		return nil
	})
}

// waitingVariant finds nonce's newest Route A variant still waiting for a
// block. The caller holds w.pq.mu.
func (w *Wallet) waitingVariant(account string, nonce uint64) (*intentRecord, *intentVariant, error) {
	intents, err := w.intentsOfLocked(account)
	if err != nil {
		return nil, nil, err
	}
	for i := range intents {
		r := &intents[i]
		if r.Nonce != nonce {
			continue
		}
		if r.State != IntentPending {
			return nil, nil, ErrPQNotWaiting
		}
		for j := len(r.Variants) - 1; j >= 0; j-- {
			if v := &r.Variants[j]; v.Route == "A" && v.Raw != nil && v.GasKeyNonce != nil {
				return r, v, nil
			}
		}
	}
	return nil, nil, ErrPQNotWaiting
}

// PQSpeedUp sends a waiting payment's gas-key transaction again at a
// higher price, at the same gas-key nonce: at least the pool's 10% bump,
// at most the maxGasPrice the payment was signed with (§8.9). The intent
// itself is unchanged; nothing is signed by the account's keys.
func (w *Wallet) PQSpeedUp(id string, nonce uint64, password string) (SentTx, error) {
	if err := w.requireOpen(); err != nil {
		return SentTx{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		return SentTx{}, err
	}
	defer done()
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	_, a, _, err := w.pqReady(id)
	if err != nil {
		return SentTx{}, err
	}
	_, v, err := w.waitingVariant(a.Address, nonce)
	if err != nil {
		return SentTx{}, err
	}
	old := new(types.Transaction)
	if err := old.UnmarshalBinary(v.Raw); err != nil {
		return SentTx{}, err
	}
	si, err := pq.UnpackExecute(old.Data())
	if err != nil {
		return SentTx{}, err
	}
	price := bumpedPrice(old.GasPrice(), pqPriceBump)
	if price.Cmp(si.Intent.MaxGasPrice) > 0 {
		return SentTx{}, ErrPQBumpTooHigh
	}
	// The gas key pays the faster transaction's whole cost up front
	gasBal, err := sc.ec.BalanceAt(ctx, util.HexToAddress(a.GasKey), nil)
	if err != nil {
		return SentTx{}, err
	}
	if !canPayBump(gasBal, price, old.Gas()) {
		return SentTx{}, fmt.Errorf("%w: it holds %s wei, a higher fee needs %s", ErrPQBumpReserve, gasBal,
			new(big.Int).Mul(price, new(big.Int).SetUint64(old.Gas())))
	}
	b := &built{in: &si.Intent, g: old.Gas()}
	tx, err := w.submitA(sc, a, b, old.Data(), *v.GasKeyNonce, price, v.Cancel, password)
	if nonceTooLow(err) {
		// In a block already: the engine says so on its next look
		return SentTx{}, fmt.Errorf("%w: %v", ErrPQNotWaiting, err)
	}
	if err != nil {
		return SentTx{}, err
	}
	return SentTx{Hash: tx.Hash().Hex(), Nonce: nonce}, nil
}

// canPayBump reports whether a gas key holding gasBal can pay a
// replacement at price for gas, its up-front cost.
func canPayBump(gasBal, price *big.Int, gas uint64) bool {
	return gasBal != nil && gasBal.Cmp(new(big.Int).Mul(price, new(big.Int).SetUint64(gas))) >= 0
}

// PQCancel tries to cancel a waiting payment (§8.6, §8.9): an empty batch
// at the same account nonce. A payment the gas key sent is replaced at its
// gas-key nonce, outbidding it; one a relay service holds gets the cancel
// from the gas key at its next nonce; when the gas key can't pay, the
// cancel goes through the relay services. If the payment makes it into a
// block first, the cancel fails instead. After a cancel, the account sends
// nothing new until it's final.
func (w *Wallet) PQCancel(id string, nonce uint64, password string) (SentTx, error) {
	if err := w.requireOpen(); err != nil {
		return SentTx{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		return SentTx{}, err
	}
	defer done()
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	_, a, entry, err := w.pqReady(id)
	if err != nil {
		return SentTx{}, err
	}
	intents, err := w.intentsOfLocked(a.Address)
	if err != nil {
		return SentTx{}, err
	}
	i := slices.IndexFunc(intents, func(r intentRecord) bool { return r.Nonce == nonce })
	if i < 0 || intents[i].State != IntentPending || len(intents[i].Variants) == 0 {
		return SentTx{}, ErrPQNotWaiting
	}
	newest := intents[i].Variants[len(intents[i].Variants)-1]
	gasKey := util.HexToAddress(a.GasKey)
	gasBal, err := sc.ec.BalanceAt(ctx, gasKey, nil)
	if err != nil {
		return SentTx{}, err
	}
	b, err := w.build(sc, a, &entry, nonce, nil, gasBal, time.Unix(int64(sc.headAt), 0).Add(pq.DeadlinePinned), routeA(a))
	if err != nil {
		return SentTx{}, err
	}

	replace := newest.Route == "A" && newest.Raw != nil && newest.GasKeyNonce != nil
	if replace {
		// Its gas-key nonce used already: in a block, or taken by another
		// transaction, which no cancel at that nonce can replace
		gn, err := sc.ec.NonceAt(ctx, gasKey, nil)
		if err != nil {
			return SentTx{}, err
		}
		if gn > *newest.GasKeyNonce {
			if used, err := sc.accountNonce(util.HexToAddress(a.Address), nil); err == nil && used > nonce {
				return SentTx{}, ErrPQNotWaiting
			}
			replace = false
		}
	}

	switch {
	case replace:
		old := new(types.Transaction)
		if err := old.UnmarshalBinary(newest.Raw); err != nil {
			return SentTx{}, err
		}
		// The replacement must outbid the waiting transaction by the
		// pool's bump, within what the cancel itself is signed for
		price := bumpedPrice(old.GasPrice(), pqPriceBump)
		if price.Cmp(sc.price) < 0 {
			price = new(big.Int).Set(sc.price)
		}
		if routeAPossible(a, gasBal, price, b.g) {
			if price.Cmp(b.in.MaxGasPrice) > 0 {
				b.in.MaxGasPrice = price
				if b.in.MaxRefund, err = pq.MaxRefund(price, b.g, sc.feeCap); err != nil {
					return SentTx{}, err
				}
			}
			data, err := w.signAndCheck(sc, a, b, password)
			if err != nil {
				return SentTx{}, err
			}
			tx, err := w.submitA(sc, a, b, data, *newest.GasKeyNonce, price, true, password)
			if nonceTooLow(err) {
				return SentTx{}, fmt.Errorf("%w: %v", ErrPQNotWaiting, err)
			}
			if err != nil {
				return SentTx{}, err
			}
			logging.Info("Sent a cancel for a quantum-safe payment", "nonce", nonce)
			return SentTx{Hash: tx.Hash().Hex(), Nonce: nonce}, nil
		}
	case routeAPossible(a, gasBal, sc.price, b.g):
		// A relay service holds it, or another transaction took its gas-key
		// nonce: the gas key races it at its next nonce
		data, err := w.signAndCheck(sc, a, b, password)
		if err != nil {
			return SentTx{}, err
		}
		gasNonce, err := sc.ec.PendingNonceAt(ctx, gasKey)
		if err != nil {
			return SentTx{}, err
		}
		tx, err := w.submitA(sc, a, b, data, gasNonce, sc.price, true, password)
		if err != nil {
			return SentTx{}, err
		}
		logging.Info("Sent a cancel for a relayed quantum-safe payment", "nonce", nonce)
		return SentTx{Hash: tx.Hash().Hex(), Nonce: nonce}, nil
	}
	// The gas key can't: through the relay services
	v, err := w.sendB(sc, a, &entry, nonce, nil, gasBal, password, 0, true)
	if err != nil {
		return SentTx{}, err
	}
	logging.Info("Sent a cancel for a quantum-safe payment through a relay service", "nonce", nonce)
	return SentTx{Hash: v.TxHash, Nonce: nonce}, nil
}

// PQIntentView is one nonce's payment as the frontend shows it.
type PQIntentView struct {
	Nonce         uint64       `json:"nonce"`
	State         string       `json:"state"`
	Calls         []PQCallView `json:"calls"`
	Cancel        bool         `json:"cancel"`     // the winner, or the newest variant, is a cancel
	Cancelling    bool         `json:"cancelling"` // a cancel was sent and nothing is in a block yet
	Success       bool         `json:"success"`    // the winner's batch ran
	Block         uint64       `json:"block,omitempty"`
	Confirmations uint64       `json:"confirmations"`
	MaxFeeWei     string       `json:"maxFeeWei,omitempty"`
	CanSpeedUp    bool         `json:"canSpeedUp"`
	BumpReserve   bool         `json:"bumpReserve"` // a faster fee is within the limit, but the fee reserve can't pay it
	TxHash        string       `json:"txHash,omitempty"`
	Reorged       bool         `json:"reorged"`
	Signed        int64        `json:"signed"`
}

// PQCallView is one payment of an intent.
type PQCallView struct {
	To       string `json:"to"`
	ValueWei string `json:"valueWei"`
}

// PQIntents lists a quantum-safe account's payments, newest first, and
// its queue.
func (w *Wallet) PQIntents(id string) ([]PQIntentView, []PQQueuedView, error) {
	if err := w.requireOpen(); err != nil {
		return nil, nil, err
	}
	var head uint64
	if prl := w.node.Parallax(); prl != nil {
		head = prl.BlockChain().CurrentBlock().NumberU64()
	}
	// The account's nonce at the head: a payment below it is in a block
	// already, though the accounts' engine, every 15 seconds, hasn't said so
	// yet. It leaves Pending with its block, as a standard account's does.
	used, haveUsed := w.pqNonceAtHead(id)
	// What the gas key holds: a speed-up it can't pay isn't offered
	gasBal := w.pqGasBalance(id)
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return nil, nil, err
	}
	a, err := findPQ(&store, id)
	if err != nil {
		return nil, nil, err
	}
	intents, err := w.intentsOfLocked(a.Address)
	if err != nil {
		return nil, nil, err
	}
	out := []PQIntentView{}
	for i := len(intents) - 1; i >= 0; i-- {
		r := intents[i]
		if len(r.Variants) == 0 {
			continue
		}
		show := r.Variants[0]
		for _, v := range r.Variants {
			if v.Digest == r.Winner {
				show = v
			}
		}
		newest := r.Variants[len(r.Variants)-1]
		iv := PQIntentView{
			Nonce: r.Nonce, State: r.State, Block: r.Block, Reorged: r.Reorged, Success: r.Success,
			Signed: show.Signed, TxHash: show.TxHash, Calls: []PQCallView{},
		}
		// Shown by the payment, not its cancel: the cancel is its state
		for _, v := range r.Variants {
			if !v.Cancel {
				show = v
				break
			}
		}
		if r.Winner != (util.Hash{}) {
			for _, v := range r.Variants {
				if v.Digest == r.Winner {
					iv.Cancel = v.Cancel
					iv.TxHash = v.TxHash
				}
			}
		}
		if r.State == IntentPending && haveUsed && r.Nonce < used {
			iv.State = IntentMined
		}
		iv.Cancelling = iv.State == IntentPending && newest.Cancel
		for _, c := range show.Calls {
			if strings.EqualFold(c.Target, a.GasKey) {
				continue // the fee reserve's top-up isn't a payment
			}
			iv.Calls = append(iv.Calls, PQCallView{To: c.Target, ValueWei: c.Value})
		}
		if r.Block > 0 && (r.State == IntentMined || r.State == IntentFinal) {
			iv.Confirmations = pq.Confirmations(r.Block, head)
		}
		if newest.Raw != nil {
			tx := new(types.Transaction)
			if tx.UnmarshalBinary(newest.Raw) == nil {
				if si, err := pq.UnpackExecute(tx.Data()); err == nil {
					iv.MaxFeeWei = si.Intent.MaxRefund.String()
					bumped := bumpedPrice(tx.GasPrice(), pqPriceBump)
					within := iv.State == IntentPending && bumped.Cmp(si.Intent.MaxGasPrice) <= 0
					iv.CanSpeedUp = within && canPayBump(gasBal, bumped, tx.Gas())
					iv.BumpReserve = within && gasBal != nil && !iv.CanSpeedUp
				}
			}
		}
		out = append(out, iv)
	}
	queue := []PQQueuedView{}
	for _, q := range a.Queue {
		queue = append(queue, PQQueuedView{ID: q.ID, To: q.To, ValueWei: q.ValueWei})
	}
	return out, queue, nil
}

// PQQueuedView is a queued payment.
type PQQueuedView struct {
	ID       string `json:"id"`
	To       string `json:"to"`
	ValueWei string `json:"valueWei"`
}

// trackIntents follows a deployed account's intents on chain (§8.7):
// a nonce the latest block has used is mined, by the variant its Executed
// event names; one the newest final block has used is final; a mined one
// the chain no longer has used is waiting again, flagged for the user;
// one every variant of which is past its deadline by the median time past
// N deep is expired. Waiting gas-key transactions go out again. A gas key
// that has sent what the wallet didn't sign is a drain: its float stops.
// Then the queue goes out when nothing waits. The caller holds w.pq.mu.
func (w *Wallet) trackIntents(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, password string) error {
	account := util.HexToAddress(a.Address)
	latest, err := sc.accountNonce(account, nil)
	if err != nil {
		return err
	}
	var deep uint64
	checkAt, haveDeep := pq.ExpiryCheckHeight(sc.head, w.finalDepth())
	if haveDeep {
		if deep, err = sc.accountNonce(account, new(big.Int).SetUint64(checkAt)); err != nil {
			// The account may not have existed that far back
			deep = 0
		}
	}
	var mtp uint64
	if haveDeep {
		mtp = w.medianTimePast(checkAt)
	}
	list, err := w.loadIntentsLocked()
	if err != nil {
		return err
	}
	changed := false
	maxGasNonce := int64(-1)
	// Route A variants whose gas-key nonce another transaction used,
	// signed again once the loop's changes are kept
	var dead []deadVariant
	slots := &gasSlots{}
	for i := range list {
		r := &list[i]
		if !strings.EqualFold(r.Account, a.Address) {
			continue
		}
		for _, v := range r.Variants {
			if v.GasKeyNonce != nil && int64(*v.GasKeyNonce) > maxGasNonce {
				maxGasNonce = int64(*v.GasKeyNonce)
			}
		}
		if r.State == IntentFinal || r.State == IntentExpired {
			continue
		}
		switch {
		case r.Nonce < latest:
			digest, success, block, err := w.executedLog(sc, account, r.Nonce, a.DeployedBlock)
			if err != nil {
				return err
			}
			state := IntentMined
			if r.Nonce < deep {
				state = IntentFinal
			}
			if r.State != state || r.Winner != digest || r.Block != block {
				if r.State == IntentMined && r.Winner != (util.Hash{}) && r.Winner != digest {
					r.Reorged = true // a reorg swapped which variant won
				}
				r.State, r.Winner, r.Block, r.Success = state, digest, block, success
				if state == IntentFinal {
					for j := range r.Variants {
						r.Variants[j].Raw = nil
					}
				}
				changed = true
			}
		default:
			if r.State == IntentMined {
				// Its block was taken away: waiting again (§8.7)
				r.State, r.Winner, r.Block, r.Reorged = IntentPending, util.Hash{}, 0, true
				changed = true
				logging.Warn("A reorganisation took a quantum-safe payment's block away", "nonce", r.Nonce)
			}
			if haveDeep && slices.IndexFunc(r.Variants, func(v intentVariant) bool { return v.Deadline >= mtp }) < 0 {
				r.State = IntentExpired
				for j := range r.Variants {
					r.Variants[j].Raw = nil
				}
				changed = true
				continue
			}
			// Through a relayer: handed on if it failed for sure (§8.5)
			if v := r.Variants[len(r.Variants)-1]; v.Route != "A" {
				if err := w.handOff(sc, a, entry, r, v, password); err != nil {
					logging.Warn("Failed to hand a quantum-safe payment to another relay service", "nonce", r.Nonce, "err", err)
				}
				continue
			}
			// Its gas-key nonce used, the payment not made: it never will be
			if d, ok := w.deadRouteA(sc, a, slots, r); ok {
				dead = append(dead, d)
				continue
			}
			// The newest variant goes out again: the node keeps no journal
			if v := r.Variants[len(r.Variants)-1]; v.Raw != nil {
				tx := new(types.Transaction)
				if tx.UnmarshalBinary(v.Raw) == nil {
					_ = sc.ec.SendTransaction(sc.ctx, tx) // already known, or replaced: either is fine
				}
			}
		}
	}
	if changed {
		if err := w.saveIntentsLocked(list); err != nil {
			return err
		}
	}
	for _, d := range dead {
		if !d.own && !a.Drained {
			a.Drained = true
			logging.Warn("A quantum-safe account's gas key sent a transaction the wallet didn't sign in place of a payment: payments go through relay services from now on", "index", a.Index, "nonce", d.nonce)
		}
		if err := w.resendDead(sc, a, entry, d.nonce, d.v, password); err != nil {
			logging.Warn("Failed to send again a quantum-safe payment whose gas-key transaction was taken over", "nonce", d.nonce, "err", err)
		}
	}

	// Drain detection (§8.5): the gas key's chain nonce is past every
	// transaction the wallet signed for it
	if !a.Drained && maxGasNonce >= 0 {
		gn, err := sc.ec.NonceAt(sc.ctx, util.HexToAddress(a.GasKey), nil)
		if err == nil && int64(gn) > maxGasNonce+1 {
			a.Drained = true
			logging.Warn("A quantum-safe account's fee reserve changed unexpectedly: payments go through relay services from now on", "index", a.Index)
		}
	}

	// The queue, once nothing waits
	if len(a.Queue) > 0 {
		intents, err := w.intentsOfLocked(a.Address)
		if err != nil {
			return err
		}
		if waiting, blocked := sendState(intents); !waiting && !blocked {
			if _, err := w.sendQueue(sc, a, entry, password); err != nil {
				return err
			}
		}
	}
	return nil
}

// deadVariant is a nonce's newest Route A variant that can't run any
// more: its gas-key nonce is used and the account's nonce didn't move.
// own says the transaction at that nonce was the wallet's, which reverted.
type deadVariant struct {
	nonce uint64
	v     intentVariant
	own   bool
}

// gasSlots are the gas key's and the account's nonces at sc.head, read
// once and together, so a block in between can't make a payment mined
// in it look taken over.
type gasSlots struct {
	read, ok       bool
	gas, accountAt uint64
}

func (s *gasSlots) load(sc *pqSendContext, a *pqAccount) bool {
	if s.read {
		return s.ok
	}
	s.read = true
	at := new(big.Int).SetUint64(sc.head)
	gn, err := sc.ec.NonceAt(sc.ctx, util.HexToAddress(a.GasKey), at)
	if err != nil {
		return false
	}
	an, err := sc.accountNonce(util.HexToAddress(a.Address), at)
	if err != nil {
		return false
	}
	s.gas, s.accountAt, s.ok = gn, an, true
	return true
}

// deadRouteA reports whether r's newest variant is a Route A transaction
// whose gas-key nonce the chain has used while r's nonce is still unused:
// another transaction took its place (the gas key's key in other hands,
// or the same phrase on another device), or the wallet's own reverted.
// Sent again as it is, the node would only refuse it.
func (w *Wallet) deadRouteA(sc *pqSendContext, a *pqAccount, slots *gasSlots, r *intentRecord) (deadVariant, bool) {
	v := r.Variants[len(r.Variants)-1]
	if v.Route != "A" || v.GasKeyNonce == nil || !slots.load(sc, a) {
		return deadVariant{}, false
	}
	if *v.GasKeyNonce >= slots.gas || r.Nonce < slots.accountAt {
		return deadVariant{}, false
	}
	d := deadVariant{nonce: r.Nonce, v: v}
	for _, o := range r.Variants {
		if o.Route != "A" || o.GasKeyNonce == nil || *o.GasKeyNonce != *v.GasKeyNonce || o.TxHash == "" {
			continue
		}
		if _, err := sc.ec.TransactionReceipt(sc.ctx, util.HexToHash(o.TxHash)); err == nil {
			d.own = true
		}
	}
	return d, true
}

// resendDead signs nonce's payment of v again: through the gas key at
// its next nonce while it can, through the relay services otherwise
// (§8.5). Either is simulated before it goes, so a payment that would
// fail again isn't sent. The caller holds w.pq.mu.
func (w *Wallet) resendDead(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, v intentVariant, password string) error {
	gasKey := util.HexToAddress(a.GasKey)
	gasBal, err := sc.ec.BalanceAt(sc.ctx, gasKey, nil)
	if err != nil {
		return err
	}
	calls := userCalls(v)
	b, err := w.build(sc, a, entry, nonce, calls, gasBal, time.Unix(int64(sc.headAt), 0).Add(pq.DeadlinePinned), routeA(a))
	if err != nil {
		return err
	}
	if !routeAPossible(a, gasBal, sc.price, b.g) {
		_, err := w.sendB(sc, a, entry, nonce, calls, gasBal, password, 0, v.Cancel)
		return err
	}
	data, err := w.signAndCheck(sc, a, b, password)
	if err != nil {
		return err
	}
	gasNonce, err := sc.ec.PendingNonceAt(sc.ctx, gasKey)
	if err != nil {
		return err
	}
	_, err = w.submitA(sc, a, b, data, gasNonce, sc.price, v.Cancel, password)
	return err
}

// executedLog finds the Executed event of account's nonce: the variant's
// digest that ran, whether its batch succeeded, and its block.
func (w *Wallet) executedLog(sc *pqSendContext, account util.Address, nonce, from uint64) (util.Hash, bool, uint64, error) {
	ev := pq.AccountABI.Events["Executed"]
	logs, err := sc.ec.FilterLogs(sc.ctx, parallax.FilterQuery{
		FromBlock: new(big.Int).SetUint64(from), Addresses: []util.Address{account},
		Topics: [][]util.Hash{{ev.ID}, {util.BigToHash(new(big.Int).SetUint64(nonce))}},
	})
	if err != nil {
		return util.Hash{}, false, 0, err
	}
	for i := len(logs) - 1; i >= 0; i-- {
		l := logs[i]
		if l.Removed {
			continue
		}
		vals, err := ev.Inputs.NonIndexed().Unpack(l.Data)
		if err != nil || len(vals) < 2 {
			continue
		}
		return util.Hash(vals[0].([32]byte)), vals[1].(bool), l.BlockNumber, nil
	}
	return util.Hash{}, false, 0, fmt.Errorf("wallet: no record of nonce %d's payment on chain", nonce)
}

// medianTimePast is consensus' median time past at a block.
func (w *Wallet) medianTimePast(block uint64) uint64 {
	prl := w.node.Parallax()
	if prl == nil {
		return 0
	}
	bc := prl.BlockChain()
	var times []uint64
	h := bc.GetHeaderByNumber(block)
	for h != nil && len(times) < pq.MTPWindow {
		times = append(times, h.Time)
		if h.Number.Sign() == 0 {
			break
		}
		h = bc.GetHeader(h.ParentHash, h.Number.Uint64()-1)
	}
	return pq.MedianTimePast(times)
}
