// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"maps"
	"math/big"
	"reflect"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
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
	entries := blockEntries(block, types.LatestSignerForChainID(chain2110), types.Receipts{{Status: 1, Logs: []*types.Log{batch, single}}}, nil)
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

// TestScreenTokens: what a token says it moved is the account's to see
// only as far as it can trust it: nothing moved is dropped; a transfer out
// of the account in a transaction it didn't make, of a token it never
// used, is dropped (address poisoning); one in, from such a token, is
// marked unverified (M9).
func TestScreenTokens(t *testing.T) {
	lookalike := util.Address{0xb0, 0x01}
	usedToken := util.Address{0x75}
	tok := func(token, from, to util.Address, amount string) HistoryToken {
		return HistoryToken{Token: token.Hex(), Standard: "erc20", From: from.Hex(), To: to.Hex(), Amount: amount}
	}
	all := func() []HistoryToken {
		return []HistoryToken{
			tok(evToken, evAccount, lookalike, "0"), // a zero-value poisoning
			tok(evToken, evAccount, lookalike, "5"), // a fake outflow
			tok(evToken, evBob, evAccount, "5000"),  // a fake (or an unasked) inflow
			tok(usedToken, evAccount, evBob, "7"),   // a token it used: an approved spender's
			tok(usedToken, evBob, evAccount, "8"),   // and in
		}
	}
	used := func(token util.Address) bool { return token == usedToken }

	got := screenTokens(all(), evAccount, false, used)
	if len(got) != 3 {
		t.Fatalf("someone else's transaction: %+v", got)
	}
	if util.HexToAddress(got[0].From) != evBob || !got[0].Unverified {
		t.Errorf("an unknown token's inflow: %+v", got[0])
	}
	if got[1].Unverified || got[2].Unverified {
		t.Errorf("a used token's transfers marked unverified: %+v", got[1:])
	}
	// The account's own transaction: all it moved is its own doing, but
	// nothing moved is still nothing
	got = screenTokens(all(), evAccount, true, nil)
	if len(got) != 4 {
		t.Fatalf("its own transaction: %+v", got)
	}
	for _, tk := range got {
		if tk.Unverified || tk.Amount == "0" {
			t.Errorf("%+v", tk)
		}
	}
	if screenTokens([]HistoryToken{tok(evToken, evAccount, lookalike, "0")}, evAccount, true, nil) != nil {
		t.Error("an item with only a zero-value transfer keeps a token list")
	}
}

// TestLAXLookalike: a token can't pass itself off as LAX, in any letters.
func TestLAXLookalike(t *testing.T) {
	for _, s := range []string{"LAX", "lax", "L.A.X", "L A X", "Lax", "1AX", "IAX", "L4X", "ＬＡＸ", "LΑX", "LАХ", "L​AX", "‮LAX", "$LAX", "ⅬΑⅩ"} {
		if !laxLookalike(s) {
			t.Errorf("%q passes for not LAX", s)
		}
	}
	for _, s := range []string{"WLAX", "LAXY", "USDT", "LAKX", "", "PLAX", "XAL"} {
		if laxLookalike(s) {
			t.Errorf("%q taken for LAX", s)
		}
	}
	// What is shown of a symbol is plain ASCII
	if got := tokenSymbol(mustPack(t, stringRet, "LΑX")); got != "LX" {
		t.Errorf("a Greek alpha kept: %q", got)
	}

	// What reads as LAX once kept to ASCII, as the app shows it, is named
	// by its address alone too (N3); what doesn't keeps its symbol
	for _, tc := range []struct {
		symbol  string
		suspect bool
		shown   string
	}{
		{"LAXж", true, ""}, {"LAXé", true, ""}, {"ЖLAX", true, ""}, {"LAX٣", true, ""}, {"LAX$", true, ""},
		{"LAX", true, ""}, {"ＬＡＸ", true, ""},
		{"USDT", false, "USDT"}, {"WLAX", false, "WLAX"}, {"LAXж1", false, "LAX1"},
	} {
		token := util.Address{0x70, 0x11}
		m := readTokenMeta(symbolCaller(mustPack(t, stringRet, tc.symbol)), token)
		w := &Wallet{}
		w.tokens.m = map[util.Address]tokenMeta{token: m}
		toks := []HistoryToken{{Token: token.Hex(), Standard: "erc20", Amount: "5"}}
		w.nameTokens(toks)
		if got := toks[0]; got.SuspectSymbol != tc.suspect || got.Unverified != tc.suspect || got.Symbol != tc.shown {
			t.Errorf("%q named %+v", tc.symbol, got)
		}
	}
}

