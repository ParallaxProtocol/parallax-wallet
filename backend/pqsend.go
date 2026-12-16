// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	"github.com/ParallaxProtocol/parallax/v2/rpc"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// Sending from quantum-safe accounts through their own gas key, Route A
// (docs/virtual-sphincsplus-spec.md §11–§15).
//
// A payment is an intent: signed by both legs, simulated in full, kept
// (intents.sealed) and only then submitted by the account's gas key, which
// the account pays back. One intent is in flight at a time (§14.3): what is
// asked for while one waits for its block is queued, unsigned, and goes
// out together in the next. The chain is the source of truth: PQRefresh
// follows each nonce to final, finalDepth deep, through reorganisations
// and expiry by median time past (§15).

var (
	ErrPQFeeReserve   = errors.New("wallet: the account's fee reserve is too low to send through it, and no relay service is set up")
	ErrPQNoFunds      = errors.New("wallet: the account doesn't hold enough to pay this and its fee")
	ErrPQNotWaiting   = errors.New("wallet: that payment isn't waiting for a block any more")
	ErrPQBumpTooHigh  = errors.New("wallet: a higher fee would be above the limit this payment was signed with")
	ErrPQBumpReserve  = errors.New("wallet: the account's fee reserve can't pay a higher fee for this payment")
	ErrPQSimulation   = errors.New("wallet: this payment would fail, so it wasn't sent; nothing was spent")
	ErrPQUnknownQueue = errors.New("wallet: no such queued payment")
	ErrPQQueueFull    = fmt.Errorf("wallet: %d payments already wait for this account's next one: send this one once they've gone out", maxQueue)
	// ErrPQPriceChanged: the payment's most fee (maxRefund and any relay
	// fee) is now more than the user reviewed. Nothing was sent: it's to
	// be reviewed again.
	ErrPQPriceChanged = errors.New("wallet: the fee went up since this payment was reviewed: review it again")
	// ErrPQGasNonceTaken: another transaction from the account's fee
	// reserve took the place of the payment's, which never ran: it can't be
	// sped up, and the wallet signs it again on its own, through the fee
	// reserve or a relay service, whichever can take it.
	ErrPQGasNonceTaken = errors.New("wallet: another transaction from the fee reserve took this payment's place; the wallet signs it again on its own")
	// ErrPQGasNonceNoRoute: as ErrPQGasNonceTaken, but the fee reserve
	// can't send it again and no relay service is set up: it waits for one
	// until its time runs out.
	ErrPQGasNonceNoRoute = errors.New("wallet: another transaction from the fee reserve took this payment's place; it can go out again only through a relay service, and none is set up")
	// ErrPQGasNonceLapsed: as ErrPQGasNonceTaken, but the payment's time to
	// go out has passed: it isn't signed again, and shows as expired.
	ErrPQGasNonceLapsed = errors.New("wallet: another transaction from the fee reserve took this payment's place, and its time to go out has passed: it won't be sent")
	// ErrPQMayBeOut: what was asked for was kept, then cut off as it went
	// out (the wallet locked, the time up, a relay service that didn't
	// answer): it may be out. It isn't an error to the user, who mustn't
	// send it again: it shows as waiting for its block, and the wallet
	// follows it (PQSendResult.Unsure).
	ErrPQMayBeOut = errors.New("wallet: the payment may have gone out: it shows as waiting for its block, and the wallet follows it")
	// errPQUnsettled: an intent kept below the account's nonce isn't
	// accounted for yet (the engine hasn't seen what used its nonce): the
	// queue waits for it, as it may be what paid some of it.
	errPQUnsettled = errors.New("wallet: a payment of this account is in a block the wallet hasn't followed yet")
	// ErrPQRefusedMayHaveRun: a payment relay services said they refused
	// may have run all the same, or still may: what used the account's
	// nonce isn't followed yet, and all that's kept at that nonce is what
	// they refused (R12); or its nonce waits for its block with another
	// payment, which would leave a new one queued behind it (R48,
	// refusedMayRun); or another payment's block took its nonce and isn't
	// final, which a reorganisation can undo (R73). The user was told
	// nothing was sent, so a payment asked for now may be that one again,
	// which would be paid twice. Nothing is signed or queued; once the
	// engine has looked (within seconds), or the payment at its nonce is
	// in a block and that block is final (the confirmations the user set),
	// the refused one shows as made, or can't be (R69).
	ErrPQRefusedMayHaveRun = errors.New("wallet: a payment from this account that a relay service refused may still be made: nothing more is sent or queued until the wallet knows, from a few seconds to when the payment at its place is in a block and final; then send again if it's still due")
)

// Fixed parts of an intent (§11).
const (
	callsGasMargin = 120 // percent over the estimate
)

// Why a queued payment can't go out now (PQQueuedView.Stuck).
const (
	StuckNoFunds      = "noFunds"      // the account can't pay it beside what goes before it
	StuckPriceChanged = "priceChanged" // its fee is now above what was reviewed
	StuckWouldFail    = "wouldFail"    // it would fail now (the recipient refuses it): the others go without it
	StuckNoRoute      = "noRoute"      // neither the fee reserve nor a relay service can send the queue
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
	rpc     gasEstimator // eth_estimateGas on the latest block
	chainID *big.Int
	price   *big.Int
	head    uint64
	headAt  uint64 // the head's timestamp
	feeCap  *big.Int
	// engine is set for the engine's own passes (PQRefresh), which wait
	// out relay services that refused lately (relayDue)
	engine bool
	// quoting is set when an intent is only priced (PQQuote, the queue's
	// budget): a batch the balance can't pay with its reserve beside still
	// gets a price, from the estimate without the reserve
	quoting bool
	// maxFee, when set, is the most fee the user reviewed for an intent
	// (its reserve: maxRefund and a relayer's fee): a dearer one isn't
	// signed. The fee reserve's top-up isn't bound: it's the user's own,
	// moved to their fee reserve, at most its float
	maxFee *big.Int
}

// gasEstimator is eth_estimateGas (pq.RPCCaller's).
type gasEstimator interface {
	EstimateGas(ctx context.Context, msg pq.CallMsg) (uint64, error)
}

// pqEstimatorForTests, when set, wraps the node's eth_estimateGas for the
// sends: the tests' way to have the node say what it wouldn't (a signed
// intent using more gas than it reserves). Nil outside tests.
var pqEstimatorForTests func(gasEstimator) gasEstimator

// pqContext is the context of an operation that signs for the accounts:
// it ends after d, or as the wallet locks (sessionContext), and then
// nothing more is signed with the password it was given (stillOn).
func (w *Wallet) pqContext(d time.Duration) (context.Context, context.CancelFunc, error) {
	parent, err := w.sessionContext()
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(parent, d)
	return ctx, cancel, nil
}

// pqClock is the computer's clock, for deadlineIn. The tests' chains keep
// times of their own, near 1970: they set it to the zero time, so a
// deadline follows the head's time there.
var pqClock = time.Now

// deadlineIn is the deadline of an intent signed now that may run for d:
// d from now (spec §11.5), by the later of the computer's clock and the
// head's time. The head's time alone would put it in the past once the
// chain has had no block for d (a development chain left idle), and the
// transaction would revert as it ran: the checks before it's sent run on
// the head, whose time is still before it.
func (sc *pqSendContext) deadlineIn(d time.Duration) time.Time {
	base := time.Unix(int64(sc.headAt), 0)
	if now := pqClock(); now.After(base) {
		base = now
	}
	return base.Add(d)
}

// stillOn is nil while ctx runs; once it's over, why: ErrLocked when the
// wallet locked (pqContext), or its time ran out.
func stillOn(ctx context.Context) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

