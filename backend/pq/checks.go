// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/rpc"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

// The checks before an account holds anything (spec §16.2): its keys
// against the deployed verifier, then the real factory, constructor and
// execute in a dry run, before it's deployed; and the same against the
// deployed account after. An immutable account with no admin is locked
// for good by a derivation bug, a wrong verifier or a digest the contract
// builds differently; these catch all of them before any funds go in.

// Caller runs eth_call on the latest block, with state overrides.
type Caller interface {
	Call(ctx context.Context, msg CallMsg, overrides map[util.Address]Override) ([]byte, error)
}

// CallMsg is an eth_call's message.
type CallMsg struct {
	From     util.Address
	To       util.Address
	Data     []byte
	Value    *big.Int
	Gas      uint64
	GasPrice *big.Int
}

// Override changes one account for an eth_call only. Unset fields are left
// as they are: an empty code would wipe the account's (the daemon's own
// client sends every field, so it isn't used).
type Override struct {
	Code      []byte
	Balance   *big.Int
	StateDiff map[util.Hash]util.Hash
}

// RPCCaller is a Caller over a node's RPC.
type RPCCaller struct{ C *rpc.Client }

func (r RPCCaller) Call(ctx context.Context, msg CallMsg, overrides map[util.Address]Override) ([]byte, error) {
	args := map[string]any{"from": msg.From, "to": msg.To, "data": hexutil.Bytes(msg.Data)}
	if msg.Value != nil {
		args["value"] = (*hexutil.Big)(msg.Value)
	}
	if msg.Gas != 0 {
		args["gas"] = hexutil.Uint64(msg.Gas)
	}
	if msg.GasPrice != nil {
		args["gasPrice"] = (*hexutil.Big)(msg.GasPrice)
	}
	var ov map[util.Address]map[string]any
	if len(overrides) > 0 {
		ov = make(map[util.Address]map[string]any, len(overrides))
		for a, o := range overrides {
			m := map[string]any{}
			if o.Code != nil {
				m["code"] = hexutil.Bytes(o.Code)
			}
			if o.Balance != nil {
				m["balance"] = (*hexutil.Big)(o.Balance)
			}
			if len(o.StateDiff) > 0 {
				m["stateDiff"] = o.StateDiff
			}
			ov[a] = m
		}
	}
	var out hexutil.Bytes
	var err error
	if ov == nil {
		err = r.C.CallContext(ctx, &out, "eth_call", args, "latest")
	} else {
		err = r.C.CallContext(ctx, &out, "eth_call", args, "latest", ov)
	}
	return out, err
}

// EstimateGas runs eth_estimateGas on the latest block, as Call runs
// eth_call: the pending block's timestamp is the node's clock, which an
// intent's deadline isn't measured against.
func (r RPCCaller) EstimateGas(ctx context.Context, msg CallMsg) (uint64, error) {
	args := map[string]any{"from": msg.From, "to": msg.To, "data": hexutil.Bytes(msg.Data)}
	if msg.Value != nil {
		args["value"] = (*hexutil.Big)(msg.Value)
	}
	if msg.Gas != 0 {
		args["gas"] = hexutil.Uint64(msg.Gas)
	}
	if msg.GasPrice != nil {
		args["gasPrice"] = (*hexutil.Big)(msg.GasPrice)
	}
	var out hexutil.Uint64
	err := r.C.CallContext(ctx, &out, "eth_estimateGas", args, "latest")
	return uint64(out), err
}

// AccountKeys are what signs an account's intents: its SLH-DSA key and
// its ECDSA leg.
type AccountKeys struct {
	SLH *SLHKey
	Leg *ecdsa.PrivateKey
}

// LegAddress is the ECDSA leg's address, the account's ecdsaSigner.
func (k AccountKeys) LegAddress() util.Address { return crypto.PubkeyToAddress(k.Leg.PublicKey) }

// PQKey is the account's pqKey: the SLH-DSA public key, then Context
// (AccountKey).
func (k AccountKeys) PQKey() []byte { return AccountKey(k.SLH.Public()) }

// digestFn is the digest the checks sign; a test breaks it to check the
// dry run catches a digest the contract builds differently.
var digestFn = func(in *Intent, chainID *big.Int, account util.Address) [32]byte {
	return in.Digest(chainID, account)
}