// symbolCaller is a token that answers symbol() with ret, and nothing
// else.
type symbolCaller []byte

func (s symbolCaller) Call(_ context.Context, msg pq.CallMsg, _ map[util.Address]pq.Override) ([]byte, error) {
	if bytes.Equal(msg.Data, selSymbol) {
		return s, nil
	}
	return nil, errors.New("reverted")
}

// TestMarkRefused: an ERC-721's transferFrom made, matched by its token
// id; a fee-on-transfer token's transfer of less made; one with no
// Transfer at all refused; and nothing refused in a batch that failed
// (L17).
func TestMarkRefused(t *testing.T) {
	nft, feeToken := util.Address{0x72}, util.Address{0x73}
	transferFrom := func(from, to util.Address, v int64) string {
		d := append(append([]byte{}, selTransferFrom...), util.LeftPadBytes(from.Bytes(), 32)...)
		d = append(d, util.LeftPadBytes(to.Bytes(), 32)...)
		return hexutil.Encode(append(d, word(v)...))
	}
	transfer := func(to util.Address, v int64) string {
		d := append(append([]byte{}, selTransfer...), util.LeftPadBytes(to.Bytes(), 32)...)
		return hexutil.Encode(append(d, word(v)...))
	}
	nftLog := &types.Log{Address: nft, Topics: []util.Hash{topicTransfer, addrTopic(evAccount), addrTopic(evBob), util.BigToHash(big.NewInt(42))}}
	logs := []*types.Log{nftLog, transferLog(feeToken, evAccount, evBob, 98), transferLog(feeToken, evAccount, util.Address{0xfe}, 2)}
	e := HistoryExecution{Success: true, Calls: []HistoryCall{
		{To: nft.Hex(), Data: transferFrom(evAccount, evBob, 42)},
		{To: nft.Hex(), Data: transferFrom(evAccount, evBob, 43)},
		{To: feeToken.Hex(), Data: transfer(evBob, 100)},
		{To: feeToken.Hex(), Data: transfer(evBob, 97)},
		{To: evToken.Hex(), Data: transfer(evBob, 1)},
	}}
	markRefused(&e, tokenMoves(logs), evAccount)
	want := []bool{false, true, false, true, true}
	for i, c := range e.Calls {
		if c.Refused != want[i] {
			t.Errorf("call %d refused %v, want %v", i, c.Refused, want[i])
		}
	}
	e.Success = false
	markRefused(&e, tokenMoves(logs), evAccount)
	for i, c := range e.Calls {
		if c.Refused {
			t.Errorf("call %d of a failed batch refused", i)
		}
	}
}

// TestBatchFailure: the account's own errors are read, the failing call
// and its reason told (L19).
func TestBatchFailure(t *testing.T) {
	reason, _ := abi.Arguments{{Type: mustABIType("string")}}.Pack("insufficient balance")
	inner := append([]byte{0x08, 0xc3, 0x79, 0xa0}, reason...)
	data := append(append([]byte{}, errCallFailed.ID[:4]...), mustPack(t, errCallFailed.Inputs, big.NewInt(1), inner)...)
	text, code, call := batchFailure(data)
	if text != "call 2 failed: insufficient balance" || code != "callFailed" || call == nil || *call != 1 {
		t.Errorf("CallFailed: %q %q %v", text, code, call)
	}
	data = append(append([]byte{}, errCallFailed.ID[:4]...), mustPack(t, errCallFailed.Inputs, big.NewInt(0), []byte{})...)
	// No reason in English for every language: the app says it (L-r)
	if text, code, call := batchFailure(data); text != "call 1 failed" || code != "callFailed" || call == nil || *call != 0 {
		t.Errorf("CallFailed without a reason: %q", text)
	}
	if text, code, call := batchFailure(errReserveSpent.ID[:4]); code != "reserveSpent" || text == "" || call != nil {
		t.Errorf("ReserveSpent: %q %q %v", text, code, call)
	}
	if text, code, _ := batchFailure(inner); text != "insufficient balance" || code != "" {
		t.Errorf("a plain revert: %q %q", text, code)
	}
	if text, _, _ := batchFailure(nil); text != "" {
		t.Errorf("out of gas: %q", text)
	}
}

