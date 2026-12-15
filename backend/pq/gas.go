// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"errors"
	"math/big"
)

// Gas (spec §8.4). The account refunds whoever submits its intent, so the
// wallet reserves G, a bound on everything the transaction can use, and
// signs maxRefund = maxGasPrice × G. Relayers read G back the same way.

// Constants of the account contract and its gas formula (spec §7.1, §15).
const (
	PostGas          = 140_000 // kept back after the batch: payout, events, storage
	PayoutCallGas    = 50_000  // the payout call's gas
	BatchCheckSlack  = 500
	BatchCheckMinAdd = 2_500
	IntrinsicGas     = 21_000
	ECRecoverGas     = 3_000
	AccountLogicGas  = 60_000
	// batchOverheadGas is G's "gas check, CALL, POST_GAS kept back".
	batchOverheadGas = 143_000
	// Rotation's extra: a second verification plus its bookkeeping.
	rotateExtraGas = 150_000
	calldataGas    = 16 // every byte priced as non-zero
	// perCallGas is G's allowance for execute's own work on each call of
	// the batch: hashing it and copying it into executeBatch's calldata.
	// Measured on the compiled account at about 2,000 (the contracts'
	// test/MemoryTerm.t.sol checks this bound and the memory term's).
	perCallGas = 2_500
)

// baseGas tails (spec §8.4): the payout call and events after the last
// gasleft(), by who is paid.
const (
	TailOrigin     = 15_000 // payee is tx.origin, already warm
	TailOther      = 25_000 // any other refundReceiver: cold access and value
	TailEmptyPayee = 25_000 // extra when that receiver is an empty account
	TailCodePayee  = 50_000 // extra when it has code (whole payout gas)
)

// Payee is what's known about refundReceiver when baseGas is computed.
type Payee int

const (
	PayeeOrigin   Payee = iota // refundReceiver = 0, or the submitter itself
	PayeeEOA                   // another account with a balance or nonce
	PayeeEmpty                 // another account with neither
	PayeeContract              // another account with code
)

var (
	ErrFeeCap   = errors.New("pq: the intent's fee would exceed the node's fee cap")
	ErrGasPrice = errors.New("pq: maxGasPrice must be above zero")
)

// BaseGas is baseGas for an execute calldata of the given length: 21,000
// intrinsic, every byte at 16 gas whatever it turns out to be (the
// signatures' bytes aren't known until signed, their length is), and the
// payee's tail.
func BaseGas(calldataLen int, payee Payee) uint64 {
	g := uint64(IntrinsicGas) + uint64(calldataGas)*uint64(calldataLen)
	switch payee {
	case PayeeOrigin:
		g += TailOrigin
	case PayeeEOA:
		g += TailOther
	case PayeeEmpty:
		g += TailOther + TailEmptyPayee
	case PayeeContract:
		g += TailOther + TailCodePayee
	}
	return g
}

// ExecuteCalldataLen is the length of execute's calldata for an intent:
// fixed once the calls are, since every number is a word and the
// signatures have fixed lengths.
func ExecuteCalldataLen(in *Intent, withECDSA bool) (int, error) {
	pq := make([]byte, SLHSignatureLen)
	var ec []byte
	if withECDSA {
		ec = make([]byte, ECDSASigLen)
	}
	probe := *in
	zero := new(big.Int)
	for _, f := range []**big.Int{&probe.Nonce, &probe.Deadline, &probe.CallsGas, &probe.BaseGas, &probe.MaxGasPrice, &probe.MaxRefund, &probe.RelayerFee} {
		if *f == nil {
			*f = zero
		}
	}
	data, err := PackExecute(&probe, pq, ec)
	if err != nil {
		return 0, err
	}
	return len(data), nil
}

// callsWords is w in G's memory term: the 32-byte words of the batch's
// ABI encoding, which execute hashes and copies into memory.
func callsWords(calls []Call) (uint64, error) {
	data, err := PackExecuteBatch(calls, new(big.Int))
	if err != nil {
		return 0, err
	}
	return uint64(len(data)-4+31) / 32, nil
}

// TotalGas is G (spec §8.4 step 2):
//
//	ceil(callsGas·64/63) + 143,000 + VERIFY_GAS_BOUND + 3,000 + 60,000
//	+ 2,500·n + 4·(7w + w²/512) + baseGas
//
// for a batch of n calls of w words. The batch term is the figure measured
// on the compiled contract that spec §8.4 asks for: execute's own frame
// was measured at about 18 gas a word plus w²/128, and about 2,000 gas a
// call (parallax-pq-account test/MemoryTerm.t.sol, which checks it).
// extraGas adds a batch's fixed allowances the estimate can't see
// (ROTATE_GAS for a rotation, spec §7.1).
func TotalGas(callsGas, verifyGasBound, baseGas, extraGas uint64, calls []Call) (uint64, error) {
	w, err := callsWords(calls)
	if err != nil {
		return 0, err
	}
	cg := callsGas + extraGas
	return (cg*64+62)/63 + batchOverheadGas + verifyGasBound + ECRecoverGas + AccountLogicGas +
		perCallGas*uint64(len(calls)) + 4*(7*w+w*w/512) + baseGas, nil
}

// RotateGas is ROTATE_GAS for a rotation to a verifier.
func RotateGas(newVerifyGasBound uint64) uint64 {
	return newVerifyGasBound + rotateExtraGas
}

// BatchGasCheck is what execute requires gasleft() to be right before
// the batch call (spec §7.1 step 9.2).
func BatchGasCheck(callsGas uint64) uint64 {
	return max((callsGas*64)/63, callsGas+BatchCheckMinAdd) + BatchCheckSlack + PostGas
}

// MaxRefund is maxGasPrice × G, refused above the node's fee cap (spec §3,
// §8.4 step 4). feeCap nil means no cap.
func MaxRefund(maxGasPrice *big.Int, g uint64, feeCap *big.Int) (*big.Int, error) {
	if maxGasPrice == nil || maxGasPrice.Sign() <= 0 {
		return nil, ErrGasPrice
	}
	r := new(big.Int).Mul(maxGasPrice, new(big.Int).SetUint64(g))
	if feeCap != nil && feeCap.Sign() > 0 && r.Cmp(feeCap) > 0 {
		return nil, ErrFeeCap
	}
	return r, nil
}

// GasFromIntent is G as a relayer reads it: maxRefund / maxGasPrice
// (spec §8.5 rule 3). maxGasPrice is never zero in a valid intent.
func GasFromIntent(in *Intent) (uint64, error) {
	if in.MaxGasPrice == nil || in.MaxGasPrice.Sign() <= 0 {
		return 0, ErrGasPrice
	}
	g := new(big.Int).Quo(in.MaxRefund, in.MaxGasPrice)
	if !g.IsUint64() {
		return 0, ErrIntentBounds
	}
	return g.Uint64(), nil
}

// Payout is what execute pays its submitter (spec §7.1 step 10):
// min(maxRefund, (gasUsed + baseGas) · min(gasPrice, maxGasPrice)) +
// relayerFee, where gasUsed is what execute measured.
func Payout(in *Intent, gasUsed uint64, txGasPrice *big.Int) *big.Int {
	price := txGasPrice
	if price.Cmp(in.MaxGasPrice) > 0 {
		price = in.MaxGasPrice
	}
	cost := new(big.Int).SetUint64(gasUsed)
	cost.Add(cost, in.BaseGas).Mul(cost, price)
	if cost.Cmp(in.MaxRefund) > 0 {
		cost.Set(in.MaxRefund)
	}
	return cost.Add(cost, in.RelayerFee)
}