// SignIntent signs an intent for account with both legs, with the fault
// countermeasures (signer.go). It refuses an intent out of execute's
// bounds (Validate), which the account would refuse anyway, so nothing is
// ever signed for one.
func (k AccountKeys) SignIntent(in *Intent, chainID *big.Int, account util.Address) (pqSig, ecdsaSig []byte, err error) {
	if err := in.Validate(); err != nil {
		return nil, nil, err
	}
	if chainID == nil || chainID.Sign() <= 0 || chainID.BitLen() > 256 {
		return nil, nil, fmt.Errorf("%w: chain ID", ErrIntentBounds)
	}
	d := digestFn(in, chainID, account)
	if pqSig, err = k.SLH.Sign(d, nil); err != nil {
		return nil, nil, err
	}
	if ecdsaSig, err = SignECDSA(k.Leg, d); err != nil {
		return nil, nil, err
	}
	return pqSig, ecdsaSig, nil
}

// LivenessChecks is how many fresh signatures the verifier must accept
// before an account is made (§16.2 step 1, §23).
const LivenessChecks = 32

var (
	ErrLiveness = errors.New("pq: the new account's keys didn't pass their check, so nothing was created")
	ErrDryRun   = errors.New("pq: the account's dry run failed, so no funds were sent")
)

// HarnessCode is the dry run's runtime code, pinned from the contracts
// repository; the wallet places it with a state override (§16.2 step 3).
var HarnessCode = func() []byte {
	a, err := LoadArtifact("DryRunHarness")
	if err != nil {
		panic(err)
	}
	return a.Runtime
}()

// LivenessCheck signs n fresh random digests with the account's keys and
// has the deployed verifier check each SLH-DSA signature through eth_call,
// and ecrecover each ECDSA one, in parallel (each fault-checked signature
// takes about half a second). Any failure aborts (§16.2 steps 1, 2).
func LivenessCheck(ctx context.Context, c Caller, e *Deployment, k AccountKeys, n int) error {
	return LivenessCheckProgress(ctx, c, e, k, n, nil)
}

// LivenessCheckProgress is LivenessCheck telling progress, if not nil,
// how many signatures have passed so far, from whichever goroutine passed
// the last.
func LivenessCheckProgress(ctx context.Context, c Caller, e *Deployment, k AccountKeys, n int, progress func(done int)) error {
	// The verifier is the one listed, and takes these keys
	pk := k.PQKey()
	vk, err := VerifierABI.Pack("validKey", pk)
	if err != nil {
		return err
	}
	valid, err := c.Call(ctx, CallMsg{To: e.Verifier, Data: vk}, nil)
	if err != nil {
		return fmt.Errorf("%w: the verifier didn't answer: %v", ErrLiveness, err)
	}
	if len(valid) != 32 || new(big.Int).SetBytes(valid).Cmp(big.NewInt(1)) != 0 {
		return fmt.Errorf("%w: the verifier doesn't take the account's key", ErrLiveness)
	}
	leg := k.LegAddress()
	workers := max(1, min(runtime.NumCPU()/2, 8))
	jobs := make(chan struct{}, n)
	for range n {
		jobs <- struct{}{}
	}
	close(jobs)
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		first  error
		passed atomic.Int32
	)
	fail := func(err error) {
		mu.Lock()
		if first == nil {
			first = err
		}
		mu.Unlock()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for range workers {
		wg.Go(func() {
			for range jobs {
				if ctx.Err() != nil {
					return
				}
				var d [32]byte
				if _, err := rand.Read(d[:]); err != nil {
					fail(err)
					cancel()
					return
				}
				sig, err := k.SLH.Sign(d, nil)
				if err != nil {
					fail(err)
					cancel()
					return
				}
				data, err := PackVerify(pk, d, sig)
				if err != nil {
					fail(err)
					cancel()
					return
				}
				ret, err := c.Call(ctx, CallMsg{To: e.Verifier, Data: data, Gas: 30_000_000}, nil)
				if err != nil || !VerifyAccepted(ret) {
					fail(fmt.Errorf("%w: the verifier refused a valid signature", ErrLiveness))
					cancel()
					return
				}
				ec, err := SignECDSA(k.Leg, d)
				if err != nil {
					fail(err)
					cancel()
					return
				}
				if got, err := RecoverECDSA(d, ec); err != nil || got != leg {
					fail(fmt.Errorf("%w: the ECDSA key doesn't recover to itself", ErrLiveness))
					cancel()
					return
				}
				if done := passed.Add(1); progress != nil {
					progress(int(done))
				}
			}
		})
	}
	wg.Wait()
	if first != nil && (errors.Is(first, ErrLiveness) || errors.Is(first, ErrSigningFault) || errors.Is(first, ErrFaultLatched)) {
		return first
	}
	if first != nil {
		return fmt.Errorf("%w: %v", ErrLiveness, first)
	}
	return ctx.Err()
}

