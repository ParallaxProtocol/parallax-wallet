// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
)

// newCheckFixture puts the listed contracts on a node's Berlin chain and
// derives an account's keys by the wallet's derivation.
func newCheckFixture(t *testing.T) (*berlintest.Node, Caller, Deployment, AccountKeys, util.Address) {
	t.Helper()
	entry := testEntry(t)
	entry.Factory, entry.Verifier = util.Address{0xfa, 0xc7}, util.Address{0x5e, 0x1f}
	funder, _ := crypto.ToECDSA(crypto.Keccak256([]byte("check funder")))
	n := berlintest.StartNode(t, MainnetChainID, validation.GenesisAlloc{
		crypto.PubkeyToAddress(funder.PublicKey): {Balance: new(big.Int).Mul(big.NewInt(100), oneLAX)},
		entry.Factory:                            {Balance: new(big.Int), Code: loadArtifact(t, "PQAccountFactory").Runtime},
		entry.Verifier:                           {Balance: new(big.Int), Code: loadArtifact(t, "SlhDsaSha2_128sVerifier").Runtime},
	})
	seed := katSeed(t)
	okm, _ := SLHSeed(seed, MainnetChainID, Own, 0, 0)
	slh, err := NewSLHKey(okm)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(slh.Wipe)
	lp, _ := ECDSALegPath(MainnetChainID, Own, 0, 0)
	leg, _ := DeriveECDSA(seed, lp)
	gp, _ := GasKeyPath(MainnetChainID, Own, 0)
	gk, _ := DeriveECDSA(seed, gp)
	return n, RPCCaller{C: n.RPC}, entry, AccountKeys{SLH: slh, Leg: leg}, crypto.PubkeyToAddress(gk.PublicKey)
}

var chain2110 = big.NewInt(int64(MainnetChainID))

func TestHarnessArtifactPinned(t *testing.T) {
	if !bytes.Equal(HarnessCode, loadArtifact(t, "DryRunHarness").Runtime) {
		t.Fatal("the embedded dry-run harness differs from the pinned contracts")
	}
}

// TestChecksBeforeAndAfterDeployment: the liveness check, the dry run
// through the real factory, and the check of the deployed account all
// pass for good keys, leave nothing on chain, and can't be replayed for
// real (§16.2, §25 item 5).
func TestChecksBeforeAndAfterDeployment(t *testing.T) {
	if testing.Short() {
		t.Skip("signs 36 SLH-DSA digests")
	}
	n, c, entry, keys, gasKey := newCheckFixture(t)
	ctx := context.Background()
	now := time.Unix(int64(n.Head().Time()), 0)

	if err := LivenessCheck(ctx, c, &entry, keys, LivenessChecks); err != nil {
		t.Fatal(err)
	}
	if err := PreDeployDryRun(ctx, c, &entry, keys, chain2110, big.NewInt(0), gasKey, oneGwei, now); err != nil {
		t.Fatal(err)
	}
	account, _ := entry.Predict(keys.PQKey(), keys.LegAddress(), big.NewInt(0))
	st, _ := n.BC.StateAt(n.Head().Root())
	if len(st.GetCode(account)) != 0 {
		t.Fatal("the dry run left the account on chain")
	}

	// Deployed for real, the same checks pass against it
	funder, _ := crypto.ToECDSA(crypto.Keccak256([]byte("check funder")))
	data, _ := PackFactory("deployAndFund", entry.Verifier, keys.PQKey(), keys.LegAddress(), big.NewInt(0))
	tx, _ := types.SignTx(types.NewTransaction(0, entry.Factory, new(big.Int).Div(oneLAX, big.NewInt(100)), 3_000_000, oneGwei, data), types.LatestSignerForChainID(chain2110), funder)
	if _, rs := n.Mine(tx); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("deployAndFund failed")
	}
	if err := PostDeployCheck(ctx, c, account, keys, chain2110, gasKey, oneGwei, now); err != nil {
		t.Fatal(err)
	}
	// Its intents, at nonce 2^255, can never run on the real account
	in := dryRunIntents(PostDeployNonce, gasKey, now.Add(time.Hour), IntentMaxGasPrice(oneGwei, nil))[0]
	pqSig, ec, err := keys.SignIntent(in, chain2110, account)
	if err != nil {
		t.Fatal(err)
	}
	exec, _ := PackExecute(in, pqSig, ec)
	if _, err := c.Call(ctx, CallMsg{From: dryRunFrom, To: account, Data: exec, Gas: 30_000_000}, nil); err == nil {
		t.Fatal("a post-deployment check's intent ran on the real account")
	} else if got := revertDetail(err); got != "BadNonce" {
		t.Fatalf("reverted with %q, want BadNonce", got)
	}
}

