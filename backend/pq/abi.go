// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// The contracts' interfaces (spec §7–§9). A test checks every selector
// against the compiled contracts' (testdata), so this can't drift from
// what's deployed.

const accountABIJSON = `[
{"type":"function","name":"execute","stateMutability":"nonpayable","inputs":[
 {"name":"calls","type":"tuple[]","components":[{"name":"target","type":"address"},{"name":"value","type":"uint256"},{"name":"data","type":"bytes"}]},
 {"name":"nonce_","type":"uint256"},{"name":"deadline","type":"uint256"},{"name":"callsGas","type":"uint256"},
 {"name":"baseGas","type":"uint256"},{"name":"maxGasPrice","type":"uint256"},{"name":"maxRefund","type":"uint256"},
 {"name":"relayerFee","type":"uint256"},{"name":"refundReceiver","type":"address"},
 {"name":"pqSig","type":"bytes"},{"name":"ecdsaSig","type":"bytes"}],
 "outputs":[{"name":"success","type":"bool"},{"name":"payout","type":"uint256"}]},
{"type":"function","name":"executeBatch","stateMutability":"nonpayable","inputs":[
 {"name":"calls","type":"tuple[]","components":[{"name":"target","type":"address"},{"name":"value","type":"uint256"},{"name":"data","type":"bytes"}]},
 {"name":"reserve","type":"uint256"}],"outputs":[]},
{"type":"function","name":"rotate","stateMutability":"nonpayable","inputs":[
 {"name":"newVerifier","type":"address"},{"name":"newPqKey","type":"bytes"},{"name":"newEcdsaSigner","type":"address"},
 {"name":"newKeyGeneration","type":"uint256"},{"name":"newPqSig","type":"bytes"},{"name":"newEcdsaSig","type":"bytes"}],"outputs":[]},
{"type":"function","name":"nonce","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"signer","stateMutability":"view","inputs":[],"outputs":[
 {"name":"verifier","type":"address"},{"name":"pqKey","type":"bytes"},{"name":"ecdsaSigner","type":"address"},{"name":"keyGeneration","type":"uint256"}]},
{"type":"function","name":"domainSeparator","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"bytes32"}]},
{"type":"event","name":"Received","anonymous":false,"inputs":[{"name":"from","type":"address","indexed":true},{"name":"value","type":"uint256","indexed":false}]},
{"type":"event","name":"Executed","anonymous":false,"inputs":[{"name":"nonce","type":"uint256","indexed":true},{"name":"digest","type":"bytes32","indexed":false},{"name":"success","type":"bool","indexed":false},{"name":"failure","type":"bytes","indexed":false}]},
{"type":"event","name":"Refunded","anonymous":false,"inputs":[{"name":"to","type":"address","indexed":true},{"name":"amount","type":"uint256","indexed":false},{"name":"ok","type":"bool","indexed":false}]},
{"type":"event","name":"Rotated","anonymous":false,"inputs":[{"name":"pqKeyHash","type":"bytes32","indexed":true},{"name":"ecdsaSigner","type":"address","indexed":true},{"name":"verifier","type":"address","indexed":false},{"name":"pqKey","type":"bytes","indexed":false},{"name":"keyGeneration","type":"uint256","indexed":false}]},
{"type":"error","name":"Reentrant","inputs":[]},
{"type":"error","name":"BadParams","inputs":[]},
{"type":"error","name":"BadNonce","inputs":[]},
{"type":"error","name":"Expired","inputs":[]},
{"type":"error","name":"CannotPay","inputs":[]},
{"type":"error","name":"BadEcdsaSig","inputs":[]},
{"type":"error","name":"BadPqSig","inputs":[]},
{"type":"error","name":"InsufficientGas","inputs":[]},
{"type":"error","name":"ReserveSpent","inputs":[]},
{"type":"error","name":"NotSelf","inputs":[]},
{"type":"error","name":"BadVerifier","inputs":[]},
{"type":"error","name":"BadKey","inputs":[]},
{"type":"error","name":"BadRotationSig","inputs":[]},
{"type":"error","name":"CallFailed","inputs":[{"name":"index","type":"uint256"},{"name":"reason","type":"bytes"}]}
]`