// TestBlockEntriesManyLogs: a transaction with many events lists each
// address once, its roles together, and a batch's token ids are capped
// in an item (I23).
func TestBlockEntriesManyLogs(t *testing.T) {
	var logs []*types.Log
	for i := range 3000 {
		to := util.Address{0x10, byte(i), byte(i >> 8)}
		logs = append(logs, transferLog(evToken, evAccount, to, 1), transferLog(evToken, to, evAccount, 1))
	}
	block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(1), Coinbase: util.Address{0xcb}}).WithBody([]*types.Transaction{types.NewTransaction(0, evToken, new(big.Int), 1, big.NewInt(1), nil)})
	entries := blockEntries(block, types.LatestSignerForChainID(chain2110), types.Receipts{{Status: 1, Logs: logs}}, nil)
	seen := map[util.Address]bool{}
	for _, e := range entries {
		if e.pos == posMined {
			continue
		}
		if seen[e.addr] {
			t.Fatalf("%s listed twice", e.addr.Hex())
		}
		seen[e.addr] = true
		if e.addr == evAccount && e.roles&(roleTokenIn|roleTokenOut) != roleTokenIn|roleTokenOut {
			t.Errorf("the account's roles: %08b", e.roles)
		}
	}
	if len(seen) != 3000+2 {
		t.Errorf("%d addresses", len(seen))
	}
	ids := make([]*big.Int, 500)
	for i := range ids {
		ids[i] = big.NewInt(int64(i))
	}
	batch := &types.Log{Address: evToken, Topics: []util.Hash{topicTransferBatch, addrTopic(evBob), addrTopic(evBob), addrTopic(evAccount)},
		Data: mustPack(t, uint256Arrs, ids, ids)}
	if got := historyTokens([]*types.Log{batch}, evAccount); len(got) != maxHistoryTokens {
		t.Errorf("%d token transfers in an item", len(got))
	}
}

// TestPQCSV: a fee-reserve top-up counts in the fee, not the amount paid;
// one alone is said to be one (M10).
func TestPQCSV(t *testing.T) {
	gasKey := util.Address{0x9a}
	e := HistoryExecution{Success: true, Known: true, FeeWei: "10", FeePaid: true, Calls: []HistoryCall{
		{To: gasKey.Hex(), ValueWei: "100", Role: "feeReserve"},
		{To: evBob.Hex(), ValueWei: "1000", Role: "payment"},
	}}
	kind, other, value, fee, net, failed := pqCSV(&HistoryPQ{Executions: []HistoryExecution{e}}, evAccount)
	if kind != "Sent" || util.HexToAddress(other) != evBob || value.Int64() != 1000 || fee.Int64() != 110 || net.Int64() != -1110 || failed {
		t.Errorf("a payment with a top-up: %s %s %v %v %v", kind, other, value, fee, net)
	}
	e.Calls = e.Calls[:1]
	kind, _, value, fee, net, _ = pqCSV(&HistoryPQ{Executions: []HistoryExecution{e}}, evAccount)
	if kind != "Fee reserve top-up" || value.Sign() != 0 || fee.Int64() != 110 || net.Int64() != -110 {
		t.Errorf("a top-up alone: %s %v %v %v", kind, value, fee, net)
	}
	if !pqCallsKnown(HistoryTx{PQ: &HistoryPQ{Executions: []HistoryExecution{e}}}) {
		t.Error("known calls taken as unknown")
	}
	e.Known = false
	if pqCallsKnown(HistoryTx{PQ: &HistoryPQ{Executions: []HistoryExecution{e}}}) {
		t.Error("a batch whose calls nothing says taken as known")
	}
}