// TestChecksCatch: each mistake that would lock an account for good is
// caught before any funds go in (§16.2, §25 item 5).
func TestChecksCatch(t *testing.T) {
	if testing.Short() {
		t.Skip("signs SLH-DSA digests")
	}
	n, c, entry, keys, gasKey := newCheckFixture(t)
	ctx := context.Background()
	now := time.Unix(int64(n.Head().Time()), 0)
	pre := func(e Deployment, k AccountKeys, chainID *big.Int) error {
		return PreDeployDryRun(ctx, c, &e, k, chainID, big.NewInt(0), gasKey, oneGwei, now)
	}

	t.Run("wrong verifier", func(t *testing.T) {
		for _, v := range []util.Address{entry.Factory, {0x99}} {
			e := entry
			e.Verifier = v
			if err := LivenessCheck(ctx, c, &e, keys, 2); !errors.Is(err, ErrLiveness) {
				t.Errorf("verifier %s: %v", v.Hex(), err)
			}
		}
	})
	t.Run("corrupted key", func(t *testing.T) {
		bad := &SLHKey{priv: bytes.Clone(keys.SLH.priv), pub: bytes.Clone(keys.SLH.pub)}
		bad.pub[20] ^= 1 // the public key no longer matches the private one
		k := AccountKeys{SLH: bad, Leg: keys.Leg}
		if err := LivenessCheck(ctx, c, &entry, k, 2); !errors.Is(err, ErrSigningFault) && !errors.Is(err, ErrLiveness) {
			t.Fatalf("liveness: %v", err)
		}
		faultLatched.Store(false)
	})
	t.Run("wrong chain", func(t *testing.T) {
		if err := pre(entry, keys, big.NewInt(int64(TestnetChainID))); !errors.Is(err, ErrDryRun) {
			t.Fatalf("intents for 2111 on 2110: %v", err)
		}
	})
	t.Run("broken digest", func(t *testing.T) {
		saved := digestFn
		defer func() { digestFn = saved }()
		digestFn = func(in *Intent, chainID *big.Int, account util.Address) [32]byte {
			d := saved(in, chainID, account)
			d[0] ^= 1
			return d
		}
		if err := pre(entry, keys, chain2110); !errors.Is(err, ErrDryRun) {
			t.Fatalf("broken digest: %v", err)
		}
	})
	t.Run("wrong domain", func(t *testing.T) {
		saved := digestFn
		defer func() { digestFn = saved }()
		digestFn = func(in *Intent, chainID *big.Int, _ util.Address) [32]byte {
			return saved(in, chainID, util.Address{0x0d})
		}
		if err := pre(entry, keys, chain2110); !errors.Is(err, ErrDryRun) {
			t.Fatalf("wrong domain: %v", err)
		}
	})
	t.Run("predict differs from the factory", func(t *testing.T) {
		e := entry
		e.AccountCreationCode = append(bytes.Clone(entry.AccountCreationCode), 0)
		if err := pre(e, keys, chain2110); !errors.Is(err, ErrDryRun) {
			t.Fatalf("wrong creation code: %v", err)
		}
	})
	t.Run("post-deployment on no account", func(t *testing.T) {
		if err := PostDeployCheck(ctx, c, util.Address{0x77}, keys, chain2110, gasKey, oneGwei, now); !errors.Is(err, ErrDryRun) {
			t.Fatalf("no account: %v", err)
		}
	})
}

// TestRPCCallerOmitsUnset: an override sends only what's set, so a
// stateDiff on a real account leaves its code alone.
func TestRPCCallerOmitsUnset(t *testing.T) {
	_, c, entry, _, _ := newCheckFixture(t)
	ctx := context.Background()
	data, _ := VerifierABI.Pack("validKey", AccountKey(make([]byte, SLHPublicKeyLen)))
	ret, err := c.Call(ctx, CallMsg{To: entry.Verifier, Data: data}, map[util.Address]Override{
		entry.Verifier: {StateDiff: map[util.Hash]util.Hash{{1}: {2}}},
	})
	if err != nil || new(big.Int).SetBytes(ret).Int64() != 1 {
		t.Fatalf("validKey with a stateDiff override = %x, %v: the code was wiped", ret, err)
	}
	ret, err = c.Call(ctx, CallMsg{To: entry.Verifier, Data: data}, map[util.Address]Override{
		entry.Verifier: {Code: []byte{0x00}},
	})
	if err != nil || len(ret) != 0 {
		t.Fatalf("a code override wasn't applied: %x, %v", ret, err)
	}
}