// Dry-run intents' limits (§16.2 step 3): harmless if they ever reached the
// chain, paying the account's own gas key at most this, per intent.
var dryRunMaxRefund = new(big.Int).Div(new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil), big.NewInt(1000)) // 0.001 LAX

// dryRunIntents are the two intents a dry run runs, from nonce on: a
// cancel, and 0 LAX to the account's own gas key, both paying it.
func dryRunIntents(nonce *big.Int, gasKey util.Address, deadline time.Time, maxGasPrice *big.Int) []*Intent {
	mk := func(n *big.Int, calls []Call, callsGas int64) *Intent {
		return &Intent{
			Calls: calls, Nonce: n, Deadline: big.NewInt(deadline.Unix()), CallsGas: big.NewInt(callsGas),
			BaseGas: big.NewInt(100_000), MaxGasPrice: maxGasPrice, MaxRefund: new(big.Int).Set(dryRunMaxRefund),
			RelayerFee: new(big.Int), RefundReceiver: gasKey,
		}
	}
	return []*Intent{
		mk(new(big.Int).Set(nonce), nil, 0),
		mk(new(big.Int).Add(nonce, big.NewInt(1)), []Call{{Target: gasKey, Value: new(big.Int)}}, 50_000),
	}
}

// executeResult checks an execute's eth_call result: it ran, succeeded,
// and paid at most what was signed.
func executeResult(in *Intent, ret []byte) error {
	ok, payout, err := UnpackExecuteResult(ret)
	switch {
	case err != nil:
		return fmt.Errorf("%w: execute reverted (%s)", ErrDryRun, RevertName(ret))
	case !ok:
		return fmt.Errorf("%w: execute ran but its batch failed", ErrDryRun)
	case payout.Sign() <= 0 || payout.Cmp(in.Reserve()) > 0:
		return fmt.Errorf("%w: the payout %s isn't within what was signed", ErrDryRun, payout)
	}
	return nil
}

// OpenSimulationSender stands in for whoever submits an open intent when
// the wallet simulates it, its balance given by override.
var OpenSimulationSender = util.HexToAddress("0x000000000000000000000000000000000000bEEF")

// dryRunFrom is the made-up sender of the dry runs' eth_calls, given a
// balance by override for the gas they pay.
var dryRunFrom = util.HexToAddress("0x000000000000000000000000000000000000dEaD")

