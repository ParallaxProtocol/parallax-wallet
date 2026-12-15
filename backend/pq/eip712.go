// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// The intent's EIP-712 encoding (spec §8.1, §8.2). Both legs sign the same
// digest; the contract builds it from block.chainid and its own address on
// every call.

const (
	DomainName    = "Parallax PQ Account"
	DomainVersion = "1"
)

var (
	domainTypeHash  = crypto.Keccak256Hash([]byte("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"))
	callTypeHash    = crypto.Keccak256Hash([]byte("Call(address target,uint256 value,bytes data)"))
	executeTypeHash = crypto.Keccak256Hash([]byte("Execute(Call[] calls,uint256 nonce,uint256 deadline,uint256 callsGas,uint256 baseGas,uint256 maxGasPrice,uint256 maxRefund,uint256 relayerFee,address refundReceiver)Call(address target,uint256 value,bytes data)"))
	rotateTypeHash  = crypto.Keccak256Hash([]byte("Rotate(uint256 nonce,address verifier,bytes32 pqKeyHash,address ecdsaSigner,uint256 keyGeneration)"))
	nameHash        = crypto.Keccak256Hash([]byte(DomainName))
	versionHash     = crypto.Keccak256Hash([]byte(DomainVersion))
)

// Signed-field bounds (spec §7.1 step 3, §15): with them no arithmetic in
// execute can overflow.
var (
	MaxGasField     = new(big.Int).Lsh(big.NewInt(1), 32)  // callsGas, baseGas ≤ 2^32
	MaxGasPriceSign = new(big.Int).Lsh(big.NewInt(1), 64)  // 0 < maxGasPrice ≤ 2^64
	MaxAmountField  = new(big.Int).Lsh(big.NewInt(1), 128) // maxRefund, relayerFee ≤ 2^128
	maxUint256      = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
)

var ErrIntentBounds = errors.New("pq: intent field out of bounds")

// Call is one call of an intent's batch.
type Call struct {
	Target util.Address
	Value  *big.Int
	Data   []byte
}

// Intent is what both legs sign: execute's arguments without the
// signatures (spec §7.1).
type Intent struct {
	Calls          []Call
	Nonce          *big.Int
	Deadline       *big.Int
	CallsGas       *big.Int
	BaseGas        *big.Int
	MaxGasPrice    *big.Int
	MaxRefund      *big.Int
	RelayerFee     *big.Int
	RefundReceiver util.Address
}

// Rotation is what a rotation's new keys sign as proof of possession
// (spec §7.1, rotate).
type Rotation struct {
	Nonce         *big.Int
	Verifier      util.Address
	PQKey         []byte
	ECDSASigner   util.Address
	KeyGeneration *big.Int
}

// word is a uint256's 32-byte encoding; nil is 0. A value no uint256 can
// hold panics: FillBytes would encode a negative one as its absolute
// value, the digest of another intent. Every caller passes a value it
// checked (SignIntent and the send path run Validate) or decoded from a
// uint256, so a panic here is a bug, never input.
func word(v *big.Int) []byte {
	b := make([]byte, 32)
	if v != nil {
		if v.Sign() < 0 || v.BitLen() > 256 {
			panic("pq: EIP-712 uint256 out of range")
		}
		v.FillBytes(b)
	}
	return b
}

func addrWord(a util.Address) []byte {
	b := make([]byte, 32)
	copy(b[12:], a[:])
	return b
}

func uint256(name string, v *big.Int) error {
	if v == nil || v.Sign() < 0 || v.Cmp(maxUint256) > 0 {
		return fmt.Errorf("%w: %s isn't a uint256", ErrIntentBounds, name)
	}
	return nil
}

