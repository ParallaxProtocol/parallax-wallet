// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"crypto/ecdsa"
	"math/big"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
)

var (
	oneLAX  = new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	oneGwei = big.NewInt(1e9)
	feeCap  = new(big.Int).Mul(big.NewInt(5), oneLAX) // RPCTxFeeCap, §3
)

// pqFixture is a quantum-safe account on a Berlin chain, built only from
// the wallet's own code: keys by derive.go, the address by predict, every
// signature by the fault-checked signer, gas by gas.go.
type pqFixture struct {
	t       *testing.T
	c       *berlintest.Chain
	entry   Deployment
	slh     *SLHKey
	leg     *ecdsa.PrivateKey
	gasKey  *ecdsa.PrivateKey
	funder  *ecdsa.PrivateKey
	account util.Address
	signer  types.Signer
}

func newPQFixture(t *testing.T) *pqFixture {
	t.Helper()
	return newPQFixtureWith(t, loadArtifact(t, "SlhDsaSha2_128sVerifier").Runtime)
}

// newPQFixtureWith is newPQFixture with verifierCode at the listed
// verifier's address, the entry's code hash made to match.
func newPQFixtureWith(t *testing.T, verifierCode []byte) *pqFixture {
	t.Helper()
	seed := katSeed(t)
	okm, err := SLHSeed(seed, MainnetChainID, Own, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	slh, err := NewSLHKey(okm)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(slh.Wipe)
	derive := func(p []uint32, err error) *ecdsa.PrivateKey {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		k, err := DeriveECDSA(seed, p)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	f := &pqFixture{
		t:      t,
		slh:    slh,
		leg:    derive(ECDSALegPath(MainnetChainID, Own, 0, 0)),
		gasKey: derive(GasKeyPath(MainnetChainID, Own, 0)),
	}
	f.funder, _ = crypto.ToECDSA(crypto.Keccak256([]byte("berlin funder")))
	f.entry = testEntry(t)
	f.entry.Factory, f.entry.Verifier = util.Address{0xfa, 0xc7}, util.Address{0x5e, 0x1f}
	f.entry.VerifierCodeHash = crypto.Keccak256Hash(verifierCode)
	f.c = berlintest.New(t, MainnetChainID, validation.GenesisAlloc{
		crypto.PubkeyToAddress(f.funder.PublicKey): {Balance: new(big.Int).Mul(big.NewInt(100), oneLAX)},
		crypto.PubkeyToAddress(f.gasKey.PublicKey): {Balance: new(big.Int).Div(oneLAX, big.NewInt(100))}, // the float
		f.entry.Factory:  {Balance: new(big.Int), Code: loadArtifact(t, "PQAccountFactory").Runtime},
		f.entry.Verifier: {Balance: new(big.Int), Code: verifierCode},
	})
	f.signer = types.LatestSignerForChainID(big.NewInt(int64(MainnetChainID)))
	if err := f.entry.CheckCode(func(a util.Address) ([]byte, error) { return f.state().GetCode(a), nil }); err != nil {
		t.Fatalf("the genesis contracts aren't the listed ones: %v", err)
	}
	f.account, err = f.entry.Predict(AccountKey(slh.Public()), f.legAddr(), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *pqFixture) legAddr() util.Address { return crypto.PubkeyToAddress(f.leg.PublicKey) }
func (f *pqFixture) gasAddr() util.Address { return crypto.PubkeyToAddress(f.gasKey.PublicKey) }

func (f *pqFixture) state() interface {
	GetCode(util.Address) []byte
	GetBalance(util.Address) *big.Int
	GetState(util.Address, util.Hash) util.Hash
	GetNonce(util.Address) uint64
} {
	f.t.Helper()
	st, err := f.c.BC.StateAt(f.c.Head().Root())
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

// tx signs a plain transaction from key, at its next nonce.
func (f *pqFixture) tx(key *ecdsa.PrivateKey, to util.Address, value *big.Int, gas uint64, data []byte) *types.Transaction {
	f.t.Helper()
	nonce := f.state().GetNonce(crypto.PubkeyToAddress(key.PublicKey))
	tx, err := types.SignTx(types.NewTransaction(nonce, to, value, gas, oneGwei, data), f.signer, key)
	if err != nil {
		f.t.Fatal(err)
	}
	return tx
}

// intent builds a Route A intent paying calls, priced and bounded as the
// wallet does (§11.3), and signs it with both legs.
func (f *pqFixture) intent(nonce uint64, deadline uint64, calls []Call) (*Intent, []byte) {
	f.t.Helper()
	in := &Intent{
		Calls: calls, Nonce: new(big.Int).SetUint64(nonce), Deadline: new(big.Int).SetUint64(deadline),
		CallsGas: big.NewInt(0), BaseGas: big.NewInt(0), MaxGasPrice: IntentMaxGasPrice(oneGwei, nil),
		MaxRefund: big.NewInt(0), RelayerFee: big.NewInt(0), RefundReceiver: f.gasAddr(),
	}
	callsGas := uint64(0)
	if len(calls) > 0 {
		callsGas = 100_000
	}
	in.CallsGas.SetUint64(callsGas)
	l, err := ExecuteCalldataLen(in, true)
	if err != nil {
		f.t.Fatal(err)
	}
	// The gas key submits and is paid: it is tx.origin, already warm
	in.BaseGas.SetUint64(BaseGas(l, PayeeOrigin))
	g, err := TotalGas(callsGas, f.entry.VerifyGasBound, in.BaseGas.Uint64(), 0, calls)
	if err != nil {
		f.t.Fatal(err)
	}
	if in.MaxRefund, err = MaxRefund(in.MaxGasPrice, g, feeCap); err != nil {
		f.t.Fatal(err)
	}
	if err := in.Validate(); err != nil {
		f.t.Fatal(err)
	}
	d := in.Digest(new(big.Int).SetUint64(MainnetChainID), f.account)
	pqSig, err := f.slh.Sign(d, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	ec, err := SignECDSA(f.leg, d)
	if err != nil {
		f.t.Fatal(err)
	}
	data, err := PackExecute(in, pqSig, ec)
	if err != nil {
		f.t.Fatal(err)
	}
	return in, data
}

// submit sends an execute through the gas key with gas limit G, as Route A
// does, in a block at time (0 for the next one's default).
func (f *pqFixture) submit(in *Intent, data []byte, time uint64) (*types.Receipt, error) {
	f.t.Helper()
	g, err := GasFromIntent(in)
	if err != nil {
		f.t.Fatal(err)
	}
	_, rs, err := f.c.Build(berlintest.Block{Time: time, Txs: []*types.Transaction{f.tx(f.gasKey, f.account, new(big.Int), g, data)}})
	if err != nil {
		return nil, err
	}
	return rs[0], nil
}

// executed reads the account's Executed event from a receipt.
func (f *pqFixture) executed(r *types.Receipt) (found, success bool) {
	ev := AccountABI.Events["Executed"]
	for _, l := range r.Logs {
		if l.Address == f.account && len(l.Topics) > 0 && l.Topics[0] == ev.ID {
			vals, err := ev.Inputs.NonIndexed().Unpack(l.Data)
			if err != nil {
				f.t.Fatal(err)
			}
			return true, vals[1].(bool)
		}
	}
	return false, false
}

// TestPQAccountOnBerlin deploys an account through the real factory and
// spends from it on mainnet's rules, with nothing but the wallet's code
// deciding keys, address, digest, signatures and gas (§25 item 5).
func TestPQAccountOnBerlin(t *testing.T) {
	if testing.Short() {
		t.Skip("signs several SLH-DSA intents")
	}
	f := newPQFixture(t)

	// First funding deploys it: deployAndFund at the predicted address
	data, err := PackFactory("deployAndFund", f.entry.Verifier, AccountKey(f.slh.Public()), f.legAddr(), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	_, rs := f.c.Mine(f.tx(f.funder, f.entry.Factory, oneLAX, 3_000_000, data))
	if rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("deployAndFund failed")
	}
	st := f.state()
	if !f.entry.IsAccountCode(st.GetCode(f.account)) {
		t.Fatal("no genuine account at the predicted address")
	}
	if st.GetBalance(f.account).Cmp(oneLAX) != 0 {
		t.Fatalf("account holds %s", st.GetBalance(f.account))
	}
	t.Logf("deployAndFund used %d gas", rs[0].GasUsed)

	// A payment, through the gas key (Route A)
	recipient := util.Address{0xbe, 0xef}
	tenth := new(big.Int).Div(oneLAX, big.NewInt(10))
	in, data := f.intent(0, f.c.Head().Time()+86_400, []Call{{Target: recipient, Value: tenth}})
	floatBefore := f.state().GetBalance(f.gasAddr())
	r, err := f.submit(in, data, 0)
	if err != nil {
		t.Fatal(err)
	}
	if found, ok := f.executed(r); r.Status != types.ReceiptStatusSuccessful || !found || !ok {
		t.Fatalf("execute: status %d, Executed found %v success %v", r.Status, found, ok)
	}
	g, _ := GasFromIntent(in)
	if r.GasUsed > g {
		t.Fatalf("used %d gas, above G = %d", r.GasUsed, g)
	}
	st = f.state()
	if st.GetBalance(recipient).Cmp(tenth) != 0 {
		t.Fatalf("recipient got %s", st.GetBalance(recipient))
	}
	// The refund covers what the gas key paid: the float stays level, and
	// gains at most the pre-London refund and the baseGas allowance
	floatAfter := st.GetBalance(f.gasAddr())
	if floatAfter.Cmp(floatBefore) < 0 {
		t.Fatalf("the float shrank: %s → %s", floatBefore, floatAfter)
	}
	spent := new(big.Int).Sub(oneLAX, st.GetBalance(f.account))
	spent.Sub(spent, tenth)
	if spent.Cmp(in.MaxRefund) > 0 {
		t.Fatalf("the account paid %s, above maxRefund %s", spent, in.MaxRefund)
	}
	t.Logf("one-call execute: G %d, used %d, payout %s wei", g, r.GasUsed, spent)

	// The same intent again: the nonce is used, it reverts
	if r, err := f.submit(in, data, 0); err != nil || r.Status != types.ReceiptStatusFailed {
		t.Fatalf("replay: %v, %v", r, err)
	}

	// Expiry (§15): a deadline the head's clock has passed can still be met
	// by a block backdated above the median time past
	f.c.MineEmpty(12)
	head := f.c.Head()
	mtp := MedianTimePast(f.c.Times(head, MTPWindow))
	deadline := head.Time() - 1000 // past by the head's clock...
	if deadline <= mtp {
		t.Fatal("bad setup: the deadline must be above the median time past")
	}
	late, lateData := f.intent(1, deadline, nil) // a cancel
	checkAt, _ := ExpiryCheckHeight(head.NumberU64(), 12)
	if IntentExpired(deadline, MedianTimePast(f.c.Times(f.c.BC.GetBlockByNumber(checkAt), MTPWindow))) {
		t.Fatal("declared expired while a block can still run it")
	}
	// ...and a block at mtp+1, earlier than the head, runs it
	r, err = f.submit(late, lateData, mtp+1)
	if err != nil {
		t.Fatalf("backdated block: %v", err)
	}
	if found, ok := f.executed(r); !found || !ok {
		t.Fatal("the intent didn't run in the backdated block, which the chain allows")
	}

	// Once the median time past, N deep, is past the deadline, no block can
	// run it again: the wallet's expiry is never wrong
	expiring, expData := f.intent(2, f.c.Head().Time()+600, nil)
	for {
		head, _ = f.c.Mine()
		at, ok := ExpiryCheckHeight(head.NumberU64(), 12)
		if ok && IntentExpired(expiring.Deadline.Uint64(), MedianTimePast(f.c.Times(f.c.BC.GetBlockByNumber(at), MTPWindow))) {
			break
		}
	}
	lowest := MedianTimePast(f.c.Times(f.c.Head(), MTPWindow)) + 1
	if lowest <= expiring.Deadline.Uint64() {
		t.Fatal("a block could still be timed within the deadline")
	}
	if r, err := f.submit(expiring, expData, lowest); err != nil || r.Status != types.ReceiptStatusFailed {
		t.Fatalf("expired intent at the earliest allowed time: %v, %v", r, err)
	}
}

// boundBurner is a verifier that costs what VERIFY_GAS_BOUND allows: verify
// burns `burn` gas, counted from its first GAS, then answers ERC-7913's
// magic value, whatever it is asked, and runs out of gas, never answering,
// when it was given too little; validKey accepts any key.
func boundBurner(burn uint64) []byte {
	return []byte{
		0x60, 0x00, 0x35, 0x60, 0xe0, 0x1c, // selector
		0x63, 0xd8, 0xe8, 0x01, 0x0e, 0x14, // == validKey(bytes)
		0x60, 0x2c, 0x57, // to 0x2c
		0x5a,             // start := gas
		0x5b,             // 0x10: loop
		0x5a, 0x81, 0x03, // burned := start - gas
		0x62, byte(burn >> 16), byte(burn >> 8), byte(burn), 0x11, // burn > burned
		0x60, 0x10, 0x57, // to the loop
		0x63, 0x02, 0x4a, 0xd3, 0x18, 0x60, 0xe0, 0x1b, 0x60, 0x00, 0x52, // mstore(0, magic << 224)
		0x60, 0x20, 0x60, 0x00, 0xf3, // return(0, 32)
		0x5b, 0x60, 0x01, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xf3, // 0x2c: return 1
	}
}

// TestGCoversTheVerifyBound runs execute against a verifier that needs all
// of VERIFY_GAS_BOUND forwarded (a real signature needs about 530k of it,
// the verifier's forced worst case 919,904): with the wallet's G it runs;
// with less, it reverts and leaves the nonce for the intent to run later.
// The account forwards gas() to verify, so G must leave the verifier its
// bound past the 1/64 the call keeps back.
func TestGCoversTheVerifyBound(t *testing.T) {
	if testing.Short() {
		t.Skip("signs SLH-DSA intents")
	}
	f := newPQFixtureWith(t, boundBurner(testEntry(t).VerifyGasBound-100))
	data, err := PackFactory("deployAndFund", f.entry.Verifier, AccountKey(f.slh.Public()), f.legAddr(), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	if _, rs := f.c.Mine(f.tx(f.funder, f.entry.Factory, oneLAX, 3_000_000, data)); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("deployAndFund failed")
	}
	nonceSlot := util.BigToHash(big.NewInt(3))
	in, data := f.intent(0, f.c.Head().Time()+86_400, []Call{{Target: util.Address{0xbe, 0xef}, Value: big.NewInt(1)}})
	g, err := GasFromIntent(in)
	if err != nil {
		t.Fatal(err)
	}

	// Short of G by enough that verify can't have its bound: reverts, and
	// the nonce stays
	for _, short := range []uint64{60_000, 150_000, 400_000} {
		_, rs, err := f.c.Build(berlintest.Block{Txs: []*types.Transaction{f.tx(f.gasKey, f.account, new(big.Int), g-short, data)}})
		if err != nil {
			t.Fatal(err)
		}
		if rs[0].Status != types.ReceiptStatusFailed {
			t.Fatalf("G - %d: execute succeeded", short)
		}
		if n := f.state().GetState(f.account, nonceSlot); n != (util.Hash{}) {
			t.Fatalf("G - %d: the nonce moved to %x", short, n)
		}
	}

	// G itself: runs, within G
	r, err := f.submit(in, data, 0)
	if err != nil {
		t.Fatal(err)
	}
	if found, ok := f.executed(r); r.Status != types.ReceiptStatusSuccessful || !found || !ok {
		t.Fatalf("execute at G = %d: status %d, Executed found %v success %v", g, r.Status, found, ok)
	}
	if r.GasUsed > g {
		t.Fatalf("used %d gas, above G = %d", r.GasUsed, g)
	}
	t.Logf("G %d, used %d with verify spending its bound (%d left unused)", g, r.GasUsed, g-r.GasUsed)
}
