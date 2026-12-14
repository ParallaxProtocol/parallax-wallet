// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"math/big"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

// What a transaction's events say of an account, beyond its sender and
// recipient (PQ-ACCOUNT-SPEC.md §10.2): the token transfers to or from it,
// and, for a quantum-safe account, the intents it ran and the LAX it
// received. Its own events say it; the transaction's input is read only
// when it calls the account's execute directly, since a miner or a
// front-runner may wrap the call in a contract of its own.

// maxHistoryFailure bounds the failed call's revert data an item keeps.
const maxHistoryFailure = 256

var (
	evExecuted = pq.AccountABI.Events["Executed"]
	evRefunded = pq.AccountABI.Events["Refunded"]
	evReceived = pq.AccountABI.Events["Received"]

	// ERC-20 transfer(address,uint256) and transferFrom(address,address,uint256)
	selTransfer     = []byte{0xa9, 0x05, 0x9c, 0xbb}
	selTransferFrom = []byte{0x23, 0xb8, 0x72, 0xdd}

	uint256Pair = abi.Arguments{{Type: mustABIType("uint256")}, {Type: mustABIType("uint256")}}
	uint256Arrs = abi.Arguments{{Type: mustABIType("uint256[]")}, {Type: mustABIType("uint256[]")}}
)

func mustABIType(s string) abi.Type {
	t, err := abi.NewType(s, "", nil)
	if err != nil {
		panic(err)
	}
	return t
}

// historyTokens are the token transfers in logs to or from addr.
func historyTokens(logs []*types.Log, addr util.Address) []HistoryToken {
	var out []HistoryToken
	for _, l := range logs {
		from, to, ok := tokenParties(l)
		if !ok || (from != addr && to != addr) {
			continue
		}
		base := HistoryToken{Token: l.Address.Hex(), From: from.Hex(), To: to.Hex()}
		switch l.Topics[0] {
		case topicTransfer:
			if len(l.Topics) == 4 {
				base.Standard, base.Amount, base.TokenID = "erc721", "1", l.Topics[3].Big().String()
			} else {
				if len(l.Data) != 32 {
					continue
				}
				base.Standard, base.Amount = "erc20", new(big.Int).SetBytes(l.Data).String()
			}
			out = append(out, base)
		case topicTransferSingle:
			vals, err := uint256Pair.Unpack(l.Data)
			if err != nil {
				continue
			}
			base.Standard, base.TokenID, base.Amount = "erc1155", vals[0].(*big.Int).String(), vals[1].(*big.Int).String()
			out = append(out, base)
		case topicTransferBatch:
			vals, err := uint256Arrs.Unpack(l.Data)
			if err != nil {
				continue
			}
			ids, amounts := vals[0].([]*big.Int), vals[1].([]*big.Int)
			for i := 0; i < len(ids) && i < len(amounts); i++ {
				t := base
				t.Standard, t.TokenID, t.Amount = "erc1155", ids[i].String(), amounts[i].String()
				out = append(out, t)
			}
		}
	}
	return out
}

