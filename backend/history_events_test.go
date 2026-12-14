// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"math/big"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

var (
	evAccount = util.Address{0xac}
	evToken   = util.Address{0x70}
	evBob     = util.Address{0xb0}
	evGasKey  = util.Address{0x9a}
	chain2110 = big.NewInt(2110)
)

func addrTopic(a util.Address) util.Hash { return util.BytesToHash(a.Bytes()) }

func word(v int64) []byte { return util.LeftPadBytes(big.NewInt(v).Bytes(), 32) }

func transferLog(token, from, to util.Address, amount int64) *types.Log {
	return &types.Log{Address: token, Topics: []util.Hash{topicTransfer, addrTopic(from), addrTopic(to)}, Data: word(amount)}
}

func mustPack(t *testing.T, args abi.Arguments, vals ...any) []byte {
	t.Helper()
	b, err := args.Pack(vals...)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// executedLogs are the account's Executed and Refunded for an intent.
func executedLogs(t *testing.T, in *pq.Intent, success bool, failure []byte, fee int64) []*types.Log {
	t.Helper()
	d := in.Digest(chain2110, evAccount)
	return []*types.Log{
		{Address: evAccount, Topics: []util.Hash{evExecuted.ID, util.BigToHash(in.Nonce)},
			Data: mustPack(t, evExecuted.Inputs.NonIndexed(), d, success, failure)},
		{Address: evAccount, Topics: []util.Hash{evRefunded.ID, addrTopic(evGasKey)},
			Data: mustPack(t, evRefunded.Inputs.NonIndexed(), big.NewInt(fee), true)},
	}
}

func testIntent(nonce int64, calls ...pq.Call) *pq.Intent {
	return &pq.Intent{
		Calls: calls, Nonce: big.NewInt(nonce), Deadline: big.NewInt(1 << 40), CallsGas: big.NewInt(100_000),
		BaseGas: big.NewInt(50_000), MaxGasPrice: big.NewInt(1e9), MaxRefund: big.NewInt(1e15),
		RelayerFee: big.NewInt(0), RefundReceiver: evGasKey,
	}
}

func executeTx(t *testing.T, to util.Address, in *pq.Intent) *types.Transaction {
	t.Helper()
	data, err := pq.PackExecute(in, make([]byte, 16), make([]byte, 65))
	if err != nil {
		t.Fatal(err)
	}
	return types.NewTransaction(0, to, new(big.Int), 2_000_000, big.NewInt(1e9), data)
}

// TestHistoryPQEvents: a direct execute's calls are read from its input,
// its payout from the Refunded after it; a token transfer the token didn't
// make is flagged; a failed batch keeps its reason; an input that isn't
// this intent gives no calls.
func TestHistoryPQEvents(t *testing.T) {
	transfer := append(append(append([]byte{}, selTransfer...), util.LeftPadBytes(evBob.Bytes(), 32)...), word(50)...)
	refusedTo := util.Address{0xbb}
	refused := append(append(append([]byte{}, selTransfer...), util.LeftPadBytes(refusedTo.Bytes(), 32)...), word(9)...)
	in := testIntent(3,
		pq.Call{Target: evBob, Value: big.NewInt(7)},
		pq.Call{Target: evToken, Value: big.NewInt(0), Data: transfer},
		pq.Call{Target: evToken, Value: big.NewInt(0), Data: refused},
	)
	logs := append(executedLogs(t, in, true, nil, 1234), transferLog(evToken, evAccount, evBob, 50))
	sender := util.Address{0x5e}
	p := historyPQ(executeTx(t, evAccount, in), chain2110, sender, logs, evAccount)
	if p == nil || len(p.Executions) != 1 {
		t.Fatalf("%+v", p)
	}
	e := p.Executions[0]
	if !e.Direct || !e.Success || e.Nonce != 3 || e.FeeWei != "1234" || !e.FeePaid || util.HexToAddress(e.FeeTo) != evGasKey || util.HexToAddress(e.Submitter) != sender {
		t.Fatalf("%+v", e)
	}
	if len(e.Calls) != 3 || e.Calls[0].ValueWei != "7" || e.Calls[0].Data != "" || e.Calls[1].Refused || !e.Calls[2].Refused {
		t.Fatalf("calls: %+v", e.Calls)
	}
	// The token moved out of the account shows among its tokens
	toks := historyTokens(logs, evAccount)
	if len(toks) != 1 || toks[0].Amount != "50" || toks[0].Standard != "erc20" || util.HexToAddress(toks[0].To) != evBob {
		t.Fatalf("tokens: %+v", toks)
	}

	// A failed batch: its reason, and no transfer counted as refused
	reason, _ := abi.NewMethod("Error", "Error", abi.Function, "", false, false, abi.Arguments{{Type: mustABIType("string")}}, nil).Inputs.Pack("no")
	failData := append([]byte{0x08, 0xc3, 0x79, 0xa0}, reason...)
	p = historyPQ(executeTx(t, evAccount, in), chain2110, sender, executedLogs(t, in, false, failData, 99), evAccount)
	if e := p.Executions[0]; e.Success || e.Failure != "no" || e.Calls[2].Refused {
		t.Fatalf("failed batch: %+v", e)
	}

	// Another intent's input (a different nonce), or a call that isn't to
	// the account: the event alone, calls unknown
	other := testIntent(4)
	for _, tx := range []*types.Transaction{executeTx(t, evAccount, other), executeTx(t, util.Address{0x99}, in)} {
		p = historyPQ(tx, chain2110, sender, executedLogs(t, in, true, nil, 1), evAccount)
		if e := p.Executions[0]; e.Direct || e.Known || len(e.Calls) != 0 {
			t.Fatalf("not this intent's input, read as %+v", e)
		}
	}

	// Received, and nothing for another address's events
	recv := &types.Log{Address: evAccount, Topics: []util.Hash{evReceived.ID, addrTopic(evBob)}, Data: word(77)}
	p = historyPQ(types.NewTransaction(0, evAccount, big.NewInt(77), 60_000, big.NewInt(1), nil), chain2110, evBob, []*types.Log{recv}, evAccount)
	if p == nil || len(p.Received) != 1 || p.Received[0].ValueWei != "77" || util.HexToAddress(p.Received[0].From) != evBob {
		t.Fatalf("received: %+v", p)
	}
	if historyPQ(types.NewTransaction(0, evAccount, big.NewInt(77), 60_000, big.NewInt(1), nil), chain2110, evBob, []*types.Log{recv}, evBob) != nil {
		t.Fatal("another address's events read as its own")
	}
}

// TestHistoryTokenStandards: ERC-721 and ERC-1155 transfers, batches
// split per token id; mints and burns have no party at the zero address.
func TestHistoryTokenStandards(t *testing.T) {
	op := util.Address{0x0e}
	nft := &types.Log{Address: evToken, Topics: []util.Hash{topicTransfer, addrTopic(evBob), addrTopic(evAccount), util.BigToHash(big.NewInt(42))}}
	single := &types.Log{Address: evToken, Topics: []util.Hash{topicTransferSingle, addrTopic(op), addrTopic(evAccount), addrTopic(evBob)},
		Data: mustPack(t, uint256Pair, big.NewInt(5), big.NewInt(3))}
	batch := &types.Log{Address: evToken, Topics: []util.Hash{topicTransferBatch, addrTopic(op), addrTopic(util.Address{}), addrTopic(evAccount)},
		Data: mustPack(t, uint256Arrs, []*big.Int{big.NewInt(1), big.NewInt(2)}, []*big.Int{big.NewInt(10), big.NewInt(20)})}
	bad := &types.Log{Address: evToken, Topics: []util.Hash{topicTransfer, addrTopic(evBob), addrTopic(evAccount)}, Data: []byte{1}}
	toks := historyTokens([]*types.Log{nft, single, batch, bad}, evAccount)
	if len(toks) != 4 {
		t.Fatalf("%d transfers: %+v", len(toks), toks)
	}
	if toks[0].Standard != "erc721" || toks[0].TokenID != "42" || toks[0].Amount != "1" {
		t.Errorf("erc721: %+v", toks[0])
	}
	if toks[1].Standard != "erc1155" || toks[1].TokenID != "5" || toks[1].Amount != "3" || util.HexToAddress(toks[1].From) != evAccount {
		t.Errorf("erc1155 single: %+v", toks[1])
	}
	if toks[2].TokenID != "1" || toks[2].Amount != "10" || toks[3].TokenID != "2" || toks[3].Amount != "20" {
		t.Errorf("erc1155 batch: %+v %+v", toks[2], toks[3])
	}
	// The index: the mint's zero address has no entry
	block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(1), Coinbase: util.Address{0xcb}}).WithBody([]*types.Transaction{types.NewTransaction(0, evToken, new(big.Int), 1, big.NewInt(1), nil)})
	entries := blockEntries(block, types.LatestSignerForChainID(chain2110), types.Receipts{{Status: 1, Logs: []*types.Log{batch, single}}})
	for _, e := range entries {
		if e.addr == (util.Address{}) {
			t.Fatal("an entry for the zero address")
		}
		if e.addr == evAccount && e.roles&(roleTokenIn|roleTokenOut) != roleTokenIn|roleTokenOut {
			t.Errorf("the account's roles: %08b", e.roles)
		}
		if e.addr == evToken && e.roles&roleEmitter == 0 {
			t.Errorf("the token's roles: %08b", e.roles)
		}
	}
}

// TestTokenSymbol: what a token says of itself is kept short and plain.
func TestTokenSymbol(t *testing.T) {
	str := mustPack(t, stringRet, "USD‮T<script>verylongsymbolname")
	if got := tokenSymbol(str); got != "USDTscriptve" {
		t.Errorf("string: %q", got)
	}
	var b32 [32]byte
	copy(b32[:], "MKR")
	if got := tokenSymbol(b32[:]); got != "MKR" {
		t.Errorf("bytes32: %q", got)
	}
	if got := tokenSymbol([]byte{1, 2}); got != "" {
		t.Errorf("garbage: %q", got)
	}
}