// knownAccounts is a strict account check that knows accounts genuine and
// nothing else, as one with listed code and the head's state does.
func knownAccounts(accounts ...util.Address) *pqAccountCheck {
	c := &pqAccountCheck{codes: map[util.Hash]bool{{0xc0}: true}, chainID: chain2110, seen: map[util.Address]bool{}}
	for _, a := range accounts {
		c.seen[a] = true
	}
	return c
}

// TestBlockUses: the tokens a transaction's sender used (the contract it
// called, those that emitted an event), and those a quantum-safe account
// used in an intent sent to it directly that ran there (every contract
// that emitted an event, and its calls' targets), but none in a batch
// that failed, nor in one another contract's call ran: its wrapper's spam
// token isn't the account's (N4, R2). Only an account known genuine by
// the strict check uses anything (R1).
func TestBlockUses(t *testing.T) {
	key, _ := crypto.GenerateKey()
	sender := crypto.PubkeyToAddress(key.PublicKey)
	signer := types.LatestSignerForChainID(chain2110)
	silent := util.Address{0x51}
	spam := util.Address{0x5a}
	lookalike := util.Address{0xb0, 0x01}
	in := testIntent(1, pq.Call{Target: evToken, Value: big.NewInt(0), Data: transferData(evBob, 5)}, pq.Call{Target: silent, Value: big.NewInt(0), Data: []byte{1}})
	sign := func(tx *types.Transaction) *types.Transaction {
		signed, err := types.SignTx(tx, signer, key)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	direct := sign(executeTx(t, evAccount, in))
	wrapper := util.Address{0x77}
	wrapped := sign(executeTx(t, wrapper, in))
	ran := append(executedLogs(t, in, true, nil, 1), transferLog(evToken, evAccount, evBob, 5))
	// The wrapper runs the intent, then a spam token's Transfer out of the
	// account to a look-alike of its payee
	wrappedRan := append(append([]*types.Log{}, ran...), transferLog(spam, evAccount, lookalike, 5))
	failed := executedLogs(t, in, false, nil, 1)
	block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(1)}).WithBody([]*types.Transaction{direct, wrapped, direct})
	receipts := types.Receipts{{Status: 1, Logs: ran}, {Status: 1, Logs: wrappedRan}, {Status: 1, Logs: failed}}

	type use struct {
		addr, token util.Address
		pos         uint32
	}
	uses := func(accounts *pqAccountCheck) map[use]byte {
		got := map[use]byte{}
		for _, u := range blockUses(block, signer, receipts, accounts) {
			got[use{u.addr, u.token, u.pos}] = u.how
		}
		return got
	}
	sent := map[use]byte{
		{sender, evAccount, 0}: useSent, {sender, evToken, 0}: useSent,
		{sender, wrapper, 1}: useSent, {sender, evAccount, 1}: useSent, {sender, evToken, 1}: useSent, {sender, spam, 1}: useSent,
		{sender, evAccount, 2}: useSent,
	}
	want := maps.Clone(sent)
	want[use{evAccount, evToken, 0}] = useRan
	want[use{evAccount, silent, 0}] = useRan
	if got := uses(knownAccounts(evAccount)); !reflect.DeepEqual(got, want) {
		t.Fatalf("uses\n got %v\nwant %v", got, want)
	}
	// Known genuine or not, a wrapper is never the account's
	if got := uses(knownAccounts(evAccount, wrapper)); !reflect.DeepEqual(got, want) {
		t.Fatalf("uses with the wrapper genuine\n got %v\nwant %v", got, want)
	}
	// An account not genuine, or one it can't tell for genuine, used
	// nothing: none checked, a lenient check of a chain that lists no
	// account code (the index's on one), one whose state it can't read,
	// one whose code it read and isn't listed
	unlisted := knownAccounts()
	unlisted.seen[evAccount] = false
	for name, accounts := range map[string]*pqAccountCheck{
		"none":     nil,
		"lenient":  {chainID: chain2110, lenient: true, seen: map[util.Address]bool{}},
		"no state": knownAccounts(),
		"unlisted": unlisted,
	} {
		if got := uses(accounts); !reflect.DeepEqual(got, sent) {
			t.Fatalf("%s: uses\n got %v\nwant %v", name, got, sent)
		}
	}
	// Without the receipts, only what the sender called
	if uses := blockUses(block, signer, nil, knownAccounts(evAccount)); len(uses) != 3 {
		t.Fatalf("without receipts: %+v", uses)
	}
}