const factoryABIJSON = `[
{"type":"function","name":"predict","stateMutability":"view","inputs":[{"name":"verifier","type":"address"},{"name":"pqKey","type":"bytes"},{"name":"ecdsaSigner","type":"address"},{"name":"keyGeneration","type":"uint256"}],"outputs":[{"name":"","type":"address"}]},
{"type":"function","name":"deploy","stateMutability":"nonpayable","inputs":[{"name":"verifier","type":"address"},{"name":"pqKey","type":"bytes"},{"name":"ecdsaSigner","type":"address"},{"name":"keyGeneration","type":"uint256"}],"outputs":[{"name":"","type":"address"}]},
{"type":"function","name":"deployAndFund","stateMutability":"payable","inputs":[{"name":"verifier","type":"address"},{"name":"pqKey","type":"bytes"},{"name":"ecdsaSigner","type":"address"},{"name":"keyGeneration","type":"uint256"}],"outputs":[{"name":"","type":"address"}]},
{"type":"event","name":"AccountDeployed","anonymous":false,"inputs":[{"name":"account","type":"address","indexed":true},{"name":"verifier","type":"address","indexed":false},{"name":"pqKey","type":"bytes","indexed":false},{"name":"ecdsaSigner","type":"address","indexed":false}]}
]`

const verifierABIJSON = `[
{"type":"function","name":"verify","stateMutability":"view","inputs":[{"name":"key","type":"bytes"},{"name":"hash","type":"bytes32"},{"name":"signature","type":"bytes"}],"outputs":[{"name":"","type":"bytes4"}]},
{"type":"function","name":"validKey","stateMutability":"pure","inputs":[{"name":"key","type":"bytes"}],"outputs":[{"name":"","type":"bool"}]}
]`

// harnessABIJSON is DryRunHarness's (contracts repo src/DryRunHarness.sol).
const harnessABIJSON = `[
{"type":"function","name":"run","stateMutability":"nonpayable","inputs":[
 {"name":"factory","type":"address"},{"name":"deployCall","type":"bytes"},{"name":"value","type":"uint256"},{"name":"executes","type":"bytes[]"}],
 "outputs":[{"name":"account","type":"address"},
  {"name":"deployed","type":"tuple","components":[{"name":"ok","type":"bool"},{"name":"ret","type":"bytes"}]},
  {"name":"results","type":"tuple[]","components":[{"name":"ok","type":"bool"},{"name":"ret","type":"bytes"}]}]}
]`

var (
	HarnessABI  = mustABI(harnessABIJSON)
	AccountABI  = mustABI(accountABIJSON)
	FactoryABI  = mustABI(factoryABIJSON)
	VerifierABI = mustABI(verifierABIJSON)
)

// ERC7913Magic is what a verifier returns for a valid signature
// (verify's selector, spec §7.5 step 7).
var ERC7913Magic = [4]byte{0x02, 0x4a, 0xd3, 0x18}

func mustABI(s string) abi.ABI {
	a, err := abi.JSON(strings.NewReader(s))
	if err != nil {
		panic(err)
	}
	return a
}

// abiCall is Call as the ABI package encodes a tuple.
type abiCall struct {
	Target util.Address `abi:"target"`
	Value  *big.Int     `abi:"value"`
	Data   []byte       `abi:"data"`
}

func toABICalls(calls []Call) []abiCall {
	out := make([]abiCall, len(calls))
	for i, c := range calls {
		v := c.Value
		if v == nil {
			v = new(big.Int)
		}
		out[i] = abiCall{Target: c.Target, Value: v, Data: c.Data}
	}
	return out
}

// PackExecute is execute's calldata for a signed intent. ecdsaSig is
// empty when the account's ECDSA leg is off.
func PackExecute(in *Intent, pqSig, ecdsaSig []byte) ([]byte, error) {
	if ecdsaSig == nil {
		ecdsaSig = []byte{}
	}
	return AccountABI.Pack("execute", toABICalls(in.Calls), in.Nonce, in.Deadline, in.CallsGas,
		in.BaseGas, in.MaxGasPrice, in.MaxRefund, in.RelayerFee, in.RefundReceiver, pqSig, ecdsaSig)
}

// PackExecuteBatch is executeBatch's calldata, for estimating callsGas
// with the account as sender (spec §11.3 step 1).
func PackExecuteBatch(calls []Call, reserve *big.Int) ([]byte, error) {
	return AccountABI.Pack("executeBatch", toABICalls(calls), reserve)
}

