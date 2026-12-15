// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"errors"
	"math/big"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

func selector(sig string) string { return string(crypto.Keccak256([]byte(sig))[:4]) }

// TestSelectors pins every function, event and error to its canonical
// signature, as the contracts define them (spec §7.1–7.3).
func TestSelectors(t *testing.T) {
	for _, c := range []struct {
		a      abi.ABI
		method string
		sig    string
	}{
		{AccountABI, "execute", "execute((address,uint256,bytes)[],uint256,uint256,uint256,uint256,uint256,uint256,uint256,address,bytes,bytes)"},
		{AccountABI, "executeBatch", "executeBatch((address,uint256,bytes)[],uint256)"},
		{AccountABI, "rotate", "rotate(address,bytes,address,uint256,bytes,bytes)"},
		{AccountABI, "signer", "signer()"},
		{AccountABI, "nonce", "nonce()"},
		{FactoryABI, "predict", "predict(address,bytes,address,uint256)"},
		{FactoryABI, "deployAndFund", "deployAndFund(address,bytes,address,uint256)"},
		{VerifierABI, "verify", "verify(bytes,bytes32,bytes)"},
		{VerifierABI, "keyLength", "keyLength()"},
	} {
		if got := string(c.a.Methods[c.method].ID); got != selector(c.sig) {
			t.Errorf("%s selector differs from %s", c.method, c.sig)
		}
	}
	if [4]byte([]byte(selector("verify(bytes,bytes32,bytes)"))) != ERC7913Magic {
		t.Fatal("ERC-7913 magic isn't verify's selector")
	}
	for name, sig := range map[string]string{
		"Received": "Received(address,uint256)",
		"Executed": "Executed(uint256,bytes32,bool,bytes)",
		"Refunded": "Refunded(address,uint256,bool)",
		"Rotated":  "Rotated(bytes32,address,address,bytes,uint256)",
	} {
		if AccountABI.Events[name].ID != crypto.Keccak256Hash([]byte(sig)) {
			t.Errorf("event %s topic differs from %s", name, sig)
		}
	}
	if FactoryABI.Events["AccountDeployed"].ID != crypto.Keccak256Hash([]byte("AccountDeployed(address,address,bytes,address)")) {
		t.Error("AccountDeployed topic")
	}
}

func TestExecuteRoundTrip(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	for i := range 40 {
		in := randIntent(r, i%5)
		pq := make([]byte, SLHSignatureLen)
		for j := range pq {
			pq[j] = byte(r.Uint32())
		}
		var ec []byte
		if i%3 != 0 {
			ec = bytes.Repeat([]byte{byte(i)}, ECDSASigLen)
		}
		data, err := PackExecute(in, pq, ec)
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnpackExecute(data)
		if err != nil {
			t.Fatal(err)
		}
		if got.Intent.Digest(big.NewInt(2110), util.Address{1}) != in.Digest(big.NewInt(2110), util.Address{1}) {
			t.Fatalf("round trip changed the intent")
		}
		if !bytes.Equal(got.PQSig, pq) || !bytes.Equal(got.ECDSASig, ec) {
			t.Fatal("round trip changed the signatures")
		}
		if l, _ := ExecuteCalldataLen(in, ec != nil); l != len(data) {
			t.Fatalf("ExecuteCalldataLen = %d, packed %d", l, len(data))
		}
	}
}

