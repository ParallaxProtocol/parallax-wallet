// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"errors"
	"math/big"
	"math/rand/v2"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
	"github.com/ParallaxProtocol/parallax/v2/util/math"
	"github.com/ParallaxProtocol/parallax/v2/wallet/signer/core/apitypes"
)

var eip712Types = apitypes.Types{
	"EIP712Domain": {
		{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
		{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
	},
	"Call": {{Name: "target", Type: "address"}, {Name: "value", Type: "uint256"}, {Name: "data", Type: "bytes"}},
	"Execute": {
		{Name: "calls", Type: "Call[]"}, {Name: "nonce", Type: "uint256"}, {Name: "deadline", Type: "uint256"},
		{Name: "callsGas", Type: "uint256"}, {Name: "baseGas", Type: "uint256"}, {Name: "maxGasPrice", Type: "uint256"},
		{Name: "maxRefund", Type: "uint256"}, {Name: "relayerFee", Type: "uint256"}, {Name: "refundReceiver", Type: "address"},
	},
	"Rotate": {
		{Name: "nonce", Type: "uint256"}, {Name: "verifier", Type: "address"}, {Name: "pqKeyHash", Type: "bytes32"},
		{Name: "ecdsaSigner", Type: "address"}, {Name: "keyGeneration", Type: "uint256"},
	},
}

func dec(v *big.Int) string { return v.String() }

// independentDigest computes the digest with the daemon's general EIP-712
// implementation, which shares no code with eip712.go.
func independentDigest(t *testing.T, primary string, msg apitypes.TypedDataMessage, chainID *big.Int, account util.Address) [32]byte {
	t.Helper()
	td := apitypes.TypedData{
		Types:       eip712Types,
		PrimaryType: primary,
		Domain: apitypes.TypedDataDomain{
			Name: DomainName, Version: DomainVersion,
			ChainId: (*math.HexOrDecimal256)(chainID), VerifyingContract: account.Hex(),
		},
		Message: msg,
	}
	dom, err := td.HashStruct("EIP712Domain", td.Domain.Map())
	if err != nil {
		t.Fatal(err)
	}
	sh, err := td.HashStruct(primary, msg)
	if err != nil {
		t.Fatal(err)
	}
	return crypto.Keccak256Hash([]byte{0x19, 0x01}, dom, sh)
}

func randBig(r *rand.Rand, bits int) *big.Int {
	b := make([]byte, (bits+7)/8)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	v := new(big.Int).SetBytes(b)
	return v.Rsh(v, uint(len(b)*8-bits))
}

func randAddr(r *rand.Rand) util.Address {
	var a util.Address
	for i := range a {
		a[i] = byte(r.Uint32())
	}
	return a
}

func randIntent(r *rand.Rand, nCalls int) *Intent {
	calls := make([]Call, nCalls)
	for i := range calls {
		data := make([]byte, r.IntN(200))
		for j := range data {
			data[j] = byte(r.Uint32())
		}
		calls[i] = Call{Target: randAddr(r), Value: randBig(r, 1+r.IntN(255)), Data: data}
	}
	return &Intent{
		Calls: calls, Nonce: randBig(r, 1+r.IntN(255)), Deadline: randBig(r, 40),
		CallsGas: randBig(r, 32), BaseGas: randBig(r, 32), MaxGasPrice: new(big.Int).Add(randBig(r, 63), big.NewInt(1)),
		MaxRefund: randBig(r, 128), RelayerFee: randBig(r, 127), RefundReceiver: randAddr(r),
	}
}

func intentMessage(in *Intent) apitypes.TypedDataMessage {
	calls := make([]any, len(in.Calls))
	for i, c := range in.Calls {
		calls[i] = map[string]any{"target": c.Target.Hex(), "value": dec(c.Value), "data": hexutil.Encode(c.Data)}
	}
	return apitypes.TypedDataMessage{
		"calls": calls, "nonce": dec(in.Nonce), "deadline": dec(in.Deadline),
		"callsGas": dec(in.CallsGas), "baseGas": dec(in.BaseGas), "maxGasPrice": dec(in.MaxGasPrice),
		"maxRefund": dec(in.MaxRefund), "relayerFee": dec(in.RelayerFee), "refundReceiver": in.RefundReceiver.Hex(),
	}
}

// TestDigestMatchesIndependent: our digests equal the daemon's general
// EIP-712 implementation's, on mainnet and testnet, for random intents
// with 0–5 calls and random rotations (spec §10.2, §25 item 2).
func TestDigestMatchesIndependent(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, chain := range []*big.Int{big.NewInt(2110), big.NewInt(2111)} {
		for i := range 60 {
			account := randAddr(r)
			in := randIntent(r, i%6)
			got := in.Digest(chain, account)
			want := independentDigest(t, "Execute", intentMessage(in), chain, account)
			if got != want {
				t.Fatalf("chain %s, %d calls: digest %x, independent %x", chain, len(in.Calls), got, want)
			}
			rot := &Rotation{Nonce: randBig(r, 64), Verifier: randAddr(r), PQKey: randBig(r, 256).FillBytes(make([]byte, 32)), ECDSASigner: randAddr(r), KeyGeneration: big.NewInt(int64(r.IntN(1000)))}
			kh := crypto.Keccak256Hash(rot.PQKey)
			rmsg := apitypes.TypedDataMessage{
				"nonce": dec(rot.Nonce), "verifier": rot.Verifier.Hex(), "pqKeyHash": kh.Hex(),
				"ecdsaSigner": rot.ECDSASigner.Hex(), "keyGeneration": dec(rot.KeyGeneration),
			}
			if got, want := rot.Digest(chain, account), independentDigest(t, "Rotate", rmsg, chain, account); got != want {
				t.Fatalf("rotation digest %x, independent %x", got, want)
			}
		}
	}
}

// TestDigestSeparation: chain, account, nonce and every field change the
// digest; nothing signed for one context is valid in another (spec §10.4).
func TestDigestSeparation(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	in := randIntent(r, 2)
	acct := randAddr(r)
	base := in.Digest(big.NewInt(2110), acct)
	if base == in.Digest(big.NewInt(2111), acct) {
		t.Fatal("same digest on two chains")
	}
	if base == in.Digest(big.NewInt(2110), randAddr(r)) {
		t.Fatal("same digest for two accounts")
	}
	mutations := []func(*Intent){
		func(x *Intent) { x.Nonce = new(big.Int).Add(x.Nonce, big.NewInt(1)) },
		func(x *Intent) { x.Deadline = new(big.Int).Add(x.Deadline, big.NewInt(1)) },
		func(x *Intent) { x.CallsGas = new(big.Int).Add(x.CallsGas, big.NewInt(1)) },
		func(x *Intent) { x.BaseGas = new(big.Int).Add(x.BaseGas, big.NewInt(1)) },
		func(x *Intent) { x.MaxGasPrice = new(big.Int).Add(x.MaxGasPrice, big.NewInt(1)) },
		func(x *Intent) { x.MaxRefund = new(big.Int).Add(x.MaxRefund, big.NewInt(1)) },
		func(x *Intent) { x.RelayerFee = new(big.Int).Add(x.RelayerFee, big.NewInt(1)) },
		func(x *Intent) { x.RefundReceiver[0] ^= 1 },
		func(x *Intent) { x.Calls[0].Target[19] ^= 1 },
		func(x *Intent) { x.Calls[1].Value = new(big.Int).Add(x.Calls[1].Value, big.NewInt(1)) },
		func(x *Intent) { x.Calls[0].Data = append(bytes.Clone(x.Calls[0].Data), 0) },
		func(x *Intent) { x.Calls[0], x.Calls[1] = x.Calls[1], x.Calls[0] },
		func(x *Intent) { x.Calls = x.Calls[:1] },
	}
	for i, mut := range mutations {
		c := *in
		c.Calls = append([]Call(nil), in.Calls...)
		mut(&c)
		if c.Digest(big.NewInt(2110), acct) == base {
			t.Errorf("mutation %d didn't change the digest", i)
		}
	}
	// The digest starts with 0x19 0x01, so it can't be a transaction's or
	// personal_sign message's hash without a Keccak collision (spec §5.2);
	// a cancel's (empty batch) differs from any payment's.
	empty := &Intent{Nonce: in.Nonce, Deadline: in.Deadline, CallsGas: new(big.Int), BaseGas: in.BaseGas, MaxGasPrice: in.MaxGasPrice, MaxRefund: in.MaxRefund, RelayerFee: in.RelayerFee, RefundReceiver: in.RefundReceiver}
	if CallsHash(nil) != crypto.Keccak256Hash() {
		t.Fatal("empty Call[] isn't keccak256 of nothing")
	}
	if empty.Digest(big.NewInt(2110), acct) == base {
		t.Fatal("cancel digest equals the payment's")
	}
}

func TestValidateBounds(t *testing.T) {
	ok := func() *Intent {
		return &Intent{
			Calls: []Call{{Value: big.NewInt(1)}}, Nonce: new(big.Int), Deadline: big.NewInt(1),
			CallsGas: new(big.Int).Set(MaxGasField), BaseGas: new(big.Int).Set(MaxGasField),
			MaxGasPrice: new(big.Int).Set(MaxGasPriceSign), MaxRefund: new(big.Int).Set(MaxAmountField),
			RelayerFee: new(big.Int).Set(MaxAmountField),
		}
	}
	if err := ok().Validate(); err != nil {
		t.Fatalf("every field at its bound: %v", err)
	}
	one := big.NewInt(1)
	for name, mut := range map[string]func(*Intent){
		"callsGas 2^32+1":    func(x *Intent) { x.CallsGas.Add(x.CallsGas, one) },
		"baseGas 2^32+1":     func(x *Intent) { x.BaseGas.Add(x.BaseGas, one) },
		"maxGasPrice 0":      func(x *Intent) { x.MaxGasPrice.SetInt64(0) },
		"maxGasPrice 2^64+1": func(x *Intent) { x.MaxGasPrice.Add(x.MaxGasPrice, one) },
		"maxRefund 2^128+1":  func(x *Intent) { x.MaxRefund.Add(x.MaxRefund, one) },
		"relayerFee 2^128+1": func(x *Intent) { x.RelayerFee.Add(x.RelayerFee, one) },
		"nonce nil":          func(x *Intent) { x.Nonce = nil },
		"nonce negative":     func(x *Intent) { x.Nonce = big.NewInt(-1) },
		"nonce 2^256":        func(x *Intent) { x.Nonce = new(big.Int).Lsh(one, 256) },
		"value nil":          func(x *Intent) { x.Calls[0].Value = nil },
		"cancel with gas":    func(x *Intent) { x.Calls = nil },
	} {
		x := ok()
		mut(x)
		if err := x.Validate(); !errors.Is(err, ErrIntentBounds) {
			t.Errorf("%s: %v", name, err)
		}
	}
	x := ok()
	x.Calls, x.CallsGas = nil, new(big.Int)
	if err := x.Validate(); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if r := ok().Reserve(); r.Cmp(new(big.Int).Lsh(MaxAmountField, 1)) != 0 {
		t.Fatalf("reserve = %s", r)
	}
}

// TestSignIntentValidates: an intent out of execute's bounds is never
// signed, and nothing encodes a value no uint256 holds as another's digest.
func TestSignIntentValidates(t *testing.T) {
	keys := AccountKeys{SLH: &SLHKey{}} // never reached: no key to sign with
	keys.Leg, _ = crypto.GenerateKey()
	good := func() *Intent {
		return &Intent{
			Calls: []Call{{Value: big.NewInt(1)}}, Nonce: big.NewInt(1), Deadline: big.NewInt(1),
			CallsGas: big.NewInt(1), BaseGas: big.NewInt(1), MaxGasPrice: big.NewInt(1),
			MaxRefund: big.NewInt(1), RelayerFee: new(big.Int),
		}
	}
	bad := good()
	bad.Nonce = big.NewInt(-1)
	if _, _, err := keys.SignIntent(bad, chain2110, util.Address{1}); !errors.Is(err, ErrIntentBounds) {
		t.Fatalf("a negative nonce: %v", err)
	}
	for _, chain := range []*big.Int{nil, big.NewInt(0), big.NewInt(-2110)} {
		if _, _, err := keys.SignIntent(good(), chain, util.Address{1}); !errors.Is(err, ErrIntentBounds) {
			t.Fatalf("chain ID %v: %v", chain, err)
		}
	}
	// A valid intent reaches the signer, which has no key here
	if _, _, err := keys.SignIntent(good(), chain2110, util.Address{1}); !errors.Is(err, ErrKeyWiped) {
		t.Fatalf("a valid intent: %v", err)
	}
	for _, v := range []*big.Int{big.NewInt(-1), new(big.Int).Lsh(big.NewInt(1), 256)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("word(%s) encoded", v)
				}
			}()
			x := good()
			x.Nonce = v
			x.Digest(chain2110, util.Address{1})
		}()
	}
	if got := word(maxUint256); !bytes.Equal(got, bytes.Repeat([]byte{0xff}, 32)) {
		t.Fatalf("word(2^256-1) = %x", got)
	}
}
