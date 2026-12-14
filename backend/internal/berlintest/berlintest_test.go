// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package berlintest

import (
	"math/big"
	"strings"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
)

var (
	key, _  = crypto.ToECDSA(crypto.Keccak256([]byte("berlintest funder")))
	funder  = crypto.PubkeyToAddress(key.PublicKey)
	baseFee = util.Address{0xbf} // BASEFEE; STOP
	push0   = util.Address{0x50} // PUSH0; STOP
	lax     = new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
)

func newChain(t *testing.T) *Chain {
	return New(t, 2110, validation.GenesisAlloc{
		funder:  {Balance: new(big.Int).Mul(big.NewInt(100), lax)},
		baseFee: {Balance: new(big.Int), Code: []byte{0x48, 0x00}},
		push0:   {Balance: new(big.Int), Code: []byte{0x5f, 0x00}},
	})
}

func (c *Chain) call(t *testing.T, to util.Address, nonce uint64) *types.Receipt {
	t.Helper()
	tx, err := types.SignTx(types.NewTransaction(nonce, to, big.NewInt(0), 100_000, big.NewInt(1e9), nil),
		types.LatestSignerForChainID(c.BC.Config().ChainID), key)
	if err != nil {
		t.Fatal(err)
	}
	_, rs := c.Mine(tx)
	return rs[0]
}

// TestMainnetRules: no London, no base fee, no post-Berlin opcodes, the
// mainnet block gas limit and coinbase maturity.
func TestMainnetRules(t *testing.T) {
	c := newChain(t)
	cfg := c.BC.Config()
	if cfg.IsLondon(big.NewInt(1_000_000)) || !cfg.IsBerlin(big.NewInt(0)) {
		t.Fatal("not Berlin-only")
	}
	if cfg.XHash.CoinbaseMaturityBlocks != 100 {
		t.Fatalf("coinbase maturity %d", cfg.XHash.CoinbaseMaturityBlocks)
	}
	if r := c.call(t, baseFee, 0); r.Status != types.ReceiptStatusFailed {
		t.Fatal("BASEFEE ran")
	}
	if r := c.call(t, push0, 1); r.Status != types.ReceiptStatusFailed {
		t.Fatal("PUSH0 ran")
	}
	h := c.Head().Header()
	if h.BaseFee != nil || h.GasLimit != GasLimit {
		t.Fatalf("base fee %v, gas limit %d", h.BaseFee, h.GasLimit)
	}
}

// TestBackdatedTimestamps: a block's timestamp may go backwards as long as
// it stays above the median of the last 11, as on mainnet (§8.7); the
// median is pq.MedianTimePast's.
func TestBackdatedTimestamps(t *testing.T) {
	c := newChain(t)
	c.MineEmpty(12)
	head := c.Head()
	mtp := pq.MedianTimePast(c.Times(head, pq.MTPWindow))
	if mtp >= head.Time() {
		t.Fatalf("median %d not below the head's %d", mtp, head.Time())
	}
	// At the median: refused
	if _, _, err := c.Build(Block{Time: mtp}); err == nil || !strings.Contains(err.Error(), "timestamp older than parent") {
		t.Fatalf("a block at the median time past: %v, want the consensus rule's refusal", err)
	}
	// Just above it, though earlier than its parent: accepted
	back, _, err := c.Build(Block{Time: mtp + 1})
	if err != nil {
		t.Fatalf("a backdated block above the median: %v", err)
	}
	if back.Time() >= head.Time() {
		t.Fatal("the block isn't backdated")
	}
	// Forks build on any parent
	fork, _, err := c.Build(Block{Parent: head, Time: head.Time() + 1, Extra: []byte("fork")})
	if err != nil || fork.ParentHash() != head.Hash() {
		t.Fatalf("fork: %v", err)
	}
}