func (w *Wallet) newPQSendContext(ctx context.Context) (*pqSendContext, func(), error) {
	ec, caller, chainID, done, err := w.pqNode()
	if err != nil {
		return nil, nil, err
	}
	sc := &pqSendContext{ctx: ctx, ec: ec, caller: caller, chainID: chainID, feeCap: w.nodeFeeCap()}
	rpc, _ := caller.(pq.RPCCaller)
	sc.rpc = rpc
	if pqEstimatorForTests != nil {
		sc.rpc = pqEstimatorForTests(sc.rpc)
	}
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

// pqGasKeyAtHead is a deployed account's gas-key balance and nonce at the
// head, each nil when it couldn't be read.
func (w *Wallet) pqGasKeyAtHead(id string) (*big.Int, *uint64) {
	a, err := w.pqAccountByID(id)
	if err != nil || a.State != PQDeployed || a.GasKey == "" {
		return nil, nil
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return nil, nil
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	gasKey := util.HexToAddress(a.GasKey)
	var bal *big.Int
	if b, err := ec.BalanceAt(ctx, gasKey, nil); err == nil {
		bal = b
	}
	var nonce *uint64
	if n, err := ec.NonceAt(ctx, gasKey, nil); err == nil {
		nonce = &n
	}
	return bal, nonce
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
	in    *pq.Intent
	g     uint64
	topUp *big.Int // the float top-up call's value, if one is in the batch
	queued
}

// cost is what b takes from the account beyond its payments, at most: its
// reserve (maxRefund and a relayer's fee) and the fee reserve's top-up,
// which stays the user's but leaves the account.
func (b *built) cost() *big.Int {
	c := b.in.Reserve()
	if b.topUp != nil {
		c.Add(c, b.topUp)
	}
	return c
}

// reviewedFeeSlack is how far, in percent, the most fee a review shows
// (PQQuoteView.MaxFeeWei, PQCancelQuoteView.MaxFeeWei) is above the
// reserve it priced: the estimate moves a little between the review and
// the signing (a top-up call added as the fee reserve dipped below its
// float, say), which isn't the price going up. It's in what's shown, so
// "up to" is the most that can be signed (L-b).
const reviewedFeeSlack = 10

// reviewedMaxFee is the most fee a review of an intent reserving reserve
// shows, and binds the signing to: reserve and reviewedFeeSlack, rounded
// up.
func reviewedMaxFee(reserve *big.Int) *big.Int {
	m := new(big.Int).Mul(reserve, big.NewInt(100+reviewedFeeSlack))
	m.Add(m, big.NewInt(99))
	return m.Quo(m, big.NewInt(100))
}

// feeAbove reports whether b's most fee (its reserve) is above bound, the
// one reviewed (reviewedMaxFee); never without a bound.
func feeAbove(b *built, bound *big.Int) bool {
	return bound != nil && b.in.Reserve().Cmp(bound) > 0
}

// callsTotal is what calls pay out.
func callsTotal(calls []pq.Call) *big.Int {
	t := new(big.Int)
	for _, c := range calls {
		if c.Value != nil {
			t.Add(t, c.Value)
		}
	}
	return t
}

// queued is what an intent carries of its account's queue: the entries'
// IDs, kept on each variant (intentVariant.QueueIDs), and the check that
// they still wait as it's kept (queueCheck; nil for none).
type queued struct {
	queueIDs []string
	check    func(*pqStoreFile) error
}

// build prices an intent of calls at nonce (§11): callsGas estimated by
// running executeBatch as the account, twice so the reserve is in, G, and
// maxRefund at 1.25 times the policy price. A top-up of the gas key's
// float goes in the batch when it's below F (§12.1).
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
			// The node's trouble, or the operation over, isn't the batch's:
			// nothing is marked as failing for it (R64)
			if nodeTrouble(sc.ctx, err) {
				return 0, err
			}
			if _, cerr := sc.caller.Call(sc.ctx, pq.CallMsg{From: account, To: account, Data: data}, nil); cerr != nil {
				if nodeTrouble(sc.ctx, cerr) {
					return 0, cerr
				}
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
			// Only priced: the first pass's figures stand
			if pass == 1 && sc.quoting && errors.Is(err, ErrPQSimulation) {
				break
			}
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
	return &built{in: in, g: g, topUp: topUp}, nil
}

// signAndCheck signs b with the account's keys and checks the signed
// intent runs (§11.3 step 6): eth_estimateGas within G and success from
// eth_call, from the gas key. A verifier refusal is retried with a fresh
// randomizer, then with the deadline a second later, which changes the
// digest (§11.3 step 6); other failures stop it.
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
	// Locked meanwhile: nothing more is signed with the password given
	if err := stillOn(sc.ctx); err != nil {
		return nil, err
	}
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

// nodeTrouble reports whether a simulation's error is the node's or the
// operation's rather than the calls': the operation over (the wallet
// locked, its time up), no answer from the node (not a JSON-RPC error),
// or an answer that it couldn't read the state or ran out of time. Any
// other answer is the calls failing (ErrPQSimulation): taken for trouble,
// a batch that fails would hold the queue up with nothing marked, which
// is worse than a mark that's wrong until the next try (R64).
func nodeTrouble(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var re rpc.Error
	if !errors.As(err, &re) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, s := range []string{"header not found", "block not found", "unknown block", "missing trie node", "execution aborted", "state is not available", "historical state"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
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
// gasNonce and gasPrice: kept first, so it is never out unrecorded. Cut
// off as it goes out (the wallet locked, the time up), the node may have
// taken it all the same: it stays kept, goes out again from there, and
// the transaction comes back with ErrPQMayBeOut, which the user's
// operations take as success (N1). After a signing fault latched
// (pq.FaultLatched) the gas key signs nothing either, a speed-up's
// transaction included, which reuses an intent signed before: nothing more
// is signed for any account until the app restarts (spec §5.4).
func (w *Wallet) submitA(sc *pqSendContext, a *pqAccount, b *built, data []byte, gasNonce uint64, gasPrice *big.Int, cancel bool, password string) (*types.Transaction, error) {
	account := util.HexToAddress(a.Address)
	if pq.FaultLatched() {
		return nil, pq.ErrFaultLatched
	}
	if err := stillOn(sc.ctx); err != nil {
		return nil, err
	}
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
		// Signed twice, the two compared and the signature recovered to
		// the gas key, as the account's own keys are checked (spec §5.4):
		// a fault here latches, and nothing more is signed (R81)
		signer := types.LatestSignerForChainID(sc.chainID)
		unsigned := types.NewTransaction(gasNonce, account, new(big.Int), b.g, gasPrice, data)
		if signed, err = gasKeySign(unsigned, signer, key); err != nil {
			return err
		}
		again, err := gasKeySign(unsigned, signer, key)
		if err != nil {
			return err
		}
		if signed.Hash() != again.Hash() {
			logging.Error("The fee reserve's two signatures of a quantum-safe payment differ: signing stops")
			return pq.ReportFault()
		}
		if from, err := types.Sender(signer, signed); err != nil || from != util.HexToAddress(a.GasKey) {
			logging.Error("The fee reserve's signature of a quantum-safe payment isn't its key's: signing stops", "err", err)
			return pq.ReportFault()
		}
		return nil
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
		TopUpTo: a.GasKey, QueueIDs: b.queueIDs,
	}
	nonce := b.in.Nonce.Uint64()
	// The same intent sent again (a speed-up) is kept already, and its
	// transaction may still be in the pool: what's kept changes only once
	// the node takes the new one, so a refusal leaves the payment tracked
	resend, err := w.keepVariant(a.Address, nonce, v, b.check)
	if err != nil {
		return nil, err
	}
	if pqBeforeBroadcast != nil {
		pqBeforeBroadcast()
	}
	// The tests' cut-off (DevPQCutOffNext, development builds only): kept,
	// never reaching the node, as a send cut off before it got there
	if !resend && devCutOff() {
		return signed, devCutOffErr
	}
	if err := sc.ec.SendTransaction(sc.ctx, signed); err != nil {
		if sc.ctx.Err() != nil {
			// Cut off: kept, and a speed-up's faster transaction is what's
			// sent again from now on, as either may be the one out
			if resend {
				if rerr := w.recordIntent(a.Address, nonce, v); rerr != nil {
					logging.Warn("Failed to keep a payment's faster transaction, cut off as it went out", "nonce", nonce, "err", rerr)
				}
			}
			return signed, fmt.Errorf("%w: %w", ErrPQMayBeOut, err)
		}
		// Never broadcast: the variant goes again, so nothing waits on it
		if !resend {
			w.dropVariant(a.Address, nonce, v.Digest)
		}
		return nil, fmt.Errorf("wallet: the node refused the transaction: %w", err)
	}
	if resend {
		if err := w.recordIntent(a.Address, nonce, v); err != nil {
			// The intent is kept and followed by its digest all the same
			logging.Error("Failed to keep a payment's faster transaction", "nonce", nonce, "err", err)
		}
	}
	return signed, nil
}

// gasKeySign signs a gas-key transaction (submitA): types.SignTx, which
// the tests replace to have a signature come out wrong.
var gasKeySign = types.SignTx

// pqBeforeBroadcast, when set, runs as submitA is about to broadcast a
// kept transaction: the tests' way to cut the operation off there. Nil
// outside tests.
var pqBeforeBroadcast func()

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

// PQQuoteView is what a payment would cost, for the Send screen: the most
// it can cost and what it usually does, any fee-reserve top-up it
// carries, the most that can be sent, and whether it would go out now or
// wait in the queue. It's priced as it
// would go out: with the queued payments, which go in the same intent
// (§14.3), and after what waiting intents may still take; through a relay
// service (Relayed) at the most fee one may ask when the fee reserve
// can't send it. NoRoute: neither can, as no relay service is set up.
// MaxFeeWei is the most the payment is signed with (reviewedMaxFee), the
// bound PQSend takes.
type PQQuoteView struct {
	MaxFeeWei     string `json:"maxFeeWei"`
	TypicalFeeWei string `json:"typicalFeeWei"`
	TopUpWei      string `json:"topUpWei,omitempty"`
	MaxValueWei   string `json:"maxValueWei"`
	BalanceWei    string `json:"balanceWei"`
	// CommittedWei is what the account has signed or queued that the
	// balance still holds: waiting payments at their most, queued ones
	CommittedWei string `json:"committedWei"`
	Sufficient   bool   `json:"sufficient"`
	Queued       bool   `json:"queued"`
	Blocked      bool   `json:"blocked"`
	Relayed      bool   `json:"relayed"`
	NoRoute      bool   `json:"noRoute"`
	// RefusedMayRun: a payment relay services refused may still run, so
	// PQSend would refuse this one now (ErrPQRefusedMayHaveRun,
	// refusedHolds) rather than sign or queue it (R76)
	RefusedMayRun bool `json:"refusedMayRun,omitempty"`
	// What the Send page shows as it shows a standard send's (SendQuote):
	// the gas price the payment goes out at, the policy price beside it,
	// the gas it reserves, and FeeWei, the most its network fee comes to
	// (GasLimit × GasPriceWei when the fee reserve sends it; MaxFeeWei
	// through a relay service, which picks its own price)
	GasPriceWei       string `json:"gasPriceWei"`
	SuggestedPriceWei string `json:"suggestedPriceWei"`
	GasLimit          uint64 `json:"gasLimit"`
	FeeWei            string `json:"feeWei"`
	ToContract        bool   `json:"toContract"`
	ToSelf            bool   `json:"toSelf"`
	// ReserveMaxPriceWei, with NoRoute, is the highest gas price the fee
	// reserve could send it at, when that's at least the policy price: the
	// price chosen is above what it holds
	ReserveMaxPriceWei string `json:"reserveMaxPriceWei,omitempty"`
}

// routeAPossible reports whether the gas key can submit an intent
// reserving g gas: it isn't drained, the fee reserve is on, and it holds
// the up-front cost at the price it would pay.
func routeAPossible(a *pqAccount, gasBal, price *big.Int, g uint64) bool {
	return !a.Drained && a.Settings.FeeReserve && gasBal.Cmp(new(big.Int).Mul(price, new(big.Int).SetUint64(g))) >= 0
}

// pqReady is a copy of a deployed account, for sending, and its
// deployment; what the send changes goes back by pqCommit.
func (w *Wallet) pqReady(id string) (*pqAccount, pq.Deployment, error) {
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	w.pq.mu.Unlock()
	if err != nil {
		return nil, pq.Deployment{}, err
	}
	found, err := findPQ(&store, id)
	if err != nil {
		return nil, pq.Deployment{}, err
	}
	a := cloneAccount(*found)
	if a.State != PQDeployed {
		return nil, pq.Deployment{}, ErrPQNotDeployed
	}
	entry, err := w.pqEntry(&a)
	return &a, entry, err
}

// sendState says whether an account has an intent waiting for its block,
// and whether new ones are held back by a nonce whose variants pay
// differently (a cancel, a merge) until it's final (§15: no conflicting
// re-send before finality). A hand-off to another relayer pays the same,
// so it holds nothing back. What relay services refused counts for
// neither, unless it's what ran.
func sendState(intents []intentRecord) (waiting, blocked bool) {
	for _, r := range intents {
		vs := liveVariants(r)
		for _, v := range r.Variants {
			if v.Refused && r.Winner != (util.Hash{}) && v.Digest == r.Winner {
				vs = append(vs, v)
			}
		}
		if len(vs) == 0 {
			continue
		}
		switch r.State {
		case IntentPending:
			waiting = true
			blocked = blocked || variantsDiffer(vs)
		case IntentMined:
			blocked = blocked || variantsDiffer(vs)
		}
	}
	return
}

// variantsDiffer reports whether a nonce's variants make different
// payments, the fee reserve's top-ups aside.
func variantsDiffer(vs []intentVariant) bool {
	for _, v := range vs[min(1, len(vs)):] {
		if paymentsKey(v) != paymentsKey(vs[0]) {
			return true
		}
	}
	return false
}

// paymentsKey names the payments a variant makes, the fee reserve's
// top-up aside: variants with the same key pay the same.
func paymentsKey(v intentVariant) string {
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

// refusedMayRun reports whether a variant a relay service refused may
// still run, paying what no live variant of its nonce does: its record
// waits for its block, or is in one another variant took that isn't final
// yet, which a reorganisation can take away (R73). The user was told it
// wasn't sent, so a payment they ask for now may be that one again.
// Signed at that same nonce, only one of the two can run; queued behind
// it, or signed past it, both could (R48). Compared call by call, the fee
// reserve's top-up aside (refusedUncovered): a refused hand-off of a
// payment still waiting with another service, or a refused variant whose
// payments a live one makes too, holds nothing back; nor does a refused
// cancel, which pays nothing (R66), nor the winner itself, which ran.
func refusedMayRun(intents []intentRecord) bool {
	for _, r := range intents {
		if r.State != IntentPending && r.State != IntentMined {
			continue
		}
		if refusedUncovered(r) {
			return true
		}
	}
	return false
}

// refusedUncovered reports whether one of r's refused variants, not a
// cancel nor r's winner, makes a payment (by to, value and data, counted)
// that none of r's live variants, nor its winner, makes as many times.
func refusedUncovered(r intentRecord) bool {
	var live []map[string]int
	for _, v := range r.Variants {
		if !v.Refused || (r.Winner != (util.Hash{}) && v.Digest == r.Winner) {
			live = append(live, paymentCounts(v))
		}
	}
	for _, v := range r.Variants {
		if !v.Refused || v.Cancel || (r.Winner != (util.Hash{}) && v.Digest == r.Winner) {
			continue
		}
		for k, n := range paymentCounts(v) {
			if !slices.ContainsFunc(live, func(l map[string]int) bool { return l[k] >= n }) {
				return true
			}
		}
	}
	return false
}

// paymentCounts counts a variant's payments by what each pays, the fee
// reserve's top-up aside.
func paymentCounts(v intentVariant) map[string]int {
	out := map[string]int{}
	for _, c := range v.Calls {
		if v.TopUpTo != "" && strings.EqualFold(c.Target, v.TopUpTo) {
			continue
		}
		out[fmt.Sprintf("%s:%s:%x", strings.ToLower(c.Target), c.Value, c.Data)]++
	}
	return out
}

// minedRecords are intents' records in a block not yet final.
func minedRecords(intents []intentRecord) []intentRecord {
	return slices.DeleteFunc(slices.Clone(intents), func(r intentRecord) bool { return r.State != IntentMined })
}

// refusedHolds reports whether a payment asked for now would be refused
// for a variant relay services refused that may still run
// (ErrPQRefusedMayHaveRun), the account's nonce at the head being nonce,
// as PQSend works it out: queued behind a waiting or unsettled nonce
// while refusedMayRun; signed at the next nonce while a refused-only
// record below it isn't followed yet (R12), or while a record in a block
// not yet final holds one (R73). For the quote to say so (R76).
func refusedHolds(intents []intentRecord, nonce uint64) bool {
	if waiting, blocked := sendState(intents); waiting || blocked {
		return refusedMayRun(intents)
	}
	unsettled := false
	for _, r := range intents {
		if r.State == IntentPending && r.Nonce < nonce {
			if len(liveVariants(r)) == 0 {
				return true
			}
			unsettled = true
		}
	}
	if unsettled {
		return refusedMayRun(intents)
	}
	return refusedMayRun(minedRecords(intents))
}

// refusedHeldIDs are the queued payments a refused variant carries while
// its record is in a block another variant took, not yet final: a
// reorganisation may take that block away and the refused one run at the
// nonce, so they aren't signed past it meanwhile (R73). They stay in the
// queue and go once the payment at that nonce is final. Should a reorg put
// the record back to waiting, they stay queued while its nonce waits: they
// go at that nonce if it expires, or past it once the payment there is
// final.
func refusedHeldIDs(intents []intentRecord) map[string]bool {
	out := map[string]bool{}
	for _, r := range intents {
		if r.State != IntentMined {
			continue
		}
		for _, v := range r.Variants {
			if v.Refused && v.Digest != r.Winner {
				for _, id := range v.QueueIDs {
					out[id] = true
				}
			}
		}
	}
	return out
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
	// An intent carries at most 2^128 wei a call (pq.ErrIntentBounds), far
	// above all the LAX there will ever be (21 million is about 2^84 wei)
	if value.BitLen() > 128 {
		return pq.Call{}, ErrPQNoFunds
	}
	return pq.Call{Target: recipient, Value: value}, nil
}

// pendingSpend is the most an account's waiting intents can still take
// from it, the latest block's nonce being latest: for each nonce not used
// there, its costliest live variant's calls (a top-up among them) and
// reserve.
func pendingSpend(intents []intentRecord, latest uint64) *big.Int {
	out := new(big.Int)
	for _, r := range intents {
		if r.State != IntentPending || r.Nonce < latest {
			continue
		}
		most := new(big.Int)
		for _, v := range liveVariants(r) {
			if s := variantSpend(v); s.Cmp(most) > 0 {
				most = s
			}
		}
		out.Add(out, most)
	}
	return out
}

// variantSpend is the most a variant can take from its account: its
// calls and its reserve.
func variantSpend(v intentVariant) *big.Int {
	s := new(big.Int)
	for _, c := range v.Calls {
		if value, ok := new(big.Int).SetString(c.Value, 10); ok {
			s.Add(s, value)
		}
	}
	if si := variantIntent(v); si != nil {
		s.Add(s, si.Intent.Reserve())
	}
	return s
}

// variantIntent is a variant's signed intent, from its Raw: a transaction
// (Route A) or execute's calldata (B, open); nil once that's dropped.
func variantIntent(v intentVariant) *pq.SignedIntent {
	if v.Raw == nil {
		return nil
	}
	data := []byte(v.Raw)
	if v.Route == "A" {
		tx := new(types.Transaction)
		if tx.UnmarshalBinary(v.Raw) != nil {
			return nil
		}
		data = tx.Data()
	}
	si, err := pq.UnpackExecute(data)
	if err != nil {
		return nil
	}
	return si
}

// priceRoute prices calls at nonce as they'd go out: through the gas key
// (Route A) when it can submit them, else through a relay service, at the
// most fee one may ask (25% of maxRefund, above an open intent's 10%) and
// its payee's tail (§11.1, §12). With no relay service set up it returns
// the Route A price and ErrPQFeeReserve.
func (w *Wallet) priceRoute(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal *big.Int) (b *built, relayed bool, err error) {
	deadline := sc.deadlineIn(pq.DeadlinePinned)
	if b, err = w.build(sc, a, entry, nonce, calls, gasBal, deadline, routeA(a)); err != nil {
		return nil, false, err
	}
	if routeAPossible(a, gasBal, sc.price, b.g) {
		return b, false, nil
	}
	if len(w.relayers()) == 0 {
		return b, false, ErrPQFeeReserve
	}
	b, err = w.priceRelayed(sc, a, entry, nonce, calls, gasBal, deadline)
	return b, true, err
}

// priceRelayed prices calls at nonce through a relay service: at the most
// fee one may ask (25% of maxRefund) and its payee's tail.
func (w *Wallet) priceRelayed(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal *big.Int, deadline time.Time) (*built, error) {
	rt := route{receiver: util.Address{1}, payee: pq.PayeeEOA}
	p, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline, rt)
	if err != nil {
		return nil, err
	}
	rt.fee = new(big.Int).Mul(p.in.MaxRefund, big.NewInt(pq.RelayerFeeCapPct))
	rt.fee.Quo(rt.fee, big.NewInt(100))
	return w.build(sc, a, entry, nonce, calls, gasBal, deadline, rt)
}

// probeValue is what each of n calls carries when they're only priced: a
// wei, so the estimate pays for a value transfer and a new account as the
// payment will, or nothing when the account can't hold even that.
func probeValue(bal *big.Int, n int) *big.Int {
	if bal.Cmp(big.NewInt(int64(n))) < 0 {
		return new(big.Int)
	}
	return big.NewInt(1)
}

// pqSpendable is one more payment from an account priced after what it
// has committed (PQQuoteView).
type pqSpendable struct {
	bal, committed, max *big.Int
	gasBal              *big.Int // the fee reserve's balance
	b                   *built   // the batch priced: the queue and the payment
	relayed, noRoute    bool
}

// spendable prices one more payment to to from a: in one intent with
// what's queued (§14.3), after what waiting intents may still take.
func (w *Wallet) spendable(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, intents []intentRecord, to util.Address) (*pqSpendable, error) {
	account := util.HexToAddress(a.Address)
	bal, err := sc.ec.BalanceAt(sc.ctx, account, nil)
	if err != nil {
		return nil, err
	}
	gasBal, err := sc.ec.BalanceAt(sc.ctx, util.HexToAddress(a.GasKey), nil)
	if err != nil {
		return nil, err
	}
	nonce, err := sc.accountNonce(account, nil)
	if err != nil {
		return nil, err
	}
	out := &pqSpendable{bal: bal, gasBal: gasBal, committed: pendingSpend(intents, nonce)}
	queue := waitingQueue(a, intents)
	pv := probeValue(bal, len(queue)+1)
	calls := make([]pq.Call, 0, len(queue)+1)
	for _, e := range queue {
		value, ok := new(big.Int).SetString(e.ValueWei, 10)
		if !ok {
			return nil, fmt.Errorf("wallet: unreadable queued payment %s", e.ID)
		}
		out.committed.Add(out.committed, value)
		// One that would fail now goes without the others: not priced in
		if w.pq.stuck.get(e.ID) == StuckWouldFail {
			continue
		}
		calls = append(calls, pq.Call{Target: util.HexToAddress(e.To), Value: pv})
	}
	calls = append(calls, pq.Call{Target: to, Value: pv})
	qsc := *sc
	qsc.quoting = true
	out.b, out.relayed, err = w.priceRoute(&qsc, a, entry, nonce, calls, gasBal)
	if errors.Is(err, ErrPQSimulation) && len(calls) > 1 {
		// A queued one that would fail now, not marked yet, shouldn't
		// make this one look as though it would: priced with those that
		// wouldn't, unless it's this one
		failing, ferr := w.failingCalls(&qsc, a, entry, nonce, calls, gasBal)
		if ferr != nil {
			return nil, ferr
		}
		if !slices.Contains(failing, len(calls)-1) && len(failing) > 0 {
			kept := calls[:0:0]
			for i, c := range calls {
				if !slices.Contains(failing, i) {
					kept = append(kept, c)
				}
			}
			out.b, out.relayed, err = w.priceRoute(&qsc, a, entry, nonce, kept, gasBal)
		}
	}
	if errors.Is(err, ErrPQFeeReserve) {
		out.noRoute, err = true, nil
	}
	if err != nil {
		return nil, err
	}
	out.max = new(big.Int).Sub(bal, out.committed)
	out.max.Sub(out.max, out.b.cost())
	if out.max.Sign() < 0 {
		out.max.SetInt64(0)
	}
	return out, nil
}

// PQQuote prices a payment of valueWei to to from a quantum-safe account,
// at the policy price.
func (w *Wallet) PQQuote(id, to, valueWei string) (PQQuoteView, error) {
	return w.PQQuoteAt(id, to, valueWei, "")
}

// customPrice reads the gas price the user chose on the Send page: nil for
// none (""). Like a standard send's custom fee it may pay more, never less
// than the price the account's payments are signed for (ErrFeeTooLow).
func customPrice(gasPriceWei string, policy *big.Int) (*big.Int, error) {
	if strings.TrimSpace(gasPriceWei) == "" {
		return nil, nil
	}
	p, err := parseWei(gasPriceWei, ErrBadFee)
	if err != nil {
		return nil, err
	}
	if p.Sign() <= 0 {
		return nil, ErrBadFee
	}
	if p.Cmp(policy) < 0 {
		return nil, ErrFeeTooLow
	}
	return p, nil
}

// queuePrice is the highest gas price the entries chose (GasPriceWei), nil
// when none did: the batch they go out in pays it.
func queuePrice(queue []pqQueued) *big.Int {
	var out *big.Int
	for _, e := range queue {
		if e.GasPriceWei == "" {
			continue
		}
		if v, ok := new(big.Int).SetString(e.GasPriceWei, 10); ok && (out == nil || v.Cmp(out) > 0) {
			out = v
		}
	}
	return out
}

// atPrice is sc at price when that's above sc's own, else sc.
func atPrice(sc *pqSendContext, price *big.Int) *pqSendContext {
	if price == nil || price.Cmp(sc.price) <= 0 {
		return sc
	}
	c := *sc
	c.price = new(big.Int).Set(price)
	return &c
}

// PQQuoteAt prices a payment of valueWei to to from a quantum-safe account
// at gasPriceWei, the price chosen on the Send page ("" for the policy
// price), or what the payments queued before it chose, if higher.
func (w *Wallet) PQQuoteAt(id, to, valueWei, gasPriceWei string) (PQQuoteView, error) {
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
	policy := sc.price
	custom, err := customPrice(gasPriceWei, policy)
	if err != nil {
		return PQQuoteView{}, err
	}
	// Read only: priced on a copy, under no lock while it asks the node
	a, entry, err := w.pqReady(id)
	if err != nil {
		return PQQuoteView{}, err
	}
	if err := w.restoreBlock(a); err != nil {
		return PQQuoteView{}, err
	}
	intents, err := w.intentsOf(a.Address)
	if err != nil {
		return PQQuoteView{}, err
	}
	waiting, blocked := sendState(intents)
	nonce, err := sc.accountNonce(util.HexToAddress(a.Address), nil)
	if err != nil {
		return PQQuoteView{}, err
	}
	sc = atPrice(atPrice(sc, custom), queuePrice(waitingQueue(a, intents)))
	s, err := w.spendable(sc, a, &entry, intents, call.Target)
	if err != nil {
		return PQQuoteView{}, err
	}
	b := s.b
	code, err := sc.ec.CodeAt(sc.ctx, call.Target, nil)
	if err != nil {
		return PQQuoteView{}, err
	}
	typical := new(big.Int).Mul(sc.price, new(big.Int).SetUint64(b.g*6/10)) // §11.6: about 60% of G is used
	if s.relayed {
		// A relay service's usual fee: an open intent's
		typical.Add(typical, new(big.Int).Div(b.in.MaxRefund, big.NewInt(10)))
	}
	q := PQQuoteView{
		MaxFeeWei: reviewedMaxFee(b.in.Reserve()).String(), TypicalFeeWei: typical.String(), BalanceWei: s.bal.String(),
		CommittedWei: s.committed.String(), MaxValueWei: s.max.String(),
		Queued: waiting, Blocked: blocked, Relayed: s.relayed, NoRoute: s.noRoute,
		RefusedMayRun: refusedHolds(intents, nonce),
		GasPriceWei:   sc.price.String(), SuggestedPriceWei: policy.String(), GasLimit: b.g,
		FeeWei: new(big.Int).Mul(sc.price, new(big.Int).SetUint64(b.g)).String(),
		// One of the user's own quantum-safe accounts is theirs, named so in
		// the review, and anyone's is badged as one: neither is a contract
		// to be warned of (as Quote has it)
		ToContract: len(code) > 0 && !w.isOwnPQ(call.Target) && !w.node.isPQAccountCode(code, sc.chainID),
		ToSelf:     call.Target == util.HexToAddress(a.Address),
	}
	if s.relayed {
		q.FeeWei = q.MaxFeeWei
	}
	if s.noRoute && custom != nil && b.g > 0 && !a.Drained && a.Settings.FeeReserve {
		if most := new(big.Int).Quo(s.gasBal, new(big.Int).SetUint64(b.g)); most.Cmp(policy) >= 0 {
			q.ReserveMaxPriceWei = most.String()
		}
	}
	if b.topUp != nil {
		q.TopUpWei = b.topUp.String()
	}
	q.Sufficient = call.Value.Cmp(s.max) <= 0
	return q, nil
}

// PQSendResult says where a payment went: out in an intent at Nonce, or
// into the queue for the next one. Unsure: it was kept and cut off as it
// went out (the wallet locked, the time up, a relay service that didn't
// answer), so it may be out: it shows as waiting for its block and the
// wallet follows it, but nothing confirmed it went (no Hash). It mustn't
// be sent again (ErrPQMayBeOut).
type PQSendResult struct {
	Queued bool   `json:"queued"`
	Nonce  uint64 `json:"nonce"`
	Hash   string `json:"hash,omitempty"`
	Unsure bool   `json:"unsure,omitempty"`
}

// pqSendTimeout bounds a payment or a cancel the user asks for, from when
// it has the accounts to itself (w.pq.opMu); pqSpeedUpTimeout a speed-up.
var (
	pqSendTimeout    = 2 * time.Minute
	pqSpeedUpTimeout = time.Minute
)

// pqOperation is what a payment, a speed-up or a cancel the user asks for
// runs with, once it holds w.pq.opMu: its context, from then (pqContext),
// and what it reads of the chain (newPQSendContext). Waiting for an
// engine pass to end doesn't take from its time, and the price and head
// it signs with are those it finds then.
func (w *Wallet) pqOperation(d time.Duration) (*pqSendContext, func(), error) {
	ctx, cancel, err := w.pqContext(d)
	if err != nil {
		return nil, nil, err
	}
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return sc, func() { done(); cancel() }, nil
}

// PQSend pays valueWei to to from a quantum-safe account: at once when
// nothing of it waits for a block, with whatever is queued; queued
// otherwise, to go out with the next intent (§14.3). maxFeeWei is the most
// fee the user reviewed (PQQuote's maxFeeWei), "" for no bound: what would
// cost more isn't signed or queued (ErrPQPriceChanged), and the queued
// payment keeps the bound until it goes out. A queued payment the account can't pay after what's
// committed is refused (ErrPQNoFunds).
func (w *Wallet) PQSend(id, to, valueWei, maxFeeWei, password string) (PQSendResult, error) {
	return w.PQSendAt(id, to, valueWei, maxFeeWei, "", password)
}

// PQSendAt is PQSend at gasPriceWei, the gas price chosen on the Send page
// ("" for the policy price): kept with the payment should it queue, the
// batch it goes out in paying the highest its payments chose.
func (w *Wallet) PQSendAt(id, to, valueWei, maxFeeWei, gasPriceWei, password string) (PQSendResult, error) {
	return w.PQSendFor(id, to, valueWei, maxFeeWei, gasPriceWei, password, nil)
}

// PQSendFor is PQSendAt paying the payment request payFor, if any: the
// payment must be exactly what it asks, and moves it on once it's out or
// queued (docs/payment-requests-spec.md §13.1).
func (w *Wallet) PQSendFor(id, to, valueWei, maxFeeWei, gasPriceWei, password string, payFor *PayFor) (PQSendResult, error) {
	if payFor != nil {
		if err := w.requireOpen(); err != nil {
			return PQSendResult{}, err
		}
		recipient, err := parseRecipient(to)
		if err != nil {
			return PQSendResult{}, err
		}
		value, err := parseWei(valueWei, ErrBadAmount)
		if err != nil {
			return PQSendResult{}, err
		}
		if err := w.checkPayFor(payFor, recipient, value); err != nil {
			return PQSendResult{}, err
		}
	}
	res, err := w.pqSend(id, to, valueWei, maxFeeWei, gasPriceWei, password)
	if err == nil && payFor != nil {
		if a, aerr := w.pqAccountByID(id); aerr == nil {
			w.markPaySent(payFor, res.Hash, util.HexToAddress(a.Address))
		}
	}
	return res, err
}

// pqSend is PQSendAt's payment.
func (w *Wallet) pqSend(id, to, valueWei, maxFeeWei, gasPriceWei, password string) (PQSendResult, error) {
	if err := w.requireOpen(); err != nil {
		return PQSendResult{}, err
	}
	// After a signing fault nothing is signed, nor queued to be (R82)
	if pq.FaultLatched() {
		return PQSendResult{}, pq.ErrFaultLatched
	}
	call, err := parseCall(to, valueWei)
	if err != nil {
		return PQSendResult{}, err
	}
	var bound *big.Int
	if maxFeeWei != "" {
		if bound, err = parseWei(maxFeeWei, ErrBadFee); err != nil {
			return PQSendResult{}, err
		}
	}
	// The accounts to itself first, then its time and the chain's price
	// and head: an engine pass it waited for takes nothing from them (N1)
	w.pq.opMu.Lock()
	defer w.pq.opMu.Unlock()
	sc, done, err := w.pqOperation(pqSendTimeout)
	if err != nil {
		return PQSendResult{}, err
	}
	defer done()
	custom, err := customPrice(gasPriceWei, sc.price)
	if err != nil {
		return PQSendResult{}, err
	}
	// What the background signer sends again while locked, as it is now
	defer func() { go w.BackgroundRefresh() }()
	a, entry, err := w.pqReady(id)
	if err != nil {
		return PQSendResult{}, err
	}
	before := cloneAccount(*a)
	if err := w.restoreBlock(a); err != nil {
		return PQSendResult{}, err
	}
	intents, err := w.intentsOf(a.Address)
	if err != nil {
		return PQSendResult{}, err
	}
	// What kept intents carry is paid already, whatever the queue says
	a.Queue = waitingQueue(a, intents)
	if len(a.Queue) >= maxQueue {
		return PQSendResult{}, ErrPQQueueFull
	}
	var qid [8]byte
	_, _ = rand.Read(qid[:])
	fresh := pqQueued{ID: hex.EncodeToString(qid[:]), To: call.Target.Hex(), ValueWei: call.Value.String(), Added: time.Now().Unix()}
	if bound != nil {
		fresh.MaxFeeWei = bound.String()
	}
	if custom != nil {
		fresh.GasPriceWei = custom.String()
	}
	// Queued only if it can be paid after what's committed, at no more
	// than was reviewed
	queue := func() (PQSendResult, error) {
		s, err := w.spendable(atPrice(atPrice(sc, custom), queuePrice(a.Queue)), a, &entry, intents, call.Target)
		if err != nil {
			return PQSendResult{}, err
		}
		// Neither the fee reserve nor a relay service could send it
		if s.noRoute {
			return PQSendResult{}, ErrPQFeeReserve
		}
		if call.Value.Cmp(s.max) > 0 {
			return PQSendResult{}, ErrPQNoFunds
		}
		if feeAbove(s.b, bound) {
			return PQSendResult{}, ErrPQPriceChanged
		}
		a.Queue = append(a.Queue, fresh)
		if err := w.pqCommit(id, before, *a); err != nil {
			return PQSendResult{}, err
		}
		return PQSendResult{Queued: true}, nil
	}
	// Behind a payment a relay service refused, which may still run: the
	// user may be asking for it again (R48)
	behind := func() (PQSendResult, error) {
		if refusedMayRun(intents) {
			return PQSendResult{}, ErrPQRefusedMayHaveRun
		}
		return queue()
	}
	if waiting, blocked := sendState(intents); waiting || blocked {
		return behind()
	}
	// Signed past a nonce whose block isn't final, where a variant a relay
	// service refused may yet run should a reorganisation take that block
	// away (R73)
	if refusedMayRun(minedRecords(intents)) {
		return PQSendResult{}, ErrPQRefusedMayHaveRun
	}
	queued := a.Queue
	a.Queue = append(slices.Clone(queued), fresh)
	res, err := w.sendQueue(sc, a, &entry, intents, password, fresh.ID)
	if errors.Is(err, errPQUnsettled) {
		a.Queue = queued
		return behind()
	}
	if err != nil {
		return PQSendResult{}, err // the queue is left as it was: nothing saved
	}
	// The intent kept carries what it paid of the queue: should this save
	// not come, a later look drops those entries all the same, unpaid twice
	if err := w.pqCommit(id, before, *a); err != nil {
		logging.Error("Failed to save the quantum-safe account after a send", "err", err)
	}
	return res, nil
}

// failingCalls are the indices of calls that make a batch of them fail
// at nonce (ErrPQSimulation), each priced as sc prices (a quote's wei, or
// the payments as they are): each that fails on its own, then, the oldest
// first, each that makes those kept before it fail once it's added (a
// recipient that refuses a second payment, say). What's left runs
// together, so one call finds them all, in at most twice as many
// simulations as there are calls (R63). Empty when none fails. A failure
// that isn't the batch's (the node, the operation over) is returned.
func (w *Wallet) failingCalls(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal *big.Int) ([]int, error) {
	deadline := sc.deadlineIn(pq.DeadlinePinned)
	fails := func(cs []pq.Call) (bool, error) {
		return w.callsFail(sc, a, entry, nonce, cs, gasBal, deadline)
	}
	var out []int
	alone := make([]bool, len(calls))
	for i, c := range calls {
		bad, err := fails([]pq.Call{c})
		if err != nil {
			return nil, err
		}
		if alone[i] = !bad; bad {
			out = append(out, i)
		}
	}
	var good []pq.Call
	for i, c := range calls {
		if !alone[i] {
			continue
		}
		if len(good) == 0 {
			good = append(good, c) // ran on its own
			continue
		}
		bad, err := fails(append(slices.Clone(good), c))
		if err != nil {
			return nil, err
		}
		if bad {
			out = append(out, i)
			continue
		}
		good = append(good, c)
	}
	slices.Sort(out)
	return out, nil
}

// callsFail reports whether calls, as one batch at nonce, fail
// (ErrPQSimulation); any other failure is returned.
func (w *Wallet) callsFail(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, calls []pq.Call, gasBal *big.Int, deadline time.Time) (bool, error) {
	_, err := w.build(sc, a, entry, nonce, calls, gasBal, deadline, routeA(a))
	if errors.Is(err, ErrPQSimulation) {
		return true, nil
	}
	return false, err
}

// maxQueueRounds bounds the rounds sendQueue drops what would fail in
// before its last (R63): each round finds what fails among those it picks
// (failingCalls) and, at their amounts, among those it couldn't
// afford beside them, so a round more is needed only for payments that
// fail together and weren't picked together. Its last round sends what
// it can and marks the rest, so the simulations a pass runs stay bounded
// (R72).
const maxQueueRounds = 4

// reviewedBound is the most fee a batch of queued payments may be signed
// with (its reserve): the highest bound one of them was reviewed with,
// each review having priced the queue before it with it; nil when none
// has one.
func reviewedBound(batch []pqQueued) *big.Int {
	var out *big.Int
	for _, e := range batch {
		if e.MaxFeeWei == "" {
			continue
		}
		if v, ok := new(big.Int).SetString(e.MaxFeeWei, 10); ok && (out == nil || v.Cmp(out) > 0) {
			out = v
		}
	}
	return out
}

// sendQueue signs what is queued for a (at most maxQueue, the oldest
// first) into one intent at the account's next nonce and submits it
// through the gas key, or the relay services. Entries the account can't
// pay beside those before them and the fee stay queued, marked stuck
// (StuckNoFunds); a batch dearer than it was reviewed (reviewedBound)
// isn't sent (StuckPriceChanged). With fresh, the payment asked for now
// (not kept in the queue yet), either is the user's error instead, and
// nothing goes. The entries it carries (intentVariant.QueueIDs) leave a's
// queue on success; it's kept only if they all still wait in the store's
// (queueCheck), fresh aside. Nothing is signed while an intent kept below
// the account's nonce is unaccounted for (errPQUnsettled). a is the
// caller's copy, which it commits; the caller holds w.pq.opMu.
func (w *Wallet) sendQueue(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, intents []intentRecord, password, fresh string) (PQSendResult, error) {
	if len(a.Queue) == 0 {
		return PQSendResult{}, nil
	}
	// At the highest price its payments chose on the Send page, if above
	// the policy price
	sc = atPrice(sc, queuePrice(a.Queue))
	account := util.HexToAddress(a.Address)
	gasKey := util.HexToAddress(a.GasKey)
	nonce, err := sc.accountNonce(account, nil)
	if err != nil {
		return PQSendResult{}, err
	}
	// One of them may be what used the nonce, paying entries about to be
	// signed again: a variant a relay service said it refused, run anyway.
	// One the user was told wasn't sent at all may be what they ask for
	// again now (ErrPQRefusedMayHaveRun)
	unsettled := false
	for _, r := range intents {
		if r.State == IntentPending && r.Nonce < nonce {
			if len(liveVariants(r)) == 0 {
				return PQSendResult{}, ErrPQRefusedMayHaveRun
			}
			unsettled = true
		}
	}
	if unsettled {
		return PQSendResult{}, errPQUnsettled
	}
	gasBal, err := sc.ec.BalanceAt(sc.ctx, gasKey, nil)
	if err != nil {
		return PQSendResult{}, err
	}
	bal, err := sc.ec.BalanceAt(sc.ctx, account, nil)
	if err != nil {
		return PQSendResult{}, err
	}
	// What a refused variant in a block not yet final carries waits: it may
	// still run there (R73)
	held := refusedHeldIDs(intents)
	ready := slices.DeleteFunc(slices.Clone(a.Queue), func(e pqQueued) bool { return held[e.ID] })
	batch := ready[:min(len(ready), maxQueue)]
	values := make([]*big.Int, len(batch))
	probe := make([]pq.Call, len(batch))
	pv := probeValue(bal, len(batch))
	for i, e := range batch {
		v, ok := new(big.Int).SetString(e.ValueWei, 10)
		if !ok {
			return PQSendResult{}, fmt.Errorf("wallet: unreadable queued payment %s", e.ID)
		}
		values[i] = v
		probe[i] = pq.Call{Target: util.HexToAddress(e.To), Value: pv}
	}
	ids := func(l []pqQueued) []string {
		out := make([]string, len(l))
		for i, e := range l {
			out[i] = e.ID
		}
		return out
	}
	// Why each waits is worked out again on this try; a held one waits on
	// the refused variant alone, with no marker left from an earlier pass
	var heldIDs []string
	for _, e := range a.Queue {
		if held[e.ID] {
			heldIDs = append(heldIDs, e.ID)
		}
	}
	w.pq.stuck.set(ids(batch), "")
	w.pq.stuck.set(heldIDs, "")
	psc := *sc
	psc.quoting = true
	bsc := *sc
	// Those that would fail now wait, marked, and the others go without
	// them, rather than the whole queue waiting on them (L-c): those
	// failingCalls names, or every one when it names none. The payment
	// asked for now is the user's error instead
	wouldFail := func(stuck []string, err error) error {
		if len(stuck) == 0 {
			stuck = ids(batch)
		}
		if fresh != "" && slices.Contains(stuck, fresh) {
			return err
		}
		w.pq.stuck.set(stuck, StuckWouldFail)
		logging.Info("Queued quantum-safe payments wait: they would fail now", "index", a.Index, "failing", len(stuck), "err", err)
		var keep []pqQueued
		var keepValues []*big.Int
		var keepProbe []pq.Call
		for i, e := range batch {
			if !slices.Contains(stuck, e.ID) {
				keep, keepValues, keepProbe = append(keep, e), append(keepValues, values[i]), append(keepProbe, probe[i])
			}
		}
		batch, values, probe = keep, keepValues, keepProbe
		return nil
	}
	var (
		picked []pqQueued
		calls  []pq.Call
		b      *built
	)
	// Each round drops what makes the batch fail: as priced, a wei each
	// (a recipient that refuses any payment, or a second one), then as it
	// is (one that refuses more than some amount). The last round
	// (maxQueueRounds) drops what fails as the others do, then sends what
	// is left of the payments it picked, which ran together as
	// failingCalls tried them, or marks them should they still fail: none
	// is marked without its batch simulated (R72)
	for round := 0; ; round++ {
		if len(batch) == 0 {
			return PQSendResult{}, nil
		}
		last := round >= maxQueueRounds
		// What the batch costs beyond its payments, as it would go out: the
		// budget the payments share, the oldest first
		pb, _, err := w.priceRoute(&psc, a, entry, nonce, probe, gasBal)
		if errors.Is(err, ErrPQSimulation) {
			failing, ferr := w.failingCalls(&psc, a, entry, nonce, probe, gasBal)
			if ferr != nil {
				return PQSendResult{}, ferr
			}
			var stuck []string
			for _, i := range failing {
				stuck = append(stuck, batch[i].ID)
			}
			// At least one dropped (all, when it names none), so rounds past
			// the last end too
			if err := wouldFail(stuck, err); err != nil {
				return PQSendResult{}, err
			}
			continue
		}
		if errors.Is(err, ErrPQFeeReserve) && fresh == "" {
			// Neither the fee reserve nor a relay service can send them: they
			// wait, marked, until one can
			w.pq.stuck.set(ids(batch), StuckNoRoute)
			logging.Info("Queued quantum-safe payments wait: no fee reserve or relay service can send them", "index", a.Index, "queued", len(batch))
			return PQSendResult{}, nil
		}
		if err != nil {
			return PQSendResult{}, err
		}
		budget := new(big.Int).Sub(bal, pb.cost())
		picked, calls = nil, nil
		var short []string
		for i, e := range batch {
			if values[i].Cmp(budget) > 0 {
				short = append(short, e.ID)
				continue
			}
			budget.Sub(budget, values[i])
			picked = append(picked, e)
			calls = append(calls, pq.Call{Target: util.HexToAddress(e.To), Value: values[i]})
		}
		if fresh != "" && slices.Contains(short, fresh) {
			return PQSendResult{}, ErrPQNoFunds
		}
		w.pq.stuck.set(short, StuckNoFunds)
		if len(picked) == 0 {
			logging.Info("Queued quantum-safe payments wait: the account can't pay them", "index", a.Index, "queued", len(batch))
			return PQSendResult{}, nil
		}
		deadline := sc.deadlineIn(pq.DeadlinePinned)
		bsc.maxFee = reviewedBound(picked)
		b, err = w.build(&bsc, a, entry, nonce, calls, gasBal, deadline, routeA(a))
		if errors.Is(err, ErrPQSimulation) {
			// The payments as they are fail where a wei each didn't: those
			// that make them fail wait, and the rest are priced again
			failing, ferr := w.failingCalls(&bsc, a, entry, nonce, calls, gasBal)
			if ferr != nil {
				return PQSendResult{}, ferr
			}
			var stuck []string
			for _, i := range failing {
				stuck = append(stuck, picked[i].ID)
			}
			if len(stuck) == 0 {
				stuck = ids(picked)
			}
			// Those the budget left out this round, each at its amount on
			// its own: one that fails so waits too, rather than coming back
			// a round at a time, each round finding another (R72). One the
			// budget can't hold alone is short of funds, not failing
			room := new(big.Int).Sub(bal, pb.cost())
			for i, e := range batch {
				if !slices.Contains(short, e.ID) || values[i].Cmp(room) > 0 {
					continue
				}
				bad, ferr := w.callsFail(&bsc, a, entry, nonce, []pq.Call{{Target: util.HexToAddress(e.To), Value: values[i]}}, gasBal, deadline)
				if ferr != nil {
					return PQSendResult{}, ferr
				}
				if bad {
					stuck = append(stuck, e.ID)
				}
			}
			if err := wouldFail(stuck, err); err != nil {
				return PQSendResult{}, err
			}
			if !last {
				continue
			}
			// The last round: what's left of those picked ran together in
			// failingCalls, so it goes now; marked should it fail all the same
			picked, calls = slices.DeleteFunc(picked, func(e pqQueued) bool { return slices.Contains(stuck, e.ID) }), calls[:0]
			if len(picked) == 0 {
				return PQSendResult{}, nil
			}
			for _, e := range picked {
				v, _ := new(big.Int).SetString(e.ValueWei, 10)
				calls = append(calls, pq.Call{Target: util.HexToAddress(e.To), Value: v})
			}
			bsc.maxFee = reviewedBound(picked)
			b, err = w.build(&bsc, a, entry, nonce, calls, gasBal, deadline, routeA(a))
			if errors.Is(err, ErrPQSimulation) {
				if err := wouldFail(ids(picked), err); err != nil {
					return PQSendResult{}, err
				}
				return PQSendResult{}, nil
			}
		}
		if err != nil {
			return PQSendResult{}, err
		}
		break
	}
	pickedIDs := ids(picked)
	q := queued{queueIDs: pickedIDs, check: queueCheck(pqID(*a), pickedIDs, fresh)}
	sent := func() {
		a.Queue = slices.DeleteFunc(a.Queue, func(e pqQueued) bool { return slices.Contains(q.queueIDs, e.ID) })
		w.pq.stuck.set(q.queueIDs, "")
	}
	// Dearer than reviewed: the user's to see again, not sent
	priceChanged := func() (PQSendResult, error) {
		if fresh != "" {
			return PQSendResult{}, ErrPQPriceChanged
		}
		w.pq.stuck.set(pickedIDs, StuckPriceChanged)
		logging.Info("Queued quantum-safe payments wait: their fee went up since they were reviewed", "index", a.Index, "queued", len(picked))
		return PQSendResult{}, nil
	}
	b.queued = q
	// Route A needs the gas key to hold the transaction's up-front cost;
	// otherwise the relay services take it, carrying the same top-up
	// (§12.1), each priced and checked as it quotes
	if !routeAPossible(a, gasBal, sc.price, b.g) {
		v, err := w.sendB(&bsc, a, entry, nonce, calls, gasBal, password, 0, false, q)
		if errors.Is(err, ErrPQPriceChanged) {
			return priceChanged()
		}
		if err != nil {
			return PQSendResult{}, err
		}
		sent()
		logging.Info("Sent a quantum-safe payment through a relay service", "nonce", nonce, "calls", len(calls))
		// No transaction named: a service may hold it (errRelayUnsure)
		return PQSendResult{Nonce: nonce, Hash: v.TxHash, Unsure: v.TxHash == ""}, nil
	}
	if bal.Cmp(new(big.Int).Add(callsTotal(calls), b.cost())) < 0 {
		return PQSendResult{}, ErrPQNoFunds
	}
	if feeAbove(b, bsc.maxFee) {
		return priceChanged()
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
	if errors.Is(err, ErrPQMayBeOut) {
		// Kept, and it may be out: the queue's entries are its
		sent()
		logging.Warn("A quantum-safe payment was cut off as it went out: it stays kept", "nonce", nonce, "err", err)
		return PQSendResult{Nonce: nonce, Unsure: true}, nil
	}
	if err != nil {
		return PQSendResult{}, err
	}
	sent()
	logging.Info("Sent a quantum-safe payment", "nonce", nonce, "calls", len(calls), "hash", tx.Hash())
	return PQSendResult{Nonce: nonce, Hash: tx.Hash().Hex()}, nil
}

// PQUnqueue takes a queued payment out: it was never signed, so it is
// gone at once. One a kept intent carries has
// gone out already: it's no longer queued (ErrPQUnknownQueue).
func (w *Wallet) PQUnqueue(id, queueID string) error {
	return w.updatePQ(func(s *pqStoreFile) error {
		a, err := findPQ(s, id)
		if err != nil {
			return err
		}
		intents, err := w.intentsOfLocked(a.Address)
		if err != nil {
			return err
		}
		if keptQueueIDs(intents)[queueID] {
			return ErrPQUnknownQueue
		}
		n := len(a.Queue)
		a.Queue = slices.DeleteFunc(a.Queue, func(q pqQueued) bool { return q.ID == queueID })
		if len(a.Queue) == n {
			return ErrPQUnknownQueue
		}
		return nil
	})
}

// waitingVariant finds nonce's newest variant still waiting for a block,
// if it's a gas-key transaction: one sent after it (a cancel through a
// relay service) is what stands, and no speed-up goes over it.
func (w *Wallet) waitingVariant(account string, nonce uint64) (*intentRecord, *intentVariant, error) {
	intents, err := w.intentsOf(account)
	if err != nil {
		return nil, nil, err
	}
	i := openRecord(intents, account, nonce)
	if i < 0 || intents[i].State != IntentPending {
		return nil, nil, ErrPQNotWaiting
	}
	r := &intents[i]
	v, ok := newestLive(*r)
	if ok && v.Route == "A" && v.Raw != nil && v.GasKeyNonce != nil {
		return r, &v, nil
	}
	return nil, nil, ErrPQNotWaiting
}

// PQSpeedUp sends a waiting payment's gas-key transaction again at a
// higher price, at the same gas-key nonce: at least the pool's bump
// (--txpool.pricebump), at most the maxGasPrice the payment was signed
// with (§14.2). The intent itself is unchanged; nothing is signed by the
// account's keys.
func (w *Wallet) PQSpeedUp(id string, nonce uint64, password string) (SentTx, error) {
	if err := w.requireOpen(); err != nil {
		return SentTx{}, err
	}
	if pq.FaultLatched() {
		return SentTx{}, pq.ErrFaultLatched
	}
	w.pq.opMu.Lock()
	defer w.pq.opMu.Unlock()
	sc, done, err := w.pqOperation(pqSpeedUpTimeout)
	if err != nil {
		return SentTx{}, err
	}
	defer done()
	ctx := sc.ctx
	// What the background signer sends again while locked, as it is now
	defer func() { go w.BackgroundRefresh() }()
	a, _, err := w.pqReady(id)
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
	price := bumpedPrice(old.GasPrice(), w.priceBump())
	if price.Cmp(si.Intent.MaxGasPrice) > 0 {
		return SentTx{}, ErrPQBumpTooHigh
	}
	// Its gas-key nonce used: in a block, or another transaction took its
	// place, which no replacement at that nonce can undo
	if gn, err := sc.ec.NonceAt(ctx, util.HexToAddress(a.GasKey), nil); err == nil && gn > *v.GasKeyNonce {
		return SentTx{}, w.gasNonceUsed(sc, a, nonce)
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
	b := &built{in: &si.Intent, g: old.Gas(), queued: queued{queueIDs: v.QueueIDs}}
	tx, err := w.submitA(sc, a, b, old.Data(), *v.GasKeyNonce, price, v.Cancel, password)
	if nonceTooLow(err) {
		// Its gas-key nonce used since: the engine says how on its next look
		return SentTx{}, fmt.Errorf("%w: %v", w.gasNonceUsed(sc, a, nonce), err)
	}
	if errors.Is(err, ErrPQMayBeOut) {
		// The faster one may be out, the payment waits either way
		return SentTx{Nonce: nonce, Unsure: true}, nil
	}
	if err != nil {
		return SentTx{}, err
	}
	return SentTx{Hash: tx.Hash().Hex(), Nonce: nonce}, nil
}

// gasNonceUsed says why a waiting payment's gas-key nonce is used: the
// payment is in a block (ErrPQNotWaiting), or, its account nonce still
// unused, another transaction took its place. Then what the engine does
// of it (L-f): nothing, its time to go out having passed by the head's
// (ErrPQGasNonceLapsed, as deadRouteA's lapsed); nothing until a relay
// service is set up, the fee reserve being unable to send it
// (ErrPQGasNonceNoRoute); else it signs it again (ErrPQGasNonceTaken).
func (w *Wallet) gasNonceUsed(sc *pqSendContext, a *pqAccount, nonce uint64) error {
	used, err := sc.accountNonce(util.HexToAddress(a.Address), nil)
	if err != nil || used > nonce {
		return ErrPQNotWaiting
	}
	// Another's transaction took it (not the wallet's own, reverted): the
	// engine marks the fee reserve drained, and sends it through relay
	// services only
	own := true
	if intents, err := w.intentsOf(a.Address); err == nil {
		if i := openRecord(intents, a.Address, nonce); i >= 0 {
			if d, ok := w.deadRouteA(sc, a, &gasSlots{}, &intents[i]); ok {
				if d.lapsed {
					return ErrPQGasNonceLapsed
				}
				own = d.own
			} else if live := liveVariants(intents[i]); len(live) > 0 && !slices.ContainsFunc(live, func(v intentVariant) bool { return v.Deadline >= sc.headAt }) {
				return ErrPQGasNonceLapsed
			}
		}
	}
	if (a.Drained || !own || !a.Settings.FeeReserve) && len(w.relayers()) == 0 {
		return ErrPQGasNonceNoRoute
	}
	return ErrPQGasNonceTaken
}

// canPayBump reports whether a gas key holding gasBal can pay a
// replacement at price for gas, its up-front cost.
func canPayBump(gasBal, price *big.Int, gas uint64) bool {
	return gasBal != nil && gasBal.Cmp(new(big.Int).Mul(price, new(big.Int).SetUint64(gas))) >= 0
}

// cancelPlan is how a cancel of a waiting payment goes out (PQCancel), and
// what it signs, priced: replacing the payment's own gas-key transaction
// at its gas-key nonce, outbidding it (replace); from the gas key at its
// next nonce, racing a relay service's (viaA, not replace); or, when the
// gas key can't pay either, through the relay services (neither).
type cancelPlan struct {
	b       *built
	newest  intentVariant // the payment's newest live variant
	replace bool
	viaA    bool
	price   *big.Int // the gas key's price, when viaA
}

// planCancel works out how a cancel of account a's waiting payment at nonce
// would go out (cancelPlan): ErrPQNotWaiting when nothing waits there, or
// what waits is in a block already.
func (w *Wallet) planCancel(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, gasBal *big.Int) (*cancelPlan, error) {
	intents, err := w.intentsOf(a.Address)
	if err != nil {
		return nil, err
	}
	i := openRecord(intents, a.Address, nonce)
	if i < 0 || intents[i].State != IntentPending {
		return nil, ErrPQNotWaiting
	}
	newest, ok := newestLive(intents[i])
	if !ok {
		return nil, ErrPQNotWaiting
	}
	b, err := w.build(sc, a, entry, nonce, nil, gasBal, sc.deadlineIn(pq.DeadlinePinned), routeA(a))
	if err != nil {
		return nil, err
	}
	p := &cancelPlan{b: b, newest: newest}
	replace := newest.Route == "A" && newest.Raw != nil && newest.GasKeyNonce != nil
	if replace {
		// Its gas-key nonce used already: in a block, or taken by another
		// transaction, which no cancel at that nonce can replace
		gn, err := sc.ec.NonceAt(sc.ctx, util.HexToAddress(a.GasKey), nil)
		if err != nil {
			return nil, err
		}
		if gn > *newest.GasKeyNonce {
			if used, err := sc.accountNonce(util.HexToAddress(a.Address), nil); err == nil && used > nonce {
				return nil, ErrPQNotWaiting
			}
			replace = false
		}
	}
	if !replace {
		if routeAPossible(a, gasBal, sc.price, b.g) {
			p.viaA, p.price = true, new(big.Int).Set(sc.price)
		}
		return p, nil
	}
	old := new(types.Transaction)
	if err := old.UnmarshalBinary(newest.Raw); err != nil {
		return nil, err
	}
	// The replacement must outbid the waiting transaction by the pool's
	// bump, within what the cancel itself is signed for
	price := bumpedPrice(old.GasPrice(), w.priceBump())
	if price.Cmp(sc.price) < 0 {
		price = new(big.Int).Set(sc.price)
	}
	if !routeAPossible(a, gasBal, price, b.g) {
		return p, nil // through the relay services
	}
	if price.Cmp(b.in.MaxGasPrice) > 0 {
		b.in.MaxGasPrice = price
		if b.in.MaxRefund, err = pq.MaxRefund(price, b.g, sc.feeCap); err != nil {
			return nil, err
		}
	}
	p.replace, p.viaA, p.price = true, true, price
	return p, nil
}

// PQCancelQuoteView is what cancelling a waiting payment would cost, for
// its review (PQCancelQuote): the most the account pays for it (MaxFeeWei,
// the cancel's reserve: maxRefund and, through a relay service, its fee at
// the most one may ask; reviewedMaxFee of it, the bound PQCancel takes)
// and what it usually does. A cancel carries no
// calls, so it never tops the fee reserve up. Relayed: the fee reserve
// can't send it, a relay service would; NoRoute: neither can, as none is
// set up. Sufficient: the account's balance, less what its other waiting
// payments may still take, covers the cancel's reserve, and it can go out.
type PQCancelQuoteView struct {
	MaxFeeWei     string `json:"maxFeeWei"`
	TypicalFeeWei string `json:"typicalFeeWei"`
	BalanceWei    string `json:"balanceWei"`
	Relayed       bool   `json:"relayed"`
	NoRoute       bool   `json:"noRoute"`
	Sufficient    bool   `json:"sufficient"`
}

// PQCancelQuote prices cancelling account id's waiting payment at nonce
// as PQCancel would send it, signing nothing: ErrPQNotWaiting when nothing
// waits there.
func (w *Wallet) PQCancelQuote(id string, nonce uint64) (PQCancelQuoteView, error) {
	if err := w.requireOpen(); err != nil {
		return PQCancelQuoteView{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		return PQCancelQuoteView{}, err
	}
	defer done()
	sc.quoting = true
	// Read only: priced on a copy, under no lock while it asks the node
	a, entry, err := w.pqReady(id)
	if err != nil {
		return PQCancelQuoteView{}, err
	}
	account := util.HexToAddress(a.Address)
	gasBal, err := sc.ec.BalanceAt(ctx, util.HexToAddress(a.GasKey), nil)
	if err != nil {
		return PQCancelQuoteView{}, err
	}
	p, err := w.planCancel(sc, a, &entry, nonce, gasBal)
	if err != nil {
		return PQCancelQuoteView{}, err
	}
	q := PQCancelQuoteView{}
	b, price := p.b, p.price
	if !p.viaA {
		price = sc.price
		if len(w.relayers()) == 0 {
			q.NoRoute = true
		} else {
			q.Relayed = true
			deadline := sc.deadlineIn(pq.DeadlinePinned)
			if b, err = w.priceRelayed(sc, a, &entry, nonce, nil, gasBal, deadline); err != nil {
				return PQCancelQuoteView{}, err
			}
		}
	}
	typical := new(big.Int).Mul(price, new(big.Int).SetUint64(b.g*6/10)) // §11.6: about 60% of G is used
	if q.Relayed {
		// A relay service's usual fee: an open intent's
		typical.Add(typical, new(big.Int).Div(b.in.MaxRefund, big.NewInt(10)))
	}
	bal, err := sc.ec.BalanceAt(ctx, account, nil)
	if err != nil {
		return PQCancelQuoteView{}, err
	}
	latest, err := sc.accountNonce(account, nil)
	if err != nil {
		return PQCancelQuoteView{}, err
	}
	intents, err := w.intentsOf(a.Address)
	if err != nil {
		return PQCancelQuoteView{}, err
	}
	// The payment it cancels takes nothing once cancelled; the others may
	others := slices.DeleteFunc(intents, func(r intentRecord) bool { return r.Nonce == nonce })
	free := new(big.Int).Sub(bal, pendingSpend(others, latest))
	q.MaxFeeWei, q.TypicalFeeWei, q.BalanceWei = reviewedMaxFee(b.in.Reserve()).String(), typical.String(), bal.String()
	q.Sufficient = !q.NoRoute && free.Cmp(b.in.Reserve()) >= 0
	return q, nil
}

// PQCancel tries to cancel a waiting payment (§14.1, §14.2): an empty batch
// at the same account nonce. A payment the gas key sent is replaced at its
// gas-key nonce, outbidding it; one a relay service holds gets the cancel
// from the gas key at its next nonce; when the gas key can't pay, the
// cancel goes through the relay services. If the payment makes it into a
// block first, the cancel fails instead. After a cancel, the account sends
// nothing new until it's final. maxFeeWei is the most fee the user
// reviewed (PQCancelQuote's maxFeeWei), "" for no bound: a dearer cancel
// isn't signed (ErrPQPriceChanged), and no relay service dearer than it
// is asked.
func (w *Wallet) PQCancel(id string, nonce uint64, maxFeeWei, password string) (SentTx, error) {
	if err := w.requireOpen(); err != nil {
		return SentTx{}, err
	}
	if pq.FaultLatched() {
		return SentTx{}, pq.ErrFaultLatched
	}
	var bound *big.Int
	if maxFeeWei != "" {
		var err error
		if bound, err = parseWei(maxFeeWei, ErrBadFee); err != nil {
			return SentTx{}, err
		}
	}
	w.pq.opMu.Lock()
	defer w.pq.opMu.Unlock()
	sc, done, err := w.pqOperation(pqSendTimeout)
	if err != nil {
		return SentTx{}, err
	}
	defer done()
	ctx := sc.ctx
	sc.maxFee = bound
	// What the background signer sends again while locked, as it is now
	defer func() { go w.BackgroundRefresh() }()
	a, entry, err := w.pqReady(id)
	if err != nil {
		return SentTx{}, err
	}
	gasKey := util.HexToAddress(a.GasKey)
	gasBal, err := sc.ec.BalanceAt(ctx, gasKey, nil)
	if err != nil {
		return SentTx{}, err
	}
	p, err := w.planCancel(sc, a, &entry, nonce, gasBal)
	if err != nil {
		return SentTx{}, err
	}
	b := p.b
	// Through the fee reserve: priced as reviewed, or not signed. Through
	// a relay service, each is held to it as it quotes (sendRelayed)
	if (p.replace || p.viaA) && feeAbove(b, bound) {
		return SentTx{}, ErrPQPriceChanged
	}
	// Kept and cut off as it went out: it may be out, and shows so
	cutOff := func(err error) (SentTx, error) {
		logging.Warn("A cancel for a quantum-safe payment was cut off as it went out: it stays kept", "nonce", nonce, "err", err)
		return SentTx{Nonce: nonce, Unsure: true}, nil
	}
	switch {
	case p.replace:
		data, err := w.signAndCheck(sc, a, b, password)
		if err != nil {
			return SentTx{}, err
		}
		tx, err := w.submitA(sc, a, b, data, *p.newest.GasKeyNonce, p.price, true, password)
		if nonceTooLow(err) {
			return SentTx{}, fmt.Errorf("%w: %v", ErrPQNotWaiting, err)
		}
		if errors.Is(err, ErrPQMayBeOut) {
			return cutOff(err)
		}
		if err == nil {
			logging.Info("Sent a cancel for a quantum-safe payment", "nonce", nonce)
			return SentTx{Hash: tx.Hash().Hex(), Nonce: nonce}, nil
		}
		// The node didn't take the replacement (its own bump rule, a
		// full pool): through the relay services, at the same account
		// nonce, when there are any
		if stillOn(ctx) != nil || len(w.relayers()) == 0 {
			return SentTx{}, err
		}
		logging.Warn("The node refused a cancel's replacement transaction: through a relay service", "nonce", nonce, "err", err)
	case p.viaA:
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
		tx, err := w.submitA(sc, a, b, data, gasNonce, p.price, true, password)
		if errors.Is(err, ErrPQMayBeOut) {
			return cutOff(err)
		}
		if err != nil {
			return SentTx{}, err
		}
		logging.Info("Sent a cancel for a relayed quantum-safe payment", "nonce", nonce)
		return SentTx{Hash: tx.Hash().Hex(), Nonce: nonce}, nil
	}
	// The gas key can't: through the relay services
	v, err := w.sendB(sc, a, &entry, nonce, nil, gasBal, password, 0, true, queued{})
	if err != nil {
		return SentTx{}, err
	}
	logging.Info("Sent a cancel for a quantum-safe payment through a relay service", "nonce", nonce)
	return SentTx{Hash: v.TxHash, Nonce: nonce, Unsure: v.TxHash == ""}, nil
}

// IntentFailedView is the state PQIntents shows a waiting nonce in whose
// every variant failed (intentVariant.Failed): its transaction didn't
// run, and won't go out again. Sent again, the payment is signed at its
// nonce.
const IntentFailedView = "failed"

// PQIntentView is one nonce's payment as the frontend shows it.
type PQIntentView struct {
	Nonce         uint64       `json:"nonce"`
	State         string       `json:"state"`
	Calls         []PQCallView `json:"calls"`
	Cancel        bool         `json:"cancel"`     // the winner, or the newest variant, is a cancel
	Cancelling    bool         `json:"cancelling"` // a cancel was sent and nothing is in a block yet
	Success       bool         `json:"success"`    // the winner's batch ran; false when Foreign
	Block         uint64       `json:"block,omitempty"`
	Confirmations uint64       `json:"confirmations"`
	MaxFeeWei     string       `json:"maxFeeWei,omitempty"`
	CanSpeedUp    bool         `json:"canSpeedUp"`
	BumpReserve   bool         `json:"bumpReserve"` // a faster fee is within the limit, but the fee reserve can't pay it
	TxHash        string       `json:"txHash,omitempty"`
	Reorged       bool         `json:"reorged"`
	Signed        int64        `json:"signed"`
	// Record names the record shown, apart from any other at its nonce (an
	// expired one's nonce takes a record of its own later): its first
	// variant's digest, which nothing changes once it's shown as not made.
	// The app puts a not-made payment away by it (R3)
	Record string `json:"record"`
	// Foreign: an intent this wallet didn't sign here used the nonce (the
	// same phrase on another computer, or the keys in other hands). Calls
	// were not paid by it; the user may send them again
	Foreign bool `json:"foreign"`
	// NotMade are payments signed at this nonce that weren't made and
	// never will be, for the user to send again (unmadeCalls): an expired
	// record's (State "expired"), unless it was being cancelled; and, once
	// a variant that pays is final, those only the nonce's other variants
	// carried; and a failed one's (State "failed"), as they'd be listed
	// should it expire. Any back in the queue, or paid from there by a later
	// record, aren't listed
	NotMade []PQCallView `json:"notMade,omitempty"`
}

// unmadeCalls are the payments r's variants carried that weren't made and
// never will be (PQIntentView.NotMade): every payment of an expired
// record, unless it was being cancelled; once a variant of ours that pays
// is final (paidBy), those only the other variants carried, counted
// apart. Everything the winner carried counts as paid, whatever queue ID
// it carried it under: a payment the user sent again at the same nonce,
// told a relay service refused it, was made by the refused one that ran
// (R47). What a relay service refused isn't among them: the user was told
// nothing was sent. A losing variant's payments whose queue entries go
// out, or went out, from elsewhere (by queue ID: sentElsewhere, for r)
// aren't either. gasKey's top-ups aren't payments.
func unmadeCalls(r intentRecord, gasKey string, elsewhere map[string]bool) []PQCallView {
	won, decided := paidBy(r)
	if !decided && (r.State != IntentExpired || cancelling(r)) {
		return nil
	}
	type call struct {
		key  string
		view PQCallView
	}
	calls := func(v intentVariant, skipElsewhere bool) []call {
		var out []call
		user := 0
		for _, c := range v.Calls {
			if strings.EqualFold(c.Target, gasKey) || (v.TopUpTo != "" && strings.EqualFold(c.Target, v.TopUpTo)) {
				continue
			}
			i := user
			user++
			if skipElsewhere && i < len(v.QueueIDs) && elsewhere[v.QueueIDs[i]] {
				continue
			}
			out = append(out, call{key: fmt.Sprintf("%s|%s|%x", strings.ToLower(c.Target), c.Value, c.Data), view: PQCallView{To: c.Target, ValueWei: c.Value}})
		}
		return out
	}
	// What the winner paid, all of it
	paid := map[string]int{}
	if decided {
		for _, c := range calls(won, false) {
			paid[c.key]++
		}
	}
	// Each payment as many times as one variant carries it: a hand-off or
	// a merge carries the same payment again, not a second one
	need := map[string]int{}
	first := map[string]PQCallView{}
	var order []string
	for _, v := range r.Variants {
		if v.Refused || v.Cancel || (decided && v.Digest == won.Digest) {
			continue
		}
		n := map[string]int{}
		for _, c := range calls(v, true) {
			if _, ok := first[c.key]; !ok {
				first[c.key] = c.view
				order = append(order, c.key)
			}
			n[c.key]++
		}
		for k, c := range n {
			need[k] = max(need[k], c)
		}
	}
	var out []PQCallView
	for _, k := range order {
		for i := paid[k]; i < need[k]; i++ {
			v := first[k]
			v.ID = notMadeID(k, i)
			out = append(out, v)
		}
	}
	return out
}

// notMadeID names the i-th copy of payment key among a record's payments
// not made (PQCallView.ID): by what it pays and which copy it is, not by
// where it falls in the list, so it stays the same as others come off it
// (a queue entry sent from elsewhere, R55). Copies are counted from what
// the winner paid: fewer needed takes the last off, the rest keep theirs.
func notMadeID(key string, i int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s#%d", key, i))
	return hex.EncodeToString(sum[:8])
}

// PQCallView is one payment of an intent.
type PQCallView struct {
	To       string `json:"to"`
	ValueWei string `json:"valueWei"`
	// ID names a payment not made (PQIntentView.NotMade) within its
	// record, whatever else comes off the list: the app puts it away by
	// it. Empty for any other payment
	ID string `json:"id,omitempty"`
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
	// What the gas key holds and its nonce: a speed-up it can't pay, or of
	// a transaction another took the place of, isn't offered
	gasBal, gasNonce := w.pqGasKeyAtHead(id)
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
	// What goes out from elsewhere (the queue again, a later record) isn't
	// shown as not made too
	elsewhere := sentElsewhere(a, intents)
	out := []PQIntentView{}
	for i := len(intents) - 1; i >= 0; i-- {
		r := intents[i]
		live := liveVariants(r)
		var winner *intentVariant
		for j := range r.Variants {
			if r.Winner != (util.Hash{}) && r.Variants[j].Digest == r.Winner {
				winner = &r.Variants[j]
			}
		}
		// Nothing live and none of it run: what relay services refused alone
		// wasn't sent, and isn't shown; what failed is, as failed while the
		// nonce waits, until it expires or what's sent next uses it
		failedOnly := false
		if len(live) == 0 && winner == nil {
			failed := failedVariants(r)
			if len(failed) == 0 {
				continue
			}
			live, failedOnly = failed, true
		}
		if len(live) == 0 {
			live = []intentVariant{*winner}
		}
		newest := live[len(live)-1]
		// Shown by the payment, not its cancel: the cancel is its state. The
		// winner's, once one is in a block: what was paid
		show := newest
		for _, v := range live {
			if !v.Cancel {
				show = v
				break
			}
		}
		if winner != nil && !winner.Cancel {
			show = *winner
		}
		iv := PQIntentView{
			Nonce: r.Nonce, State: r.State, Block: r.Block, Reorged: r.Reorged, Success: r.Success && !r.Foreign,
			Signed: show.Signed, TxHash: show.TxHash, Calls: []PQCallView{}, Foreign: r.Foreign,
			Record: r.Variants[0].Digest.Hex(),
		}
		if winner != nil {
			iv.Cancel, iv.TxHash = winner.Cancel, winner.TxHash
		}
		if r.State == IntentPending && haveUsed && r.Nonce < used {
			iv.State = IntentMined
		} else if failedOnly && r.State == IntentPending {
			// Its payments listed as not made, to send again: signed at this nonce
			iv.State, iv.NotMade = IntentFailedView, failedCalls(r, a.GasKey, elsewhere(r))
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
		if si := variantIntent(newest); si != nil {
			iv.MaxFeeWei = si.Intent.Reserve().String()
		}
		if iv.State != IntentFailedView {
			iv.NotMade = unmadeCalls(r, a.GasKey, elsewhere(r))
		}
		if newest.Route == "A" && newest.Raw != nil && newest.GasKeyNonce != nil && iv.State == IntentPending {
			tx := new(types.Transaction)
			if si := variantIntent(newest); si != nil && tx.UnmarshalBinary(newest.Raw) == nil {
				bumped := bumpedPrice(tx.GasPrice(), w.priceBump())
				// Its gas-key nonce used, the payment not made: another
				// transaction took its place, and it's sent again anew
				taken := gasNonce != nil && *gasNonce > *newest.GasKeyNonce
				within := !taken && bumped.Cmp(si.Intent.MaxGasPrice) <= 0
				iv.CanSpeedUp = within && canPayBump(gasBal, bumped, tx.Gas())
				iv.BumpReserve = within && gasBal != nil && !iv.CanSpeedUp
			}
		}
		out = append(out, iv)
	}
	queue := []PQQueuedView{}
	for _, q := range waitingQueue(a, intents) {
		queue = append(queue, PQQueuedView{ID: q.ID, To: q.To, ValueWei: q.ValueWei, Stuck: w.pq.stuck.get(q.ID)})
	}
	return out, queue, nil
}

// PQQueuedView is a queued payment. Stuck says why it couldn't go out on
// the last try: StuckNoFunds, StuckPriceChanged, StuckWouldFail,
// StuckNoRoute, or "" for none of them.
type PQQueuedView struct {
	ID       string `json:"id"`
	To       string `json:"to"`
	ValueWei string `json:"valueWei"`
	Stuck    string `json:"stuck,omitempty"`
}

// trackIntents follows a deployed account's intents on chain (§15):
// a nonce the latest block has used is mined, by the variant its Executed
// event names, or by an intent the wallet didn't sign here (Foreign); one
// the newest final block has used is final; a mined one the chain no
// longer has used is waiting again, flagged for the user; one every
// variant of which is past its deadline by the median time past N deep is
// expired. Waiting gas-key transactions go out again. A gas key that has
// sent what the chain can't account for is a drain: its float stops.
// Then the queue goes out when nothing waits. a is the caller's copy of
// the account, which it commits (pqCommit); what is learnt of the nonces
// is written as it is learnt (applyIntentStates). The caller holds
// w.pq.opMu, not w.pq.mu: this asks the node and the relay services, and
// signs.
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
	list, err := w.loadIntents()
	if err != nil {
		return err
	}
	changed := map[int]bool{}
	maxGasNonce := int64(-1)
	// Route A variants whose gas-key nonce another transaction used,
	// signed again once the loop's changes are kept
	var dead []deadVariant
	// Records whose payments, or some of them, this look found won't be
	// made: expired (N6), or final with another variant of ours that pays
	// (N2). The user is told, by nonce (R39)
	notMade := map[uint64]string{}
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
			// Matched against every variant, those relay services refused
			// among them: one may have run all the same
			foreign := !slices.ContainsFunc(r.Variants, func(v intentVariant) bool { return v.Digest == digest })
			if r.State != state || r.Winner != digest || r.Block != block || r.Foreign != foreign {
				if r.State == IntentMined && r.Winner != (util.Hash{}) && r.Winner != digest {
					r.Reorged = true // a reorg swapped which variant won
				}
				if foreign && r.Winner != digest {
					logging.Warn("An intent the wallet didn't sign here used a quantum-safe payment's nonce: the payment wasn't made", "index", a.Index, "nonce", r.Nonce)
				}
				if state == IntentFinal && r.State != IntentFinal {
					notMade[r.Nonce] = NotMadeReplaced
				}
				r.State, r.Winner, r.Block, r.Success, r.Foreign = state, digest, block, success, foreign
				changed[i] = true
			}
		default:
			if r.State == IntentMined {
				// Its block was taken away: waiting again (§15)
				r.State, r.Winner, r.Block, r.Reorged, r.Foreign = IntentPending, util.Hash{}, 0, true, false
				changed[i] = true
				logging.Warn("A reorganisation took a quantum-safe payment's block away", "nonce", r.Nonce)
			}
			if haveDeep && slices.IndexFunc(r.Variants, func(v intentVariant) bool { return v.Deadline >= mtp }) < 0 {
				r.State = IntentExpired
				changed[i] = true
				// What failed was told so as it failed
				if len(failedVariants(*r)) == 0 || len(liveVariants(*r)) > 0 {
					notMade[r.Nonce] = NotMadeExpired
				}
				continue
			}
			newest, ok := newestLive(*r)
			if !ok {
				// Only what relay services refused: nothing to follow but
				// whether one of them runs all the same, or expires
				continue
			}
			// Through a relayer: handed on if it failed for sure (§12.4)
			if newest.Route != "A" {
				if err := w.handOff(sc, a, entry, r, newest, password); err != nil {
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
			if newest.Raw != nil {
				tx := new(types.Transaction)
				if tx.UnmarshalBinary(newest.Raw) == nil {
					_ = sc.ec.SendTransaction(sc.ctx, tx) // already known, or replaced: either is fine
				}
			}
		}
	}
	// Onto the records as they are now: a hand-off above kept a variant
	updates := make([]intentRecord, 0, len(changed))
	for i := range list {
		if changed[i] {
			updates = append(updates, list[i])
		}
	}
	applied, now, err := w.applyIntentStates(a.Address, updates)
	if err != nil {
		return err
	}
	if len(notMade) > 0 {
		w.tellNotMade(a, applied, now, notMade)
	}
	for _, d := range dead {
		if !d.own && !a.Drained {
			a.Drained, a.DrainReason = true, DrainTakenOver
			logging.Warn("A quantum-safe account's gas key sent a transaction the wallet didn't sign in place of a payment: payments go through relay services until it's trusted again", "index", a.Index, "nonce", d.nonce)
		}
		if d.lapsed {
			// Its deadline is behind the chain: it can't run, and signing it
			// again would make a payment go out anew unasked. Set aside as
			// failed: the user sends it again, at this same nonce, so only one
			// of the two can ever run
			w.failVariant(a.Address, d.nonce, d.v.Digest)
			logging.Info("A quantum-safe payment's transaction didn't run and its deadline is past: shown as failed", "nonce", d.nonce)
			w.tellFailed(a, d.nonce)
			continue
		}
		if err := w.resendDead(sc, a, entry, d.nonce, d.v, password); err != nil {
			logging.Warn("Failed to send again a quantum-safe payment whose gas-key transaction was taken over", "nonce", d.nonce, "err", err)
		}
	}

	// Drain detection (§12.1): the gas key's chain nonce is past every
	// transaction the wallet signed for it, and past those the chain shows
	// ran the account's intents (another computer's, with the same phrase)
	if !a.Drained && (maxGasNonce >= 0 || a.GasNonceKnown > 0) {
		known := max(uint64(maxGasNonce+1), a.GasNonceKnown)
		gn, err := sc.ec.NonceAt(sc.ctx, util.HexToAddress(a.GasKey), nil)
		if err == nil && gn > known {
			ok, err := w.gasNoncesExplained(sc, a, known, gn)
			switch {
			case err != nil:
				logging.Warn("Failed to check a quantum-safe account's fee reserve", "index", a.Index, "err", err)
			case ok:
				a.GasNonceKnown = gn
			default:
				a.Drained, a.DrainReason = true, DrainUnexpected
				logging.Warn("A quantum-safe account's fee reserve sent what the wallet can't account for: payments go through relay services until it's trusted again", "index", a.Index)
			}
		}
	}

	// The queue, once nothing waits. What a kept intent carries is paid by
	// it already, though the queue's save never came (a lock, a crash)
	if len(a.Queue) > 0 {
		intents, err := w.intentsOf(a.Address)
		if err != nil {
			return err
		}
		a.Queue = waitingQueue(a, intents)
		if waiting, blocked := sendState(intents); len(a.Queue) > 0 && !waiting && !blocked {
			if _, err := w.sendQueue(sc, a, entry, intents, password, ""); err != nil && !errors.Is(err, errPQUnsettled) && !errors.Is(err, ErrPQRefusedMayHaveRun) {
				return err
			}
		}
	}
	return nil
}

// tellNotMade tells the app of a's payments that this look found won't
// be made (EventPaymentNotMade), as now kept (applyIntentStates: applied,
// and all a's records): each record of a nonce in why, for the reason it
// gives, that carries any (unmadeCalls). A record being cancelled expired
// as the user asked: no news; nor are payments that go out, or went out,
// from elsewhere (sentElsewhere).
func (w *Wallet) tellNotMade(a *pqAccount, applied, all []intentRecord, why map[uint64]string) {
	elsewhere := sentElsewhere(a, all)
	for _, r := range applied {
		reason, ok := why[r.Nonce]
		if !ok {
			continue
		}
		calls := unmadeCalls(r, a.GasKey, elsewhere(r))
		if len(calls) == 0 {
			continue
		}
		logging.Warn("A quantum-safe payment won't be made", "index", a.Index, "nonce", r.Nonce, "reason", reason)
		w.emitBackground(BackgroundEvent{Kind: EventPaymentNotMade, Reason: reason, Account: pqID(*a), Nonce: r.Nonce, Calls: calls})
	}
}

// tellFailed tells the app of nonce's payments that failed (NotMadeFailed),
// once every live variant there has: what it would have paid, as it will
// be listed should the nonce expire unused.
func (w *Wallet) tellFailed(a *pqAccount, nonce uint64) {
	intents, err := w.intentsOf(a.Address)
	if err != nil {
		return
	}
	i := openRecord(intents, a.Address, nonce)
	if i < 0 || len(liveVariants(intents[i])) > 0 {
		return
	}
	calls := failedCalls(intents[i], a.GasKey, sentElsewhere(a, intents)(intents[i]))
	if len(calls) == 0 {
		return
	}
	logging.Warn("A quantum-safe payment won't be made", "index", a.Index, "nonce", nonce, "reason", NotMadeFailed)
	w.emitBackground(BackgroundEvent{Kind: EventPaymentNotMade, Reason: NotMadeFailed, Account: pqID(*a), Nonce: nonce, Calls: calls})
}

// failedCalls are the payments of a waiting record whose variants all
// failed: listed as they will be should it expire unused (unmadeCalls),
// under the same IDs, so one put away stays away.
func failedCalls(r intentRecord, gasKey string, elsewhere map[string]bool) []PQCallView {
	r.State = IntentExpired
	return unmadeCalls(r, gasKey, elsewhere)
}

// sentElsewhere gives, for each of a's records r, the queue entries (by
// ID) r's variants carry whose payments go out, or went out, from
// elsewhere than r: waiting in the queue again (its save after the send
// lost), or carried by another record still kept (keptQueueIDs), one that
// paid them again from the queue among them (R19). What r itself keeps
// (its winner's) isn't elsewhere: counted so, the winner would seem to
// have paid nothing (R47). unmadeCalls doesn't list them.
func sentElsewhere(a *pqAccount, intents []intentRecord) func(r intentRecord) map[string]bool {
	// By queue ID, how many records keep it
	kept := map[string]int{}
	for _, r := range intents {
		for id := range recordKeptIDs(r) {
			kept[id]++
		}
	}
	waiting := map[string]bool{}
	for _, q := range waitingQueue(a, intents) {
		waiting[q.ID] = true
	}
	return func(r intentRecord) map[string]bool {
		own := recordKeptIDs(r)
		out := map[string]bool{}
		for _, v := range r.Variants {
			for _, id := range v.QueueIDs {
				n := kept[id]
				if own[id] {
					n--
				}
				if waiting[id] || n > 0 {
					out[id] = true
				}
			}
		}
		return out
	}
}

// maxExplainedGasTxs bounds the gas-key transactions the engine looks for
// on chain at once (gasNoncesExplained): more unaccounted for than that is
// a drain.
const maxExplainedGasTxs = 64

// maxExplainLogs bounds the account's newest Executed events looked
// through for them.
const maxExplainLogs = 512

// gasNoncesExplained reports whether the gas key's transactions at nonces
// from up to to, none of which the wallet signed here, all ran one of the
// account's intents: payments through its fee reserve from another
// computer with the same phrase. What the chain can't account for that
// way is a drain (§12.1).
func (w *Wallet) gasNoncesExplained(sc *pqSendContext, a *pqAccount, from, to uint64) (bool, error) {
	if to <= from {
		return true, nil
	}
	if to-from > maxExplainedGasTxs {
		return false, nil
	}
	account, gasKey := util.HexToAddress(a.Address), util.HexToAddress(a.GasKey)
	ev := pq.AccountABI.Events["Executed"]
	logs, err := sc.ec.FilterLogs(sc.ctx, parallax.FilterQuery{
		FromBlock: new(big.Int).SetUint64(a.DeployedBlock), Addresses: []util.Address{account},
		Topics: [][]util.Hash{{ev.ID}},
	})
	if err != nil {
		return false, err
	}
	signer := types.LatestSignerForChainID(sc.chainID)
	seen := map[uint64]bool{}
	// Newest first: the nonces asked about are the gas key's latest
	for i, n := len(logs)-1, 0; i >= 0 && n < maxExplainLogs && uint64(len(seen)) < to-from; i, n = i-1, n+1 {
		l := logs[i]
		if l.Removed {
			continue
		}
		tx, _, err := sc.ec.TransactionByHash(sc.ctx, l.TxHash)
		if err != nil {
			return false, err
		}
		if tx.Nonce() < from || tx.Nonce() >= to {
			continue
		}
		if sender, err := types.Sender(signer, tx); err == nil && sender == gasKey {
			seen[tx.Nonce()] = true
		}
	}
	return uint64(len(seen)) == to-from, nil
}

// PQTrustFeeReserve clears a gas-key drain (§12.1) once the user has seen
// it: the account's payments go through its fee reserve again, topping it
// up, and what its gas key sent up to now counts as accounted for.
func (w *Wallet) PQTrustFeeReserve(id string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	a, err := w.pqAccountByID(id)
	if err != nil {
		return err
	}
	if a.State != PQDeployed {
		return ErrPQNotDeployed
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return err
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	gn, err := ec.NonceAt(ctx, util.HexToAddress(a.GasKey), nil)
	if err != nil {
		return err
	}
	return w.updatePQ(func(s *pqStoreFile) error {
		cur, err := findPQ(s, id)
		if err != nil {
			return err
		}
		cur.Drained, cur.DrainReason = false, ""
		cur.GasNonceKnown = max(cur.GasNonceKnown, gn)
		return nil
	})
}

// deadVariant is a nonce's newest Route A variant that can't run any
// more: its gas-key nonce is used and the account's nonce didn't move.
// own says the transaction at that nonce was the wallet's, which reverted;
// lapsed that every live variant's deadline is behind the head's time.
type deadVariant struct {
	nonce  uint64
	v      intentVariant
	own    bool
	lapsed bool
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
// or the same phrase on another device), or the wallet's own reverted:
// any transaction it sent at that gas-key nonce, a speed-up's replaced
// ones among them, in a block. Sent again as it is, the node would only
// refuse it.
func (w *Wallet) deadRouteA(sc *pqSendContext, a *pqAccount, slots *gasSlots, r *intentRecord) (deadVariant, bool) {
	v, ok := newestLive(*r)
	if !ok || v.Route != "A" || v.GasKeyNonce == nil || !slots.load(sc, a) {
		return deadVariant{}, false
	}
	if *v.GasKeyNonce >= slots.gas || r.Nonce < slots.accountAt {
		return deadVariant{}, false
	}
	d := deadVariant{nonce: r.Nonce, v: v, lapsed: true}
	for _, o := range liveVariants(*r) {
		if o.Deadline >= sc.headAt {
			d.lapsed = false
		}
		if o.Route != "A" || o.GasKeyNonce == nil || *o.GasKeyNonce != *v.GasKeyNonce {
			continue
		}
		for _, h := range append([]string{o.TxHash}, o.PrevTxHashes...) {
			if h == "" {
				continue
			}
			if _, err := sc.ec.TransactionReceipt(sc.ctx, util.HexToHash(h)); err == nil {
				d.own = true
			}
		}
	}
	return d, true
}

// resendDead signs nonce's payment of v again: through the gas key at
// its next nonce while it can, through the relay services otherwise
// (§12.3). Either is simulated before it goes, so a payment that would
// fail again isn't sent. The caller holds w.pq.opMu.
func (w *Wallet) resendDead(sc *pqSendContext, a *pqAccount, entry *pq.Deployment, nonce uint64, v intentVariant, password string) error {
	gasKey := util.HexToAddress(a.GasKey)
	gasBal, err := sc.ec.BalanceAt(sc.ctx, gasKey, nil)
	if err != nil {
		return err
	}
	calls := userCalls(v)
	b, err := w.build(sc, a, entry, nonce, calls, gasBal, sc.deadlineIn(pq.DeadlinePinned), routeA(a))
	if err != nil {
		return err
	}
	carried := queued{queueIDs: v.QueueIDs}
	b.queued = carried
	if !routeAPossible(a, gasBal, sc.price, b.g) {
		_, err := w.sendB(sc, a, entry, nonce, calls, gasBal, password, 0, v.Cancel, carried)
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
	if errors.Is(err, ErrPQMayBeOut) {
		return nil // kept: it goes out again from there
	}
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