// historyPQ reads a quantum-safe account's events in one transaction:
// each Executed with the Refunded after it, and each Received. It is nil
// when the account emitted none of them.
func historyPQ(tx *types.Transaction, chainID *big.Int, sender util.Address, logs []*types.Log, addr util.Address) *HistoryPQ {
	var out HistoryPQ
	// The input, when it is execute on the account itself
	var direct *pq.SignedIntent
	if to := tx.To(); to != nil && *to == addr {
		direct, _ = pq.UnpackExecute(tx.Data())
	}
	for i, l := range logs {
		if l.Address != addr || len(l.Topics) == 0 {
			continue
		}
		switch l.Topics[0] {
		case evReceived.ID:
			vals, err := evReceived.Inputs.NonIndexed().Unpack(l.Data)
			if err != nil || len(l.Topics) != 2 {
				continue
			}
			out.Received = append(out.Received, HistoryReceived{
				From:     util.BytesToAddress(l.Topics[1].Bytes()).Hex(),
				ValueWei: vals[0].(*big.Int).String(),
			})
		case evExecuted.ID:
			vals, err := evExecuted.Inputs.NonIndexed().Unpack(l.Data)
			if err != nil || len(l.Topics) != 2 {
				continue
			}
			digest := vals[0].([32]byte)
			e := HistoryExecution{
				Nonce:     l.Topics[1].Big().Uint64(),
				Digest:    util.Hash(digest).Hex(),
				Success:   vals[1].(bool),
				FeeWei:    "0",
				Submitter: sender.Hex(),
				Calls:     []HistoryCall{},
			}
			if !e.Success {
				e.Failure = failureText(vals[2].([]byte))
			}
			// Its payout is the next log the account emits
			for _, r := range logs[i+1:] {
				if r.Address != addr || len(r.Topics) != 2 || r.Topics[0] != evRefunded.ID {
					continue
				}
				if rv, err := evRefunded.Inputs.NonIndexed().Unpack(r.Data); err == nil {
					e.FeeTo = util.BytesToAddress(r.Topics[1].Bytes()).Hex()
					e.FeeWei = rv[0].(*big.Int).String()
					e.FeePaid = rv[1].(bool)
				}
				break
			}
			if direct != nil && direct.Intent.Nonce.IsUint64() && direct.Intent.Nonce.Uint64() == e.Nonce &&
				direct.Intent.Digest(chainID, addr) == digest {
				e.Direct, e.Known = true, true
				e.Calls = historyCalls(direct.Intent.Calls)
				e.Cancel = len(e.Calls) == 0
			}
			out.Executions = append(out.Executions, e)
		}
	}
	if len(out.Executions) == 0 && len(out.Received) == 0 {
		return nil
	}
	for i := range out.Executions {
		markRefused(&out.Executions[i], logs, addr)
	}
	return &out
}

// executedCalls are the calls of a quantum-safe account's intent that ran
// in tx, and the account: tx is execute on the account itself (its own
// fee reserve's submission) and the account says its batch ran. A relay
// service's submission wraps the call in its own, which isn't read: its
// payees go unlisted.
func executedCalls(tx *types.Transaction, logs []*types.Log) (util.Address, []pq.Call) {
	to := tx.To()
	if to == nil {
		return util.Address{}, nil
	}
	ran := false
	for _, l := range logs {
		if l.Address != *to || len(l.Topics) != 2 || l.Topics[0] != evExecuted.ID {
			continue
		}
		if vals, err := evExecuted.Inputs.NonIndexed().Unpack(l.Data); err == nil && vals[1].(bool) {
			ran = true
		}
	}
	if !ran {
		return util.Address{}, nil
	}
	si, err := pq.UnpackExecute(tx.Data())
	if err != nil {
		return util.Address{}, nil
	}
	return *to, si.Intent.Calls
}

// historyPaid is the LAX a quantum-safe account's payment in tx paid addr
// from inside its call (executedCalls): received, though addr is neither
// the transaction's sender nor its recipient.
func historyPaid(tx *types.Transaction, logs []*types.Log, addr util.Address) []HistoryReceived {
	acct, calls := executedCalls(tx, logs)
	if acct == addr {
		return nil
	}
	var out []HistoryReceived
	for _, c := range calls {
		if c.Target == addr && c.Value != nil && c.Value.Sign() > 0 {
			out = append(out, HistoryReceived{From: acct.Hex(), ValueWei: c.Value.String()})
		}
	}
	return out
}

// historyCalls are an intent's calls as history shows them.
func historyCalls(calls []pq.Call) []HistoryCall {
	out := make([]HistoryCall, 0, len(calls))
	for _, c := range calls {
		hc := HistoryCall{To: c.Target.Hex(), ValueWei: "0"}
		if c.Value != nil {
			hc.ValueWei = c.Value.String()
		}
		if len(c.Data) > 0 {
			hc.Data = hexutil.Encode(c.Data)
		}
		out = append(out, hc)
	}
	return out
}