// PreDeployDryRun runs the account's whole path before it exists (§16.2
// step 3): with a state override, the harness at an unused address calls
// the listed factory's deployAndFund, then execute with a cancel at nonce
// 0 and a 0-LAX payment to the gas key at nonce 1. Both must succeed and
// pay within their caps. Their signatures are real but harmless: they
// pay only the gas key, 0.001 LAX at most, until a deadline 15 minutes on.
func PreDeployDryRun(ctx context.Context, c Caller, e *Deployment, k AccountKeys, chainID *big.Int, generation *big.Int, gasKey util.Address, price *big.Int, now time.Time) error {
	pk := k.PQKey()
	account, err := e.Predict(pk, k.LegAddress(), generation)
	if err != nil {
		return err
	}
	deployCall, err := PackFactory("deployAndFund", e.Verifier, pk, k.LegAddress(), generation)
	if err != nil {
		return err
	}
	intents := dryRunIntents(new(big.Int), gasKey, now.Add(DeadlineDryRun), IntentMaxGasPrice(price, nil))
	var execs [][]byte
	for _, in := range intents {
		pqSig, ec, err := k.SignIntent(in, chainID, account)
		if err != nil {
			return err
		}
		data, err := PackExecute(in, pqSig, ec)
		if err != nil {
			return err
		}
		execs = append(execs, data)
	}
	fund := new(big.Int).Mul(dryRunMaxRefund, big.NewInt(10))
	data, err := HarnessABI.Pack("run", e.Factory, deployCall, fund, execs)
	if err != nil {
		return err
	}
	harness := dryRunHarnessAddress()
	plenty := new(big.Int).Exp(big.NewInt(10), big.NewInt(20), nil)
	ret, err := c.Call(ctx, CallMsg{From: dryRunFrom, To: harness, Data: data, Gas: 100_000_000, GasPrice: price},
		map[util.Address]Override{
			harness:    {Code: HarnessCode, Balance: plenty},
			dryRunFrom: {Balance: plenty},
		})
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDryRun, err)
	}
	vals, err := HarnessABI.Unpack("run", ret)
	if err != nil {
		return fmt.Errorf("%w: unreadable harness result: %v", ErrDryRun, err)
	}
	type result = struct {
		Ok  bool   `json:"ok"`
		Ret []byte `json:"ret"`
	}
	got := vals[0].(util.Address)
	deployed := vals[1].(result)
	results := vals[2].([]result)
	switch {
	case !deployed.Ok:
		return fmt.Errorf("%w: deployAndFund failed (%s)", ErrDryRun, RevertName(deployed.Ret))
	case got != account:
		return fmt.Errorf("%w: the factory made %s, the wallet predicted %s", ErrDryRun, got.Hex(), account.Hex())
	case len(results) != len(intents):
		return fmt.Errorf("%w: %d results", ErrDryRun, len(results))
	}
	for i, r := range results {
		if !r.Ok {
			return fmt.Errorf("%w: intent %d reverted (%s)", ErrDryRun, i, RevertName(r.Ret))
		}
		if err := executeResult(intents[i], r.Ret); err != nil {
			return fmt.Errorf("intent %d: %w", i, err)
		}
	}
	return nil
}

// dryRunHarnessAddress is a fresh, unused address for the harness.
func dryRunHarnessAddress() util.Address {
	var a util.Address
	_, _ = rand.Read(a[:])
	a[0] = 0xd7
	return a
}

// PostDeployNonce is the nonce the post-deployment check's intents are
// signed for, set by a state override: one no real account reaches, so
// they can never run (§16.2 step 4).
var PostDeployNonce = new(big.Int).Lsh(big.NewInt(1), 255)

// PostDeployCheck checks the deployed account itself (§16.2 step 4): its
// nonce slot overridden to 2^255 (and its balance, a first deposit being
// smaller than an intent's reserve), a cancel and a 0-LAX payment to the
// gas key signed for that nonce run through eth_call. Both must succeed.
func PostDeployCheck(ctx context.Context, c Caller, account util.Address, k AccountKeys, chainID *big.Int, gasKey util.Address, price *big.Int, now time.Time) error {
	intents := dryRunIntents(PostDeployNonce, gasKey, now.Add(DeadlineDryRun), IntentMaxGasPrice(price, nil))
	plenty := new(big.Int).Exp(big.NewInt(10), big.NewInt(20), nil)
	for i, in := range intents {
		pqSig, ec, err := k.SignIntent(in, chainID, account)
		if err != nil {
			return err
		}
		data, err := PackExecute(in, pqSig, ec)
		if err != nil {
			return err
		}
		var slot util.Hash
		slot[31] = accountNonceSlot
		ret, err := c.Call(ctx, CallMsg{From: dryRunFrom, To: account, Data: data, Gas: 30_000_000, GasPrice: price},
			map[util.Address]Override{
				account:    {Balance: new(big.Int).Mul(dryRunMaxRefund, big.NewInt(10)), StateDiff: map[util.Hash]util.Hash{slot: util.BigToHash(in.Nonce)}},
				dryRunFrom: {Balance: plenty},
			})
		if err != nil {
			return fmt.Errorf("%w: intent %d: %v", ErrDryRun, i, revertDetail(err))
		}
		if err := executeResult(in, ret); err != nil {
			return fmt.Errorf("intent %d: %w", i, err)
		}
	}
	return nil
}

// accountNonceSlot is PQAccount's storage slot of the nonce (spec §7.2).
const accountNonceSlot = 3

// revertDetail names a reverted eth_call's custom error when the node
// gives its data.
func revertDetail(err error) string {
	var de rpc.DataError
	if errors.As(err, &de) {
		if s, ok := de.ErrorData().(string); ok {
			if b, err := hexutil.Decode(s); err == nil {
				return RevertName(b)
			}
		}
	}
	return strings.TrimSpace(err.Error())
}
