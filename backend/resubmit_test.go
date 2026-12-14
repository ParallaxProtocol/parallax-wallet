// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"encoding/hex"
	"fmt"
	"math/big"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/kernel/xhash"
	protocol "github.com/ParallaxProtocol/parallax/v2/node/fullnode"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
	"github.com/ParallaxProtocol/parallax/v2/validation/rawdb"
)

// mineOn makes n blocks on parent in prl's chain, the first holding txs,
// extra telling a fork apart, and inserts them.
func mineOn(t *testing.T, prl *protocol.Parallax, genesis *validation.Genesis, parent *types.Block, n int, txs []*types.Transaction, extra string) *types.Block {
	t.Helper()
	bc := prl.BlockChain()
	gendb := rawdb.NewMemoryDatabase()
	genesis.MustCommit(gendb)
	var prefix []*types.Block
	for num := uint64(1); num <= parent.NumberU64(); num++ {
		prefix = append(prefix, bc.GetBlockByHash(rawdb.ReadCanonicalHash(prl.ChainDb(), num)))
	}
	// The parent may be off the canonical chain: walk back from it instead
	if parent.NumberU64() > 0 && prefix[len(prefix)-1].Hash() != parent.Hash() {
		prefix = prefix[:0]
		for b := parent; b.NumberU64() > 0; b = bc.GetBlockByHash(b.ParentHash()) {
			prefix = append([]*types.Block{b}, prefix...)
		}
	}
	blocks, _ := validation.GenerateChain(genesis.Config, bc.Genesis(), xhash.NewFaker(), gendb, len(prefix)+n, func(i int, g *validation.BlockGen) {
		if i < len(prefix) {
			old := prefix[i]
			g.SetCoinbase(old.Coinbase())
			g.SetExtra(old.Extra())
			for _, tx := range old.Transactions() {
				g.AddTx(tx)
			}
			return
		}
		g.SetExtra([]byte(fmt.Sprintf("%s %d", extra, i)))
		if i == len(prefix) {
			for _, tx := range txs {
				g.AddTx(tx)
			}
		}
	})
	blocks = blocks[len(prefix):]
	if _, err := bc.InsertChain(blocks); err != nil {
		t.Fatalf("insert: %v", err)
	}
	return blocks[len(blocks)-1]
}

func keptHashes(t *testing.T, w *Wallet) map[string]bool {
	t.Helper()
	var list []pendingSend
	if _, err := w.ReadSealed(w.pendingPath(), sealedPending, &list); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, p := range list {
		out[p.Hash] = true
	}
	return out
}

// TestResubmitKeepsUntilFinal: a send stays kept while its block is less
// than 12 deep, so a shallow reorg that takes it away finds it again and
// it goes back out (B3); once final, it's forgotten.
func TestResubmitKeepsUntilFinal(t *testing.T) {
	w, _ := newTestWallet(t)
	priv, _ := crypto.GenerateKey()
	from := crypto.PubkeyToAddress(priv.PublicKey)
	acc, err := w.ImportPrivateKey("", hex.EncodeToString(crypto.FromECDSA(priv)), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	lax := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	prl, genesis := startTestNode(t, w, validation.GenesisAlloc{from: {Balance: lax}})
	to := util.HexToAddress("0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed")
	q, err := w.Quote(acc.Address, to.Hex(), "1000", "")
	if err != nil {
		t.Fatal(err)
	}
	sent, err := w.Send(SendRequest{From: q.From, To: q.To, ValueWei: q.ValueWei, GasPriceWei: q.GasPriceWei, GasLimit: q.GasLimit, Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	tx := prl.TxPool().Get(util.HexToHash(sent.Hash))
	if tx == nil {
		t.Fatal("not in the pool")
	}
	gen := prl.BlockChain().Genesis()

	// Mined, one deep: kept
	mineOn(t, prl, genesis, gen, 1, []*types.Transaction{tx}, "a")
	w.Resubmit()
	if !keptHashes(t, w)[sent.Hash] {
		t.Fatal("forgotten one block deep")
	}

	// A longer fork without it takes its block away: still kept, and back
	// in the pool
	fork := mineOn(t, prl, genesis, gen, 2, nil, "b")
	if prl.BlockChain().CurrentBlock().Hash() != fork.Hash() {
		t.Fatal("the fork isn't canonical")
	}
	w.Resubmit()
	if !keptHashes(t, w)[sent.Hash] {
		t.Fatal("forgotten after the reorg took it away")
	}
	if prl.TxPool().Get(util.HexToHash(sent.Hash)) == nil {
		t.Fatal("not back in the pool after the reorg")
	}

	// Mined again on the fork, 11 deep: kept; 12 deep: forgotten
	head := mineOn(t, prl, genesis, fork, 11, []*types.Transaction{tx}, "c")
	w.Resubmit()
	if !keptHashes(t, w)[sent.Hash] {
		t.Fatal("forgotten 11 deep")
	}
	mineOn(t, prl, genesis, head, 1, nil, "d")
	w.Resubmit()
	if keptHashes(t, w)[sent.Hash] {
		t.Fatal("still kept 12 deep")
	}
}