func TestUnpackExecuteRejects(t *testing.T) {
	in := randIntent(rand.New(rand.NewPCG(7, 8)), 1)
	data, _ := PackExecute(in, make([]byte, SLHSignatureLen), nil)
	for name, d := range map[string][]byte{
		"empty":        nil,
		"3 bytes":      data[:3],
		"selector":     data[:4],
		"truncated":    data[:len(data)/2],
		"other func":   append([]byte(selector("transfer(address,uint256)")), data[4:]...),
		"executeBatch": func() []byte { b, _ := PackExecuteBatch(in.Calls, big.NewInt(0)); return b }(),
	} {
		if _, err := UnpackExecute(d); !errors.Is(err, ErrNotExecute) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func FuzzUnpackExecute(f *testing.F) {
	in := randIntent(rand.New(rand.NewPCG(9, 10)), 2)
	data, _ := PackExecute(in, make([]byte, SLHSignatureLen), make([]byte, ECDSASigLen))
	f.Add(data)
	f.Add(data[:100])
	f.Fuzz(func(t *testing.T, d []byte) {
		si, err := UnpackExecute(d)
		if err == nil {
			again, err := PackExecute(&si.Intent, si.PQSig, si.ECDSASig)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := UnpackExecute(again); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestSignerAndResults(t *testing.T) {
	want := &Signer{Verifier: util.Address{9}, PQKey: bytes.Repeat([]byte{4}, 32), ECDSASigner: util.Address{8}, KeyGeneration: big.NewInt(3)}
	ret, err := AccountABI.Methods["signer"].Outputs.Pack(want.Verifier, want.PQKey, want.ECDSASigner, want.KeyGeneration)
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnpackSigner(ret)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("signer = %+v, %v", got, err)
	}
	ret, _ = AccountABI.Methods["execute"].Outputs.Pack(true, big.NewInt(12345))
	ok, payout, err := UnpackExecuteResult(ret)
	if err != nil || !ok || payout.Int64() != 12345 {
		t.Fatalf("execute result = %v %v %v", ok, payout, err)
	}
	if _, err := UnpackSigner(ret[:10]); err == nil {
		t.Fatal("short signer() result accepted")
	}
}

func TestVerifyAccepted(t *testing.T) {
	good := make([]byte, 32)
	copy(good, ERC7913Magic[:])
	if !VerifyAccepted(good) {
		t.Fatal("magic refused")
	}
	for name, ret := range map[string][]byte{
		"short":       good[:31],
		"long":        append(bytes.Clone(good), 0),
		"dirty tail":  func() []byte { b := bytes.Clone(good); b[31] = 1; return b }(),
		"right-align": append(make([]byte, 28), ERC7913Magic[:]...),
		"0xffffffff":  append([]byte{0xff, 0xff, 0xff, 0xff}, make([]byte, 28)...),
		"empty":       nil,
	} {
		if VerifyAccepted(ret) {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestRevertName(t *testing.T) {
	for _, name := range []string{"BadNonce", "Expired", "InsufficientGas", "ReserveSpent", "BadPqSig"} {
		if id := AccountABI.Errors[name].ID; RevertName(id[:4]) != name {
			t.Errorf("RevertName(%s) = %s", name, RevertName(id[:4]))
		}
	}
	cf, _ := AccountABI.Errors["CallFailed"].Inputs.Pack(big.NewInt(1), []byte("x"))
	cfID := AccountABI.Errors["CallFailed"].ID
	if got := RevertName(append(cfID[:4:4], cf...)); got != "CallFailed" {
		t.Errorf("CallFailed = %s", got)
	}
	if RevertName(nil) != "empty" || RevertName([]byte{1, 2, 3, 4}) != "unknown" {
		t.Error("empty/unknown")
	}
}

func TestBaseGas(t *testing.T) {
	for payee, tail := range map[Payee]uint64{PayeeOrigin: 15_000, PayeeEOA: 25_000, PayeeEmpty: 50_000, PayeeContract: 75_000} {
		if got := BaseGas(100, payee); got != 21_000+1_600+tail {
			t.Errorf("payee %d: %d", payee, got)
		}
	}
	// The calldata length, hence baseGas, doesn't depend on the numbers.
	r := rand.New(rand.NewPCG(11, 12))
	in := randIntent(r, 2)
	small := *in
	small.Nonce, small.MaxRefund = big.NewInt(0), big.NewInt(1)
	a, _ := ExecuteCalldataLen(in, true)
	b, _ := ExecuteCalldataLen(&small, true)
	c, _ := ExecuteCalldataLen(in, false)
	if a != b {
		t.Fatalf("length depends on values: %d vs %d", a, b)
	}
	if a-c != 96 {
		t.Fatalf("ECDSA leg adds %d bytes, want 96 (65 padded to 96)", a-c)
	}
	// Unset fields don't break the estimate.
	if _, err := ExecuteCalldataLen(&Intent{Calls: in.Calls}, true); err != nil {
		t.Fatal(err)
	}
}

func TestTotalGas(t *testing.T) {
	one := []Call{{Target: util.Address{1}, Value: big.NewInt(1)}}
	w, _ := callsWords(one)
	g, err := TotalGas(36_000, 1_100_000, 170_000, 0, one)
	if err != nil {
		t.Fatal(err)
	}
	want := uint64((36_000*64+62)/63) + 143_000 + 1_100_000 + 3_000 + 60_000 + 2_500 + 4*(7*w+w*w/512) + 170_000
	if g != want {
		t.Fatalf("G = %d, want %d", g, want)
	}
	// The batch term grows with each call and with the calls' words, as
	// measured on the compiled account (parallax-pq-account
	// test/MemoryTerm.t.sol)
	big1 := []Call{{Target: util.Address{1}, Value: big.NewInt(1), Data: make([]byte, 64_000)}}
	wb, _ := callsWords(big1)
	gb, _ := TotalGas(36_000, 1_100_000, 170_000, 0, big1)
	if gb-g != 4*(7*(wb-w)+(wb*wb/512-w*w/512)) {
		t.Fatalf("64 kB of call data adds %d gas", gb-g)
	}
	two := append(slices.Clone(one), Call{Target: util.Address{2}, Value: big.NewInt(1)})
	w2, _ := callsWords(two)
	g2, _ := TotalGas(36_000, 1_100_000, 170_000, 0, two)
	if g2-g != 2_500+4*(7*(w2-w)+(w2*w2/512-w*w/512)) {
		t.Fatalf("a second call adds %d gas", g2-g)
	}
	// Spec §8.4's table: a one-call execute at the target verifier bound
	// reserves about 1.44M gas.
	in := &Intent{Calls: one, MaxGasPrice: big.NewInt(1)}
	l, _ := ExecuteCalldataLen(in, true)
	g, _ = TotalGas(36_000, 1_100_000, BaseGas(l, PayeeOrigin), 0, one)
	if g < 1_300_000 || g > 1_700_000 {
		t.Fatalf("one-call G = %d, outside the spec's ballpark", g)
	}
	cancel, _ := TotalGas(0, 1_100_000, 170_000, 0, nil)
	if cancel >= g {
		t.Fatal("a cancel reserves as much as a payment")
	}
	rot, _ := TotalGas(36_000, 1_100_000, 170_000, RotateGas(1_100_000), one)
	if rot-g < 1_100_000 {
		t.Fatal("rotation doesn't reserve a second verification")
	}
}

func TestBatchGasCheck(t *testing.T) {
	if got := BatchGasCheck(0); got != 2_500+500+140_000 {
		t.Fatalf("callsGas 0: %d", got)
	}
	// Below 157,500 the +2,500 floor dominates; above, 64/63.
	if got := BatchGasCheck(100_000); got != 102_500+500+140_000 {
		t.Fatalf("callsGas 100k: %d", got)
	}
	if got := BatchGasCheck(6_300_000); got != 6_400_000+500+140_000 {
		t.Fatalf("callsGas 6.3M: %d", got)
	}
}

func TestMaxRefundAndPayout(t *testing.T) {
	gwei := big.NewInt(1e9)
	cap5 := new(big.Int).Mul(big.NewInt(5), big.NewInt(1e18))
	r, err := MaxRefund(gwei, 1_500_000, cap5)
	if err != nil || r.Cmp(big.NewInt(1_500_000e9)) != 0 {
		t.Fatalf("MaxRefund = %v, %v", r, err)
	}
	if _, err := MaxRefund(big.NewInt(0), 1, nil); !errors.Is(err, ErrGasPrice) {
		t.Fatal("zero price")
	}
	// Exactly at the cap is fine; one wei over isn't.
	if _, err := MaxRefund(big.NewInt(5), 1e18, cap5); err != nil {
		t.Fatalf("at cap: %v", err)
	}
	if _, err := MaxRefund(new(big.Int).Add(cap5, big.NewInt(1)), 1, cap5); !errors.Is(err, ErrFeeCap) {
		t.Fatal("over cap accepted")
	}
	in := &Intent{MaxGasPrice: gwei, MaxRefund: r, RelayerFee: big.NewInt(7), BaseGas: big.NewInt(170_000)}
	if g, _ := GasFromIntent(in); g != 1_500_000 {
		t.Fatalf("GasFromIntent = %d", g)
	}
	// Charged at the transaction's price when below the cap...
	p := Payout(in, 500_000, big.NewInt(5e8))
	if p.Cmp(big.NewInt(670_000*5e8+7)) != 0 {
		t.Fatalf("payout = %s", p)
	}
	// ...at maxGasPrice above it, and never above maxRefund + fee.
	p = Payout(in, 500_000, big.NewInt(1e12))
	if p.Cmp(big.NewInt(670_000e9+7)) != 0 {
		t.Fatalf("payout at high price = %s", p)
	}
	p = Payout(in, 10_000_000, gwei)
	if p.Cmp(new(big.Int).Add(r, big.NewInt(7))) != 0 {
		t.Fatalf("payout over maxRefund = %s", p)
	}
	if _, err := GasFromIntent(&Intent{MaxGasPrice: new(big.Int), MaxRefund: r}); !errors.Is(err, ErrGasPrice) {
		t.Fatal("zero price")
	}
}