// TestAccountCheckPastHead (R65): read at a head behind the block looked
// at, an address not genuine there can't be told for not genuine (it may
// be deployed since), and the check is unsure; one genuine at the head is
// genuine in any block. At or below the head, it's told as read.
func TestAccountCheckPastHead(t *testing.T) {
	other := util.Address{0x07}
	c := knownAccounts(evAccount)
	c.seen[other] = false
	c.opened, c.head = true, 5
	c.forBlock(5)
	if ok, told := c.tell(other); ok || !told || c.unsure {
		t.Fatalf("at the head: %v, %v, unsure %v", ok, told, c.unsure)
	}
	c.forBlock(6)
	if ok, told := c.tell(evAccount); !ok || !told || c.unsure {
		t.Fatalf("a genuine one past the head: %v, %v, unsure %v", ok, told, c.unsure)
	}
	if ok, told := c.tell(other); ok || told || !c.unsure {
		t.Fatalf("one not genuine at the head, past it: %v, %v, unsure %v", ok, told, c.unsure)
	}
	if c.known(other) {
		t.Fatal("known past the head")
	}
	c.lenient = true
	if !c.genuine(other) {
		t.Fatal("the index's lenient check doesn't take it, to look again")
	}
	c.forBlock(4)
	if c.unsure {
		t.Fatal("unsure carried to the next block")
	}
	if c.canTell(6) {
		t.Fatal("can tell with no state")
	}
}

// TestBlockUsesLinear: a transaction whose K contracts each emit an
// Executed of their own, saying it ran, makes uses that grow with K, not
// K², and none by any of them: on a chain that lists no account code (the
// index's lenient check takes every address there), and on one where all
// of them were known genuine, only the account the transaction is sent to
// counts (R1).
func TestBlockUsesLinear(t *testing.T) {
	key, _ := crypto.GenerateKey()
	signer := types.LatestSignerForChainID(chain2110)
	in := testIntent(1, pq.Call{Target: evToken, Value: big.NewInt(0), Data: transferData(evBob, 5)})
	tx, err := types.SignTx(executeTx(t, evAccount, in), signer, key)
	if err != nil {
		t.Fatal(err)
	}
	const k = 2000
	logs := executedLogs(t, in, true, nil, 1)
	emitters := map[util.Address]bool{}
	for i := range k {
		var a util.Address
		binary.BigEndian.PutUint32(a[16:], uint32(i+1))
		emitters[a] = true
		l := *logs[0]
		l.Address = a
		logs = append(logs, &l)
	}
	block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(1)}).WithBody([]*types.Transaction{tx})
	receipts := types.Receipts{{Status: 1, Logs: logs}}

	lenient := &pqAccountCheck{chainID: chain2110, lenient: true, seen: map[util.Address]bool{}}
	uses := blockUses(block, signer, receipts, lenient)
	if len(uses) != k+1 {
		t.Fatalf("%d uses with no account code listed, want %d", len(uses), k+1)
	}
	for _, u := range uses {
		if u.how&useRan != 0 {
			t.Fatalf("a use by an intent with no account code listed: %+v", u)
		}
	}

	all := knownAccounts(evAccount)
	for a := range emitters {
		all.seen[a] = true
	}
	uses = blockUses(block, signer, receipts, all)
	ran := 0
	for _, u := range uses {
		if u.how&useRan == 0 {
			continue
		}
		if u.addr != evAccount {
			t.Fatalf("a use by an emitter the transaction isn't sent to: %+v", u)
		}
		ran++
	}
	// The account: each emitter, and its call's target
	if ran != k+1 || len(uses) > 2*k+2 {
		t.Fatalf("%d uses, %d by the account's intent", len(uses), ran)
	}
}
