// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

// Package berlintest is a chain with mainnet's rules for tests: Berlin,
// London never activated, so no base fee, pre-London gas refunds and no
// BASEFEE or PUSH0; XHash with mainnet's coinbase maturity; mainnet's
// 600M block gas limit (docs/virtual-sphincsplus-spec.md §25 item 3). The wallet's own
// development chain runs London and Clique, whose refund, tx.gasprice and
// opcode rules differ, so every quantum-safe account test that touches gas
// or payouts runs here.
//
// Blocks are built one at a time on the chain itself, so the consensus
// rules see the real chain, and each block's timestamp can be set, to go
// backwards as Parallax allows (above the median time past, §15).
//
// It is imported by tests only.
package berlintest

import (
	"fmt"
	"math/big"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/kernel"
	"github.com/ParallaxProtocol/parallax/v2/kernel/chainparams"
	"github.com/ParallaxProtocol/parallax/v2/kernel/xhash"
	"github.com/ParallaxProtocol/parallax/v2/node"
	fullnode "github.com/ParallaxProtocol/parallax/v2/node/fullnode"
	"github.com/ParallaxProtocol/parallax/v2/node/nodeconfig"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc"
	"github.com/ParallaxProtocol/parallax/v2/script"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
	"github.com/ParallaxProtocol/parallax/v2/validation/rawdb"
	"github.com/ParallaxProtocol/parallax/v2/validation/trie"
)

// GasLimit is mainnet's block gas limit.
const GasLimit = 600_000_000

// BlockTime is the default gap between blocks' timestamps.
const BlockTime = 600

// Config is mainnet's chain configuration on chainID: Berlin, no London.
func Config(chainID uint64) *chainparams.ChainConfig {
	c := *chainparams.MainnetChainConfig
	c.ChainID = new(big.Int).SetUint64(chainID)
	c.EIP150Hash = util.Hash{}
	x := *c.XHash
	// Difficulty by the Nakamoto retarget from the start: ASERT's anchor
	// is mainnet's history, which a test chain doesn't have
	x.AsertActivationHeight = 0
	c.XHash = &x
	return &c
}

// Genesis is a Berlin genesis on chainID holding alloc.
func Genesis(chainID uint64, alloc validation.GenesisAlloc) *validation.Genesis {
	return &validation.Genesis{
		Config:     Config(chainID),
		Alloc:      alloc,
		GasLimit:   GasLimit,
		Difficulty: big.NewInt(1),
		Timestamp:  1_000_000,
	}
}

// Chain is a Berlin chain and its block builder.
type Chain struct {
	t       testing.TB
	Genesis *validation.Genesis
	BC      *validation.BlockChain
	Engine  kernel.Engine
}

// New starts an in-memory Berlin chain on chainID holding alloc, with
// proof of work faked.
func New(t testing.TB, chainID uint64, alloc validation.GenesisAlloc) *Chain {
	t.Helper()
	g := Genesis(chainID, alloc)
	db := rawdb.NewMemoryDatabase()
	g.MustCommit(db)
	engine := xhash.NewFaker()
	bc, err := validation.NewBlockChain(db, nil, g.Config, engine, script.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bc.Stop)
	return &Chain{t: t, Genesis: g, BC: bc, Engine: engine}
}

// Wrap builds blocks for bc, a node's chain started from genesis (Genesis)
// with faked proof of work.
func Wrap(t testing.TB, bc *validation.BlockChain, genesis *validation.Genesis) *Chain {
	return &Chain{t: t, Genesis: genesis, BC: bc, Engine: xhash.NewFaker()}
}

// Block is what to build: its parent (the head when nil), its timestamp
// (the parent's plus BlockTime when 0), its coinbase and transactions.
type Block struct {
	Parent   *types.Block
	Time     uint64
	Coinbase util.Address
	Txs      []*types.Transaction
	Extra    []byte
}

// Head is the chain's current block.
func (c *Chain) Head() *types.Block { return c.BC.CurrentBlock() }

// Mine builds and inserts a block on the head with txs, failing the test
// if any transaction can't be included or the chain refuses the block.
func (c *Chain) Mine(txs ...*types.Transaction) (*types.Block, types.Receipts) {
	c.t.Helper()
	b, r, err := c.Build(Block{Txs: txs})
	if err != nil {
		c.t.Fatal(err)
	}
	return b, r
}