// PackRotate is rotate's calldata, a call inside an execute batch.
func PackRotate(r *Rotation, newPQSig, newECDSASig []byte) ([]byte, error) {
	if newECDSASig == nil {
		newECDSASig = []byte{}
	}
	return AccountABI.Pack("rotate", r.Verifier, r.PQKey, r.ECDSASigner, r.KeyGeneration, newPQSig, newECDSASig)
}

// SignedIntent is execute's decoded calldata.
type SignedIntent struct {
	Intent   Intent
	PQSig    []byte
	ECDSASig []byte
}

var ErrNotExecute = errors.New("pq: not an execute call")

// IsExecute reports whether data calls execute, by its selector alone: a
// cheap look before UnpackExecute.
func IsExecute(data []byte) bool {
	id := AccountABI.Methods["execute"].ID
	return len(data) >= 4 && string(data[:4]) == string(id)
}

// UnpackExecute decodes execute calldata. History uses it only when a
// transaction's input is a direct execute call (spec §19.2).
func UnpackExecute(data []byte) (*SignedIntent, error) {
	m := AccountABI.Methods["execute"]
	if len(data) < 4 || string(data[:4]) != string(m.ID) {
		return nil, ErrNotExecute
	}
	vals, err := m.Inputs.Unpack(data[4:])
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotExecute, err)
	}
	raw := vals[0].([]struct {
		Target util.Address `json:"target"`
		Value  *big.Int     `json:"value"`
		Data   []byte       `json:"data"`
	})
	calls := make([]Call, len(raw))
	for i, c := range raw {
		calls[i] = Call{Target: c.Target, Value: c.Value, Data: c.Data}
	}
	return &SignedIntent{
		Intent: Intent{
			Calls: calls, Nonce: vals[1].(*big.Int), Deadline: vals[2].(*big.Int),
			CallsGas: vals[3].(*big.Int), BaseGas: vals[4].(*big.Int), MaxGasPrice: vals[5].(*big.Int),
			MaxRefund: vals[6].(*big.Int), RelayerFee: vals[7].(*big.Int), RefundReceiver: vals[8].(util.Address),
		},
		PQSig:    vals[9].([]byte),
		ECDSASig: vals[10].([]byte),
	}, nil
}

// UnpackExecuteResult decodes execute's return value from eth_call.
func UnpackExecuteResult(ret []byte) (success bool, payout *big.Int, err error) {
	vals, err := AccountABI.Unpack("execute", ret)
	if err != nil {
		return false, nil, err
	}
	return vals[0].(bool), vals[1].(*big.Int), nil
}

// Signer is the account's signer() view.
type Signer struct {
	Verifier      util.Address
	PQKey         []byte
	ECDSASigner   util.Address
	KeyGeneration *big.Int
}

// UnpackSigner decodes signer()'s return value.
func UnpackSigner(ret []byte) (*Signer, error) {
	vals, err := AccountABI.Unpack("signer", ret)
	if err != nil {
		return nil, err
	}
	return &Signer{
		Verifier: vals[0].(util.Address), PQKey: vals[1].([]byte),
		ECDSASigner: vals[2].(util.Address), KeyGeneration: vals[3].(*big.Int),
	}, nil
}

// PackFactory is a factory call's calldata: "predict", "deploy" or
// "deployAndFund".
func PackFactory(method string, verifier util.Address, pqKey []byte, ecdsaSigner util.Address, keyGeneration *big.Int) ([]byte, error) {
	return FactoryABI.Pack(method, verifier, pqKey, ecdsaSigner, keyGeneration)
}

// PackVerify is the verifier's verify calldata.
func PackVerify(key []byte, hash [32]byte, sig []byte) ([]byte, error) {
	return VerifierABI.Pack("verify", key, hash, sig)
}

// VerifyAccepted reads a verify eth_call result as the account does: it
// must be exactly 32 bytes, the magic left-aligned and zeros after.
func VerifyAccepted(ret []byte) bool {
	if len(ret) != 32 || [4]byte(ret[:4]) != ERC7913Magic {
		return false
	}
	for _, b := range ret[4:] {
		if b != 0 {
			return false
		}
	}
	return true
}

// RevertName names a revert's custom error from the account's ABI, or
// says it is a string or unknown.
func RevertName(data []byte) string {
	if len(data) < 4 {
		return "empty"
	}
	for name, e := range AccountABI.Errors {
		if string(e.ID[:4]) == string(data[:4]) {
			return name
		}
	}
	if s, err := abi.UnpackRevert(data); err == nil {
		return "revert: " + s
	}
	return "unknown"
}