// Validate checks the bounds execute enforces before it looks at a
// signature, so the wallet never signs an intent the account would refuse
// with BadParams().
func (in *Intent) Validate() error {
	for _, f := range []struct {
		name string
		v    *big.Int
	}{
		{"nonce", in.Nonce}, {"deadline", in.Deadline}, {"callsGas", in.CallsGas},
		{"baseGas", in.BaseGas}, {"maxGasPrice", in.MaxGasPrice},
		{"maxRefund", in.MaxRefund}, {"relayerFee", in.RelayerFee},
	} {
		if err := uint256(f.name, f.v); err != nil {
			return err
		}
	}
	for i, c := range in.Calls {
		if err := uint256(fmt.Sprintf("calls[%d].value", i), c.Value); err != nil {
			return err
		}
	}
	switch {
	case in.CallsGas.Cmp(MaxGasField) > 0, in.BaseGas.Cmp(MaxGasField) > 0:
		return fmt.Errorf("%w: gas field above 2^32", ErrIntentBounds)
	case in.MaxGasPrice.Sign() == 0 || in.MaxGasPrice.Cmp(MaxGasPriceSign) > 0:
		return fmt.Errorf("%w: maxGasPrice not in (0, 2^64]", ErrIntentBounds)
	case in.MaxRefund.Cmp(MaxAmountField) > 0, in.RelayerFee.Cmp(MaxAmountField) > 0:
		return fmt.Errorf("%w: amount above 2^128", ErrIntentBounds)
	case len(in.Calls) == 0 && in.CallsGas.Sign() != 0:
		return fmt.Errorf("%w: a cancel reserves no batch gas", ErrIntentBounds)
	}
	return nil
}

// Reserve is what execute keeps back for the payout: maxRefund +
// relayerFee (spec §7.1 step 4).
func (in *Intent) Reserve() *big.Int {
	return new(big.Int).Add(in.MaxRefund, in.RelayerFee)
}

// DomainSeparator is the account's EIP-712 domain separator on a chain.
func DomainSeparator(chainID *big.Int, account util.Address) util.Hash {
	return crypto.Keccak256Hash(domainTypeHash[:], nameHash[:], versionHash[:], word(chainID), addrWord(account))
}

func (c *Call) hashStruct() []byte {
	return crypto.Keccak256(callTypeHash[:], addrWord(c.Target), word(c.Value), crypto.Keccak256(c.Data))
}

// CallsHash is the EIP-712 encoding of Call[]: keccak256 of each call's
// hashStruct, concatenated.
func CallsHash(calls []Call) util.Hash {
	parts := make([][]byte, len(calls))
	for i := range calls {
		parts[i] = calls[i].hashStruct()
	}
	return crypto.Keccak256Hash(parts...)
}

// StructHash is hashStruct(Execute).
func (in *Intent) StructHash() util.Hash {
	ch := CallsHash(in.Calls)
	return crypto.Keccak256Hash(executeTypeHash[:], ch[:], word(in.Nonce), word(in.Deadline),
		word(in.CallsGas), word(in.BaseGas), word(in.MaxGasPrice), word(in.MaxRefund),
		word(in.RelayerFee), addrWord(in.RefundReceiver))
}

func typedDigest(domain, structHash util.Hash) [32]byte {
	return crypto.Keccak256Hash([]byte{0x19, 0x01}, domain[:], structHash[:])
}

// Digest is the intent's EIP-712 digest for an account on a chain, the
// 32 bytes both legs sign (spec §8.2).
func (in *Intent) Digest(chainID *big.Int, account util.Address) [32]byte {
	return typedDigest(DomainSeparator(chainID, account), in.StructHash())
}

// StructHash is hashStruct(Rotate).
func (r *Rotation) StructHash() util.Hash {
	kh := crypto.Keccak256Hash(r.PQKey)
	return crypto.Keccak256Hash(rotateTypeHash[:], word(r.Nonce), addrWord(r.Verifier), kh[:],
		addrWord(r.ECDSASigner), word(r.KeyGeneration))
}

// Digest is the rotation's proof-of-possession digest in the account's
// own domain.
func (r *Rotation) Digest(chainID *big.Int, account util.Address) [32]byte {
	return typedDigest(DomainSeparator(chainID, account), r.StructHash())
}