// MineEmpty adds n empty blocks to the head.
func (c *Chain) MineEmpty(n int) *types.Block {
	c.t.Helper()
	for range n {
		c.Mine()
	}
	return c.Head()
}

// Build builds the block spec describes and inserts it; its error is the
// chain's refusal, for tests of what consensus rejects.
func (c *Chain) Build(spec Block) (*types.Block, types.Receipts, error) {
	parent := spec.Parent
	if parent == nil {
		parent = c.Head()
	}
	statedb, err := c.BC.StateAt(parent.Root())
	if err != nil {
		return nil, nil, err
	}
	time := spec.Time
	if time == 0 {
		time = parent.Time() + BlockTime
	}
	epoch := parent.EpochStartTime()
	if parent.NumberU64() == 0 {
		epoch = time
	} else if x := c.BC.Config().XHash; x != nil && parent.NumberU64()%x.RetargetIntervalBlocks == 0 {
		epoch = parent.Time()
	}
	header := &types.Header{
		ParentHash:     parent.Hash(),
		Coinbase:       spec.Coinbase,
		Difficulty:     c.Engine.CalcDifficulty(c.BC, time, parent.Header()),
		GasLimit:       parent.GasLimit(),
		Number:         new(big.Int).Add(parent.Number(), big.NewInt(1)),
		Time:           time,
		EpochStartTime: epoch,
		Extra:          spec.Extra,
	}
	gp := new(validation.GasPool).AddGas(header.GasLimit)
	var receipts types.Receipts
	for i, tx := range spec.Txs {
		statedb.Prepare(tx.Hash(), i)
		r, err := validation.ApplyTransaction(c.BC.Config(), c.BC, &header.Coinbase, gp, statedb, header, tx, &header.GasUsed, script.Config{})
		if err != nil {
			return nil, nil, fmt.Errorf("berlintest: transaction %d: %w", i, err)
		}
		receipts = append(receipts, r)
	}
	block, err := c.Engine.FinalizeAndAssemble(c.BC, header, statedb, spec.Txs, nil, receipts, trie.NewStackTrie(nil))
	if err != nil {
		return nil, nil, err
	}
	if _, err := c.BC.InsertChain(types.Blocks{block}); err != nil {
		return nil, nil, err
	}
	return block, receipts, nil
}

// Times are the timestamps of up to n blocks ending at block, newest
// first: what the median time past is taken over.
func (c *Chain) Times(block *types.Block, n int) []uint64 {
	var out []uint64
	for h := block.Header(); h != nil && len(out) < n; {
		out = append(out, h.Time)
		if h.Number.Sign() == 0 {
			break
		}
		h = c.BC.GetHeader(h.ParentHash, h.Number.Uint64()-1)
	}
	return out
}

// Node is a full node running the Berlin chain in-process, for what goes
// through the node's RPC (eth_call with state overrides, eth_estimateGas):
// its blocks are built with Chain, which wraps its blockchain.
type Node struct {
	Stack *node.Node
	Prl   *fullnode.Parallax
	RPC   *rpc.Client
	*Chain
}

// StartNode starts a private node (no peers, no discovery, any port) on
// a Berlin genesis on chainID holding alloc, with proof of work faked.
func StartNode(t testing.TB, chainID uint64, alloc validation.GenesisAlloc) *Node {
	t.Helper()
	g := Genesis(chainID, alloc)
	p2p := node.DefaultConfig.P2P
	p2p.ListenAddr = "127.0.0.1:0"
	p2p.NoDiscovery = true
	p2p.DNSSeeds = nil
	p2p.MaxPeers = 0
	p2p.NAT = nil // no port mapping or external-IP lookup from a test
	stack, err := node.New(&node.Config{DataDir: t.TempDir(), P2P: p2p})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stack.Close() })
	cfg := nodeconfig.Defaults
	cfg.Genesis = g
	cfg.NetworkId = chainID
	cfg.XHash.PowMode = xhash.ModeFake
	// The wallet's node and the reference relayer raise the fee cap (§3)
	cfg.RPCTxFeeCap = 5
	prl, err := fullnode.New(stack, &cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := stack.Start(); err != nil {
		t.Fatal(err)
	}
	c, err := stack.Attach()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return &Node{Stack: stack, Prl: prl, RPC: c, Chain: Wrap(t, prl.BlockChain(), g)}
}