// markRefused flags the token transfers of a batch that ran whose token
// emitted no matching Transfer: some return false instead of reverting,
// and the account takes any call that doesn't revert as done (§10.2).
func markRefused(e *HistoryExecution, logs []*types.Log, addr util.Address) {
	if !e.Success {
		return
	}
	for i := range e.Calls {
		c := &e.Calls[i]
		data, err := hexutil.Decode(c.Data)
		if c.Data == "" || err != nil || len(data) < 4 {
			continue
		}
		var from, to util.Address
		var amount *big.Int
		switch {
		case bytes.Equal(data[:4], selTransfer) && len(data) == 4+64:
			from, to, amount = addr, util.BytesToAddress(data[4:36]), new(big.Int).SetBytes(data[36:68])
		case bytes.Equal(data[:4], selTransferFrom) && len(data) == 4+96:
			from, to, amount = util.BytesToAddress(data[4:36]), util.BytesToAddress(data[36:68]), new(big.Int).SetBytes(data[68:100])
		default:
			continue
		}
		token := util.HexToAddress(c.To)
		found := false
		for _, l := range logs {
			if l.Address != token || len(l.Topics) != 3 || l.Topics[0] != topicTransfer || len(l.Data) != 32 {
				continue
			}
			if util.BytesToAddress(l.Topics[1].Bytes()) == from && util.BytesToAddress(l.Topics[2].Bytes()) == to &&
				new(big.Int).SetBytes(l.Data).Cmp(amount) == 0 {
				found = true
				break
			}
		}
		c.Refused = !found
	}
}

// failureText is a failed batch's revert data as history shows it: its
// reason when it has one, else the data, cut short.
func failureText(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	if s, err := abi.UnpackRevert(data); err == nil {
		if len(s) > maxHistoryFailure {
			s = s[:maxHistoryFailure]
		}
		return s
	}
	if len(data) > maxHistoryFailure {
		data = data[:maxHistoryFailure]
	}
	return hexutil.Encode(data)
}

// historyDirections are what an item is to addr: outgoing (it sent the
// transaction, ran an intent in it, or a token left it) and incoming (it
// received the transaction's LAX, a Received, or a token).
func historyDirections(it HistoryTx, addr util.Address) (in, out bool) {
	if it.Kind == "mined" {
		return false, false
	}
	fromMe := it.From != "" && util.HexToAddress(it.From) == addr
	toMe := it.To != "" && util.HexToAddress(it.To) == addr
	if it.PQ != nil {
		out = len(it.PQ.Executions) > 0
		in = len(it.PQ.Received) > 0
		// A plain transaction to the account is what makes its Received
		toMe = false
	}
	in = in || len(it.Paid) > 0
	out = out || fromMe
	in = in || toMe
	for _, t := range it.Tokens {
		out = out || util.HexToAddress(t.From) == addr
		in = in || util.HexToAddress(t.To) == addr
	}
	return in, out
}

// historyFailed is whether an item failed: its transaction, or a batch
// it ran.
func historyFailed(it HistoryTx) bool {
	if it.Failed {
		return true
	}
	if it.PQ != nil {
		for _, e := range it.PQ.Executions {
			if !e.Success {
				return true
			}
		}
	}
	return false
}

// keepItem is the filter's check on an item itself, after the index's on
// its roles, which can't tell an account's own events apart.
func (q *histQuery) keepItem(it HistoryTx) bool {
	switch q.filter {
	case "in":
		in, out := historyDirections(it, q.addr)
		return in && !out
	case "out":
		_, out := historyDirections(it, q.addr)
		return out
	case "failed":
		return historyFailed(it)
	}
	return true
}
